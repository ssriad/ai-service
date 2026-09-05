package toolexec

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/toolreg"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

type fakeToolRegistrySource struct{ snap toolreg.Registry }

func (f fakeToolRegistrySource) Snapshot() toolreg.Registry { return f.snap }

// alwaysValidValidator never reports a violation — the default fake for
// tests that are not exercising validation itself.
type alwaysValidValidator struct{}

func (alwaysValidValidator) Validate(arguments, schema, validationRules []byte) (ValidationOutcome, error) {
	return ValidationOutcome{Arguments: arguments}, nil
}

// markerValidator fails validation whenever the SCHEMA bytes equal marker —
// the real ArgumentValidator port signature carries no tool identity, so
// tests that need per-call behavior discriminate by schema content instead
// (schema bytes are exactly what distinguishes an input-schema check from
// an output-schema check for the same tool).
type markerValidator struct{ marker string }

func (v markerValidator) Validate(arguments, schema, validationRules []byte) (ValidationOutcome, error) {
	if string(schema) == v.marker {
		return ValidationOutcome{Violations: []FieldViolation{{Field: "x", Reason: "required"}}}, nil
	}
	return ValidationOutcome{Arguments: arguments}, nil
}

// fakeDispatcher scripts per-tool dispatch outcomes and records call order.
type fakeDispatcher struct {
	results map[tool.ID][]byte
	errors  map[tool.ID]error
	calls   []tool.ID
}

func (f *fakeDispatcher) Dispatch(ctx context.Context, ec *execctx.ExecutionContext, toolID tool.ID, arguments []byte) ([]byte, error) {
	f.calls = append(f.calls, toolID)
	if err, ok := f.errors[toolID]; ok {
		return nil, err
	}
	if r, ok := f.results[toolID]; ok {
		return r, nil
	}
	return []byte(`{}`), nil
}

func testEC() *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c", Principal: shared.Principal{Subject: "p1"}})
	return e
}

// toolConfig builds a valid, minimal tool.Config a test can override fields
// on before calling tool.New — cuts the repetition every test previously
// paid for the full 12-declaration literal.
// toolConfig defaults to a FIXED cost. Tests that register more than one
// tool for the same capability and rely on trying them in a SPECIFIC order
// must give each an explicit, distinct cost (via costMicros) — toolreg
// ranks by cost first, and two tools sharing the default cost fall through
// to a version-precedence tiebreak that does not sort by registration
// order or ID ascending, so relying on the default here would make ordering
// coincidental rather than deliberate.
func toolConfig(id tool.ID, fulfils capability.ID, idempotent bool, sideEffect capability.SideEffectClass) tool.Config {
	return toolConfigWithCost(id, fulfils, idempotent, sideEffect, 10)
}

func toolConfigWithCost(id tool.ID, fulfils capability.ID, idempotent bool, sideEffect capability.SideEffectClass, costMicros int64) tool.Config {
	return tool.Config{
		ID: id, Source: tool.SourcePlugin, Fulfils: []capability.ID{fulfils},
		InputSchema: []byte(`{}`), OutputSchema: []byte(`{}`),
		SideEffectClass: sideEffect, Idempotent: idempotent,
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 5000},
		Streaming: tool.StreamingNone,
		Cost:      tool.CostMetadata{Basis: tool.CostBasisFixed, FixedMicros: costMicros, Currency: "USD"},
		Execution: tool.ExecutionCharacteristics{
			Mode: tool.ExecSync, Determinism: tool.NonDeterministic,
			Cacheability: tool.CacheNever, Concurrency: tool.ConcurrencyParallelSafe,
			PartialFailure: tool.FailureAtomic,
		},
	}
}

