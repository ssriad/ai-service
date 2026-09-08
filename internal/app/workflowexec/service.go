// Package workflowexec is the Workflow Engine's execution loop
// ([07 §3.9.1]) — the WORKER side of "PG->>Q: outbox relay publishes
// task", "Q->>W: deliver (lease acquired)", through "W->>PG: BEGIN ·
// append NodeCompleted · enqueue next tasks · COMMIT" — AND [07 §3.12]'s
// suspension mechanics (timer / wait_event / wait_approval).
//
// L2 application layer: orchestrates internal/domain/workflow's pure fold
// (Fold/ProjectHistory/ReadyNodes), the already-built Execution Graph
// read/write ports (ports.GraphReader.History, ports.Tx.Graph().Append),
// the already-built run-principal rehydration (ports.RunReader), capability
// invocation via the SAME capreg resolution path the orchestrator already
// uses ([05 §3.3.2]) and the SAME toolexec.Service the orchestrator already
// dispatches through ([09 §3.6.1]), and internal/domain/approval's HITL
// protocol ([09 §3.9]) — no new capability-invocation or approval
// machinery, only a new caller of what already exists.
//
// The uniform pipeline ([07 §3.4.1]'s diagram): EVERY node reaching
// Completed passes through Scheduled -> Running -> Completed, including a
// resumed wait — "Waiting -> Ready: condition met" re-enters at the SAME
// Ready state a freshly-advanced node starts from, not a separate path.
// A capability node's Running step invokes a capability; a wait node's
// Running step has nothing to invoke — it reads back the ALREADY-CAPTURED
// outcome (the event payload, the approval decision, the timer firing)
// from workflow_waits and records it. Dispatch, verification-on-pickup,
// and history recording are identical either way; only what happens
// during "Running" differs by node type.
//
// Scope, decided explicitly (this increment): dependency-graph advancement
// (evaluating a Definition's Edges against folded state to enqueue newly-
// Ready nodes, including a fresh instance's own entry points) and all
// three wait mechanisms end to end — registration on Ready, durable detail
// (migration 0012), and resume (ResumeApproval/ResumeEvent/ResumeTimer).
// Deliberately NOT here (named follow-ups): the generic API's gRPC surface
// ([07 §3.16] StartInstance/SignalInstance/etc. — AdvanceInstance and the
// three Resume methods below are the INTERNAL Go entry points that
// surface will call, not gRPC handlers themselves); retry/backoff
// scheduling after a clean Failed node; the grant-ceiling half of
// ExecutionContext re-validation ([07 I12]), deferred pending a
// ConfigurationProvider exactly as ADR-0045 already recorded; non-
// capability, non-wait node types (sequence/parallel/condition/etc.) and
// condition/switch branch evaluation (so a Pending node with an untaken
// conditional dependency never becomes Ready — a real, named gap
// internal/domain/workflow/advance.go's own doc comment already states);
// compensation, child workflows.
package workflowexec

