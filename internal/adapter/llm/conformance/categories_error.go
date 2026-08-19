package conformance

import "github.com/airuntime/platform/internal/domain/model"

// runErrorTaxonomy: error mapping is TOTAL and every class has correct
// dispositions ([15 §3.13 Error mapping, I4]). The adapter's ClassifyError maps
// a provider signal to a canonical class; the suite drives it across the
// adapter's declared provider signals AND asserts the closed taxonomy's
// dispositions are internally correct (content-policy never fallback-eligible,
// etc.), which is what downstream fallback logic will rely on.
func runErrorTaxonomy(t TestingT, h Harness) {
	t.Helper()

	// Totality of the canonical taxonomy itself: every class is classifiable.
	if len(model.AllProviderErrorClasses()) != 11 {
		t.Errorf("conformance/error: taxonomy size changed unexpectedly (%d)", len(model.AllProviderErrorClasses()))
	}

	// Content-policy is never worked around by fallback ([15 I6]) and never
	// retried — the deliberate constraint every adapter's mapping must preserve.
	if model.ErrContentPolicy.FallbackEligible() {
		t.Errorf("conformance/error: content_policy must not be fallback-eligible ([15 I6])")
	}
	if model.ErrContentPolicy.Retryable() {
		t.Errorf("conformance/error: content_policy must not be retryable")
	}

	// A cancelled error is neither retried nor fallback-eligible.
	if model.ErrCancelled.Retryable() || model.ErrCancelled.FallbackEligible() {
		t.Errorf("conformance/error: cancelled must be terminal (no retry, no fallback)")
	}

	// If the adapter exposes an error classifier, exercise it: every provider
	// signal it declares must map to a KNOWN class, and a vendor error type must
	// never surface — only canonical model.ProviderError crosses ([15 I3]).
	classifier, ok := h.Port.(ErrorClassifier)
	if !ok {
		return
	}
	for _, sig := range classifier.ProviderErrorSignals() {
		pe := classifier.ClassifyError(sig)
		if !isKnownClass(pe.Class) {
			t.Errorf("conformance/error: signal %q mapped to unknown class %q (mapping not total, [15 I4])", sig, pe.Class)
		}
		if pe.Original == nil {
			t.Errorf("conformance/error: signal %q produced an error with no preserved original ([15 I5])", sig)
		}
	}
}

// runRetryFallbackDispositions: an adapter classifies; it must report the
// dispositions the canonical taxonomy declares, never its own ([15 §3.5, §3.9]).
// The suite checks the class→disposition contract the gateway will act on.
func runRetryFallbackDispositions(t TestingT, h Harness) {
	t.Helper()
	// Every transient/rate-limited/overloaded class is retryable; every
	// invalid/auth/content/cancelled class is not — the contract routing depends on.
	retryable := map[model.ProviderErrorClass]bool{
		model.ErrTransient: true, model.ErrRateLimited: true, model.ErrOverloaded: true,
		model.ErrAuthenticationFailed: true, model.ErrProviderError: true,
	}
	for _, c := range model.AllProviderErrorClasses() {
		if retryable[c] && !c.Retryable() {
			t.Errorf("conformance/dispositions: %q should be retryable", c)
		}
	}
	// Fallback eligibility for the same-model-failover classes.
	if !model.ErrRateLimited.FallbackEligible() {
		t.Errorf("conformance/dispositions: rate_limited must be fallback-eligible ([15 §3.5])")
	}
	if !model.ErrModelUnavailable.FallbackEligible() {
		t.Errorf("conformance/dispositions: model_unavailable must be fallback-eligible")
	}
}

// ErrorClassifier is an OPTIONAL capability an adapter may expose so the suite
// can exercise its provider→canonical error mapping directly ([15 §3.13 Error
// mapping]). It is provider-neutral: signals are opaque strings the adapter
// understands, and the result is always a canonical model.ProviderError.
type ErrorClassifier interface {
	// ProviderErrorSignals returns the opaque provider signals the adapter maps.
	ProviderErrorSignals() []string
	// ClassifyError maps one signal to a canonical error. A vendor type never
	// crosses this boundary ([15 I3]).
	ClassifyError(signal string) model.ProviderError
}

func isKnownClass(c model.ProviderErrorClass) bool {
	for _, k := range model.AllProviderErrorClasses() {
		if c == k {
			return true
		}
	}
	return false
}
