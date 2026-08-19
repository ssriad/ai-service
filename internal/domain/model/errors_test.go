package model

import (
	"strings"
	"testing"
)

// Every class in the closed set has declared dispositions — the mapping is
// total, so a conformance suite can rely on every class being classifiable.
func TestProviderErrorClass_TaxonomyIsTotal(t *testing.T) {
	classes := AllProviderErrorClasses()
	if len(classes) != 11 {
		t.Fatalf("expected 11 error classes, got %d", len(classes))
	}
	for _, c := range classes {
		if _, ok := providerErrorProps[c]; !ok {
			t.Fatalf("class %q has no declared dispositions", c)
		}
	}
}

// The declared dispositions match [15 §3.5]'s table exactly.
func TestProviderErrorClass_Dispositions(t *testing.T) {
	table := []struct {
		class    ProviderErrorClass
		retry    Retryability
		fallback FallbackEligibility
	}{
		{ErrTransient, RetryImmediate, FallbackYes},
		{ErrRateLimited, RetryAfterDelay, FallbackYes},
		{ErrOverloaded, RetryAfterDelay, FallbackYes},
		{ErrInvalidRequest, RetryNo, FallbackNo},
		{ErrContextLengthExceeded, RetryNo, FallbackLargerContextOnly},
		{ErrAuthenticationFailed, RetryOnceAfterRefresh, FallbackNo},
		{ErrAuthorizationFailed, RetryNo, FallbackNo},
		{ErrContentPolicy, RetryNo, FallbackNo},
		{ErrModelUnavailable, RetryNo, FallbackYes},
		{ErrProviderError, RetryAfterDelay, FallbackYes},
		{ErrCancelled, RetryNo, FallbackNo},
	}
	for _, c := range table {
		if got := c.class.Retryability(); got != c.retry {
			t.Errorf("%s retryability = %s, want %s", c.class, got, c.retry)
		}
		if got := c.class.FallbackEligibility(); got != c.fallback {
			t.Errorf("%s fallback = %s, want %s", c.class, got, c.fallback)
		}
	}
}

// Content-policy is NEVER worked around by fallback — the deliberate constraint
// ([15 §3.5]) that keeps the platform from being a policy-laundering mechanism.
func TestContentPolicy_NeverFallbackNeverRetry(t *testing.T) {
	if ErrContentPolicy.Retryable() {
		t.Fatal("content policy must not be retryable")
	}
	if ErrContentPolicy.FallbackEligible() {
		t.Fatal("content policy must never be fallback-eligible")
	}
}

// An unknown class defaults to the most conservative handling ([15 §3.5]).
func TestUnknownClass_ConservativeDefaults(t *testing.T) {
	unknown := ProviderErrorClass("not_a_real_class")
	if unknown.Retryable() {
		t.Fatal("unknown class must default to not-retryable")
	}
	if unknown.FallbackEligible() {
		t.Fatal("unknown class must default to not-fallback-eligible")
	}
}

// ProviderError surfaces its class dispositions and preserves the original.
func TestProviderError_ValueObject(t *testing.T) {
	original := []byte(`{"error":"rate limit"}`)
	e := ProviderError{Class: ErrRateLimited, Code: "429", Original: original, Deployment: "dep_1"}
	if !e.Retryable() || !e.FallbackEligible() {
		t.Fatal("rate-limited should be retryable and fallback-eligible")
	}
	if string(e.Original) != string(original) {
		t.Fatal("original payload not preserved")
	}
}

// Error() satisfies the error interface and is CONTENT-FREE: it never renders the
// preserved Original payload, which may hold prompt content ([15 §3.5]).
func TestProviderError_ErrorIsContentFree(t *testing.T) {
	secret := []byte("SECRET PROMPT CONTENT that must never render")
	var err error = ProviderError{Class: ErrContentPolicy, Code: "content_filter", Original: secret}
	msg := err.Error()
	if !strings.Contains(msg, "content_policy") || !strings.Contains(msg, "content_filter") {
		t.Fatalf("Error() should carry class and code: %q", msg)
	}
	if strings.Contains(msg, "SECRET") {
		t.Fatalf("Error() leaked the original payload: %q", msg)
	}
	// Codeless error still renders the class.
	if got := (ProviderError{Class: ErrTransient}).Error(); !strings.Contains(got, "transient") {
		t.Fatalf("codeless Error() = %q", got)
	}
}