import (
	"encoding/json"
	"time"

	"context"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/approval"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/plan"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeCancelRun / ScopeResolveApproval are the authorization scopes
// required for RunService's own CancelRun/ResolveApproval RPCs ([20 §3],
// [18 §3.4]) — deny by default, checked by THIS service, never assumed by
// the transport, mirroring internal/app/orchestrator.ScopeStartRun's own
// discipline exactly. Not checked by CancelInstance/ResumeApproval
// themselves: those are also called with a tenant-bound but
// principal-less bootstrap context by the timer poller and the
// JetStream task consumer, which have no caller principal to check a
// scope against — enforcement belongs at the RPC-facing entry point
// where a real principal exists.
const (
	ScopeCancelRun       = "run.cancel"
	ScopeResolveApproval = "run.approve"
)

// InstanceInfo is a workflow instance's own durable metadata — NOT its
// history (that is ports.GraphReader.History) — just enough for the
// executor to know which tenant, which run's principal to rehydrate from,
// and which Definition governs it.
type InstanceInfo struct {
	TenantID         string
	OriginatingRunID string
	DefinitionID     string
}

// InstanceReader reads a workflow instance's own row
// (workflow_instances, [A5 §4.5]) — deliberately separate from
// ports.GraphReader, which reads the INSTANCE's HISTORY, a different
// table entirely conceptually even though both are Execution-Graph-
// adjacent.
type InstanceReader interface {
	Instance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (InstanceInfo, error)
}

// DefinitionReader reads a workflow definition's stored graph
// (workflow_definitions, [A5 §4.5]) and decodes it into the pure domain
// shape ([07 §3.2] "a definition is a data structure the engine
// interprets").
type DefinitionReader interface {
	Definition(ctx context.Context, ec *execctx.ExecutionContext, definitionID string) (workflow.Definition, error)
}

// Wait kinds — the closed set migration 0012's CHECK constraint also
// enforces at the storage layer.
const (
	WaitKindTimer    = "timer"
	WaitKindEvent    = "wait_event"
	WaitKindApproval = "wait_approval"
)

// WaitInfo is a Waiting node's durable detail (migration 0012,
// [07 §3.12]) — what kind of wait it is, and, once Resolve has run, the
// captured outcome (Detail) a resumed node's Scheduled->Running->
// Completed pass reads to know what actually happened.
type WaitInfo struct {
	Kind           string // WaitKindTimer | WaitKindEvent | WaitKindApproval
	CorrelationKey string
	FireAt         time.Time
	Detail         []byte
	Resolved       bool
}

// WaitReader reads a node's registered wait — deliberately separate from
// ports.WorkflowWaitWriter (a Tx method, write-only): this is an
// outside-a-transaction read, the same split GraphReader/GraphAppender
// already draw.
type WaitReader interface {
	Wait(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string) (WaitInfo, error)
}

// CapabilityRegistrySource mirrors internal/app/orchestrator's own port of
// the same name exactly — the executor resolves capabilities through the
// identical snapshot-then-resolve path, never a parallel one.
type CapabilityRegistrySource interface {
	Snapshot() capreg.Registry
}

// CapabilityInvoker executes one resolved capability. Deliberately typed
// to EXACTLY match *internal/app/toolexec.Service's own Invoke method —
// that concrete service satisfies this interface with no wrapper, reusing
// its already-real policy-gate scope resolution ([09 §3.8]) rather than
// this package reinventing capability dispatch.
type CapabilityInvoker interface {
	Invoke(ctx context.Context, ec *execctx.ExecutionContext, req apptoolexec.InvokeRequest) (apptoolexec.InvokeOutcome, error)
}

// Service executes dispatched workflow tasks and resumes suspended ones.
type Service struct {
	graph       ports.GraphReader
	instances   InstanceReader
	definitions DefinitionReader
	waits       WaitReader
	runs        ports.RunReader
	uow         ports.UnitOfWork
	registry    CapabilityRegistrySource
	invoker     CapabilityInvoker
	obs         obs.Facilities
}

// New constructs the service.
func New(graph ports.GraphReader, instances InstanceReader, definitions DefinitionReader, waits WaitReader,
	runs ports.RunReader, uow ports.UnitOfWork, registry CapabilityRegistrySource, invoker CapabilityInvoker,
	o obs.Facilities) (*Service, error) {
	if graph == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_GRAPH_REQUIRED")
	}
	if instances == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_INSTANCES_REQUIRED")
	}
	if definitions == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_DEFINITIONS_REQUIRED")
	}
	if waits == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_WAITS_REQUIRED")
	}
	if runs == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_RUNS_REQUIRED")
	}
	if uow == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_UOW_REQUIRED")
	}
	if registry == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_REGISTRY_REQUIRED")
	}
	if invoker == nil {
		return nil, perr.New(perr.Invalid, "WORKFLOWEXEC_INVOKER_REQUIRED")
	}
	return &Service{
		graph: graph, instances: instances, definitions: definitions, waits: waits, runs: runs,
		uow: uow, registry: registry, invoker: invoker, obs: o,
	}, nil
}

// InstanceTask is what a workflow-task consumer hands ExecuteTask —
// deliberately not relay.TaskPayload directly, so this package does not
// import an adapter-layer wire type ([03 §9.1]).
type InstanceTask struct {
	InstanceID string
	NodeID     string
	Attempt    int
}

// nodeCompletionPayload is the Payload of a workflow-subgraph Execution
// Graph append — execution.WorkflowNodePayload plus enough of the outcome
// to audit and replay-project from, without re-invoking the capability or
// re-evaluating the wait ([07 §3.9.2] "replay reads captured results").
type nodeCompletionPayload struct {
	NodeID         string `json:"node_id"`
	ToState        string `json:"to_state"`
	CapabilityID   string `json:"capability_id,omitempty"`
	ResultRef      string `json:"result_ref,omitempty"`
	FailureClass   string `json:"failure_class,omitempty"`
	FailureCode    string `json:"failure_code,omitempty"`
	WaitKind       string `json:"wait_kind,omitempty"`
	CorrelationKey string `json:"correlation_key,omitempty"`
}

// loadedInstance is the shared context every entry point below assembles
// first: the instance's tenant-rooted ExecutionContext, its Definition,
// and its currently-folded per-node state — loading these is identical
// whether the caller is dispatching a task or resuming a wait.
type loadedInstance struct {
	tenantEC *execctx.ExecutionContext
	info     InstanceInfo
	def      workflow.Definition
	nodeIDs  []workflow.NodeID
	states   map[workflow.NodeID]workflow.NodeExecution
}

func (s *Service) load(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID string) (loadedInstance, error) {
	info, err := s.instances.Instance(ctx, bootstrapEC, instanceID)
	if err != nil {
		return loadedInstance{}, err
	}
	tenantEC, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(info.TenantID), Correlation: instanceID})
	if err != nil {
		return loadedInstance{}, err
	}
	def, err := s.definitions.Definition(ctx, tenantEC, info.DefinitionID)
	if err != nil {
		return loadedInstance{}, err
	}
	nodeIDs := make([]workflow.NodeID, 0, len(def.Nodes()))
	for _, n := range def.Nodes() {
		nodeIDs = append(nodeIDs, n.ID())
	}
	history, err := s.graph.History(ctx, tenantEC, instanceID)
	if err != nil {
		return loadedInstance{}, err
	}
	transitions, err := workflow.ProjectHistory(history)
	if err != nil {
		return loadedInstance{}, err
	}
	states, err := workflow.Fold(nodeIDs, transitions)
	if err != nil {
		return loadedInstance{}, err
	}
	return loadedInstance{tenantEC: tenantEC, info: info, def: def, nodeIDs: nodeIDs, states: states}, nil
}

func (li loadedInstance) node(id workflow.NodeID) (workflow.Node, bool) {
	for _, n := range li.def.Nodes() {
		if n.ID() == id {
			return n, true
		}
	}
	return workflow.Node{}, false
}

