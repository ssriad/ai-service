package model

// This file is the provider error taxonomy ([15 §3.5]). Every provider error an
// adapter encounters maps into exactly one of these closed classes — the mapping
// is TOTAL ([15 §3.5]: an unclassified error defaults to the most conservative
// handling and is reported as a mapping gap). Each class declares whether it is
// retryable and whether it is fallback-eligible; the adapter CLASSIFIES, the
// gateway DECIDES what to do ([15 §3.5], [14 §3.8]). This domain owns only the
// taxonomy and its declared properties — no retry or fallback logic lives here.

// ProviderErrorClass is the closed set of normalized provider error classes
// ([15 §3.5]).
type ProviderErrorClass string

const (
	// ErrTransient: connection reset, 502/503, timeout with no response.
	ErrTransient ProviderErrorClass = "transient"
	// ErrRateLimited: 429 / quota. Retryable after delay; immediately
	// fallback-eligible to another deployment of the same model.
	ErrRateLimited ProviderErrorClass = "rate_limited"
	// ErrOverloaded: provider-signalled capacity error. Retry with backoff.
	ErrOverloaded ProviderErrorClass = "overloaded"
	// ErrInvalidRequest: malformed request, unsupported parameter, schema
	// violation. Never retried, never fallback (it fails identically).
	ErrInvalidRequest ProviderErrorClass = "invalid_request"
	// ErrContextLengthExceeded: token-limit error. Not retryable; fallback only
	// to a larger-context model.
	ErrContextLengthExceeded ProviderErrorClass = "context_length_exceeded"
	// ErrAuthenticationFailed: 401. Retry once after a credential refresh.
	ErrAuthenticationFailed ProviderErrorClass = "authentication_failed"
	// ErrAuthorizationFailed: 403 / entitlement. Never retried, never fallback.
	ErrAuthorizationFailed ProviderErrorClass = "authorization_failed"
	// ErrContentPolicy: safety refusal / content filter. Never retried and NEVER
	// worked around by fallback — a different provider is not a policy workaround
	// ([15 §3.5]).
	ErrContentPolicy ProviderErrorClass = "content_policy"
	// ErrModelUnavailable: model retired or region-unavailable. Fallback-eligible.
	ErrModelUnavailable ProviderErrorClass = "model_unavailable"
	// ErrProviderError: 5xx without a clear class. Retryability depends; fallback
	// eligible.
	ErrProviderError ProviderErrorClass = "provider_error"
	// ErrCancelled: client cancellation. Never retried, never fallback.
	ErrCancelled ProviderErrorClass = "cancelled"
)

// AllProviderErrorClasses is the closed set in a stable order, so a conformance
// suite can assert an adapter maps every one ([15 §3.5], [14 I15]).
func AllProviderErrorClasses() []ProviderErrorClass {
	return []ProviderErrorClass{
		ErrTransient, ErrRateLimited, ErrOverloaded, ErrInvalidRequest,
		ErrContextLengthExceeded, ErrAuthenticationFailed, ErrAuthorizationFailed,
		ErrContentPolicy, ErrModelUnavailable, ErrProviderError, ErrCancelled,
	}
}

// Retryability is a class's declared retry disposition ([15 §3.5]). It is the
// adapter's DECLARATION; the gateway decides whether to act on it ([14 §3.8.3]).
type Retryability string

const (
	// RetryNo: retrying fails identically or is unsafe.
	RetryNo Retryability = "no"
	// RetryImmediate: safe to retry without delay.
	RetryImmediate Retryability = "immediate"
	// RetryAfterDelay: retry after the provider-indicated / backoff delay.
	RetryAfterDelay Retryability = "after_delay"
	// RetryOnceAfterRefresh: retry once, after a credential refresh.
	RetryOnceAfterRefresh Retryability = "once_after_refresh"
)

// FallbackEligibility is a class's declared fallback disposition ([15 §3.5]).
type FallbackEligibility string

