// This file is the deferred half of Definition validation ([07 §3.3]
// "Definition validation: well-formed graph · reachability · type
// compatibility · bounded loops · compensation completeness") —
// specifically [07 I7] (idempotency-key-required) and [07 I8]
// (destructive-requires-compensation), both of which need LIVE knowledge
// of what a capability node's resolved tool declares (idempotent,
// side-effect class). definition.go's NewDefinition cannot check these —
// it has no registry access, matching capreg/toolreg's "this package
// doesn't fetch" discipline — so this is a SEPARATE, pure function: the
// caller resolves live facts (real registry lookup, a later increment's
// concern) and hands them in; ValidateDefinition only evaluates,
// mirroring policygate.Evaluate's own "caller resolves, domain decides"
// split.
package workflow

import (
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// CapabilityFacts is what ValidateDefinition needs to know about ONE
// capability node's resolved tool, to evaluate [07 I7]/[07 I8]. The
// caller — an app-layer validator with real tool/capability registry
// access — resolves this per NodeCapability node in the definition; this
// package never fetches it itself.
type CapabilityFacts struct {
	Idempotent      bool
	SideEffectClass capability.SideEffectClass
}

// DefinitionCheck names one of the two live-data checks this file
// performs — a closed set, distinct from NewDefinition's structural
// checks (which need no live data and run at construction time instead).
type DefinitionCheck string

const (
	CheckIdempotencyKeys          DefinitionCheck = "idempotency_keys"          // [07 I7]
	CheckCompensationCompleteness DefinitionCheck = "compensation_completeness" // [07 I8]
)

// NodeViolation is one capability node's failure of one check — kept
// per-node (not a single pass/fail for the whole definition) because a
// definition with 50 capability nodes and one missing idempotency key
// should say WHICH node, not just that something failed ([08 §3.9]'s
// "the validation report is attached... an auditor can see... what they
// found" reasoning, applied here).
type NodeViolation struct {
	Node  NodeID
	Check DefinitionCheck
	// Reason is a stable code — never free text, matching
	// plan.CheckResult's own discipline.
	Reason string
}

// DefinitionValidationReport is the immutable, attached record of the two
// live-data checks ([07 §3.3], mirroring plan.ValidationReport's own
// "attached, immutable" shape). Empty Violations means both checks passed
// for every capability node.
type DefinitionValidationReport struct {
	violations []NodeViolation
}

// Approved reports whether every capability node passed both checks —
// the gate a definition must clear before a WorkflowInstance may pin it
// ([07 §3.3] "VAL --> INST").
func (r DefinitionValidationReport) Approved() bool { return len(r.violations) == 0 }

// Violations returns every failure found, in the order ValidateDefinition
// encountered them (definition node order, then check order per node).
func (r DefinitionValidationReport) Violations() []NodeViolation {
	out := make([]NodeViolation, len(r.violations))
	copy(out, r.violations)
	return out
}

// ValidateDefinition evaluates [07 I7] and [07 I8] for every NodeCapability
// node in d, against facts the caller resolved for each one. A capability
// node with no entry in facts is itself a validation failure — silently
// skipping a node whose facts were never resolved would defeat the point
// of a fail-closed check ([ADR-0000 P8]).
func ValidateDefinition(d Definition, facts map[NodeID]CapabilityFacts) (DefinitionValidationReport, error) {
	if facts == nil {
		return DefinitionValidationReport{}, perr.New(perr.Invalid, "WORKFLOW_VALIDATION_FACTS_REQUIRED")
	}
	var violations []NodeViolation
	for _, n := range d.nodes {
		if n.typ != NodeCapability {
			continue
		}
		f, ok := facts[n.id]
		if !ok {
			violations = append(violations, NodeViolation{
				Node: n.id, Check: CheckIdempotencyKeys, Reason: "capability_facts_missing",
			})
			continue
		}
		// [07 I7]: a non-idempotent capability node MUST declare an
		// idempotency key.
		if !f.Idempotent && n.idempotencyKey == "" {
			violations = append(violations, NodeViolation{
				Node: n.id, Check: CheckIdempotencyKeys, Reason: "idempotency_key_required",
			})
		}
		// [07 I8]: a destructive capability node MUST declare compensation.
		if f.SideEffectClass == capability.EffectDestructive && !n.hasCompensation {
			violations = append(violations, NodeViolation{
				Node: n.id, Check: CheckCompensationCompleteness, Reason: "compensation_required",
			})
		}
	}
	return DefinitionValidationReport{violations: violations}, nil
}