// AdvanceInstance seeds a freshly-started instance's own entry-point
// nodes (those with no incoming dependency edge) — the ONE thing that
// must happen before ExecuteTask ever has anything to dispatch. This is
// the internal counterpart of [07 §3.16]'s StartInstance; the gRPC
// surface itself is a separate, later increment, but its handler's job
// once an instance row exists reduces to calling this.
func (s *Service) AdvanceInstance(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID string) error {
	li, err := s.load(ctx, bootstrapEC, instanceID)
	if err != nil {
		return err
	}
	return s.advance(ctx, li)
}

// advance computes every node newly eligible for Ready ([07 §3.6]
// dependency-edge satisfaction) and dispatches each: a capability node
// gets a Ready history event plus a workflow_tasks row; a wait-type node
// (which never dispatches on Ready — [07 §3.12] "Waiting is free") gets
// its wait registered directly, going straight to Waiting. Called after
// AdvanceInstance's own seeding and after every terminal node transition
// (Completed/Failed/Skipped) ExecuteTask/resume produce.
func (s *Service) advance(ctx context.Context, li loadedInstance) error {
	instanceID := instanceIDOf(li)
	for _, id := range workflow.ReadyNodes(li.def, li.states) {
		n, ok := li.node(id)
		if !ok {
			return perr.New(perr.Internal, "WORKFLOWEXEC_READY_NODE_NOT_IN_DEFINITION", perr.I("node_id", string(id)))
		}
		readyPayload, err := json.Marshal(nodeCompletionPayload{NodeID: string(id), ToState: string(workflow.NodeStateReady)})
		if err != nil {
			return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
		}

		if isWaitType(n.Type()) {
			// [07 §3.4.1] a wait-type node's OWN diagram edge is
			// Ready -> Waiting: "timer / event / approval" — it still
			// passes through Ready first (Pending -> Waiting directly is
			// not a legal transition, [07 §3.4.1]'s diagram has no such
			// edge), it simply never reaches Scheduled. Both the Ready
			// append and the wait's own Ready->Waiting append + Register
			// happen in ONE transaction — nothing observes the
			// intermediate Ready state, so there is no reason to split
			// them across two commits.
			w, waitingPayload, err := s.buildWait(li, n)
			if err != nil {
				return err
			}
			if err := s.uow.Do(ctx, li.tenantEC, func(tx ports.Tx) error {
				if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
					RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
					Type: execution.NodeReady, Stage: "workflow_execution", ReplayRelevant: true, Payload: readyPayload,
				}); err != nil {
					return err
				}
				if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
					RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
					Type: execution.NodeWaiting, Stage: "workflow_execution", ReplayRelevant: true, Payload: waitingPayload,
				}); err != nil {
					return err
				}
				return tx.WorkflowWaits().Register(ctx, li.tenantEC, w)
			}); err != nil {
				return err
			}
			continue
		}

		scheduledPayload, err := json.Marshal(nodeCompletionPayload{NodeID: string(id), ToState: string(workflow.NodeStateScheduled)})
		if err != nil {
			return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
		}
		if err := s.uow.Do(ctx, li.tenantEC, func(tx ports.Tx) error {
			if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
				RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
				Type: execution.NodeReady, Stage: "workflow_execution", ReplayRelevant: true, Payload: readyPayload,
			}); err != nil {
				return err
			}
			// [07 §3.4.1] "Ready -> Scheduled: task enqueued" — this
			// transition belongs HERE, at the moment the workflow_tasks
			// row is created, not at pickup time: "task enqueued" is
			// true the instant the row exists, and ExecuteTask's own
			// verification-on-pickup ([07 §3.9.2]) needs a REAL
			// Scheduled state in history to check against.
			if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
				RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
				Type: execution.NodeScheduled, Stage: "workflow_execution", ReplayRelevant: true, Payload: scheduledPayload,
			}); err != nil {
				return err
			}
			return tx.WorkflowTasks().EnqueueTask(ctx, li.tenantEC, ports.WorkflowTask{InstanceID: instanceID, NodeID: string(id)})
		}); err != nil {
			return err
		}
	}
	return nil
}

// instanceIDOf recovers the instance id advance/beginWait need for
// WorkflowTask/WorkflowWait rows — loadedInstance itself does not carry
// it as a bare field (it is threaded through as the History/AppendNode
// WorkflowInstanceID instead); centralized here so a future refactor of
// loadedInstance's shape only needs to change one place. Currently
// equivalent to li.tenantEC.Correlation(), set to instanceID in load().
func instanceIDOf(li loadedInstance) string { return li.tenantEC.Correlation() }

func isWaitType(t workflow.NodeType) bool {
	return t == workflow.NodeWaitApproval || t == workflow.NodeWaitEvent || t == workflow.NodeTimer
}

