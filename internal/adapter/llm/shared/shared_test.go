package shared

import (
	"bytes"
	"strconv"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
)

// --- Error mapping ---

func TestMapProviderError_PreservesAndClassifies(t *testing.T) {
	orig := []byte("raw provider payload")
	e := MapProviderError(model.ErrRateLimited, "429", orig, "dep_1")
	if e.Class != model.ErrRateLimited || e.Code != "429" {
		t.Fatalf("unexpected mapping: %+v", e)
	}
	if !bytes.Equal(e.Original, orig) || e.Deployment != "dep_1" {
		t.Fatalf("original/deployment not preserved: %+v", e)
	}
}

func TestMapProviderError_UnknownClassCoercedConservatively(t *testing.T) {
	e := MapProviderError(model.ProviderErrorClass("bogus"), "x", []byte("o"), "dep_1")
	// Conservative default: not retryable, not fallback-eligible.
	if e.Class.Retryable() || e.Class.FallbackEligible() {
		t.Fatalf("unknown class not coerced conservatively: %+v (retryable=%v fallback=%v)",
			e.Class, e.Class.Retryable(), e.Class.FallbackEligible())
	}
	if e.Code == "x" {
		t.Fatal("mapping gap not marked in code")
	}
}

func TestMapProviderError_EveryKnownClassPassesThrough(t *testing.T) {
	for _, c := range model.AllProviderErrorClasses() {
		e := MapProviderError(c, "code", []byte("o"), "dep")
		if e.Class != c {
			t.Fatalf("known class %q was altered to %q", c, e.Class)
		}
		if e.Code != "code" {
			t.Fatalf("known class %q got a gap code %q", c, e.Code)
		}
	}
}

func TestClassifiedDispositions(t *testing.T) {
	if !ClassifiedRetryable(model.ErrTransient) {
		t.Fatal("transient should be retryable")
	}
	if ClassifiedFallbackEligible(model.ErrContentPolicy) {
		t.Fatal("content policy must not be fallback-eligible")
	}
}

// --- Finish normalization ---

func TestNormalizeFinish_AllCanonicalRoundTrip(t *testing.T) {
	for _, r := range model.AllFinishReasons() {
		got, ok := NormalizeFinish(r)
		if !ok || got != r {
			t.Fatalf("finish %q did not round-trip: got %q ok=%v", r, got, ok)
		}
	}
}

func TestNormalizeFinish_UnspecifiedAndUnknownBecomeError(t *testing.T) {
	if got, ok := NormalizeFinish(model.FinishUnspecified); ok || got != model.FinishError {
		t.Fatalf("unspecified => %q,%v, want error,false", got, ok)
	}
	if got, ok := NormalizeFinish(model.FinishReason("weird")); ok || got != model.FinishError {
		t.Fatalf("unknown => %q,%v, want error,false", got, ok)
	}
}

// --- Usage normalization ---

func TestNormalizeUsage_MeasuredVsEstimated(t *testing.T) {
	m := NormalizeUsage(10, 5, 2, 1, true)
	if m.Source != model.UsageMeasured || m.IsEstimated() {
		t.Fatalf("measured usage mislabelled: %+v", m)
	}
	e := NormalizeUsage(10, 5, 0, 0, false)
	if e.Source != model.UsageEstimated || !e.IsEstimated() {
		t.Fatalf("estimated usage mislabelled: %+v", e)
	}
}

func TestNormalizeUsage_ClampsNegative(t *testing.T) {
	u := NormalizeUsage(-1, -2, -3, -4, true)
	if u.InputTokens != 0 || u.OutputTokens != 0 || u.CachedInputTokens != 0 || u.ReasoningTokens != 0 {
		t.Fatalf("negative counts not clamped: %+v", u)
	}
}

// --- Capability helpers ---

func TestStructuredMechanismFor_StrongestWins(t *testing.T) {
	table := []struct {
		caps model.CapabilitySet
		want model.StructuredMechanism
	}{
		{capsOf(model.CapStructuredOutput, model.CapJSONMode), model.StructuredNative},
		{capsOf(model.CapGrammarConstraints), model.StructuredGrammar},
		{capsOf(model.CapToolCalling), model.StructuredToolCall},
		{capsOf(model.CapJSONMode), model.StructuredJSONMode},
		{capsOf(), model.StructuredPromptInstructed},
	}
	for _, c := range table {
		if got := StructuredMechanismFor(c.caps); got != c.want {
			t.Fatalf("mechanism = %q, want %q", got, c.want)
		}
	}
}

func TestMechanismIsDegraded(t *testing.T) {
	if MechanismIsDegraded(model.StructuredNative) || MechanismIsDegraded(model.StructuredGrammar) {
		t.Fatal("native/grammar are not degraded")
	}
	for _, m := range []model.StructuredMechanism{model.StructuredToolCall, model.StructuredJSONMode, model.StructuredPromptInstructed} {
		if !MechanismIsDegraded(m) {
			t.Fatalf("%q should be degraded", m)
		}
	}
}

// capsOf is a tiny local helper so table tests read cleanly.
func capsOf(caps ...model.Capability) model.CapabilitySet {
	return DeclareCapabilities(caps...)
}

// --- Param dropping ---

func TestDropUnsupportedParams_DropsAndReports(t *testing.T) {
	temp := 0.7
	topP := 0.9
	maxTok := 100
	seed := int64(5)
	params := model.GenerationParams{
		Temperature: &temp, TopP: &topP, MaxOutputTokens: &maxTok,
		StopSequences: []string{"x"}, ReasoningEffort: model.ReasoningHigh, Seed: &seed,
	}
	// Support only temperature.
	out, dropped := DropUnsupportedParams(params, SupportedParams{Temperature: true})
	if out.Temperature == nil {
		t.Fatal("supported temperature was dropped")
	}
	if out.TopP != nil || out.MaxOutputTokens != nil || out.StopSequences != nil ||
		out.ReasoningEffort != model.ReasoningDefault || out.Seed != nil {
		t.Fatalf("unsupported params not cleared: %+v", out)
	}
	if len(dropped) != 5 {
		t.Fatalf("expected 5 dropped params, got %d: %+v", len(dropped), dropped)
	}
}

