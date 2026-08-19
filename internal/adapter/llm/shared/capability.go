package shared

import "github.com/airuntime/platform/internal/domain/model"

// DeclareCapabilities builds a capability set from an adapter's static
// declaration ([15 §3.3.1]: the "declared" stage). It is a thin, deterministic
// constructor over the canonical CapabilitySet — the honesty of the declaration
// (that every declared capability actually works for these credentials) is
// verified separately at startup ([15 §3.3.2]) and by the conformance suite's
// capability-honesty category. This helper only assembles; it makes no claim it
// cannot check.
func DeclareCapabilities(caps ...model.Capability) model.CapabilitySet {
	return model.NewCapabilitySet(caps...)
}

// StructuredMechanismFor selects the strongest structured-output mechanism a
// capability set supports, and reports it ([14 §3.12], [15 §3.7]). The ordering
// is the documented reliability ladder: native > grammar > tool-call > json-mode
// > prompt-instructed (the floor, always available). Returning the mechanism is
// what makes a downgrade to prompt-instructed visible to the caller's validation
// ([14 §3.12]).
//
// This is deterministic selection over a declared capability set — NOT routing
// and NOT execution; it names which mechanism an adapter would use so the
// adapter and the conformance suite agree on the reported value.
func StructuredMechanismFor(caps model.CapabilitySet) model.StructuredMechanism {
	switch {
	case caps.Has(model.CapStructuredOutput):
		return model.StructuredNative
	case caps.Has(model.CapGrammarConstraints):
		return model.StructuredGrammar
	case caps.Has(model.CapToolCalling):
		return model.StructuredToolCall
	case caps.Has(model.CapJSONMode):
		return model.StructuredJSONMode
	default:
		return model.StructuredPromptInstructed
	}
}

// MechanismIsDegraded reports whether a chosen structured-output mechanism is a
// reliability degradation from native constraints ([14 §3.12]): anything weaker
// than native or grammar means output can be malformed, and the caller's
// validation must expect it. An adapter sets Resolution.CapabilityEmulated from
// this.
func MechanismIsDegraded(m model.StructuredMechanism) bool {
	switch m {
	case model.StructuredNative, model.StructuredGrammar:
		return false
	default:
		return true
	}
}
