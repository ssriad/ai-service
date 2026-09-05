package orchestrator

import (
	"context"
	"testing"

	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/money"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

// scriptedCompleter returns one scripted response/error per call, in
// order — implements ModelCompleter.
type scriptedCompleter struct {
	responses []model.CompleteResponse
	errs      []error
	calls     []model.CompleteRequest
	call      int
}

func (f *scriptedCompleter) Complete(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error) {
	f.calls = append(f.calls, req)
	i := f.call
	f.call++
	var resp model.CompleteResponse
	if i < len(f.responses) {
		resp = f.responses[i]
	}
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	return resp, err
}

func validTurnRequest() StartTurnRequest {
	return StartTurnRequest{
		Prompt: "send a welcome email", AvailableCapabilityKinds: []capability.Kind{capability.KindTool},
		ModelRequirement: model.Requirement{Capabilities: []model.Capability{model.CapToolCalling}},
		BudgetTokens:     10000, BudgetCostMicros: 1000000,
	}
}

func TestStartTurn_RequiresScope(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, &scriptedCompleter{}, obs.NewNoop())

	_, err := svc.StartTurn(context.Background(), ecWithScope(t), validTurnRequest())
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}
	if len(st.auditRecords) != 1 || st.auditRecords[0].EventType != audit.EventAuthDecision || st.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected exactly 1 Deny auth_decision audit record, got %+v", st.auditRecords)
	}
}

func TestStartTurn_RequiresCompleterConfigured(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, nil, obs.NewNoop())

	_, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err == nil || perr.AsError(err).Code() != "START_TURN_NOT_CONFIGURED" {
		t.Fatalf("expected START_TURN_NOT_CONFIGURED, got %v", err)
	}
}

func TestStartTurn_RequiresPrompt(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, &scriptedCompleter{}, obs.NewNoop())

	req := validTurnRequest()
	req.Prompt = ""
	_, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_PROMPT_REQUIRED" {
		t.Fatalf("expected ORCHESTRATOR_PROMPT_REQUIRED, got %v", err)
	}
}

func TestStartTurn_RequiresAvailableCapabilityKinds(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, &scriptedCompleter{}, obs.NewNoop())

	req := validTurnRequest()
	req.AvailableCapabilityKinds = nil
	_, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err == nil || perr.AsError(err).Code() != "ORCHESTRATOR_AVAILABLE_CAPABILITY_KINDS_REQUIRED" {
		t.Fatalf("expected ORCHESTRATOR_AVAILABLE_CAPABILITY_KINDS_REQUIRED, got %v", err)
	}
}

func TestStartTurn_NoCapabilityAvailableIsARejection(t *testing.T) {
	st := newFakeUnitOfWork()
	reg, _ := capreg.NewRegistry(nil) // nothing admitted
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, &scriptedCompleter{}, obs.NewNoop())

	out, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err != nil {
		t.Fatalf("expected a typed rejection, not a Go error: %v", err)
	}
	if out.RejectionReason != "no_capability_available" {
		t.Fatalf("expected no_capability_available, got %+v", out)
	}
}

func TestStartTurn_DirectFinishReturnsFinalText(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	completer := &scriptedCompleter{responses: []model.CompleteResponse{
		{Finish: model.FinishStop, Content: []model.ContentPart{model.TextPart("Sure, I can help with that.")}},
	}}
	tools := &fakeTools{}
	svc, _ := New(st, fakeRegistry{reg}, tools, completer, obs.NewNoop())

	ec := ecWithScope(t, ScopeStartRun)
	out, err := svc.StartTurn(context.Background(), ec, validTurnRequest())
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	if !out.Success || out.FinalText != "Sure, I can help with that." {
		t.Fatalf("expected a successful direct finish, got %+v", out)
	}
	if out.Iterations != 1 {
		t.Fatalf("expected exactly 1 iteration, got %d", out.Iterations)
	}
	if len(tools.calls) != 0 {
		t.Fatal("no tool should be invoked when the model never requests one")
	}
	if len(completer.calls) != 1 {
		t.Fatalf("expected exactly 1 Complete call, got %d", len(completer.calls))
	}
}

