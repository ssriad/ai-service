package workflowexec

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/approval"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

type fakeGraphReader struct {
	history map[string][]execution.Node
	nextSeq map[string]int64
}

func (f *fakeGraphReader) History(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) ([]execution.Node, error) {
	return f.history[instanceID], nil
}
func (f *fakeGraphReader) RunNodes(ctx context.Context, ec *execctx.ExecutionContext, runID string) ([]execution.Node, error) {
	return nil, nil
}

// append reflects a committed AppendNode back into History, mirroring
// what a real store's uncommitted-in-tx-but-visible-to-the-next-load
// behavior amounts to across two separate Do calls — this fake's Append
// and History are otherwise two unconnected maps, which would make
// reloadAndAdvance's own re-fold see stale history.
func (f *fakeGraphReader) append(n ports.AppendNode) {
	if f.history == nil {
		f.history = map[string][]execution.Node{}
	}
	if f.nextSeq == nil {
		f.nextSeq = map[string]int64{}
	}
	f.nextSeq[n.WorkflowInstanceID]++
	f.history[n.WorkflowInstanceID] = append(f.history[n.WorkflowInstanceID], execution.Node{
		Type: n.Type, HistorySeq: f.nextSeq[n.WorkflowInstanceID], ReplayRelevant: n.ReplayRelevant, Payload: n.Payload,
	})
}

type fakeInstances struct {
	byID map[string]InstanceInfo
}

func (f *fakeInstances) Instance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (InstanceInfo, error) {
	info, ok := f.byID[instanceID]
	if !ok {
		return InstanceInfo{}, perr.New(perr.NotFound, "TEST_INSTANCE_NOT_FOUND")
	}
	return info, nil
}

type fakeDefinitions struct {
	byID map[string]workflow.Definition
}

func (f *fakeDefinitions) Definition(ctx context.Context, ec *execctx.ExecutionContext, definitionID string) (workflow.Definition, error) {
	def, ok := f.byID[definitionID]
	if !ok {
		return workflow.Definition{}, perr.New(perr.NotFound, "TEST_DEFINITION_NOT_FOUND")
	}
	return def, nil
}

type fakeRunReader struct {
	byRunID         map[string]shared.Principal
	instanceByRunID map[string]string
}

func (f *fakeRunReader) RunPrincipal(ctx context.Context, ec *execctx.ExecutionContext, runID string) (shared.Principal, error) {
	p, ok := f.byRunID[runID]
	if !ok {
		return shared.Principal{}, perr.New(perr.NotFound, "TEST_RUN_NOT_FOUND")
	}
	return p, nil
}

func (f *fakeRunReader) RunWorkflowInstance(ctx context.Context, ec *execctx.ExecutionContext, runID string) (string, error) {
	if _, ok := f.byRunID[runID]; !ok {
		return "", perr.New(perr.NotFound, "TEST_RUN_NOT_FOUND")
	}
	return f.instanceByRunID[runID], nil
}

// fakeUnitOfWork/fakeTx/fakeGraphAppender mirror internal/app/orchestrator's
// own in-package fakes exactly (same reasoning: internal/app must not
// import an adapter, [03 §9.1]).
type fakeUnitOfWork struct {
	appended     []ports.AppendNode
	tasks        []ports.WorkflowTask
	waits        map[string]ports.WorkflowWait // key: instanceID+"/"+nodeID
	waitResolved map[string]bool
	graph        *fakeGraphReader // optional: when set, Append also reflects into History
	auditRecords []audit.Record
}

func (f *fakeUnitOfWork) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	return fn(&fakeTx{uow: f})
}

type fakeTx struct{ uow *fakeUnitOfWork }

func (t *fakeTx) Conversations() ports.ConversationStore  { return nil }
func (t *fakeTx) Runs() ports.RunStore                    { return nil }
func (t *fakeTx) Graph() ports.GraphAppender              { return fakeGraphAppender{t.uow} }
func (t *fakeTx) Events() ports.EventSink                 { return nil }
func (t *fakeTx) Audit() ports.AuditWriter                { return fakeAuditWriter{t.uow} }
func (t *fakeTx) WorkflowTasks() ports.WorkflowTaskWriter { return fakeWorkflowTaskWriter{t.uow} }
func (t *fakeTx) WorkflowWaits() ports.WorkflowWaitWriter { return fakeWorkflowWaitWriter{t.uow} }

