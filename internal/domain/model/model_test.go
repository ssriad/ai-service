package model

import (
	"testing"

	"github.com/airuntime/platform/internal/platform/money"
)

// --- Finish reasons ---

func TestFinishReason_TerminalSemantics(t *testing.T) {
	// Tool calls are NOT terminal — the loop continues ([06 §3.4.1]).
	if FinishToolCalls.Terminal() {
		t.Fatal("tool_calls must not be terminal")
	}
	if FinishUnspecified.Terminal() {
		t.Fatal("unspecified must not be terminal")
	}
	for _, f := range []FinishReason{FinishStop, FinishLength, FinishContentFilter, FinishCancelled, FinishError} {
		if !f.Terminal() {
			t.Fatalf("%s should be terminal", f)
		}
	}
}

func TestFinishReason_ClosedSet(t *testing.T) {
	if len(AllFinishReasons()) != 6 {
		t.Fatalf("expected 6 finish reasons, got %d", len(AllFinishReasons()))
	}
}

// --- Capability set ---

func TestCapabilitySet_HasAndHasAll(t *testing.T) {
	s := NewCapabilitySet(CapStreaming, CapToolCalling, CapVision)
	if !s.Has(CapStreaming) || !s.Has(CapVision) {
		t.Fatal("missing declared capability")
	}
	if s.Has(CapBatch) {
		t.Fatal("reports an undeclared capability")
	}
	if !s.HasAll(CapStreaming, CapToolCalling) {
		t.Fatal("HasAll false for a satisfied subset")
	}
	if s.HasAll(CapStreaming, CapBatch) {
		t.Fatal("HasAll true for an unsatisfied subset")
	}
	// Empty requirement is always satisfied.
	if !s.HasAll() {
		t.Fatal("empty requirement should be satisfied")
	}
}

func TestCapabilitySet_Missing(t *testing.T) {
	s := NewCapabilitySet(CapStreaming)
	missing := s.Missing(CapStreaming, CapVision, CapBatch)
	if len(missing) != 2 || missing[0] != CapVision || missing[1] != CapBatch {
		t.Fatalf("missing = %v, want [vision batch]", missing)
	}
	if len(s.Missing(CapStreaming)) != 0 {
		t.Fatal("expected nothing missing")
	}
}

// The set is immutable: mutating the input slice after construction does not
// change the set, and List returns a stable order.
func TestCapabilitySet_ImmutableAndStableListing(t *testing.T) {
	input := []Capability{CapVision, CapStreaming}
	s := NewCapabilitySet(input...)
	input[0] = CapBatch // mutate caller's slice
	if s.Has(CapBatch) || !s.Has(CapVision) {
		t.Fatal("set changed when caller mutated the input slice")
	}
	// List order follows AllCapabilities (streaming before vision), not input order.
	got := s.List()
	if len(got) != 2 || got[0] != CapStreaming || got[1] != CapVision {
		t.Fatalf("List order = %v, want [streaming vision]", got)
	}
}

// --- Requirement satisfaction ---

func modelInfo() ModelInfo {
	return ModelInfo{
		ID:            "logical.big",
		Capabilities:  NewCapabilitySet(CapStreaming, CapToolCalling, CapVision),
		ContextWindow: 128_000,
		MaxOutput:     8_000,
		QualityTier:   5,
		Region:        "us",
		DataHandling:  DataHandlingNoTraining,
	}
}

func TestModelInfo_Satisfies(t *testing.T) {
	mi := modelInfo()

	if !mi.Satisfies(Requirement{}) {
		t.Fatal("empty requirement should be satisfied by any model")
	}
	if !mi.Satisfies(Requirement{Capabilities: []Capability{CapToolCalling}, MinContextWindow: 100_000}) {
		t.Fatal("satisfiable requirement rejected")
	}
	// Missing capability.
	if mi.Satisfies(Requirement{Capabilities: []Capability{CapBatch}}) {
		t.Fatal("requirement with missing capability accepted")
	}
	// Context too small.
	if mi.Satisfies(Requirement{MinContextWindow: 200_000}) {
		t.Fatal("insufficient context window accepted")
	}
	// Output budget too small.
	if mi.Satisfies(Requirement{MinOutputTokens: 16_000}) {
		t.Fatal("insufficient output budget accepted")
	}
	// Quality too low.
	if mi.Satisfies(Requirement{MinQualityTier: 9}) {
		t.Fatal("insufficient quality tier accepted")
	}
	// Wrong region.
	if mi.Satisfies(Requirement{Region: "eu"}) {
		t.Fatal("wrong region accepted")
	}
	// Wrong data handling.
	if mi.Satisfies(Requirement{DataHandling: DataHandlingNoRetention}) {
		t.Fatal("unmet data handling accepted")
	}
}

func TestModelInfo_EffectiveMaxOutputFallsBackToContext(t *testing.T) {
	mi := ModelInfo{ContextWindow: 32_000} // no separate MaxOutput
	if !mi.Satisfies(Requirement{MinOutputTokens: 30_000}) {
		t.Fatal("should use context window when MaxOutput is unset")
	}
	if mi.Satisfies(Requirement{MinOutputTokens: 40_000}) {
		t.Fatal("must not exceed context window")
	}
}

// --- Content model ---

func TestContentPart_Constructors(t *testing.T) {
	p := TextPart("hello")
	if p.Kind != PartText || p.Text != "hello" {
		t.Fatalf("text part = %+v", p)
	}
}

func TestPassthrough_PresentDisablesImplied(t *testing.T) {
	var none *Passthrough
	if none.Present() {
		t.Fatal("nil passthrough should not be present")
	}
	empty := &Passthrough{}
	if empty.Present() {
		t.Fatal("empty passthrough should not be present")
	}
	set := &Passthrough{Params: []byte(`{"x":1}`)}
	if !set.Present() {
		t.Fatal("passthrough with params should be present")
	}
}

// --- Closed-set stability (operations, capabilities) ---

func TestOperationSet_Complete(t *testing.T) {
	if len(AllOperations()) != 7 {
		t.Fatalf("expected 7 operations, got %d", len(AllOperations()))
	}
}

func TestCapabilitySet_ClosedSet(t *testing.T) {
	if len(AllCapabilities()) != 12 {
		t.Fatalf("expected 12 capabilities, got %d", len(AllCapabilities()))
	}
}

// --- Resolution degradation semantics ---

func TestResolution_DegradationFlags(t *testing.T) {
	// Same-model failover: no degradation flag set.
	transparent := Resolution{Model: "m", Deployment: "d2"}
	if transparent.FellBackToDifferentModel {
		t.Fatal("same-model failover must not flag degradation ([14 I6])")
	}
	// Different-model fallback: flagged.
	degraded := Resolution{Model: "m2", FellBackToDifferentModel: true}
	if !degraded.FellBackToDifferentModel {
		t.Fatal("different-model fallback must flag degradation ([14 I5])")
	}
}

// Requirement with a cost ceiling carries the money value faithfully.
func TestRequirement_CarriesCostCeiling(t *testing.T) {
	ceil, _ := money.New("USD", 500)
	r := Requirement{MaxCostPerCall: ceil}
	if r.MaxCostPerCall.Minor() != 500 {
		t.Fatalf("cost ceiling = %d", r.MaxCostPerCall.Minor())
	}
}
