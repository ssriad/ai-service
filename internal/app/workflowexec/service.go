// Package workflowexec is the Workflow Engine's execution loop
// ([07 §3.9.1]) — the WORKER side of "PG->>Q: outbox relay publishes
// task", "Q->>W: deliver (lease acquired)", through "W->>PG: BEGIN ·
// append NodeCompleted · enqueue next tasks · COMMIT".
//
// L2 application layer: orchestrates internal/domain/workflow's pure fold
// (Fold/ProjectHistory), the already-built Execution Graph read/write
// ports (ports.GraphReader.History, ports.Tx.Graph().Append — both from
// M1), the already-built run-principal rehydration (ports.RunReader), and
// capability invocation via the SAME capreg resolution path the
// orchestrator already uses ([05 §3.3.2]) and the SAME toolexec.Service
// the orchestrator already dispatches through ([09 §3.6.1]) — no new
// capability-invocation machinery, only a new caller of the existing one.
//
// Scope, decided explicitly (this increment): execute ONE dispatched
// `capability` node end to end — load history, verify the node is still
// Scheduled, rehydrate and re-derive ExecutionContext, resolve and invoke
// the capability, record the result as NodeCompleted or NodeFailed.
// Deliberately NOT here (named follow-ups, not guessed at): advancing the
// dependency graph to enqueue newly-Ready downstream nodes (evaluating a
// Definition's Edges against the freshly-folded state); retry/backoff
// scheduling beyond the single attempt recorded here ([07 §3.10.1] —  the
// JetStream consumer's own MaxDeliver bounds REDELIVERY of a stuck
// message, but deciding to schedule a NEW attempt after a clean Failed
// node is separate logic); the grant-ceiling half of ExecutionContext
// re-validation ([07 §3.9.4], [07 I12]), which stays deferred pending a
// ConfigurationProvider exactly as ADR-0045 already recorded for JWT claim
// verification; non-capability node types (sequence/parallel/condition/
// etc. — this increment proves the pipeline on the one node kind that
// actually dispatches work).
package workflowexec