type fakeAuditWriter struct{ uow *fakeUnitOfWork }

func (w fakeAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.Record) error {
	w.uow.auditRecords = append(w.uow.auditRecords, r)
	return nil
}

type fakeGraphAppender struct{ uow *fakeUnitOfWork }

func (a fakeGraphAppender) Append(ctx context.Context, ec *execctx.ExecutionContext, n ports.AppendNode) (execution.Node, error) {
	a.uow.appended = append(a.uow.appended, n)
	if a.uow.graph != nil {
		a.uow.graph.append(n)
	}
	return execution.Node{ID: "node-1", RunID: n.RunID, Type: n.Type, Payload: n.Payload}, nil
}

type fakeWorkflowTaskWriter struct{ uow *fakeUnitOfWork }

func (w fakeWorkflowTaskWriter) EnqueueTask(ctx context.Context, ec *execctx.ExecutionContext, t ports.WorkflowTask) error {
	w.uow.tasks = append(w.uow.tasks, t)
	return nil
}

type fakeWorkflowWaitWriter struct{ uow *fakeUnitOfWork }

func waitKeyFor(instanceID, nodeID string) string { return instanceID + "/" + nodeID }

func (w fakeWorkflowWaitWriter) Register(ctx context.Context, ec *execctx.ExecutionContext, wt ports.WorkflowWait) error {
	if w.uow.waits == nil {
		w.uow.waits = make(map[string]ports.WorkflowWait)
	}
	w.uow.waits[waitKeyFor(wt.InstanceID, wt.NodeID)] = wt
	return nil
}

func (w fakeWorkflowWaitWriter) Resolve(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string, detail []byte) error {
	key := waitKeyFor(instanceID, nodeID)
	if w.uow.waitResolved == nil {
		w.uow.waitResolved = make(map[string]bool)
	}
	if w.uow.waitResolved[key] {
		return perr.New(perr.FailedPrecondition, "TEST_WAIT_ALREADY_RESOLVED")
	}
	wt, ok := w.uow.waits[key]
	if !ok {
		return perr.New(perr.NotFound, "TEST_WAIT_NOT_FOUND")
	}
	wt.Detail = detail
	w.uow.waits[key] = wt
	w.uow.waitResolved[key] = true
	return nil
}

type fakeWaitReader struct{ uow *fakeUnitOfWork }

func (r fakeWaitReader) Wait(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string) (WaitInfo, error) {
	key := waitKeyFor(instanceID, nodeID)
	wt, ok := r.uow.waits[key]
	if !ok {
		return WaitInfo{}, perr.New(perr.NotFound, "TEST_WAIT_NOT_FOUND")
	}
	return WaitInfo{
		Kind: wt.Kind, CorrelationKey: wt.CorrelationKey, FireAt: wt.FireAt,
		Detail: wt.Detail, Resolved: r.uow.waitResolved[key],
	}, nil
}

type fakeRegistry struct{ snap capreg.Registry }

func (f fakeRegistry) Snapshot() capreg.Registry { return f.snap }

type fakeInvoker struct {
	outcome apptoolexec.InvokeOutcome
	err     error
	calls   []capability.ID
}

func (f *fakeInvoker) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req apptoolexec.InvokeRequest) (apptoolexec.InvokeOutcome, error) {
	f.calls = append(f.calls, req.CapabilityID)
	return f.outcome, f.err
}

// --- test helpers ---

