package workflow

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func capabilityNode(t *testing.T, id NodeID, idempotencyKey string, hasCompensation bool) Node {
	t.Helper()
	n, err := NewNode(NodeConfig{
		ID: id, Type: NodeCapability, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		CapabilityKind: capability.KindTool, IdempotencyKey: idempotencyKey,
		HasCompensation: hasCompensation,
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestValidateDefinition_RequiresFacts(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ValidateDefinition(d, nil)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_VALIDATION_FACTS_REQUIRED" {
		t.Fatalf("expected WORKFLOW_VALIDATION_FACTS_REQUIRED, got %v", err)
	}
}

func TestValidateDefinition_MissingFactsForACapabilityNodeIsAViolation(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := ValidateDefinition(d, map[NodeID]CapabilityFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Approved() {
		t.Fatal("expected a capability node with no resolved facts to fail validation")
	}
	v := report.Violations()
	if len(v) != 1 || v[0].Node != "n1" || v[0].Reason != "capability_facts_missing" {
		t.Fatalf("expected a capability_facts_missing violation for n1, got %+v", v)
	}
}

// --- [07 I7]: idempotency key required for a non-idempotent capability ---

func TestValidateDefinition_NonIdempotentWithoutKeyIsAViolation(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: false, SideEffectClass: capability.EffectRead}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Approved() {
		t.Fatal("expected a non-idempotent capability node with no idempotency key to fail [07 I7]")
	}
	v := report.Violations()
	if len(v) != 1 || v[0].Check != CheckIdempotencyKeys || v[0].Reason != "idempotency_key_required" {
		t.Fatalf("expected an idempotency_key_required violation, got %+v", v)
	}
}

func TestValidateDefinition_NonIdempotentWithKeyPasses(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "input.order_id", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: false, SideEffectClass: capability.EffectRead}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Approved() {
		t.Fatalf("expected a non-idempotent node WITH an idempotency key to pass, got violations: %+v", report.Violations())
	}
}

func TestValidateDefinition_IdempotentWithoutKeyPasses(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: true, SideEffectClass: capability.EffectRead}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Approved() {
		t.Fatalf("expected an idempotent node with no key requirement to pass, got violations: %+v", report.Violations())
	}
}

// --- [07 I8]: destructive capability nodes require compensation ---

func TestValidateDefinition_DestructiveWithoutCompensationIsAViolation(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "key", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: true, SideEffectClass: capability.EffectDestructive}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Approved() {
		t.Fatal("expected a destructive capability node with no compensation to fail [07 I8]")
	}
	v := report.Violations()
	if len(v) != 1 || v[0].Check != CheckCompensationCompleteness || v[0].Reason != "compensation_required" {
		t.Fatalf("expected a compensation_required violation, got %+v", v)
	}
}

func TestValidateDefinition_DestructiveWithCompensationPasses(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "key", true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: true, SideEffectClass: capability.EffectDestructive}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Approved() {
		t.Fatalf("expected a destructive node WITH compensation to pass, got violations: %+v", report.Violations())
	}
}

func TestValidateDefinition_NonDestructiveNeverRequiresCompensation(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "key", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, effect := range []capability.SideEffectClass{capability.EffectRead, capability.EffectWrite, capability.EffectExternal} {
		facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: true, SideEffectClass: effect}}
		report, err := ValidateDefinition(d, facts)
		if err != nil {
			t.Fatal(err)
		}
		if !report.Approved() {
			t.Fatalf("expected side effect class %q to never require compensation, got violations: %+v", effect, report.Violations())
		}
	}
}

// --- Non-capability nodes are never subject to either check ---

func TestValidateDefinition_NonCapabilityNodesAreNeverChecked(t *testing.T) {
	n, err := NewNode(NodeConfig{ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDefinition(DefinitionConfig{ID: "wfd_test@1", Source: SourceStatic, Nodes: []Node{n}})
	if err != nil {
		t.Fatal(err)
	}
	// No facts supplied at all — a noop node must not require an entry.
	report, err := ValidateDefinition(d, map[NodeID]CapabilityFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Approved() {
		t.Fatalf("expected a non-capability node to be exempt from both checks, got violations: %+v", report.Violations())
	}
}

// --- Multi-node: violations are per-node, not a single pass/fail ---

func TestValidateDefinition_ReportsEachViolatingNodeSeparately(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{
			capabilityNode(t, "n1", "", false), // missing key
			capabilityNode(t, "n2", "key", false),
			capabilityNode(t, "n3", "key", false), // missing compensation
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{
		"n1": {Idempotent: false, SideEffectClass: capability.EffectRead},
		"n2": {Idempotent: true, SideEffectClass: capability.EffectRead},
		"n3": {Idempotent: true, SideEffectClass: capability.EffectDestructive},
	}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	v := report.Violations()
	if len(v) != 2 {
		t.Fatalf("expected exactly 2 violations (n1 and n3), got %+v", v)
	}
	if v[0].Node != "n1" || v[1].Node != "n3" {
		t.Fatalf("expected violations for n1 then n3 in definition order, got %+v", v)
	}
}

// --- Accessor immutability ---

func TestDefinitionValidationReport_ViolationsReturnsACopy(t *testing.T) {
	d, err := NewDefinition(DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{capabilityNode(t, "n1", "", false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := map[NodeID]CapabilityFacts{"n1": {Idempotent: false, SideEffectClass: capability.EffectRead}}
	report, err := ValidateDefinition(d, facts)
	if err != nil {
		t.Fatal(err)
	}
	v := report.Violations()
	v[0].Node = "mutated"
	if report.Violations()[0].Node != "n1" {
		t.Fatal("mutating the returned Violations slice leaked into the report")
	}
}