// buildWait computes a wait-type node's WorkflowWait registration and its
// Ready->Waiting history payload — a PURE step (no I/O), so advance can
// compose it into the SAME transaction as the node's own Ready append
// ([07 I15]) rather than this function opening a second one.
func (s *Service) buildWait(li loadedInstance, n workflow.Node) (ports.WorkflowWait, []byte, error) {
	instanceID := instanceIDOf(li)
	deadline := li.tenantEC.Clock().Now().Add(time.Duration(n.Timeout().DefaultMillis) * time.Millisecond)

	w := ports.WorkflowWait{InstanceID: instanceID, NodeID: string(n.ID())}
	switch n.Type() {
	case workflow.NodeTimer:
		w.Kind = WaitKindTimer
		w.FireAt = li.tenantEC.Clock().Now().Add(time.Duration(n.TimerMaxHorizonMs()) * time.Millisecond)
	case workflow.NodeWaitEvent:
		w.Kind = WaitKindEvent
		// The correlation key is tenant-scoped by construction
		// ([07 I13]): WorkflowWaitWriter.Register/Resolve always operate
		// within a tenant-bound ExecutionContext, and the durable row
		// itself carries tenant_id, so a lookup can never cross tenants
		// even though the key STRING here is just instance+node — a
		// caller wiring the actual SignalInstance path (a later
		// increment) supplies the real business correlation key at
		// registration; this executor does not invent one.
		w.CorrelationKey = string(n.ID())
		w.FireAt = deadline
	case workflow.NodeWaitApproval:
		w.Kind = WaitKindApproval
		// A wait_approval node is not necessarily gating a specific
		// capability/tool call — [07 §3.5] describes it as its own node
		// type, generically "suspend until a human decision," so
		// n.CapabilityKind() is not guaranteed populated (only a
		// `capability` node requires one, NewNode's own validation).
		// The node's own ID stands in as the opaque ToolID/CapabilityID
		// identity ([09 §3.9.1]'s Binding fields are documented as
		// opaque strings), and the digest binds over the node's
		// DEFINITION-TIME input bindings (JSON-encoded) — approving
		// "this node, as defined," not fully-resolved runtime arguments
		// (resolving a Binding against upstream node outputs is
		// separate, unbuilt logic; a real, named limitation, not a
		// fabricated resolution).
		inputBytes, err := json.Marshal(n.Inputs())
		if err != nil {
			return ports.WorkflowWait{}, nil, perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
		}
		req := approval.Request{
			Binding: approval.Binding{
				RunID: li.info.OriginatingRunID, StepID: string(n.ID()),
				ToolID: string(n.ID()), Digest: approval.DigestArguments(inputBytes),
			},
			CapabilityID: string(n.ID()), SideEffectClass: string(n.CapabilitySideEffect()),
			Summary:            "workflow node " + string(n.ID()) + " requires approval",
			DeadlineUnixMillis: deadline.UnixMilli(),
		}
		a, err := approval.NewRequest(req)
		if err != nil {
			return ports.WorkflowWait{}, nil, err
		}
		detail, err := approval.EncodeApproval(a)
		if err != nil {
			return ports.WorkflowWait{}, nil, err
		}
		w.Detail = detail
		w.FireAt = deadline
	}

	waitingPayload, err := json.Marshal(nodeCompletionPayload{
		NodeID: string(n.ID()), ToState: string(workflow.NodeStateWaiting), WaitKind: w.Kind, CorrelationKey: w.CorrelationKey,
	})
	if err != nil {
		return ports.WorkflowWait{}, nil, perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	return w, waitingPayload, nil
}

// ExecuteTask implements [07 §3.9.1]'s worker sequence for one dispatched
// task: load history, fold to state, verify the node is still Scheduled,
// rehydrate + validate ExecutionContext, execute (invoke a capability, or
// — for a resumed wait node — read back its already-captured outcome),
// and record the result. A no-op (success, no work) when the node has
// already moved past Scheduled by the time this delivery is processed —
// a duplicate delivery after completion is a no-op, per [07 §3.9.2]
// "Verification on pickup."
//
// bootstrapEC is always execctx.System(...) — matching
// eventconsumer.Service.Subscribe's own reasoning exactly: registering a
// consumer callback is platform-internal at the call site, so the caller
// (this milestone's consumer wiring in cmd/airuntime) supplies a System
// context, and ExecuteTask itself re-derives the REAL tenant-scoped
// ExecutionContext below once the instance's tenant is known.
func (s *Service) ExecuteTask(ctx context.Context, bootstrapEC *execctx.ExecutionContext, task InstanceTask) error {
	li, err := s.load(ctx, bootstrapEC, task.InstanceID)
	if err != nil {
		return err
	}
	targetNodeID := workflow.NodeID(task.NodeID)
	target, ok := li.node(targetNodeID)
	if !ok {
		return perr.New(perr.Invalid, "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION", perr.I("node_id", task.NodeID))
	}
	if target.Type() != workflow.NodeCapability && !isWaitType(target.Type()) {
		return perr.New(perr.Unimplemented, "WORKFLOWEXEC_NODE_TYPE_NOT_SUPPORTED", perr.I("node_type", string(target.Type())))
	}

	nodeExec, ok := li.states[targetNodeID]
	if !ok {
		return perr.New(perr.Invalid, "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION", perr.I("node_id", task.NodeID))
	}
	if nodeExec.State() != workflow.NodeStateScheduled {
		// [07 §3.9.2] "a duplicate delivery after completion is a no-op" —
		// this delivery is stale (the node already advanced past
		// Scheduled by a prior attempt), not a failure.
		s.obs.Log.Info(ctx, li.tenantEC, "workflowexec.task_stale",
			obs.F("instance_id", task.InstanceID), obs.F("node_id", task.NodeID), obs.F("state", string(nodeExec.State())))
		return nil
	}

	// [07 §3.9.4] ExecutionContext rehydration: re-derive from the run's
	// PERSISTED principal, never trust anything the task payload itself
	// carried. Grant-ceiling re-validation (the OTHER half of I12) stays
	// deferred pending ConfigurationProvider — the same, already-named
	// gap ADR-0045 recorded for JWT claim verification.
	principal, err := s.runs.RunPrincipal(ctx, li.tenantEC, li.info.OriginatingRunID)
	if err != nil {
		return err
	}
	runEC, err := execctx.Root(execctx.Config{
		Tenant: shared.TenantID(li.info.TenantID), Principal: principal, Correlation: task.InstanceID, RunID: li.info.OriginatingRunID,
	})
	if err != nil {
		return err
	}

	// [07 §3.4.1] Scheduled -> Running ("lease acquired") is its own
	// history event, appended BEFORE the node's own work, so a crash
	// mid-execution leaves the node durably Running (retryable per
	// §3.10.1's Running->Scheduled edge) rather than falsely still
	// Scheduled.
	startedPayload, err := json.Marshal(nodeCompletionPayload{NodeID: task.NodeID, ToState: string(workflow.NodeStateRunning)})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, runEC, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, runEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeStarted, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: startedPayload,
		})
		return err
	}); err != nil {
		return err
	}

	if isWaitType(target.Type()) {
		return s.completeResumedWait(ctx, li, runEC, task, target)
	}
	return s.invokeCapability(ctx, li, runEC, task, target)
}