func mustResult(t *testing.T, toolID tool.ID, payload []byte) tool.Result {
	t.Helper()
	r, err := tool.NewResult(tool.ResultConfig{ToolID: toolID, Payload: payload, OccurredAtUnixMillis: 1})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func activeVersionWithCap(t *testing.T, capID capability.ID) capreg.PluginVersion {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := capreg.Manifest{Name: "com.example.wf", Publisher: "example", Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1}
	v, err := capreg.NewPluginVersion(m)
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginVerification()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginValidation()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.Register(1, []capability.Descriptor{d})
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.ActivateWithInstance("inst-1")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func capabilityNode(t *testing.T, id workflow.NodeID, capID capability.ID) workflow.Node {
	t.Helper()
	n, err := workflow.NewNode(workflow.NodeConfig{
		ID: id, Type: workflow.NodeCapability, CapabilityKind: capability.KindTool,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = capID // capID is matched via CapabilityKind in these tests (single-candidate registries)
	return n
}

func historyTransition(t *testing.T, nodeID workflow.NodeID, toState workflow.NodeState, seq int64) execution.Node {
	t.Helper()
	nodeType := toExecutionType(t, toState)
	payload, err := json.Marshal(execution.WorkflowNodePayload{NodeID: string(nodeID), ToState: string(toState)})
	if err != nil {
		t.Fatal(err)
	}
	return execution.Node{Type: nodeType, HistorySeq: seq, ReplayRelevant: true, Payload: payload}
}

func toExecutionType(t *testing.T, s workflow.NodeState) execution.NodeType {
	t.Helper()
	switch s {
	case workflow.NodeStateReady:
		return execution.NodeReady
	case workflow.NodeStateScheduled:
		return execution.NodeScheduled
	case workflow.NodeStateRunning:
		return execution.NodeStarted
	case workflow.NodeStateCompleted:
		return execution.NodeCompleted
	case workflow.NodeStateFailed:
		return execution.NodeFailed
	case workflow.NodeStateWaiting:
		return execution.NodeWaiting
	default:
		t.Fatalf("unmapped state in test helper: %v", s)
		return ""
	}
}

func bootstrapEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	return execctx.System(execctx.Config{Correlation: "wi1"})
}

// callerEC is a REAL, tenant-and-principal-bound context with the given
// scopes — what the gRPC transport actually passes into CancelRun/
// ResolveApprovalForRun, distinct from bootstrapEC's principal-less
// System context (what the timer poller/task consumer use).
func callerEC(t *testing.T, scopes ...string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "wi1", Principal: shared.Principal{Subject: "caller-1", Scopes: scopes}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

func waitApprovalNode(t *testing.T, id workflow.NodeID) workflow.Node {
	t.Helper()
	n, err := workflow.NewNode(workflow.NodeConfig{
		ID: id, Type: workflow.NodeWaitApproval,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 86_400_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func waitEventNode(t *testing.T, id workflow.NodeID) workflow.Node {
	t.Helper()
	n, err := workflow.NewNode(workflow.NodeConfig{
		ID: id, Type: workflow.NodeWaitEvent,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 86_400_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func timerNode(t *testing.T, id workflow.NodeID) workflow.Node {
	t.Helper()
	n, err := workflow.NewNode(workflow.NodeConfig{
		ID: id, Type: workflow.NodeTimer,
		OnFailure:         workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		TimerMaxHorizonMs: 60_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// --- construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	graph := &fakeGraphReader{}
	inst := &fakeInstances{}
	defs := &fakeDefinitions{}
	uow := &fakeUnitOfWork{}
	waits := fakeWaitReader{uow}
	runs := &fakeRunReader{}
	reg := fakeRegistry{}
	inv := &fakeInvoker{}

	if _, err := New(nil, inst, defs, waits, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_GRAPH_REQUIRED" {
		t.Fatalf("expected graph-required, got %v", err)
	}
	if _, err := New(graph, nil, defs, waits, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_INSTANCES_REQUIRED" {
		t.Fatalf("expected instances-required, got %v", err)
	}
	if _, err := New(graph, inst, nil, waits, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_DEFINITIONS_REQUIRED" {
		t.Fatalf("expected definitions-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, nil, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_WAITS_REQUIRED" {
		t.Fatalf("expected waits-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, waits, nil, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_RUNS_REQUIRED" {
		t.Fatalf("expected runs-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, waits, runs, nil, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_UOW_REQUIRED" {
		t.Fatalf("expected uow-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, waits, runs, uow, nil, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, waits, runs, uow, reg, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_INVOKER_REQUIRED" {
		t.Fatalf("expected invoker-required, got %v", err)
	}
}

// --- ExecuteTask ---

func newTestDefinition(t *testing.T, capID capability.ID) workflow.Definition {
	t.Helper()
	n := capabilityNode(t, "n1", capID)
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: "wfd_test@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{n},
	})
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func TestExecuteTask_HappyPathAppendsStartedThenCompleted(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{}
	v := activeVersionWithCap(t, "wf.do_thing")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{v})
	if err != nil {
		t.Fatal(err)
	}
	inv := &fakeInvoker{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "wf.do_thing", []byte(`{"ok":true}`))}}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}

	if len(uow.appended) != 2 {
		t.Fatalf("expected 2 graph appends (Started, Completed), got %d: %+v", len(uow.appended), uow.appended)
	}
	if uow.appended[0].Type != execution.NodeStarted {
		t.Fatalf("first append should be NodeStarted, got %v", uow.appended[0].Type)
	}
	if uow.appended[1].Type != execution.NodeCompleted {
		t.Fatalf("second append should be NodeCompleted, got %v", uow.appended[1].Type)
	}
	if len(inv.calls) != 1 || inv.calls[0] != "wf.do_thing" {
		t.Fatalf("expected exactly one invocation of wf.do_thing, got %+v", inv.calls)
	}
}

func TestExecuteTask_StaleDeliveryAfterCompletionIsNoOp(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {
			historyTransition(t, "n1", workflow.NodeStateReady, 1),
			historyTransition(t, "n1", workflow.NodeStateScheduled, 2),
			historyTransition(t, "n1", workflow.NodeStateRunning, 3),
			historyTransition(t, "n1", workflow.NodeStateCompleted, 4),
		},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)
	inv := &fakeInvoker{}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if len(uow.appended) != 0 {
		t.Fatalf("stale delivery must not append anything, got %+v", uow.appended)
	}
	if len(inv.calls) != 0 {
		t.Fatalf("stale delivery must not invoke anything, got %+v", inv.calls)
	}
}

func TestExecuteTask_NoCandidateRecordsFailedNode(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil) // empty: nothing satisfies the requirement
	inv := &fakeInvoker{}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if len(inv.calls) != 0 {
		t.Fatalf("no candidate: invoker must not be called, got %+v", inv.calls)
	}
	if len(uow.appended) != 2 || uow.appended[1].Type != execution.NodeFailed {
		t.Fatalf("expected Started then Failed, got %+v", uow.appended)
	}
}

func TestExecuteTask_InvocationFailureRecordsFailedNode(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{}
	v := activeVersionWithCap(t, "wf.do_thing")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{v})
	if err != nil {
		t.Fatal(err)
	}
	inv := &fakeInvoker{outcome: apptoolexec.InvokeOutcome{
		Failed: true, Failure: tool.Failure{Category: tool.FailureUnhealthy, Detail: "upstream_error"},
	}}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if len(uow.appended) != 2 || uow.appended[1].Type != execution.NodeFailed {
		t.Fatalf("expected Started then Failed, got %+v", uow.appended)
	}
	var payload struct {
		FailureClass string `json:"failure_class"`
		FailureCode  string `json:"failure_code"`
	}
	if err := json.Unmarshal(uow.appended[1].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.FailureCode != "upstream_error" {
		t.Fatalf("expected failure detail carried through, got %+v", payload)
	}
}

func TestExecuteTask_UnknownNodeIsRejected(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	runs := &fakeRunReader{}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)
	inv := &fakeInvoker{}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	err = svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "does-not-exist"})
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION" {
		t.Fatalf("expected WORKFLOWEXEC_NODE_NOT_IN_DEFINITION, got %v", err)
	}
}

// --- advancement ---

func twoCapabilitySequenceDef(t *testing.T, cap1, cap2 capability.ID) workflow.Definition {
	t.Helper()
	n1 := capabilityNode(t, "n1", cap1)
	n2 := capabilityNode(t, "n2", cap2)
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: "wfd_seq@1", Source: workflow.SourceStatic,
		Nodes: []workflow.Node{n1, n2}, Edges: []workflow.Edge{{From: "n1", To: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func TestAdvanceInstance_SeedsEntryPointNode(t *testing.T) {
	def := twoCapabilitySequenceDef(t, "wf.step1", "wf.step2")
	graph := &fakeGraphReader{}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_seq@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_seq@1": def}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, &fakeRunReader{}, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}
	// [07 §3.4.1] "Ready -> Scheduled: task enqueued" happens at enqueue
	// time, in the same transaction as Ready itself.
	if len(uow.appended) != 2 || uow.appended[0].Type != execution.NodeReady || uow.appended[1].Type != execution.NodeScheduled {
		t.Fatalf("expected Ready then Scheduled appends for the entry point, got %+v", uow.appended)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n1" {
		t.Fatalf("expected n1 (the entry point) enqueued, got %+v", uow.tasks)
	}
}

func TestExecuteTask_CompletionAdvancesDownstreamNode(t *testing.T) {
	def := twoCapabilitySequenceDef(t, "wf.step1", "wf.step2")
	graph := &fakeGraphReader{
		history: map[string][]execution.Node{
			"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
		},
		nextSeq: map[string]int64{"wi1": 2},
	}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_seq@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_seq@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{graph: graph}
	v := activeVersionWithCap(t, "wf.step1")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{v})
	if err != nil {
		t.Fatal(err)
	}
	inv := &fakeInvoker{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "wf.step1", []byte(`{}`))}}

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}

	// Started(n1), Completed(n1), Ready(n2), Scheduled(n2).
	if len(uow.appended) != 4 {
		t.Fatalf("expected 4 appends (Started, Completed, Ready, Scheduled), got %d: %+v", len(uow.appended), uow.appended)
	}
	if uow.appended[2].Type != execution.NodeReady || uow.appended[3].Type != execution.NodeScheduled {
		t.Fatalf("expected the third/fourth appends to be n2's Ready then Scheduled, got %v, %v", uow.appended[2].Type, uow.appended[3].Type)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n2" {
		t.Fatalf("expected n2 enqueued after n1 completed, got %+v", uow.tasks)
	}
}

func TestExecuteTask_FailureStillAdvancesRemainingReadyNodes(t *testing.T) {
	// n1 and n2 are both independent entry points (no edge between them);
	// n1 failing must not block n2 from being advanceable, matching
	// [07 §3.6] "Skipped dependencies satisfy downstream" reasoning
	// extended to sibling nodes sharing no dependency at all.
	n1 := capabilityNode(t, "n1", "wf.step1")
	n2 := capabilityNode(t, "n2", "wf.step2")
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: "wfd_parallel@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{n1, n2},
	})
	if err != nil {
		t.Fatal(err)
	}
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_parallel@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_parallel@1": def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil) // empty: n1's resolution fails

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n2" {
		t.Fatalf("expected n2 still enqueued despite n1 failing, got %+v", uow.tasks)
	}
}

// --- wait registration ---

func TestAdvanceInstance_WaitApprovalNodeGoesStraightToWaiting(t *testing.T) {
	n := waitApprovalNode(t, "n1")
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: "wfd_wa@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{n}})
	if err != nil {
		t.Fatal(err)
	}
	graph := &fakeGraphReader{}
	inst := &fakeInstances{byID: map[string]InstanceInfo{"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_wa@1"}}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_wa@1": def}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, &fakeRunReader{}, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}

	// [07 §3.4.1]'s diagram: Pending -> Ready -> Waiting — a wait node
	// still passes through Ready (there is no Pending->Waiting edge), it
	// simply never reaches Scheduled.
	if len(uow.appended) != 2 || uow.appended[0].Type != execution.NodeReady || uow.appended[1].Type != execution.NodeWaiting {
		t.Fatalf("expected Ready then Waiting appends, got %+v", uow.appended)
	}
	if len(uow.tasks) != 0 {
		t.Fatalf("a wait node must NOT enqueue a task while waiting, got %+v", uow.tasks)
	}
	w, ok := uow.waits[waitKeyFor("wi1", "n1")]
	if !ok || w.Kind != WaitKindApproval {
		t.Fatalf("expected a registered wait_approval wait, got %+v", uow.waits)
	}
	if _, err := approval.DecodeApproval(w.Detail); err != nil {
		t.Fatalf("registered detail is not a valid encoded Approval: %v", err)
	}
}

func TestAdvanceInstance_WaitEventNodeGoesStraightToWaiting(t *testing.T) {
	n := waitEventNode(t, "n1")
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: "wfd_we@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{n}})
	if err != nil {
		t.Fatal(err)
	}
	inst := &fakeInstances{byID: map[string]InstanceInfo{"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_we@1"}}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_we@1": def}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(&fakeGraphReader{}, inst, defs, fakeWaitReader{uow}, &fakeRunReader{}, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}

	w, ok := uow.waits[waitKeyFor("wi1", "n1")]
	if !ok || w.Kind != WaitKindEvent || w.CorrelationKey == "" {
		t.Fatalf("expected a registered wait_event wait with a correlation key, got %+v", w)
	}
}

func TestAdvanceInstance_TimerNodeGoesStraightToWaiting(t *testing.T) {
	n := timerNode(t, "n1")
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: "wfd_timer@1", Source: workflow.SourceStatic, Nodes: []workflow.Node{n}})
	if err != nil {
		t.Fatal(err)
	}
	inst := &fakeInstances{byID: map[string]InstanceInfo{"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_timer@1"}}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_timer@1": def}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(&fakeGraphReader{}, inst, defs, fakeWaitReader{uow}, &fakeRunReader{}, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}

	w, ok := uow.waits[waitKeyFor("wi1", "n1")]
	if !ok || w.Kind != WaitKindTimer || w.FireAt.IsZero() {
		t.Fatalf("expected a registered timer wait with a fire-at instant, got %+v", w)
	}
}

// --- resume ---

func setupWaitingInstance(t *testing.T, node workflow.Node, defID string) (*Service, *fakeUnitOfWork, *fakeGraphReader) {
	t.Helper()
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: workflow.DefinitionID(defID), Source: workflow.SourceStatic, Nodes: []workflow.Node{node}})
	if err != nil {
		t.Fatal(err)
	}
	graph := &fakeGraphReader{}
	inst := &fakeInstances{byID: map[string]InstanceInfo{"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: defID}}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{defID: def}}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}}
	uow := &fakeUnitOfWork{graph: graph}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	// AdvanceInstance's own beginWait appends the REAL Ready->Waiting
	// history via fakeGraphAppender.Append (which, via uow.graph, is
	// reflected straight into graph.history) — the fake never needs to
	// hand-construct a Waiting-from-nothing event, which would be an
	// illegal Pending->Waiting transition ([07 §3.4.1] only permits
	// Ready->Waiting).
	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}
	return svc, uow, graph
}

func TestResumeApproval_ApprovedResumesToScheduled(t *testing.T) {
	svc, uow, graph := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_ra@1")

	if err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-1"); err != nil {
		t.Fatalf("ResumeApproval: %v", err)
	}
	if !uow.waitResolved[waitKeyFor("wi1", "n1")] {
		t.Fatal("expected the wait to be marked resolved")
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n1" {
		t.Fatalf("expected n1 re-enqueued after approval, got %+v", uow.tasks)
	}
	var found bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeApproval {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a NodeApproval (ApprovalDecided) history append, got %+v", uow.appended)
	}
	_ = graph
}

func TestResumeApproval_RejectedFailsWithoutReenqueue(t *testing.T) {
	svc, uow, _ := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_ra2@1")

	if err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", false, "human-1"); err != nil {
		t.Fatalf("ResumeApproval: %v", err)
	}
	if len(uow.tasks) != 0 {
		t.Fatalf("a rejected approval must NOT re-enqueue the node, got %+v", uow.tasks)
	}
	var failed bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeFailed {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("expected a NodeFailed append for the rejected approval, got %+v", uow.appended)
	}
}

