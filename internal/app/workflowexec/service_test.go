package workflowexec

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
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
}

func (f *fakeGraphReader) History(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) ([]execution.Node, error) {
	return f.history[instanceID], nil
}
func (f *fakeGraphReader) RunNodes(ctx context.Context, ec *execctx.ExecutionContext, runID string) ([]execution.Node, error) {
	return nil, nil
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
	byRunID map[string]shared.Principal
}

func (f *fakeRunReader) RunPrincipal(ctx context.Context, ec *execctx.ExecutionContext, runID string) (shared.Principal, error) {
	p, ok := f.byRunID[runID]
	if !ok {
		return shared.Principal{}, perr.New(perr.NotFound, "TEST_RUN_NOT_FOUND")
	}
	return p, nil
}

// fakeUnitOfWork/fakeTx/fakeGraphAppender mirror internal/app/orchestrator's
// own in-package fakes exactly (same reasoning: internal/app must not
// import an adapter, [03 §9.1]).
type fakeUnitOfWork struct {
	appended []ports.AppendNode
}

func (f *fakeUnitOfWork) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	return fn(&fakeTx{uow: f})
}

type fakeTx struct{ uow *fakeUnitOfWork }

func (t *fakeTx) Conversations() ports.ConversationStore { return nil }
func (t *fakeTx) Runs() ports.RunStore                   { return nil }
func (t *fakeTx) Graph() ports.GraphAppender             { return fakeGraphAppender{t.uow} }
func (t *fakeTx) Events() ports.EventSink                { return nil }
func (t *fakeTx) Audit() ports.AuditWriter               { return nil }

type fakeGraphAppender struct{ uow *fakeUnitOfWork }

func (a fakeGraphAppender) Append(ctx context.Context, ec *execctx.ExecutionContext, n ports.AppendNode) (execution.Node, error) {
	a.uow.appended = append(a.uow.appended, n)
	return execution.Node{ID: "node-1", RunID: n.RunID, Type: n.Type, Payload: n.Payload}, nil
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
	default:
		t.Fatalf("unmapped state in test helper: %v", s)
		return ""
	}
}

func bootstrapEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	return execctx.System(execctx.Config{Correlation: "wi1"})
}

// --- construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	graph := &fakeGraphReader{}
	inst := &fakeInstances{}
	defs := &fakeDefinitions{}
	runs := &fakeRunReader{}
	uow := &fakeUnitOfWork{}
	reg := fakeRegistry{}
	inv := &fakeInvoker{}

	if _, err := New(nil, inst, defs, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_GRAPH_REQUIRED" {
		t.Fatalf("expected graph-required, got %v", err)
	}
	if _, err := New(graph, nil, defs, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_INSTANCES_REQUIRED" {
		t.Fatalf("expected instances-required, got %v", err)
	}
	if _, err := New(graph, inst, nil, runs, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_DEFINITIONS_REQUIRED" {
		t.Fatalf("expected definitions-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, nil, uow, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_RUNS_REQUIRED" {
		t.Fatalf("expected runs-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, runs, nil, reg, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_UOW_REQUIRED" {
		t.Fatalf("expected uow-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, runs, uow, nil, inv, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(graph, inst, defs, runs, uow, reg, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_INVOKER_REQUIRED" {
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

	svc, err := New(graph, inst, defs, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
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

	svc, err := New(graph, inst, defs, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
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

	svc, err := New(graph, inst, defs, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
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

	svc, err := New(graph, inst, defs, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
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

	svc, err := New(graph, inst, defs, runs, uow, fakeRegistry{reg}, inv, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	err = svc.ExecuteTask(context.Background(), bootstrapEC(t), InstanceTask{InstanceID: "wi1", NodeID: "does-not-exist"})
	if err == nil || perr.AsError(err).Code() != "WORKFLOWEXEC_NODE_NOT_IN_DEFINITION" {
		t.Fatalf("expected WORKFLOWEXEC_NODE_NOT_IN_DEFINITION, got %v", err)
	}
}