// invokeCapability is ExecuteTask's `capability` node branch — resolve,
// dispatch, record — unchanged from Increment 8 except for the final
// step: on success/failure it now also calls advance so newly-Ready
// downstream nodes are enqueued in the SAME flow, closing the gap
// Increment 8 explicitly deferred.
func (s *Service) invokeCapability(ctx context.Context, li loadedInstance, runEC *execctx.ExecutionContext, task InstanceTask, target workflow.Node) error {
	// [05 §3.3.2] resolution, via the SAME capreg path the orchestrator
	// uses — plan.Requirement here is purely capreg.Resolve's matching
	// key, not planning ([07 I16] clarification, docs/07 §5 table).
	requirement, err := plan.NewRequirement(plan.RequirementConfig{
		ID: plan.RequirementID(target.ID()), Kind: target.CapabilityKind(),
		Tags: target.CapabilityTags(), RequiredSideEffect: target.CapabilitySideEffect(),
		RequiredScopes: target.CapabilityRequiredScopes(),
	})
	if err != nil {
		return err
	}
	scope := capreg.ScopeContext{AllPluginsEnabled: true, GrantedScopes: runEC.Principal().Scopes}
	resolution := s.registry.Snapshot().Resolve(requirement, scope)
	winner, ok := capreg.Pin(resolution.Candidates, "")
	if !ok {
		return s.recordFailure(ctx, li, runEC, task, "", "no_capability_satisfies_requirement")
	}

	outcome, invokeErr := s.invoker.Invoke(ctx, runEC, apptoolexec.InvokeRequest{
		CapabilityID: winner.Descriptor.ID(), Descriptor: winner.Descriptor,
	})
	if invokeErr != nil {
		return invokeErr
	}
	if outcome.Failed {
		return s.recordFailure(ctx, li, runEC, task, string(outcome.Failure.Category), outcome.Failure.Detail)
	}

	payload, err := json.Marshal(nodeCompletionPayload{
		NodeID: task.NodeID, ToState: string(workflow.NodeStateCompleted),
		CapabilityID: winner.Descriptor.ID().String(), ResultRef: outcome.Result.Reference(),
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, runEC, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, runEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeCompleted, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: payload,
		})
		return err
	}); err != nil {
		return err
	}
	return s.reloadAndAdvance(ctx, li)
}

// completeResumedWait is ExecuteTask's wait-type branch: a wait node only
// ever reaches Scheduled via a resume path (ResumeApproval/ResumeEvent/
// ResumeTimer below) that has ALREADY resolved its workflow_waits row —
// there is nothing to invoke here, only the captured outcome to read back
// and record ([07 §3.4.1] "Running --> Completed: result captured").
func (s *Service) completeResumedWait(ctx context.Context, li loadedInstance, runEC *execctx.ExecutionContext, task InstanceTask, target workflow.Node) error {
	w, err := s.waits.Wait(ctx, runEC, task.InstanceID, task.NodeID)
	if err != nil {
		return err
	}
	if !w.Resolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_NOT_RESOLVED", perr.I("node_id", task.NodeID))
	}

	failureCode, failed := waitFailure(w)
	if failed {
		return s.recordFailure(ctx, li, runEC, task, w.Kind, failureCode)
	}

	payload, err := json.Marshal(nodeCompletionPayload{
		NodeID: task.NodeID, ToState: string(workflow.NodeStateCompleted), WaitKind: w.Kind, CorrelationKey: w.CorrelationKey,
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, runEC, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, runEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeCompleted, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: payload,
		})
		return err
	}); err != nil {
		return err
	}
	return s.reloadAndAdvance(ctx, li)
}

// waitFailure inspects a resolved wait's captured detail for the
// outcomes that fail the node rather than complete it: a rejected or
// timed-out/invalidated approval ([09 §3.9.1] diagram — only Approved
// continues to Executing/Completed), or a timed-out event wait
// ([07 §3.12] "Timeout: Declared; on_failure decides"). A timer node has
// no failure outcome — firing IS success.
func waitFailure(w WaitInfo) (failureCode string, failed bool) {
	switch w.Kind {
	case WaitKindApproval:
		a, err := approval.DecodeApproval(w.Detail)
		if err != nil {
			return "approval_detail_corrupt", true
		}
		switch a.State() {
		case approval.StateApproved:
			return "", false
		case approval.StateRejected:
			return "rejected", true
		case approval.StateTimedOut:
			return "timed_out", true
		default:
			return "invalidated", true
		}
	case WaitKindEvent:
		var d struct {
			TimedOut bool `json:"timed_out"`
		}
		_ = json.Unmarshal(w.Detail, &d)
		if d.TimedOut {
			return "timed_out", true
		}
		return "", false
	default: // WaitKindTimer
		return "", false
	}
}