func validTool(t *testing.T, id tool.ID, fulfils capability.ID, idempotent bool, sideEffect capability.SideEffectClass) tool.Tool {
	t.Helper()
	tl, err := tool.New(toolConfig(id, fulfils, idempotent, sideEffect))
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

// validToolCost builds a tool with an EXPLICIT cost, for tests that need
// deterministic primary/fallback ordering across more than one candidate
// for the same capability.
func validToolCost(t *testing.T, id tool.ID, fulfils capability.ID, idempotent bool, sideEffect capability.SideEffectClass, costMicros int64) tool.Tool {
	t.Helper()
	tl, err := tool.New(toolConfigWithCost(id, fulfils, idempotent, sideEffect, costMicros))
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func registryWith(t *testing.T, tools ...tool.Tool) toolreg.Registry {
	t.Helper()
	regs := make([]toolreg.Registration, len(tools))
	for i, tl := range tools {
		regs[i] = toolreg.Registration{Tool: tl, Health: toolreg.HealthHealthy}
	}
	reg, err := toolreg.NewRegistry(regs)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// testDescriptor builds a minimal valid capability.Descriptor for capID —
// RequiredScopes left empty so the policy gate's Authorization stage always
// passes, since these tests exercise resolution/fallback/dispatch, not
// scope-checking itself (that is covered by policygate's own package and by
// TestInvoke_DeniesOnInsufficientScope below).
func testDescriptor(t *testing.T, capID capability.ID) capability.Descriptor {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func generousReq(t *testing.T, capID capability.ID) InvokeRequest {
	t.Helper()
	return InvokeRequest{
		CapabilityID: capID, Descriptor: testDescriptor(t, capID), Arguments: []byte(`{}`),
		RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 60_000,
	}
}

// --- Construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	reg := fakeToolRegistrySource{}
	val := alwaysValidValidator{}
	disp := &fakeDispatcher{}
	if _, err := New(nil, val, disp, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "TOOLEXEC_TOOL_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(reg, nil, disp, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "TOOLEXEC_VALIDATOR_REQUIRED" {
		t.Fatalf("expected validator-required, got %v", err)
	}
	if _, err := New(reg, val, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "TOOLEXEC_DISPATCHER_REQUIRED" {
		t.Fatalf("expected dispatcher-required, got %v", err)
	}
}

// --- Happy path ---

func TestInvoke_HappyPathReturnsNormalizedResult(t *testing.T) {
	tl := validTool(t, "crm.send_email.v1", "crm.send_email", false, capability.EffectExternal)
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{results: map[tool.ID][]byte{"crm.send_email.v1": []byte(`{"sent":true}`)}}

	svc, err := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.send_email"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Failed {
		t.Fatalf("expected success, got failure: %+v", out.Failure)
	}
	if string(out.Result.Payload()) != `{"sent":true}` {
		t.Fatalf("result payload = %s, want passthrough", out.Result.Payload())
	}
	if out.Result.ToolID() != "crm.send_email.v1" {
		t.Fatal("result tool ID not set")
	}
}

func TestInvoke_NoCandidatesIsATypedFailure(t *testing.T) {
	reg := registryWith(t) // empty
	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, &fakeDispatcher{}, obs.NewNoop())

	_, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.send_email"))
	if err == nil || perr.AsError(err).Code() != "TOOLEXEC_NO_TOOL_SATISFIES_CAPABILITY" {
		t.Fatalf("expected TOOLEXEC_NO_TOOL_SATISFIES_CAPABILITY, got %v", err)
	}
}

// --- Argument validation ([09 §3.10.1] runs before policy/dispatch) ---

func TestInvoke_InvalidArgumentsNeverReachesDispatch(t *testing.T) {
	cfg := toolConfig("crm.send_email.v1", "crm.send_email", false, capability.EffectExternal)
	cfg.InputSchema = []byte("input-schema-marker")
	tl, err := tool.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{}
	val := markerValidator{marker: "input-schema-marker"}

	svc, _ := New(fakeToolRegistrySource{reg}, val, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.send_email"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed || out.Failure.Category != tool.FailureInvalidArguments {
		t.Fatalf("expected invalid_arguments failure, got %+v", out)
	}
	if len(disp.calls) != 0 {
		t.Fatal("dispatch must never be called when argument validation fails")
	}
}

// --- Fallback: [09 §3.6.2] constraint 1, non-idempotent dispatched blocks fallback ---

func TestInvoke_NonIdempotentDispatchedNeverFallsBack(t *testing.T) {
	primary := validToolCost(t, "a", "crm.send_email", false, capability.EffectExternal, 5) // non-idempotent, cheapest
	backup := validToolCost(t, "b", "crm.send_email", false, capability.EffectExternal, 10)
	reg := registryWith(t, primary, backup)
	disp := &fakeDispatcher{errors: map[tool.ID]error{"a": perr.New(perr.Unavailable, "TRANSIENT")}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.send_email"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed {
		t.Fatal("expected a failure result")
	}
	if len(disp.calls) != 1 || disp.calls[0] != "a" {
		t.Fatalf("expected exactly ONE dispatch call (to the non-idempotent primary), got %v", disp.calls)
	}
}

// --- Fallback: idempotent dispatched failure DOES fall back ---

func TestInvoke_IdempotentDispatchedFailureFallsBack(t *testing.T) {
	primary := validToolCost(t, "a", "crm.search", true, capability.EffectRead, 5) // idempotent, cheapest
	backup := validToolCost(t, "b", "crm.search", true, capability.EffectRead, 10)
	reg := registryWith(t, primary, backup)
	disp := &fakeDispatcher{
		errors:  map[tool.ID]error{"a": perr.New(perr.Unavailable, "TRANSIENT")},
		results: map[tool.ID][]byte{"b": []byte(`{"ok":true}`)},
	}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.search"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Failed {
		t.Fatalf("expected the fallback to succeed, got %+v", out.Failure)
	}
	if len(disp.calls) != 2 || disp.calls[0] != "a" || disp.calls[1] != "b" {
		t.Fatalf("expected dispatch a then b, got %v", disp.calls)
	}
}

// --- Fallback: [09 §3.6.2] constraint 2, never across side-effect classes ---

func TestInvoke_NeverFallsBackAcrossSideEffectClasses(t *testing.T) {
	primary := validToolCost(t, "a", "crm.op", true, capability.EffectRead, 5)
	backup := validToolCost(t, "b", "crm.op", true, capability.EffectWrite, 10) // different side-effect class
	reg := registryWith(t, primary, backup)
	disp := &fakeDispatcher{errors: map[tool.ID]error{"a": perr.New(perr.Unavailable, "TRANSIENT")}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.op"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed {
		t.Fatal("expected a failure — the only fallback candidate has a different side-effect class")
	}
	if len(disp.calls) != 1 {
		t.Fatalf("expected only the primary to be dispatched, got %v", disp.calls)
	}
}

// A candidate with a mismatched side-effect class must be SKIPPED, not
// treated as a terminal failure, when a later candidate DOES share the
// first side-effect class.
func TestInvoke_SkipsMismatchedSideEffectCandidateButTriesTheNextCompatibleOne(t *testing.T) {
	primary := validToolCost(t, "a", "crm.op", true, capability.EffectRead, 5)
	mismatched := validToolCost(t, "b", "crm.op", true, capability.EffectWrite, 10)
	compatible := validToolCost(t, "c", "crm.op", true, capability.EffectRead, 15)
	reg := registryWith(t, primary, mismatched, compatible)
	disp := &fakeDispatcher{
		errors:  map[tool.ID]error{"a": perr.New(perr.Unavailable, "TRANSIENT")},
		results: map[tool.ID][]byte{"c": []byte(`{"ok":true}`)},
	}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.op"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Failed {
		t.Fatalf("expected success via the compatible fallback, got %+v", out.Failure)
	}
	for _, c := range disp.calls {
		if c == "b" {
			t.Fatal("the mismatched side-effect-class candidate must never be dispatched")
		}
	}
}

