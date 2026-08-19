package model

// Capability is a declared feature of a deployment ([14 §3.3], [15 §3.3]). It is
// a closed set: consumers ask "does this deployment support X?" — never "is this
// a particular provider?" ([15 §3.3]). Capabilities are a property of the
// deployment-plus-credentials, established through the three-stage
// declared/verified/observed model ([ADR-0030]) that adapters implement — this
// domain only names the closed set.
type Capability string

const (
	CapStreaming           Capability = "streaming"
	CapVision              Capability = "vision"
	CapAudioInput          Capability = "audio_input"
	CapAudioOutput         Capability = "audio_output"
	CapToolCalling         Capability = "tool_calling"
	CapParallelToolCalls   Capability = "parallel_tool_calls"
	CapStructuredOutput    Capability = "structured_output_native"
	CapJSONMode            Capability = "json_mode"
	CapGrammarConstraints  Capability = "grammar_constraints"
	CapReasoningEffort     Capability = "reasoning_effort"
	CapPromptCaching       Capability = "prompt_caching"
	CapBatch               Capability = "batch"
)

// AllCapabilities is the closed capability set in a stable order, so a registry
// or conformance driver can iterate deterministically.
func AllCapabilities() []Capability {
	return []Capability{
		CapStreaming, CapVision, CapAudioInput, CapAudioOutput,
		CapToolCalling, CapParallelToolCalls, CapStructuredOutput, CapJSONMode,
		CapGrammarConstraints, CapReasoningEffort, CapPromptCaching, CapBatch,
	}
}

// CapabilitySet is an immutable set of capabilities. It is constructed once
// (from an adapter's declaration or a registry entry) and only queried
// thereafter, so it carries no mutation methods — a set that cannot change after
// construction cannot drift from what was verified.
type CapabilitySet struct {
	// present maps a capability to true. Unexported so the set is immutable from
	// outside; callers build it via NewCapabilitySet and query via Has/Missing.
	present map[Capability]bool
}

// NewCapabilitySet builds a set from the given capabilities. Duplicates are
// idempotent. The input slice is copied, so the caller may reuse or mutate it.
func NewCapabilitySet(caps ...Capability) CapabilitySet {
	m := make(map[Capability]bool, len(caps))
	for _, c := range caps {
		m[c] = true
	}
	return CapabilitySet{present: m}
}

// Has reports whether the set contains a capability.
func (s CapabilitySet) Has(c Capability) bool { return s.present[c] }

// HasAll reports whether the set contains every capability in required. An empty
// requirement is satisfied by any set.
func (s CapabilitySet) HasAll(required ...Capability) bool {
	for _, c := range required {
		if !s.present[c] {
			return false
		}
	}
	return true
}

// Missing returns the capabilities in required that the set does NOT contain, in
// the order given. Empty when the set satisfies the requirement — the natural
// input to a typed "no deployment satisfies this requirement" error ([14 §5]).
func (s CapabilitySet) Missing(required ...Capability) []Capability {
	var out []Capability
	for _, c := range required {
		if !s.present[c] {
			out = append(out, c)
		}
	}
	return out
}

// List returns the set's capabilities in the stable AllCapabilities order, so
// serialization and comparison are deterministic ([15 §3.2 determinism]).
func (s CapabilitySet) List() []Capability {
	var out []Capability
	for _, c := range AllCapabilities() {
		if s.present[c] {
			out = append(out, c)
		}
	}
	return out
}