func TestDropUnsupportedParams_NeverApproximates(t *testing.T) {
	// A dropped param is nil, never remapped to another field.
	topP := 0.5
	out, dropped := DropUnsupportedParams(model.GenerationParams{TopP: &topP}, SupportedParams{Temperature: true})
	if out.Temperature != nil {
		t.Fatal("top_p was approximated onto temperature — forbidden ([15 §3.4])")
	}
	if len(dropped) != 1 || dropped[0].Name != "top_p" {
		t.Fatalf("drop record = %+v", dropped)
	}
}

func TestDropUnsupportedParams_Deterministic(t *testing.T) {
	topP := 0.5
	maxTok := 10
	p := model.GenerationParams{TopP: &topP, MaxOutputTokens: &maxTok}
	_, d1 := DropUnsupportedParams(p, SupportedParams{})
	_, d2 := DropUnsupportedParams(p, SupportedParams{})
	if len(d1) != len(d2) {
		t.Fatal("nondeterministic drop count")
	}
	for i := range d1 {
		if d1[i] != d2[i] {
			t.Fatalf("nondeterministic drop order at %d: %v vs %v", i, d1[i], d2[i])
		}
	}
}

// --- Tool-call correlator ---

func TestToolCallCorrelator_StableMappingNoProviderLeak(t *testing.T) {
	n := 0
	corr := NewToolCallCorrelator(func() string { n++; return "tc_" + strconv.Itoa(n) })

	a1 := corr.Platform("provider_A")
	a2 := corr.Platform("provider_A") // same provider id => same platform id
	b := corr.Platform("provider_B")
	if a1 != a2 {
		t.Fatalf("same provider id mapped to different platform ids: %q %q", a1, a2)
	}
	if a1 == b {
		t.Fatalf("different provider ids collided: %q", a1)
	}
	if a1 == "provider_A" || b == "provider_B" {
		t.Fatal("provider id leaked as platform id")
	}
	call := corr.Relabel("provider_A", model.ToolCall{ID: "provider_A", Name: "f"})
	if call.ID != a1 || call.ID == "provider_A" {
		t.Fatalf("relabel leaked provider id: %+v", call)
	}
}

// --- Stream assembler ---

func TestStreamAssembler_BuffersToolCallUntilComplete(t *testing.T) {
	a := NewStreamAssembler()
	start := a.BeginToolCall("tc_1", "search")
	if start.Kind != model.ChunkToolCallStart {
		t.Fatal("expected start chunk")
	}
	a.AppendToolArgs("tc_1", []byte(`{"q":`))
	a.AppendToolArgs("tc_1", []byte(`"x"}`))
	if a.Pending() != 1 {
		t.Fatalf("expected 1 pending call, got %d", a.Pending())
	}
	complete, ok := a.CompleteToolCall("tc_1")
	if !ok || complete.Kind != model.ChunkToolCallComplete {
		t.Fatal("expected complete chunk")
	}
	if string(complete.ToolCall.Arguments) != `{"q":"x"}` {
		t.Fatalf("args not assembled: %q", complete.ToolCall.Arguments)
	}
	if a.Pending() != 0 {
		t.Fatal("completed call still pending")
	}
}

func TestStreamAssembler_TerminationExactlyOnce(t *testing.T) {
	a := NewStreamAssembler()
	if a.Done() {
		t.Fatal("fresh assembler reports terminated")
	}
	_, ok := a.Finish(model.FinishStop)
	if !ok || !a.Done() {
		t.Fatal("first finish should succeed and mark done")
	}
	if _, ok := a.Finish(model.FinishStop); ok {
		t.Fatal("second finish must be rejected")
	}
	if _, ok := a.Error(model.ProviderError{Class: model.ErrTransient}); ok {
		t.Fatal("error after finish must be rejected")
	}
}

func TestStreamAssembler_CompleteUnknownFails(t *testing.T) {
	a := NewStreamAssembler()
	if _, ok := a.CompleteToolCall("never_started"); ok {
		t.Fatal("completing an unstarted call must fail")
	}
}

func TestStreamAssembler_ErrorTerminates(t *testing.T) {
	a := NewStreamAssembler()
	chunk, ok := a.Error(model.ProviderError{Class: model.ErrTransient, Original: []byte("x")})
	if !ok || chunk.Kind != model.ChunkError || !a.Done() {
		t.Fatal("error should terminate the stream")
	}
}

// --- Race safety: distinct assemblers/correlators across goroutines (each is
// single-consumer, so the race check is that constructing and using independent
// instances concurrently is clean, and the shared pure helpers are stateless). ---

func TestShared_ConcurrentPureHelpers(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				_ = MapProviderError(model.ErrRateLimited, "429", []byte("o"), "d")
				_, _ = NormalizeFinish(model.FinishStop)
				_ = NormalizeUsage(1, 2, 0, 0, true)
				_ = StructuredMechanismFor(capsOf(model.CapToolCalling))
				// Each goroutine owns its own assembler/correlator (single-consumer).
				a := NewStreamAssembler()
				a.BeginToolCall("tc", "f")
				a.AppendToolArgs("tc", []byte("{}"))
				_, _ = a.CompleteToolCall("tc")
				_, _ = a.Finish(model.FinishStop)
			}
		}()
	}
	wg.Wait()
}