func TestStartTurn_ToolCallLoopsThenFinishes(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	completer := &scriptedCompleter{responses: []model.CompleteResponse{
		{Finish: model.FinishToolCalls, Content: []model.ContentPart{
			{Kind: model.PartToolCall, ToolCall: &model.ToolCall{ID: "call-1", Name: "crm.send_email", Arguments: []byte(`{}`)}},
		}},
		{Finish: model.FinishStop, Content: []model.ContentPart{model.TextPart("Done — email sent.")}},
	}}
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "crm.send_email", []byte(`{"sent":true}`))}}
	svc, _ := New(st, fakeRegistry{reg}, tools, completer, obs.NewNoop())

	ec := ecWithScope(t, ScopeStartRun)
	out, err := svc.StartTurn(context.Background(), ec, validTurnRequest())
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	if !out.Success || out.FinalText != "Done — email sent." {
		t.Fatalf("expected a successful finish after the tool loop, got %+v", out)
	}
	if out.Iterations != 2 {
		t.Fatalf("expected exactly 2 iterations, got %d", out.Iterations)
	}
	if len(tools.calls) != 1 || tools.calls[0] != "crm.send_email" {
		t.Fatalf("expected exactly one tool invocation for crm.send_email, got %v", tools.calls)
	}

	nodes := st.RunNodes(out.RunID)
	var sawGeneration, sawToolSelection, sawInvocation, sawOutcome int
	for _, n := range nodes {
		switch n.Type {
		case "Generation":
			sawGeneration++
		case "ToolSelection":
			sawToolSelection++
		case "Invocation":
			sawInvocation++
		case "Outcome":
			sawOutcome++
		}
	}
	if sawGeneration != 2 {
		t.Fatalf("expected 2 Generation nodes (one per LLM Execution call), got %d", sawGeneration)
	}
	if sawToolSelection != 1 || sawInvocation != 1 {
		t.Fatalf("expected exactly 1 ToolSelection and 1 Invocation node, got selection=%d invocation=%d", sawToolSelection, sawInvocation)
	}
	if sawOutcome != 1 {
		t.Fatalf("expected exactly 1 terminal Outcome node, got %d", sawOutcome)
	}

	var sawCapAllow, sawInvokeAllow bool
	for _, r := range st.auditRecords {
		if r.EventType == audit.EventCapabilityResolution && r.Decision == audit.Allow {
			sawCapAllow = true
		}
		if r.EventType == audit.EventInvocation && r.Decision == audit.Allow {
			sawInvokeAllow = true
		}
	}
	if !sawCapAllow || !sawInvokeAllow {
		t.Fatalf("expected Allow capability_resolution and invocation audit records, got %+v", st.auditRecords)
	}
}

func TestStartTurn_UnknownToolNameIsReportedAsToolErrorNotDispatched(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	completer := &scriptedCompleter{responses: []model.CompleteResponse{
		{Finish: model.FinishToolCalls, Content: []model.ContentPart{
			{Kind: model.PartToolCall, ToolCall: &model.ToolCall{ID: "call-1", Name: "not.a.real.tool", Arguments: []byte(`{}`)}},
		}},
		{Finish: model.FinishStop, Content: []model.ContentPart{model.TextPart("I couldn't do that.")}},
	}}
	tools := &fakeTools{}
	svc, _ := New(st, fakeRegistry{reg}, tools, completer, obs.NewNoop())

	out, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	if !out.Success {
		t.Fatalf("expected the turn to still complete, got %+v", out)
	}
	if len(tools.calls) != 0 {
		t.Fatal("a tool name outside the model's own menu must never be dispatched")
	}

	if len(st.auditRecords) != 1 || st.auditRecords[0].EventType != audit.EventCapabilityResolution || st.auditRecords[0].Decision != audit.Deny {
		t.Fatalf("expected exactly 1 Deny capability_resolution audit record for the unknown tool, got %+v", st.auditRecords)
	}
}

