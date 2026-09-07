package workflow

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
)

func TestEncodeDecodeDefinition_RoundTripsMinimal(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	def, err := NewDefinition(cfg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeDefinition(def)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeDefinition(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID() != def.ID() || got.Source() != def.Source() {
		t.Fatalf("round trip mismatch: got %+v, want %+v", got, def)
	}
	if len(got.Nodes()) != 1 || got.Nodes()[0].ID() != "n1" {
		t.Fatalf("nodes did not round trip: %+v", got.Nodes())
	}
}

func TestEncodeDecodeDefinition_RoundTripsFullNodeShape(t *testing.T) {
	capNode, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeCapability,
		Inputs: map[string]Binding{
			"a": {FromWorkflowInput: "field"},
			"b": {Literal: []byte(`"lit"`)},
		},
		OutputSchema:    []byte(`{"type":"object"}`),
		Retry:           tool.RetryPolicy{Attempts: 3, BackoffMillis: 500, JitterFraction: 0.2, RetryableClasses: []string{"timeout"}},
		Timeout:         tool.TimeoutPolicy{DefaultMillis: 1000, MaxMillis: 5000, CallerMayExtend: true},
		HasCompensation: true, CompensationKind: capability.KindTool, CompensationTags: []string{"undo"},
		IdempotencyKey: "expr(a)",
		OnFailure:      OnFailurePolicy{Action: OnFailureFail},
		CapabilityKind: capability.KindTool, CapabilityTags: []string{"t1"},
		CapabilitySideEffect: capability.EffectDestructive, CapabilityRequiredScopes: []string{"scope:x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	n2, err := NewNode(NodeConfig{ID: "n2", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureRoute, RouteTo: "n1"}})
	if err != nil {
		t.Fatal(err)
	}
	def, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capNode, n2},
		Edges: []Edge{{From: "n1", To: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	data, err := EncodeDefinition(def)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeDefinition(data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	gotNode := got.Nodes()[0]
	if gotNode.ID() != "n1" || gotNode.Type() != NodeCapability {
		t.Fatalf("node identity lost: %+v", gotNode)
	}
	if gotNode.CapabilityKind() != capability.KindTool || gotNode.CapabilitySideEffect() != capability.EffectDestructive {
		t.Fatalf("capability requirement lost: %+v", gotNode)
	}
	if len(gotNode.CapabilityRequiredScopes()) != 1 || gotNode.CapabilityRequiredScopes()[0] != "scope:x" {
		t.Fatalf("required scopes lost: %+v", gotNode.CapabilityRequiredScopes())
	}
	if !gotNode.HasCompensation() || gotNode.CompensationKind() != capability.KindTool {
		t.Fatalf("compensation lost: %+v", gotNode)
	}
	if gotNode.Retry().Attempts != 3 || gotNode.Retry().BackoffMillis != 500 {
		t.Fatalf("retry policy lost: %+v", gotNode.Retry())
	}
	if gotNode.Timeout().MaxMillis != 5000 || !gotNode.Timeout().CallerMayExtend {
		t.Fatalf("timeout policy lost: %+v", gotNode.Timeout())
	}
	if gotNode.IdempotencyKey() != "expr(a)" {
		t.Fatalf("idempotency key lost: %q", gotNode.IdempotencyKey())
	}
	inputs := gotNode.Inputs()
	if inputs["a"].FromWorkflowInput != "field" || string(inputs["b"].Literal) != `"lit"` {
		t.Fatalf("bindings lost: %+v", inputs)
	}

	gotN2 := got.Nodes()[1]
	if gotN2.OnFailure().Action != OnFailureRoute || gotN2.OnFailure().RouteTo != "n1" {
		t.Fatalf("on_failure route lost: %+v", gotN2.OnFailure())
	}
	if len(got.Edges()) != 1 || got.Edges()[0].From != "n1" || got.Edges()[0].To != "n2" {
		t.Fatalf("edges lost: %+v", got.Edges())
	}
}

func TestDecodeDefinition_RejectsMalformedJSON(t *testing.T) {
	if _, err := DecodeDefinition([]byte("not json")); err == nil {
		t.Fatal("expected error decoding malformed JSON")
	}
}

func TestDecodeDefinition_ReValidatesStructure(t *testing.T) {
	// A definition with a dangling edge is invalid JSON-shape-wise but
	// otherwise well-formed — decoding MUST re-run NewDefinition's checks,
	// not just unmarshal blindly.
	data := []byte(`{"id":"wfd_bad@1","source":"static","nodes":[{"id":"n1","type":"noop","on_failure":{"action":"fail"}}],"edges":[{"from":"n1","to":"missing"}]}`)
	if _, err := DecodeDefinition(data); err == nil {
		t.Fatal("expected validation error for dangling edge")
	}
}