// reloadAndAdvance re-loads history (the completion just appended above
// is now part of it) and runs advance — a node's own completion often
// makes ANOTHER node newly Ready, and that enqueue must happen so the
// instance keeps moving without an external trigger.
func (s *Service) reloadAndAdvance(ctx context.Context, li loadedInstance) error {
	fresh, err := s.load(ctx, li.tenantEC, instanceIDOf(li))
	if err != nil {
		return err
	}
	return s.advance(ctx, fresh)
}

// recordFailure appends a NodeFailed history entry ([07 §3.10.1]
// "attempts exhausted -> Failed; on_failure decides" — on_failure ROUTING
// itself stays out of scope: this records the failure; routing to a
// declared on_failure target is separate, later logic). failureClass/
// failureCode are empty for a resolution failure (no capability was ever
// dispatched to fail).
func (s *Service) recordFailure(ctx context.Context, li loadedInstance, ec *execctx.ExecutionContext,
	task InstanceTask, failureClass, failureCode string) error {
	payload, err := json.Marshal(nodeCompletionPayload{
		NodeID: task.NodeID, ToState: string(workflow.NodeStateFailed),
		FailureClass: failureClass, FailureCode: failureCode,
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeFailed, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: payload,
		})
		return err
	}); err != nil {
		return err
	}
	// A Failed node can still unblock siblings sharing a fan-in, or a
	// route(edge) target ([07 §3.4] on_failure) — advancing after a
	// failure, not only a success, is required for the same reason
	// Skipped dependencies satisfy downstream nodes ([07 §3.6]).
	return s.reloadAndAdvance(ctx, li)
}

// CancelRun is RunService.CancelRun's ([20 §3]) application-layer
// counterpart: resolve the run's acquired workflow instance ([07 §3.13]
// "a Run acquires a workflow instance when it needs durability," runs.
// workflow_instance_id) and cancel it. Returns
// WORKFLOWEXEC_RUN_HAS_NO_WORKFLOW_INSTANCE for a run that never
// acquired one (e.g. a Direct-dispatch StartRun) — there is nothing this
// package governs to cancel; the caller's own CancelRun-equivalent for a
// non-durable run is a different, existing mechanism this package does
// not touch. ec is the REAL, tenant-and-principal-bound caller context
// ([18 §3.4]) — unlike CancelInstance's own bootstrapEC parameter (a
// principal-less System context the timer poller/task consumer supply),
// this is an RPC-facing entry point where a real principal exists and
// must be checked.
func (s *Service) CancelRun(ctx context.Context, ec *execctx.ExecutionContext, runID, reason string) error {
	if !ec.Principal().HasScope(ScopeCancelRun) {
		s.auditAuthDenial(ctx, ec, "CancelRun", ScopeCancelRun, runID)
		return perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeCancelRun))
	}
	instanceID, err := s.runs.RunWorkflowInstance(ctx, ec, runID)
	if err != nil {
		return err
	}
	if instanceID == "" {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_RUN_HAS_NO_WORKFLOW_INSTANCE", perr.I("run_id", runID))
	}
	return s.CancelInstance(ctx, ec, instanceID, reason)
}

// ResolveApprovalForRun is RunService.ResolveApproval's ([20 §3])
// application-layer counterpart — the same run->instance resolution
// CancelRun above uses, then ResumeApproval. ec is the real caller
// context, same reasoning as CancelRun's own doc comment.
func (s *Service) ResolveApprovalForRun(ctx context.Context, ec *execctx.ExecutionContext, runID, stepID string, approved bool, approver string) error {
	if !ec.Principal().HasScope(ScopeResolveApproval) {
		s.auditAuthDenial(ctx, ec, "ResolveApproval", ScopeResolveApproval, runID)
		return perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeResolveApproval))
	}
	instanceID, err := s.runs.RunWorkflowInstance(ctx, ec, runID)
	if err != nil {
		return err
	}
	if instanceID == "" {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_RUN_HAS_NO_WORKFLOW_INSTANCE", perr.I("run_id", runID))
	}
	return s.ResumeApproval(ctx, ec, instanceID, stepID, approved, approver)
}

// auditAuthDenial records a scope-denial as an auth_decision audit fact
// ([23 §3.8], [18 I15]: denials MUST be audited as completely as
// approvals) — mirrors internal/app/orchestrator.Service's own
// auditAuthDecision exactly.
func (s *Service) auditAuthDenial(ctx context.Context, ec *execctx.ExecutionContext, rpc, scope, runID string) {
	err := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Audit().Record(ctx, ec, audit.Record{
			ID:            ids.New("aud"),
			EventType:     audit.EventAuthDecision,
			Actor:         audit.Actor{Subject: ec.Principal().Subject, AssertedBy: ec.Principal().AssertedBy},
			Decision:      audit.Deny,
			Resource:      map[string]string{"rpc": rpc, "scope": scope, "run_id": runID},
			Detail:        map[string]string{"reason": "scope_required"},
			RunID:         runID,
			CorrelationID: ec.Correlation(),
			OccurredAt:    ec.Clock().Now(),
		})
	})
	if err != nil {
		s.obs.Log.Error(ctx, ec, "workflowexec.audit_write_failed", obs.F("event_type", string(audit.EventAuthDecision)))
	}
}