func TestResumeApproval_WrongKindIsRejected(t *testing.T) {
	svc, _, _ := setupWaitingInstance(t, waitEventNode(t, "n1"), "wfd_ra3@1")
	err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-1")
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_WAIT_KIND_MISMATCH" {
		t.Fatalf("expected WORKFLOWEXEC_WAIT_KIND_MISMATCH, got %v", err)
	}
}

func TestResumeApproval_AlreadyResolvedIsRejected(t *testing.T) {
	svc, _, _ := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_ra4@1")
	if err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-1"); err != nil {
		t.Fatal(err)
	}
	err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-2")
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_WAIT_ALREADY_RESOLVED" {
		t.Fatalf("expected WORKFLOWEXEC_WAIT_ALREADY_RESOLVED, got %v", err)
	}
}

func TestResumeEvent_DeliversAndReenqueues(t *testing.T) {
	svc, uow, _ := setupWaitingInstance(t, waitEventNode(t, "n1"), "wfd_re@1")

	if err := svc.ResumeEvent(context.Background(), bootstrapEC(t), "wi1", "n1", []byte(`{"x":1}`)); err != nil {
		t.Fatalf("ResumeEvent: %v", err)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n1" {
		t.Fatalf("expected n1 re-enqueued after the event, got %+v", uow.tasks)
	}
	w := uow.waits[waitKeyFor("wi1", "n1")]
	if string(w.Detail) != `{"x":1}` {
		t.Fatalf("expected the event payload stored as the wait detail, got %q", w.Detail)
	}
}

