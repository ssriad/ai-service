// Package shared is the provider-neutral adapter SDK ([15 §3.4–§3.9], [03
// §3.6.3]). It holds the reusable translation and normalization logic every
// provider adapter needs — error mapping, finish/usage normalization, capability
// declaration, unsupported-parameter dropping, tool-call correlation, and stream
// assembly — expressed entirely over the canonical model types. It is the ONE
// package adapters may share ([15 I2]).
//
// It is strictly provider-neutral: no provider name, no vendor SDK, no transport
// or HTTP, no networking, no retry/fallback logic (those are gateway policy, [15
// §3.9]). It invents no platform conventions: where the architecture specifies a
// property (e.g. platform-generated tool-call IDs, [15 I13]) but not a mechanism,
// this package provides the reusable part the architecture names and delegates
// the rest to an existing platform seam.
package shared

import "github.com/airuntime/platform/internal/domain/model"

// MapProviderError builds a canonical model.ProviderError from an adapter's
// classification of a provider failure. It is the single boundary helper that
// makes error mapping TOTAL ([15 I4]) and preserves the original ([15 I5]): the
// adapter passes the class it determined, a stable code, the raw provider bytes,
// and the deployment; a vendor error type never escapes ([15 I3]) because only
// these canonical fields cross the boundary.
//
// The adapter is responsible for classifying; this helper does not guess. What
// it guarantees is that an UNRECOGNIZED class (the adapter returning an empty or
// unknown class) is coerced to the most conservative class ([15 §3.5]: an
// unclassified error defaults to conservative handling), so totality holds even
// if an adapter's classifier has a gap — and the gap is observable via the
// MappingGap flag rather than silently mishandled.
func MapProviderError(class model.ProviderErrorClass, code string, original []byte, deployment model.DeploymentID) model.ProviderError {
	mapped, gap := coerceClass(class)
	e := model.ProviderError{
		Class:      mapped,
		Code:       code,
		Original:   original,
		Deployment: deployment,
	}
	if gap {
		// Record the gap in the code so it is observable in telemetry without
		// inventing a new field: a conservative default with a reported gap is
		// exactly [15 §3.5]'s rule ("default-to-conservative with a reported gap").
		e.Code = mappingGapCode(code)
	}
	return e
}

// coerceClass returns the class unchanged if it is a known class, or the most
// conservative class (ErrProviderError — retryable-with-backoff, fallback-
// eligible is TOO permissive; the conservative default is the non-retryable,
// non-fallback InvalidRequest is TOO specific). [15 §3.5] says "most conservative
// handling": the safest is to NOT retry and NOT fall back, i.e. treat an unknown
// failure as a terminal provider error the gateway will not silently paper over.
// gap reports whether coercion happened.
func coerceClass(class model.ProviderErrorClass) (model.ProviderErrorClass, bool) {
	for _, known := range model.AllProviderErrorClasses() {
		if class == known {
			return class, false
		}
	}
	// Unknown/empty: conservative default. ErrProviderError with the conservative
	// disposition table entry (RetryAfterDelay/FallbackYes) would be too eager, so
	// we choose the class whose declared dispositions are the most restrictive
	// among general failures: no retry, no fallback.
	return conservativeUnknownClass, true
}

// conservativeUnknownClass is the class an unrecognized provider error maps to.
// ErrInvalidRequest declares RetryNo + FallbackNo — the most conservative
// handling ([15 §3.5]): an unclassifiable error is not retried and not routed
// elsewhere, so a mapping gap never causes duplicate spend or a policy bypass.
const conservativeUnknownClass = model.ErrInvalidRequest

// mappingGapCode marks a code as originating from a coerced (gap) classification,
// so operators can see that totality was preserved by the conservative default
// rather than by a real classification ([15 §3.5], [15 §5]).
func mappingGapCode(code string) string {
	if code == "" {
		return "MAPPING_GAP"
	}
	return "MAPPING_GAP:" + code
}

// ClassifiedRetryable and ClassifiedFallbackEligible surface the domain
// taxonomy's declared dispositions for a class, so an adapter reports them
// without re-implementing the table ([15 §3.5], [15 §3.9]: the adapter
// classifies, the gateway decides). These are pure lookups — no retry or
// fallback is performed here.
func ClassifiedRetryable(class model.ProviderErrorClass) bool {
	return class.Retryable()
}

func ClassifiedFallbackEligible(class model.ProviderErrorClass) bool {
	return class.FallbackEligible()
}
