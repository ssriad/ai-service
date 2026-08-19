package shared

import "github.com/airuntime/platform/internal/domain/model"

// NormalizeFinish maps an adapter's already-classified finish signal to the
// canonical taxonomy, guaranteeing totality: an unrecognized signal coerces to
// FinishError rather than leaking an out-of-taxonomy value ([14 §3.4], [15
// §3.6]). The adapter decides which canonical reason a provider signal means;
// this helper enforces that the result is always a valid member of the closed
// set. ok reports whether the input was already a recognized canonical reason.
func NormalizeFinish(reason model.FinishReason) (result model.FinishReason, ok bool) {
	if reason == model.FinishUnspecified {
		// Unspecified is the zero value and is never a completed response's reason;
		// an adapter that produced no reason is treated as an error, not a silent
		// "stop".
		return model.FinishError, false
	}
	for _, valid := range model.AllFinishReasons() {
		if reason == valid {
			return reason, true
		}
	}
	return model.FinishError, false
}

// NormalizeUsage produces a canonical Usage from an adapter's counts. When the
// provider reported usage, the adapter passes measured=true and the counts are
// labelled UsageMeasured. When the provider omitted usage, the adapter passes
// measured=false — the counts are whatever the adapter synthesized (e.g. by
// tokenizer counting) and are labelled UsageEstimated ([15 §3.6]: "synthesized
// from counting when absent, and marked estimated"; [14 I8]). Negative counts
// are clamped to zero — a negative token count is meaningless and must never
// reach cost computation.
func NormalizeUsage(input, output, cachedInput, reasoning int, measured bool) model.Usage {
	src := model.UsageEstimated
	if measured {
		src = model.UsageMeasured
	}
	return model.Usage{
		InputTokens:       clampNonNegative(input),
		OutputTokens:      clampNonNegative(output),
		CachedInputTokens: clampNonNegative(cachedInput),
		ReasoningTokens:   clampNonNegative(reasoning),
		Source:            src,
	}
}

func clampNonNegative(n int) int {
	if n < 0 {
		return 0
	}
	return n
}