func TestResumeTimer_FiresAndReenqueues(t *testing.T) {
	svc, uow, _ := setupWaitingInstance(t, timerNode(t, "n1"), "wfd_rt@1")

	if err := svc.ResumeTimer(context.Background(), bootstrapEC(t), "wi1", "n1"); err != nil {
		t.Fatalf("ResumeTimer: %v", err)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n1" {
		t.Fatalf("expected n1 re-enqueued after the timer fired, got %+v", uow.tasks)
	}
	var firedEvent bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeTimerFired {
			firedEvent = true
		}
	}
	if !firedEvent {
		t.Fatalf("expected a NodeTimerFired history append, got %+v", uow.appended)
	}
}

// --- CancelInstance ---

func TestCancelInstance_CancelsAWaitingNodeImmediately(t *testing.T) {
	svc, uow, _ := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_cancel@1")

	if err := svc.CancelInstance(context.Background(), bootstrapEC(t), "wi1", "operator requested"); err != nil {
		t.Fatalf("CancelInstance: %v", err)
	}
	var cancelled bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeCancelled {
			cancelled = true
		}
	}
	if !cancelled {
		t.Fatalf("expected a NodeCancelled history append, got %+v", uow.appended)
	}
	if len(uow.tasks) != 0 {
		t.Fatalf("cancelling a waiting node must not enqueue a task, got %+v", uow.tasks)
	}
	if !uow.waitResolved[waitKeyFor("wi1", "n1")] {
		t.Fatal("expected the wait to be marked resolved")
	}
}

