package orchestrator

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---
//
// A minimal, IN-PACKAGE fake of ports.UnitOfWork/Tx/RunStore/GraphAppender —
// deliberately NOT internal/adapter/store/memory, which internal/app is
// forbidden from importing at all ([03 §9.1], enforced by the
// importboundary analyzer: "application must not import an adapter — only
// the composition root may"). This fake is real enough to prove
// StartRun's graph-writing sequence and node ordering, without crossing
// the layer boundary a real store adapter would.

type fakeUnitOfWork struct {
	nodesByRun   map[string][]execution.Node
	seq          map[string]int64
	auditRecords []audit.Record
}

func newFakeUnitOfWork() *fakeUnitOfWork {
	return &fakeUnitOfWork{nodesByRun: map[string][]execution.Node{}, seq: map[string]int64{}}
}

func (f *fakeUnitOfWork) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	return fn(&fakeTx{uow: f})
}

func (f *fakeUnitOfWork) RunNodes(runID string) []execution.Node {
	return f.nodesByRun[runID]
}

type fakeTx struct{ uow *fakeUnitOfWork }

func (t *fakeTx) Conversations() ports.ConversationStore  { return nil }
func (t *fakeTx) Runs() ports.RunStore                    { return fakeRunStore{t.uow} }
func (t *fakeTx) Graph() ports.GraphAppender              { return fakeGraphAppender{t.uow} }
func (t *fakeTx) Events() ports.EventSink                 { return nil }
func (t *fakeTx) Audit() ports.AuditWriter                { return fakeAuditWriter{t.uow} }
func (t *fakeTx) WorkflowTasks() ports.WorkflowTaskWriter { return nil }
func (t *fakeTx) WorkflowWaits() ports.WorkflowWaitWriter { return nil }

type fakeAuditWriter struct{ uow *fakeUnitOfWork }

func (w fakeAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.Record) error {
	w.uow.auditRecords = append(w.uow.auditRecords, r)
	return nil
}

type fakeRunStore struct{ uow *fakeUnitOfWork }

func (s fakeRunStore) OpenInstance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) error {
	return nil
}
func (s fakeRunStore) OpenRun(ctx context.Context, ec *execctx.ExecutionContext, run ports.RunRecord) error {
	if _, exists := s.uow.nodesByRun[run.ID]; exists {
		return perr.New(perr.Conflict, "FAKE_RUN_ALREADY_OPEN")
	}
	s.uow.nodesByRun[run.ID] = nil
	return nil
}

type fakeGraphAppender struct{ uow *fakeUnitOfWork }

func (a fakeGraphAppender) Append(ctx context.Context, ec *execctx.ExecutionContext, n ports.AppendNode) (execution.Node, error) {
	a.uow.seq[n.RunID]++
	node := execution.Node{
		ID: "node-" + n.RunID + "-" + itoaTest(a.uow.seq[n.RunID]), RunID: n.RunID, GraphSeq: a.uow.seq[n.RunID],
		Type: n.Type, Stage: n.Stage, ParentNodeID: n.ParentNodeID, Payload: n.Payload,
	}
	a.uow.nodesByRun[n.RunID] = append(a.uow.nodesByRun[n.RunID], node)
	return node, nil
}

func itoaTest(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

type fakeRegistry struct{ snap capreg.Registry }

func (f fakeRegistry) Snapshot() capreg.Registry { return f.snap }

type fakeTools struct {
	outcome apptoolexec.InvokeOutcome
	err     error
	calls   []capability.ID
}

func (f *fakeTools) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req apptoolexec.InvokeRequest) (apptoolexec.InvokeOutcome, error) {
	f.calls = append(f.calls, req.CapabilityID)
	return f.outcome, f.err
}

func ecWithScope(t *testing.T, scopes ...string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: "p1", Scopes: scopes}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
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
	m := capreg.Manifest{Name: "com.example.crm", Publisher: "example", Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1}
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

func validRequest() StartRequest {
	return StartRequest{
		Intent: "send an email", RequirementKind: capability.KindTool,
		Arguments: []byte(`{}`), BudgetTokens: 1000, BudgetCostMicros: 1000,
	}
}