// CancelInstance implements the ONE case [07 §3.14]'s Cancel mode can
// resolve immediately with what this milestone has built: a currently-
// Waiting node ("Waiting nodes resolve immediately," no in-flight work
// to signal or grace-period). A Scheduled/Running node needs the OTHER
// half of Cancel this method deliberately does not implement — "signalled
// and given a grace period," which requires a real signal-delivery
// mechanism to whatever is executing, and "compensation runs if
// requested," which requires the compensation mechanism [07 §3.11] names
// as later-phase — so cancelling a running instance returns a distinct,
// honest WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED rather than
// silently no-op'ing or pretending to stop work it cannot actually reach.
//
// findWaitingNode assumes at most one node is Waiting at a time — true
// for every definition shape this milestone executes (no parallel/fan_out
// dispatch yet, [07 advance.go]'s own named scope). More than one Waiting
// node is a real, reported error, not a guess at which one the caller meant.
func (s *Service) CancelInstance(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID, reason string) error {
	li, err := s.load(ctx, bootstrapEC, instanceID)
	if err != nil {
		return err
	}
	nodeID, ok, err := findWaitingNode(li)
	if err != nil {
		return err
	}
	if !ok {
		return perr.New(perr.Unimplemented, "WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED")
	}

	w, err := s.waits.Wait(ctx, li.tenantEC, instanceID, nodeID)
	if err != nil {
		return err
	}
	if w.Resolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_ALREADY_RESOLVED", perr.I("node_id", nodeID))
	}

	cancelledPayload, err := json.Marshal(nodeCompletionPayload{
		NodeID: nodeID, ToState: string(workflow.NodeStateCancelled), FailureCode: reason,
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	cancelDetail, err := json.Marshal(struct {
		Cancelled bool   `json:"cancelled"`
		Reason    string `json:"reason,omitempty"`
	}{Cancelled: true, Reason: reason})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	return s.uow.Do(ctx, li.tenantEC, func(tx ports.Tx) error {
		if err := tx.WorkflowWaits().Resolve(ctx, li.tenantEC, instanceID, nodeID, cancelDetail); err != nil {
			return err
		}
		_, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
			Type: execution.NodeCancelled, Stage: "workflow_execution", ReplayRelevant: true, Payload: cancelledPayload,
		})
		return err
	})
}

// findWaitingNode scans the folded state for the one node currently
// Waiting. Returns ok=false, no error, when nothing is waiting (the
// caller then knows to report the Running-node-not-supported case
// instead of a stale/missing-node error).
func findWaitingNode(li loadedInstance) (nodeID string, ok bool, err error) {
	var found workflow.NodeID
	count := 0
	for id, exec := range li.states {
		if exec.State() == workflow.NodeStateWaiting {
			found = id
			count++
		}
	}
	if count == 0 {
		return "", false, nil
	}
	if count > 1 {
		return "", false, perr.New(perr.Internal, "WORKFLOWEXEC_MULTIPLE_WAITING_NODES", perr.I("instance_id", instanceIDOf(li)))
	}
	return string(found), true, nil
}

// ResumeApproval records a human decision on a wait_approval node
// ([09 §3.9.1]) and, if approved, resumes the instance. approved=false
// covers both an explicit rejection and an operator-asserted invalidation
// (reason carries which); the caller (the future SignalInstance/approval-
// decision RPC surface) is responsible for timeout detection — a
// deadline passing with no call is ResumeTimer's/an approval-deadline
// poller's concern, not this method's, mirroring how internal/domain/
// approval.TimeOut is a distinct mutator from Reject.
func (s *Service) ResumeApproval(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID, nodeID string, approved bool, approver string) error {
	li, err := s.load(ctx, bootstrapEC, instanceID)
	if err != nil {
		return err
	}
	w, err := s.waits.Wait(ctx, li.tenantEC, instanceID, nodeID)
	if err != nil {
		return err
	}
	if w.Kind != WaitKindApproval {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_KIND_MISMATCH", perr.I("node_id", nodeID))
	}
	if w.Resolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_ALREADY_RESOLVED", perr.I("node_id", nodeID))
	}
	a, err := approval.DecodeApproval(w.Detail)
	if err != nil {
		return err
	}
	if approved {
		a, err = a.Approve(approver)
	} else {
		a, err = a.Reject(approver)
	}
	if err != nil {
		return err
	}
	detail, err := approval.EncodeApproval(a)
	if err != nil {
		return err
	}
	if !approved {
		// [09 §3.9.1] diagram: Rejected is terminal for the step —
		// Waiting -> Failed directly ([07 §3.4.1] "wait timeout, deny
		// policy"), never through Ready/Scheduled/Running (there is
		// nothing left to execute).
		return s.failWait(ctx, li, instanceID, nodeID, detail, "rejected")
	}
	return s.resolveAndReenqueue(ctx, li, instanceID, nodeID, execution.NodeApproval, detail)
}