func TestCancelInstance_RunningNodeIsNotSupported(t *testing.T) {
	def := newTestDefinition(t, "wf.do_thing")
	graph := &fakeGraphReader{history: map[string][]execution.Node{
		"wi1": {historyTransition(t, "n1", workflow.NodeStateReady, 1), historyTransition(t, "n1", workflow.NodeStateScheduled, 2)},
	}}
	inst := &fakeInstances{byID: map[string]InstanceInfo{
		"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: "wfd_test@1"},
	}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{"wfd_test@1": def}}
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, &fakeRunReader{}, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	err = svc.CancelInstance(context.Background(), bootstrapEC(t), "wi1", "operator requested")
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED" {
		t.Fatalf("expected WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED, got %v", err)
	}
}

func TestCancelInstance_AlreadyResolvedWaitIsRejected(t *testing.T) {
	svc, _, _ := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_cancel2@1")
	if err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-1"); err != nil {
		t.Fatal(err)
	}
	err := svc.CancelInstance(context.Background(), bootstrapEC(t), "wi1", "operator requested")
	// The node already moved past Waiting (to Ready/Scheduled), so
	// findWaitingNode finds nothing waiting anymore — the same
	// "nothing to cancel immediately" path a running node takes.
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED" {
		t.Fatalf("expected WORKFLOWEXEC_CANCEL_RUNNING_NODE_NOT_SUPPORTED, got %v", err)
	}
}