func TestInvoke_AllCandidatesMismatchedSideEffectIsATypedFailure(t *testing.T) {
	primary := validToolCost(t, "a", "crm.op", true, capability.EffectRead, 5)
	mismatched := validToolCost(t, "b", "crm.op", true, capability.EffectWrite, 10)
	reg := registryWith(t, primary, mismatched)
	disp := &fakeDispatcher{errors: map[tool.ID]error{"a": perr.New(perr.Unavailable, "TRANSIENT")}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.op"))
	if err != nil {
		t.Fatal(err)
	}
	// The primary WAS attempted (its failure is the lastOutcome); this is
	// different from "no candidate ever attempted" and must not return the
	// TOOLEXEC_NO_COMPATIBLE_TOOL_SIDE_EFFECT_CLASS platform error.
	if !out.Failed {
		t.Fatal("expected a failure outcome")
	}
}

// --- Timeout is never retried ([09 §3.10.3]) ---

func TestInvoke_TimeoutIsNeverRetryable(t *testing.T) {
	primary := validToolCost(t, "a", "crm.op", true, capability.EffectRead, 5)
	backup := validToolCost(t, "b", "crm.op", true, capability.EffectRead, 10)
	reg := registryWith(t, primary, backup)
	disp := &fakeDispatcher{errors: map[tool.ID]error{"a": perr.New(perr.DeadlineExceeded, "TIMEOUT")}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.op"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed || out.Failure.Category != tool.FailureTimeout {
		t.Fatalf("expected a timeout failure, got %+v", out)
	}
	if out.Failure.RetryMayHelp {
		t.Fatal("a timeout must never be marked retryable — the effect is unknown")
	}
	if len(disp.calls) != 1 {
		t.Fatalf("a timeout must not trigger fallback, got %v", disp.calls)
	}
}

// --- Result normalization ---

func TestInvoke_OutputValidationFailureIsAToolFailure(t *testing.T) {
	cfg := toolConfig("a", "crm.op", true, capability.EffectRead)
	cfg.OutputSchema = []byte("output-schema-marker")
	tl, err := tool.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{}
	val := markerValidator{marker: "output-schema-marker"}

	svc, _ := New(fakeToolRegistrySource{reg}, val, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.op"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed || out.Failure.Category != tool.FailureOutputInvalid {
		t.Fatalf("expected output_invalid failure, got %+v", out)
	}
}

func TestInvoke_ResultCarriesToolIDAndTimestamp(t *testing.T) {
	tl := validTool(t, "crm.search.v1", "crm.search", true, capability.EffectRead)
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{results: map[tool.ID][]byte{"crm.search.v1": []byte(`{"count":3}`)}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.search"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Result.OccurredAtUnixMillis() == 0 {
		t.Fatal("result should carry a non-zero timestamp from the ExecutionContext clock")
	}
}

// --- Policy gate: real scope resolution ([09 §3.8]) ---

// descriptorWithScopes builds a capability.Descriptor for capID requiring
// the given scopes — the Authorization stage's source of truth
// ([09 §3.8] "Verified claims + capability required_scopes").
func descriptorWithScopes(t *testing.T, capID capability.ID, scopes []string) capability.Descriptor {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead, RequiredScopes: scopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestInvoke_RejectsDescriptorCapabilityMismatch(t *testing.T) {
	tl := validTool(t, "crm.search.v1", "crm.search", true, capability.EffectRead)
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	req := InvokeRequest{
		CapabilityID: "crm.search", Descriptor: testDescriptor(t, "crm.some_other_capability"),
		Arguments: []byte(`{}`), RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 60_000,
	}
	_, err := svc.Invoke(context.Background(), testEC(), req)
	if err == nil || perr.AsError(err).Code() != "TOOLEXEC_DESCRIPTOR_MISMATCH" {
		t.Fatalf("expected TOOLEXEC_DESCRIPTOR_MISMATCH, got %v", err)
	}
	if len(disp.calls) != 0 {
		t.Fatal("expected the dispatcher never to be called for a mismatched descriptor")
	}
}

// TestInvoke_DeniesOnInsufficientScope proves the policy gate now evaluates
// the CAPABILITY's own required_scopes against the caller's granted scopes,
// closing the gap where RequiredScopes was previously hardcoded to nil and
// could never deny anything.
func TestInvoke_DeniesOnInsufficientScope(t *testing.T) {
	tl := validTool(t, "crm.search.v1", "crm.search", true, capability.EffectRead)
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	req := InvokeRequest{
		CapabilityID: "crm.search", Descriptor: descriptorWithScopes(t, "crm.search", []string{"crm.read"}),
		Arguments: []byte(`{}`), RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 60_000,
	}
	// testEC's principal carries no scopes at all.
	out, err := svc.Invoke(context.Background(), testEC(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed || out.Failure.Category != tool.FailurePolicyDenied {
		t.Fatalf("expected a policy_denied failure for insufficient scope, got %+v", out)
	}
	if len(disp.calls) != 0 {
		t.Fatal("expected the dispatcher never to be called when the policy gate denies")
	}
}

func TestInvoke_AllowsWhenGrantedScopesSatisfyRequired(t *testing.T) {
	tl := validTool(t, "crm.search.v1", "crm.search", true, capability.EffectRead)
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{results: map[tool.ID][]byte{"crm.search.v1": []byte(`{"count":1}`)}}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	ec, err := execctx.Root(execctx.Config{
		Tenant: "tnt", Correlation: "c",
		Principal: shared.Principal{Subject: "p1", Scopes: []string{"crm.read"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := InvokeRequest{
		CapabilityID: "crm.search", Descriptor: descriptorWithScopes(t, "crm.search", []string{"crm.read"}),
		Arguments: []byte(`{}`), RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 60_000,
	}
	out, err := svc.Invoke(context.Background(), ec, req)
	if err != nil {
		t.Fatal(err)
	}
	if out.Failed {
		t.Fatalf("expected success once granted scopes satisfy required_scopes, got failure: %+v", out.Failure)
	}
}

// TestInvoke_RequiresApprovalFromToolDeclaration proves RequiresApproval now
// comes from the tool's OWN declaration (tool.ApprovalPolicy.Required) via
// policygate.InputFromDescriptorAndTool, not a value this package invents.
func TestInvoke_RequiresApprovalFromToolDeclaration(t *testing.T) {
	cfg := toolConfig("crm.delete.v1", "crm.delete", true, capability.EffectDestructive)
	cfg.Approval = tool.ApprovalPolicy{Required: true, TimeoutSeconds: 300}
	tl, err := tool.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reg := registryWith(t, tl)
	disp := &fakeDispatcher{}

	svc, _ := New(fakeToolRegistrySource{reg}, alwaysValidValidator{}, disp, obs.NewNoop())
	out, err := svc.Invoke(context.Background(), testEC(), generousReq(t, "crm.delete"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed || out.Failure.Detail != "requires_approval" {
		t.Fatalf("expected a requires_approval failure, got %+v", out)
	}
	if len(disp.calls) != 0 {
		t.Fatal("expected the dispatcher never to be called when approval is required")
	}
}