func TestStartTurn_EmptyCompletionIsARejection(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	completer := &scriptedCompleter{responses: []model.CompleteResponse{{Finish: model.FinishStop}}} // no content at all
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, completer, obs.NewNoop())

	out, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err != nil {
		t.Fatalf("expected a typed rejection, not a Go error: %v", err)
	}
	if out.RejectionReason != "empty_completion" {
		t.Fatalf("expected empty_completion, got %+v", out)
	}
}

func TestStartTurn_CompleterErrorPropagates(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	completer := &scriptedCompleter{errs: []error{perr.New(perr.Unavailable, "GATEWAY_NO_ROUTABLE_DEPLOYMENT")}}
	svc, _ := New(st, fakeRegistry{reg}, &fakeTools{}, completer, obs.NewNoop())

	_, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err == nil || perr.AsError(err).Code() != "GATEWAY_NO_ROUTABLE_DEPLOYMENT" {
		t.Fatalf("expected the gateway's own error to propagate, got %v", err)
	}
}

func TestStartTurn_IterationBoundStopsTheLoop(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})

	// Always request the same tool call — the model never terminates on its
	// own, so MaxLoopIterations must be what stops this.
	var responses []model.CompleteResponse
	for i := 0; i < MaxLoopIterations+2; i++ {
		responses = append(responses, model.CompleteResponse{Finish: model.FinishToolCalls, Content: []model.ContentPart{
			{Kind: model.PartToolCall, ToolCall: &model.ToolCall{ID: "call", Name: "crm.send_email", Arguments: []byte(`{}`)}},
		}})
	}
	completer := &scriptedCompleter{responses: responses}
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "crm.send_email", []byte(`{}`))}}
	svc, _ := New(st, fakeRegistry{reg}, tools, completer, obs.NewNoop())

	out, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), validTurnRequest())
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	if !out.BudgetExhausted {
		t.Fatalf("expected BudgetExhausted once the iteration bound is hit, got %+v", out)
	}
	if out.Iterations != MaxLoopIterations {
		t.Fatalf("expected exactly %d iterations, got %d", MaxLoopIterations, out.Iterations)
	}
	if len(completer.calls) != MaxLoopIterations {
		t.Fatalf("expected exactly %d Complete calls, got %d", MaxLoopIterations, len(completer.calls))
	}
}

func TestStartTurn_CostBudgetExhaustionStopsTheLoop(t *testing.T) {
	st := newFakeUnitOfWork()
	v := activeVersionWithCap(t, "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})

	amt, err := money.New("USD", 100) // 100 minor units = 1,000,000 micros per call
	if err != nil {
		t.Fatal(err)
	}
	completer := &scriptedCompleter{responses: []model.CompleteResponse{
		{Finish: model.FinishToolCalls, Content: []model.ContentPart{
			{Kind: model.PartToolCall, ToolCall: &model.ToolCall{ID: "call", Name: "crm.send_email", Arguments: []byte(`{}`)}},
		}, Cost: model.Cost{Amount: amt}},
	}}
	tools := &fakeTools{outcome: apptoolexec.InvokeOutcome{Result: mustResult(t, "crm.send_email", []byte(`{}`))}}
	svc, _ := New(st, fakeRegistry{reg}, tools, completer, obs.NewNoop())

	req := validTurnRequest()
	req.BudgetCostMicros = 1000000 // exactly one call's cost — the SECOND call must never happen
	out, err := svc.StartTurn(context.Background(), ecWithScope(t, ScopeStartRun), req)
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	if !out.BudgetExhausted {
		t.Fatalf("expected BudgetExhausted after the cost budget is spent, got %+v", out)
	}
	if len(completer.calls) != 1 {
		t.Fatalf("expected exactly 1 Complete call before the budget was exhausted, got %d", len(completer.calls))
	}
}