// --- CancelRun / ResolveApprovalForRun (run-scoped wrappers) ---

func setupWaitingInstanceWithRun(t *testing.T, node workflow.Node, defID string) (*Service, *fakeUnitOfWork) {
	t.Helper()
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{ID: workflow.DefinitionID(defID), Source: workflow.SourceStatic, Nodes: []workflow.Node{node}})
	if err != nil {
		t.Fatal(err)
	}
	graph := &fakeGraphReader{}
	inst := &fakeInstances{byID: map[string]InstanceInfo{"wi1": {TenantID: "tnt", OriginatingRunID: "run1", DefinitionID: defID}}}
	defs := &fakeDefinitions{byID: map[string]workflow.Definition{defID: def}}
	runs := &fakeRunReader{
		byRunID:         map[string]shared.Principal{"run1": {Subject: "p1"}},
		instanceByRunID: map[string]string{"run1": "wi1"},
	}
	uow := &fakeUnitOfWork{graph: graph}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdvanceInstance(context.Background(), bootstrapEC(t), "wi1"); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}
	return svc, uow
}

func TestCancelRun_ResolvesInstanceAndCancels(t *testing.T) {
	svc, uow := setupWaitingInstanceWithRun(t, waitApprovalNode(t, "n1"), "wfd_cancelrun@1")

	if err := svc.CancelRun(context.Background(), callerEC(t, ScopeCancelRun), "run1", "operator requested"); err != nil {
		t.Fatalf("CancelRun: %v", err)
	}
	var cancelled bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeCancelled {
			cancelled = true
		}
	}
	if !cancelled {
		t.Fatalf("expected a NodeCancelled history append, got %+v", uow.appended)
	}
}

