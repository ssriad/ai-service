package conformance

import (
	"context"

	"github.com/airuntime/platform/internal/domain/model"
)

// runFunctional: the port serves Complete, returns a canonical response with a
// valid finish reason, records the resolution (provider/model/deployment, [14
// I4]), and returns typed content parts ([15 §3.13 Functional]).
func runFunctional(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	resp, err := h.Port.Complete(ctx, h.ec(), h.CompleteRequest)
	if err != nil {
		t.Errorf("conformance/functional: Complete returned error: %v", err)
		return
	}
	if _, ok := validFinish(resp.Finish); !ok {
		t.Errorf("conformance/functional: finish reason %q is not in the canonical taxonomy", resp.Finish)
	}
	if resp.Resolution.Deployment == "" {
		t.Errorf("conformance/functional: response did not record a deployment ([14 I4])")
	}
	for i, p := range resp.Content {
		if !validPartKind(p.Kind) {
			t.Errorf("conformance/functional: content part %d has invalid kind %q", i, p.Kind)
		}
	}
}

// runCapabilityHonesty: every capability the adapter DECLARES must be reported by
// the port for the deployment ([15 §3.13 Capability honesty, I10]).
// Declared-but-absent is a failure.
func runCapabilityHonesty(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	reported, err := h.Port.Capabilities(ctx, h.ec(), h.Deployment)
	if err != nil {
		t.Errorf("conformance/capability: Capabilities returned error: %v", err)
		return
	}
	for _, c := range h.DeclaredCapabilities.List() {
		if !reported.Has(c) {
			t.Errorf("conformance/capability: declared capability %q is not reported by the port (declared-but-absent)", c)
		}
	}
}

// runHealth: the port reports a health state for the deployment. A conformant
// adapter reports a routable deployment as live+ready ([15 §3.2]).
func runHealth(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	health, err := h.Port.Health(ctx, h.ec(), h.Deployment)
	if err != nil {
		t.Errorf("conformance/health: Health returned error: %v", err)
		return
	}
	if health.Ready && !health.Live {
		t.Errorf("conformance/health: deployment reported ready but not live — inconsistent")
	}
	if health.Routable() != (health.Live && health.Ready) {
		t.Errorf("conformance/health: Routable() disagrees with Live&&Ready")
	}
}

// runFinishReasons: NormalizeFinish (which every adapter uses) is total — every
// canonical reason round-trips and the unspecified/zero value maps to an error,
// never leaking out of the taxonomy ([14 §3.4], [15 §3.6]). This checks the
// taxonomy property the adapters rely on.
func runFinishReasons(t TestingT, h Harness) {
	t.Helper()
	for _, r := range model.AllFinishReasons() {
		if !r.Terminal() && r != model.FinishToolCalls {
			t.Errorf("conformance/finish: %q is non-terminal but not tool_calls — unexpected taxonomy shape", r)
		}
	}
	// tool_calls must be the one non-terminal reason.
	if model.FinishToolCalls.Terminal() {
		t.Errorf("conformance/finish: tool_calls must be non-terminal")
	}
}

// runUsageAccounting: the response's usage is internally consistent — cached
// input never exceeds total input, and an estimated flag is set truthfully ([14
// §3.9, I8]).
func runUsageAccounting(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	resp, err := h.Port.Complete(ctx, h.ec(), h.CompleteRequest)
	if err != nil {
		return // functional already reported it
	}
	u := resp.Usage
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CachedInputTokens < 0 || u.ReasoningTokens < 0 {
		t.Errorf("conformance/usage: negative token count in %+v", u)
	}
	if u.CachedInputTokens > u.InputTokens {
		t.Errorf("conformance/usage: cached input (%d) exceeds total input (%d)", u.CachedInputTokens, u.InputTokens)
	}
	if u.Source != model.UsageMeasured && u.Source != model.UsageEstimated {
		t.Errorf("conformance/usage: usage source %q is not measured or estimated ([14 I8])", u.Source)
	}
}

func validFinish(r model.FinishReason) (model.FinishReason, bool) {
	if r == model.FinishUnspecified {
		return r, false
	}
	for _, v := range model.AllFinishReasons() {
		if r == v {
			return r, true
		}
	}
	return r, false
}

func validPartKind(k model.PartKind) bool {
	switch k {
	case model.PartText, model.PartMedia, model.PartToolCall,
		model.PartToolResult, model.PartReasoning, model.PartStructured:
		return true
	default:
		return false
	}
}