const (
	// FallbackNo: do not route elsewhere.
	FallbackNo FallbackEligibility = "no"
	// FallbackYes: eligible to fail over / fall back per the ladder ([14 §3.8.1]).
	FallbackYes FallbackEligibility = "yes"
	// FallbackLargerContextOnly: only to a larger-context model.
	FallbackLargerContextOnly FallbackEligibility = "larger_context_only"
)

// classProps holds the declared dispositions for one class. The table below is
// the single source of truth for [15 §3.5]'s retryable/fallback columns.
type classProps struct {
	retry    Retryability
	fallback FallbackEligibility
}

var providerErrorProps = map[ProviderErrorClass]classProps{
	ErrTransient:             {RetryImmediate, FallbackYes},
	ErrRateLimited:           {RetryAfterDelay, FallbackYes},
	ErrOverloaded:            {RetryAfterDelay, FallbackYes},
	ErrInvalidRequest:        {RetryNo, FallbackNo},
	ErrContextLengthExceeded: {RetryNo, FallbackLargerContextOnly},
	ErrAuthenticationFailed:  {RetryOnceAfterRefresh, FallbackNo},
	ErrAuthorizationFailed:   {RetryNo, FallbackNo},
	ErrContentPolicy:         {RetryNo, FallbackNo},
	ErrModelUnavailable:      {RetryNo, FallbackYes},
	ErrProviderError:         {RetryAfterDelay, FallbackYes},
	ErrCancelled:             {RetryNo, FallbackNo},
}

// Retryability returns the class's declared retry disposition. An unknown class
// (which the closed set makes unreachable from mapped adapters) is treated as the
// most conservative RetryNo ([15 §3.5] "most conservative handling").
func (c ProviderErrorClass) Retryability() Retryability {
	if p, ok := providerErrorProps[c]; ok {
		return p.retry
	}
	return RetryNo
}

// FallbackEligibility returns the class's declared fallback disposition; unknown
// classes default to the most conservative FallbackNo.
func (c ProviderErrorClass) FallbackEligibility() FallbackEligibility {
	if p, ok := providerErrorProps[c]; ok {
		return p.fallback
	}
	return FallbackNo
}

// Retryable reports whether the class permits any retry.
func (c ProviderErrorClass) Retryable() bool { return c.Retryability() != RetryNo }

// FallbackEligible reports whether the class permits any fallback.
func (c ProviderErrorClass) FallbackEligible() bool {
	return c.FallbackEligibility() != FallbackNo
}

// ProviderError is a normalized provider failure ([15 §3.5]). It carries the
// canonical class plus the PRESERVED original provider payload for debugging —
// "normalize into canonical errors while preserving the original" ([15 §3.5]).
// The original is subject to prompt-logging policy ([ADR-0010]) because it may
// contain prompt content; this value object only carries it, it does not log it.
type ProviderError struct {
	Class ProviderErrorClass
	// Code is the adapter's short, stable code for the specific failure within
	// the class (e.g. a provider status). Not free-form message text.
	Code string
	// Original is the raw provider response bytes, preserved for debugging. Never
	// interpreted by the domain; handled under prompt-logging policy upstream.
	Original []byte
	// Deployment identifies where the error occurred, for telemetry ([14 I4]).
	Deployment DeploymentID
}

// Retryable / FallbackEligible surface the class dispositions on the error value.
func (e ProviderError) Retryable() bool       { return e.Class.Retryable() }
func (e ProviderError) FallbackEligible() bool { return e.Class.FallbackEligible() }

// Error makes ProviderError satisfy the error interface, so it can be returned
// from the LLMPort ([15 I3]: "every provider error normalizes into
// ProviderError", and the port returns error). It is CONTENT-FREE: it renders
// only the canonical class and code, NEVER the preserved Original payload, which
// may hold prompt content ([15 §3.5], [ADR-0010]). The Original travels on the
// struct for debugging under prompt-logging policy, never through Error().
func (e ProviderError) Error() string {
	if e.Code == "" {
		return "provider error: " + string(e.Class)
	}
	return "provider error: " + string(e.Class) + "/" + e.Code
}