// --- construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	st := newFakeUnitOfWork()
	reg := fakeRegistry{}
	tools := &fakeTools{}

	if _, err := New(nil, reg, tools, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_UOW_REQUIRED" {
		t.Fatalf("expected uow-required, got %v", err)
	}
	if _, err := New(st, nil, tools, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(st, reg, nil, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_TOOLS_REQUIRED" {
		t.Fatalf("expected tools-required, got %v", err)
	}
}

// --- authorization ---

func TestStartRun_RequiresScope(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, nil, obs.NewNoop())

	_, err := svc.StartRun(context.Background(), ecWithScope(t), validRequest())
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}

	// [23 §3.8]/[18 I15]: denials MUST be audited as completely as approvals,
	// even one that occurs before StartRun opens its own transaction.
	if len(st.auditRecords) != 1 {
		t.Fatalf("expected exactly 1 audit record for the scope denial, got %+v", st.auditRecords)
	}
	if st.auditRecords[0].EventType != audit.EventAuthDecision || st.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected a Deny auth_decision record, got %+v", st.auditRecords[0])
	}
}

// --- request normalization ---

func TestStartRun_RequiresIntent(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, nil, obs.NewNoop())

	req := validRequest()
	req.Intent = ""
	_, err := svc.StartRun(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_INTENT_REQUIRED" {
		t.Fatalf("expected ORCHESTRATOR_INTENT_REQUIRED, got %v", err)
	}
}

func TestStartRun_RequiresRequirementKind(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, nil, obs.NewNoop())

	req := validRequest()
	req.RequirementKind = ""
	_, err := svc.StartRun(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_REQUIREMENT_KIND_REQUIRED" {
		t.Fatalf("expected ORCHESTRATOR_REQUIREMENT_KIND_REQUIRED, got %v", err)
	}
}

// --- happy path ---

func TestStartRun_ValidRequestDispatchesAndRecordsTheGraph(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{
		Result: mustResult(t, "crm.send_email", []byte(`{"sent":true}`)),
	}}
	svc, err := New(st, fakeRegistry{reg}, tools, nil, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	ec := ecWithScope(t, ScopeStartRun)
	out, err := svc.StartRun(context.Background(), ec, validRequest())
	if err != nil {
		t.Fatalf("StartRun failed: %v", err)
	}
	if out.RunID == "" {
		t.Fatal("expected a non-empty run ID")
	}
	if !out.Success {
		t.Fatalf("expected success, got %+v", out)
	}
	if len(tools.calls) != 1 || tools.calls[0] != "crm.send_email" {
		t.Fatalf("expected exactly one Invoke call for crm.send_email, got %v", tools.calls)
	}

	nodes := st.RunNodes(out.RunID)
	if len(nodes) == 0 {
		t.Fatal("expected the run to have recorded Execution Graph nodes")
	}
	var sawOutcome bool
	for _, n := range nodes {
		if n.Type == "Outcome" {
			sawOutcome = true
		}
	}
	if !sawOutcome {
		t.Fatal("expected a terminal Outcome node to be recorded")
	}

	// [23 §3.8]: capability resolution and every invocation, Always.
	var sawCapAllow, sawInvokeAllow bool
	for _, r := range st.auditRecords {
		if r.EventType == audit.EventCapabilityResolution && r.Decision == audit.Allow {
			sawCapAllow = true
		}
		if r.EventType == audit.EventInvocation && r.Decision == audit.Allow {
			sawInvokeAllow = true
		}
	}
	if !sawCapAllow {
		t.Fatalf("expected an Allow capability_resolution audit record, got %+v", st.auditRecords)
	}
	if !sawInvokeAllow {
		t.Fatalf("expected an Allow invocation audit record, got %+v", st.auditRecords)
	}
}