func TestCancelRun_RunWithNoWorkflowInstanceIsRejected(t *testing.T) {
	graph := &fakeGraphReader{}
	inst := &fakeInstances{}
	defs := &fakeDefinitions{}
	runs := &fakeRunReader{byRunID: map[string]shared.Principal{"run1": {Subject: "p1"}}} // no instanceByRunID entry
	uow := &fakeUnitOfWork{}
	reg, _ := capreg.NewRegistry(nil)

	svc, err := New(graph, inst, defs, fakeWaitReader{uow}, runs, uow, fakeRegistry{reg}, &fakeInvoker{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	err = svc.CancelRun(context.Background(), callerEC(t, ScopeCancelRun), "run1", "operator requested")
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_RUN_HAS_NO_WORKFLOW_INSTANCE" {
		t.Fatalf("expected WORKFLOWEXEC_RUN_HAS_NO_WORKFLOW_INSTANCE, got %v", err)
	}
}

func TestResolveApprovalForRun_ResolvesInstanceAndResumes(t *testing.T) {
	svc, uow := setupWaitingInstanceWithRun(t, waitApprovalNode(t, "n1"), "wfd_resolverun@1")

	if err := svc.ResolveApprovalForRun(context.Background(), callerEC(t, ScopeResolveApproval), "run1", "n1", true, "human-1"); err != nil {
		t.Fatalf("ResolveApprovalForRun: %v", err)
	}
	if len(uow.tasks) != 1 || uow.tasks[0].NodeID != "n1" {
		t.Fatalf("expected n1 re-enqueued after approval, got %+v", uow.tasks)
	}
}

func TestCancelRun_RequiresScope(t *testing.T) {
	svc, uow := setupWaitingInstanceWithRun(t, waitApprovalNode(t, "n1"), "wfd_cancelscope@1")

	err := svc.CancelRun(context.Background(), callerEC(t), "run1", "operator requested")
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}
	if len(uow.auditRecords) != 1 || uow.auditRecords[0].EventType != audit.EventAuthDecision || uow.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected exactly 1 Deny auth_decision record, got %+v", uow.auditRecords)
	}
}

func TestResolveApprovalForRun_RequiresScope(t *testing.T) {
	svc, uow := setupWaitingInstanceWithRun(t, waitApprovalNode(t, "n1"), "wfd_resolvescope@1")

	err := svc.ResolveApprovalForRun(context.Background(), callerEC(t), "run1", "n1", true, "human-1")
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}
	if len(uow.auditRecords) != 1 || uow.auditRecords[0].EventType != audit.EventAuthDecision || uow.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected exactly 1 Deny auth_decision record, got %+v", uow.auditRecords)
	}
}

func TestExecuteTask_ResumedWaitApprovalCompletesOnScheduled(t *testing.T) {
	svc, uow, _ := setupWaitingInstance(t, waitApprovalNode(t, "n1"), "wfd_full@1")
	// ResumeApproval's own Waiting->Ready->Scheduled appends (NodeApproval
	// then NodeScheduled, [07 §3.4.1] "task enqueued") land straight into
	// graph.history via the shared fakeGraphAppender (uow.graph wiring in
	// setupWaitingInstance) — real behavior now, no manual splice needed.
	if err := svc.ResumeApproval(context.Background(), bootstrapEC(t), "wi1", "n1", true, "human-1"); err != nil {
		t.Fatal(err)
	}

	if err := svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	var completed bool
	for _, n := range uow.appended {
		if n.Type == execution.NodeCompleted {
			completed = true
		}
	}
	if !completed {
		t.Fatalf("expected the resumed wait node to reach Completed, got %+v", uow.appended)
	}
}