import (
	"encoding/json"

	"context"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/plan"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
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

// Service executes dispatched workflow tasks.
type Service struct {
	graph       ports.GraphReader
	instances   InstanceReader
	definitions DefinitionReader
	runs        ports.RunReader
	uow         ports.UnitOfWork
	registry    CapabilityRegistrySource
	invoker     CapabilityInvoker
	obs         obs.Facilities
}

// New constructs the service.
func New(graph ports.GraphReader, instances InstanceReader, definitions DefinitionReader,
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
		graph: graph, instances: instances, definitions: definitions, runs: runs,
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

// nodeCompletionPayload is the Payload of a NodeCompleted/NodeFailed
// Execution Graph append — execution.WorkflowNodePayload plus enough of
// the outcome to audit and replay-project from, without re-invoking the
// capability ([07 §3.9.2] "replay reads captured results").
type nodeCompletionPayload struct {
	NodeID       string `json:"node_id"`
	ToState      string `json:"to_state"`
	CapabilityID string `json:"capability_id,omitempty"`
	ResultRef    string `json:"result_ref,omitempty"`
	FailureClass string `json:"failure_class,omitempty"`
	FailureCode  string `json:"failure_code,omitempty"`
}

// ExecuteTask implements [07 §3.9.1]'s worker sequence for one dispatched
// task: load history, fold to state, verify the node is still Scheduled,
// rehydrate + validate ExecutionContext, invoke the capability, and
// record the result. A no-op (success, no invocation) when the node has
// already moved past Scheduled by the time this delivery is processed —
// a duplicate delivery after completion is a no-op, per [07 §3.9.2]
// "Verification on pickup."
// bootstrapEC is always execctx.System(...) — matching
// eventconsumer.Service.Subscribe's own reasoning exactly: registering a
// consumer callback is platform-internal at the call site, so the caller
// (this milestone's consumer wiring in cmd/airuntime) supplies a System
// context, and ExecuteTask itself re-derives the REAL tenant-scoped
// ExecutionContext below once the instance's tenant is known.
func (s *Service) ExecuteTask(ctx context.Context, bootstrapEC *execctx.ExecutionContext, task InstanceTask) error {
	info, err := s.instances.Instance(ctx, bootstrapEC, task.InstanceID)
	if err != nil {
		return err
	}

	tenantEC, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(info.TenantID), Correlation: task.InstanceID})
	if err != nil {
		return err
	}

	def, err := s.definitions.Definition(ctx, tenantEC, info.DefinitionID)
	if err != nil {
		return err
	}
	targetNodeID := workflow.NodeID(task.NodeID)
	var target *workflow.Node
	nodeIDs := make([]workflow.NodeID, 0, len(def.Nodes()))
	for _, n := range def.Nodes() {
		nodeIDs = append(nodeIDs, n.ID())
		if n.ID() == targetNodeID {
			nn := n
			target = &nn
		}
	}
	if target == nil {
		return perr.New(perr.Invalid, "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION", perr.I("node_id", task.NodeID))
	}
	if target.Type() != workflow.NodeCapability {
		return perr.New(perr.Unimplemented, "WORKFLOWEXEC_NODE_TYPE_NOT_SUPPORTED", perr.I("node_type", string(target.Type())))
	}

	history, err := s.graph.History(ctx, tenantEC, task.InstanceID)
	if err != nil {
		return err
	}
	transitions, err := workflow.ProjectHistory(history)
	if err != nil {
		return err
	}
	states, err := workflow.Fold(nodeIDs, transitions)
	if err != nil {
		return err
	}
	nodeExec, ok := states[targetNodeID]
	if !ok {
		return perr.New(perr.Invalid, "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION", perr.I("node_id", task.NodeID))
	}
	if nodeExec.State() != workflow.NodeStateScheduled {
		// [07 §3.9.2] "a duplicate delivery after completion is a no-op" —
		// this delivery is stale (the node already advanced past
		// Scheduled by a prior attempt), not a failure.
		s.obs.Log.Info(ctx, tenantEC, "workflowexec.task_stale",
			obs.F("instance_id", task.InstanceID), obs.F("node_id", task.NodeID), obs.F("state", string(nodeExec.State())))
		return nil
	}

	// [07 §3.9.4] ExecutionContext rehydration: re-derive from the run's
	// PERSISTED principal, never trust anything the task payload itself
	// carried. Grant-ceiling re-validation (the OTHER half of I12) stays
	// deferred pending ConfigurationProvider — the same, already-named
	// gap ADR-0045 recorded for JWT claim verification.
	principal, err := s.runs.RunPrincipal(ctx, tenantEC, info.OriginatingRunID)
	if err != nil {
		return err
	}
	runEC, err := execctx.Root(execctx.Config{
		Tenant: shared.TenantID(info.TenantID), Principal: principal, Correlation: task.InstanceID, RunID: info.OriginatingRunID,
	})
	if err != nil {
		return err
	}

	// [07 §3.4.1] Scheduled -> Running ("lease acquired") is its own
	// history event, appended BEFORE invocation, so a crash mid-invocation
	// leaves the node durably Running (retryable per §3.10.1's
	// Running->Scheduled edge) rather than falsely still Scheduled.
	startedPayload, err := json.Marshal(nodeCompletionPayload{NodeID: task.NodeID, ToState: string(workflow.NodeStateRunning)})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	if err := s.uow.Do(ctx, runEC, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, runEC, ports.AppendNode{
			RunID: info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeStarted, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: startedPayload,
		})
		return err
	}); err != nil {
		return err
	}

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
		return s.recordFailure(ctx, runEC, info, task, "", "no_capability_satisfies_requirement")
	}

	outcome, invokeErr := s.invoker.Invoke(ctx, runEC, apptoolexec.InvokeRequest{
		CapabilityID: winner.Descriptor.ID(), Descriptor: winner.Descriptor,
	})
	if invokeErr != nil {
		return invokeErr
	}
	if outcome.Failed {
		return s.recordFailure(ctx, runEC, info, task, string(outcome.Failure.Category), outcome.Failure.Detail)
	}

	payload, err := json.Marshal(nodeCompletionPayload{
		NodeID: task.NodeID, ToState: string(workflow.NodeStateCompleted),
		CapabilityID: winner.Descriptor.ID().String(), ResultRef: outcome.Result.Reference(),
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	return s.uow.Do(ctx, runEC, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, runEC, ports.AppendNode{
			RunID: info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeCompleted, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: payload,
		})
		return err
	})
}

// recordFailure appends a NodeFailed history entry ([07 §3.10.1]
// "attempts exhausted -> Failed; on_failure decides" — on_failure routing
// itself is part of the deferred dependency-graph-advancement follow-up,
// not this increment). failureClass/failureCode are empty for a
// resolution failure (no capability was ever dispatched to fail).
func (s *Service) recordFailure(ctx context.Context, ec *execctx.ExecutionContext, info InstanceInfo,
	task InstanceTask, failureClass, failureCode string) error {
	payload, err := json.Marshal(nodeCompletionPayload{
		NodeID: task.NodeID, ToState: string(workflow.NodeStateFailed),
		FailureClass: failureClass, FailureCode: failureCode,
	})
	if err != nil {
		return perr.New(perr.Internal, "WORKFLOWEXEC_PAYLOAD_ENCODE_FAILED")
	}
	return s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: info.OriginatingRunID, WorkflowInstanceID: task.InstanceID,
			Type: execution.NodeFailed, Stage: "workflow_execution",
			ReplayRelevant: true, Payload: payload,
		})
		return err
	})
}