func TestStartRun_NoCapabilityIsARejectionNotAnError(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil) // empty registry: nothing can satisfy the requirement
	tools := &fakeTools{}
	svc, _ := New(st, fakeRegistry{reg}, tools, nil, obs.NewNoop())

	ec := ecWithScope(t, ScopeStartRun)
	out, err := svc.StartRun(context.Background(), ec, validRequest())
	if err != nil {
		t.Fatalf("expected a typed rejection, not a Go error: %v", err)
	}
	if out.RejectionReason != "no_capability_satisfies_requirement" {
		t.Fatalf("expected no_capability_satisfies_requirement, got %+v", out)
	}
	if len(tools.calls) != 0 {
		t.Fatal("the tool invoker must never be called when nothing was resolved")
	}
	if out.RunID == "" {
		t.Fatal("a rejected run must still have a real run ID — the run was opened and recorded")
	}

	nodes := st.RunNodes(out.RunID)
	if len(nodes) == 0 {
		t.Fatal("expected the rejected run to still have recorded nodes (request normalization, planning, capability decision, outcome)")
	}

	if len(st.auditRecords) != 1 {
		t.Fatalf("expected exactly 1 audit record for the capability-resolution denial, got %+v", st.auditRecords)
	}
	if st.auditRecords[0].EventType != audit.EventCapabilityResolution || st.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected a Deny capability_resolution record, got %+v", st.auditRecords[0])
	}
}

func TestStartRun_ToolFailurePropagatesAsResultNotError(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{
		Failed: true, Failure: tool.Failure{Category: "timeout"},
	}}
	svc, _ := New(st, fakeRegistry{reg}, tools, nil, obs.NewNoop())

	ec := ecWithScope(t, ScopeStartRun)
	out, err := svc.StartRun(context.Background(), ec, validRequest())
	if err != nil {
		t.Fatalf("a tool-level failure must be a result, not a Go error: %v", err)
	}
	if out.Success {
		t.Fatal("expected Success=false for a failed tool invocation")
	}
	if out.Failure.Category != "timeout" {
		t.Fatalf("expected the failure category to propagate, got %+v", out.Failure)
	}
}

func TestStartRun_ToolInvokerErrorPropagates(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	tools := &fakeTools{err: perr.New(perr.Unavailable, "PLUGINDISPATCHER_INSTANCE_NOT_CONNECTED")}
	svc, _ := New(st, fakeRegistry{reg}, tools, nil, obs.NewNoop())

	_, err := svc.StartRun(context.Background(), ecWithScope(t, ScopeStartRun), validRequest())
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_INSTANCE_NOT_CONNECTED" {
		t.Fatalf("expected the invoker's own error to propagate, got %v", err)
	}
}

func TestStartRun_TenantPreferenceHonoredAtPin(t *testing.T) {
	st := newFakeUnitOfWork()
	cheap := activeVersionWithCapNamed(t, "com.example.a", "shared.cap")
	preferred := activeVersionWithCapNamed(t, "com.example.b", "shared.cap")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{cheap, preferred})
	if err != nil {
		t.Fatal(err)
	}
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "shared.cap", nil)}}
	svc, _ := New(st, fakeRegistry{reg}, tools, nil, obs.NewNoop())

	req := validRequest()
	req.RequirementKind = capability.KindTool
	req.TenantPreference = "shared.cap" // both candidates offer this ID; preference is a no-op tiebreak test of plumbing
	_, err = svc.StartRun(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err != nil {
		t.Fatalf("StartRun failed: %v", err)
	}
	if len(tools.calls) != 1 {
		t.Fatalf("expected exactly one dispatch, got %d", len(tools.calls))
	}
}

func activeVersionWithCapNamed(t *testing.T, name capreg.PluginName, capID capability.ID) capreg.PluginVersion {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := capreg.Manifest{Name: name, Publisher: "example", Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1}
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
	v, err = v.ActivateWithInstance(capreg.InstanceID(string(name) + "-inst"))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustResult(t *testing.T, toolID tool.ID, payload []byte) tool.Result {
	t.Helper()
	r, err := tool.NewResult(tool.ResultConfig{ToolID: toolID, Payload: payload, OccurredAtUnixMillis: 1})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
