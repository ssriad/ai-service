package model

// FinishReason is the platform's normalized reason a generation stopped ([14
// §3.4, §3.13]). Providers report a wide, inconsistent set of stop signals;
// adapters map every one of them onto this closed taxonomy so downstream stages
// need no provider-specific handling. FinishUnspecified is the zero value and is
// never emitted for a completed response — a mapped response always has a reason.
type FinishReason string

const (
	FinishUnspecified FinishReason = ""
	// FinishStop: the model completed naturally (hit a stop sequence or decided
	// it was done).
	FinishStop FinishReason = "stop"
	// FinishLength: generation stopped at the max-output-token limit.
	FinishLength FinishReason = "length"
	// FinishToolCalls: the model emitted tool calls and is awaiting their results.
	FinishToolCalls FinishReason = "tool_calls"
	// FinishContentFilter: output was stopped by a provider content filter.
	FinishContentFilter FinishReason = "content_filter"
	// FinishCancelled: the caller cancelled before completion.
	FinishCancelled FinishReason = "cancelled"
	// FinishError: generation ended because of an error ([15 §3.5] carries which).
	FinishError FinishReason = "error"
)

// AllFinishReasons is the closed set (excluding the unspecified zero value) in a
// stable order, for deterministic iteration in tests and conformance.
func AllFinishReasons() []FinishReason {
	return []FinishReason{
		FinishStop, FinishLength, FinishToolCalls,
		FinishContentFilter, FinishCancelled, FinishError,
	}
}

// Terminal reports whether the reason ends the interaction with no expected
// continuation. FinishToolCalls is NOT terminal: the tool-calling loop feeds
// results back and generation continues ([06 §3.4.1]).
func (f FinishReason) Terminal() bool {
	return f != FinishToolCalls && f != FinishUnspecified
}