// ResumeEvent delivers a correlated external event to a wait_event node
// ([07 §3.12] "Correlation key registered; matched events resume the
// instance"). Content-based matching vs. exact-key matching is [07 §7]'s
// own OPEN question (Q5, owner "Platform," not yet decided) — this method
// implements exact-key only, the documented safe default, and does not
// guess at the open question's resolution. payload MUST be valid JSON —
// it is stored verbatim into workflow_waits.detail (JSONB, migration
// 0012); a caller with a non-JSON event payload must wrap it (e.g. as a
// JSON string) before calling.
func (s *Service) ResumeEvent(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID, nodeID string, payload []byte) error {
	li, err := s.load(ctx, bootstrapEC, instanceID)
	if err != nil {
		return err
	}
	w, err := s.waits.Wait(ctx, li.tenantEC, instanceID, nodeID)
	if err != nil {
		return err
	}
	if w.Kind != WaitKindEvent {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_KIND_MISMATCH", perr.I("node_id", nodeID))
	}
	if w.Resolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_ALREADY_RESOLVED", perr.I("node_id", nodeID))
	}
	return s.resolveAndReenqueue(ctx, li, instanceID, nodeID, execution.NodeEventReceived, payload)
}

// ResumeTimer fires a timer node ([07 §3.12] "Durable timer; survives
// restarts; fires at least once"). The caller (a timer poller, see
// internal/adapter/bus/jetstream or cmd/relay's own polling loop for the
// established cross-tenant infrastructure pattern) is responsible for
// deciding WHEN — this method only performs the fire, and is itself
// idempotent via the SAME resolve-once claim every resume path shares.
func (s *Service) ResumeTimer(ctx context.Context, bootstrapEC *execctx.ExecutionContext, instanceID, nodeID string) error {
	li, err := s.load(ctx, bootstrapEC, instanceID)
	if err != nil {
		return err
	}
	w, err := s.waits.Wait(ctx, li.tenantEC, instanceID, nodeID)
	if err != nil {
		return err
	}
	if w.Kind != WaitKindTimer {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_KIND_MISMATCH", perr.I("node_id", nodeID))
	}
	if w.Resolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOWEXEC_WAIT_ALREADY_RESOLVED", perr.I("node_id", nodeID))
	}
	return s.resolveAndReenqueue(ctx, li, instanceID, nodeID, execution.NodeTimerFired, nil)
}

// resolveAndReenqueue is the "condition met" resume path's common tail:
// claim the wait (Resolve refuses a second caller — [07 §3.12]'s "matched
// events resume the instance" is claim-once, not first-writer-wins-
// silently), append Waiting->Ready under the event type appropriate to
// what resumed it ([07 §3.8.3]'s TimerFired/EventReceived/ApprovalDecided
// — the last one reusing execution.NodeApproval, [07 fold.go]'s own
// Increment 5 decision), and enqueue a fresh workflow_tasks row so the
// SAME dispatch pipeline ExecuteTask already implements picks the node
// back up — all in ONE transaction ([07 I15]).
func (s *Service) resolveAndReenqueue(ctx context.Context, li loadedInstance, instanceID, nodeID string, eventType execution.NodeType, detail []byte) error {
	readyPayload, err := json.Marshal(nodeCompletionPayload{NodeID: nodeID, ToState: string(workflow.NodeStateReady)})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	scheduledPayload, err := json.Marshal(nodeCompletionPayload{NodeID: nodeID, ToState: string(workflow.NodeStateScheduled)})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	return s.uow.Do(ctx, li.tenantEC, func(tx ports.Tx) error {
		if err := tx.WorkflowWaits().Resolve(ctx, li.tenantEC, instanceID, nodeID, detail); err != nil {
			return err
		}
		if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
			Type: eventType, Stage: "workflow_execution", ReplayRelevant: true, Payload: readyPayload,
		}); err != nil {
			return err
		}
		// [07 §3.4.1] "Ready -> Scheduled: task enqueued" — same
		// enqueue-time reasoning as advance's own capability-node path.
		if _, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
			Type: execution.NodeScheduled, Stage: "workflow_execution", ReplayRelevant: true, Payload: scheduledPayload,
		}); err != nil {
			return err
		}
		return tx.WorkflowTasks().EnqueueTask(ctx, li.tenantEC, ports.WorkflowTask{InstanceID: instanceID, NodeID: nodeID})
	})
}

// failWait handles the "Waiting -> Failed" edge directly ([07 §3.4.1]
// "wait timeout, deny policy") — used when the captured outcome means
// there is nothing left to execute (an approval Rejected, or a future
// approval/event timeout poller's own call), as distinct from
// resolveAndReenqueue's "Waiting -> Ready" path.
func (s *Service) failWait(ctx context.Context, li loadedInstance, instanceID, nodeID string, detail []byte, failureCode string) error {
	failedPayload, err := json.Marshal(nodeCompletionPayload{NodeID: nodeID, ToState: string(workflow.NodeStateFailed), FailureCode: failureCode})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, li.tenantEC, func(tx ports.Tx) error {
		if err := tx.WorkflowWaits().Resolve(ctx, li.tenantEC, instanceID, nodeID, detail); err != nil {
			return err
		}
		_, err := tx.Graph().Append(ctx, li.tenantEC, ports.AppendNode{
			RunID: li.info.OriginatingRunID, WorkflowInstanceID: instanceID,
			Type: execution.NodeFailed, Stage: "workflow_execution", ReplayRelevant: true, Payload: failedPayload,
		})
		return err
	}); err != nil {
		return err
	}
	return s.reloadAndAdvance(ctx, li)
}
