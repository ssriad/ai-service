// Package config is the configuration-class domain ([01 §3.12.2]).
//
// Classes exist because different configuration has different freshness needs,
// different failure behaviour, and different sensitivity — so they are resolved
// and cached independently. This package encodes [01 §3.12.2]'s table as data
// rather than as scattered conditionals, because the table IS the specification:
// a class's TTL, its stale window, and what happens at hard expiry are the whole
// of its policy, and keeping them in one value makes [01 I22] checkable per
// class instead of inferred from control flow.
//
// The package is pure: no I/O, no clock, no cache. It says what each class's
// policy IS; the resolver applies it.
package config

import "time"

// Class is a configuration class ([01 §3.12.2]). A closed set — a new class is
// an additive contract change ([01 §"New configuration class"]), never an
// arbitrary string.
type Class string

const (
	// ClassGrants is capability permissions and the tenant grant ceiling.
	ClassGrants Class = "grants"
	// ClassPolicy is content rules, safety thresholds, confirmation requirements.
	ClassPolicy Class = "policy"
	// ClassSecrets is provider credentials.
	ClassSecrets Class = "secrets"
	// ClassProviders is model preferences, routing policy, fallback order.
	ClassProviders Class = "providers"
	// ClassPrompts is prompt templates by label.
	ClassPrompts Class = "prompts"
	// ClassBudgets is token, cost, rate, and concurrency limits.
	ClassBudgets Class = "budgets"
	// ClassComposition is enabled plugins and pipeline overrides.
	ClassComposition Class = "composition"
	// ClassBehaviors is Behavior definitions ([01 §3.13], [27]).
	ClassBehaviors Class = "behaviors"
)

// ExpiryBehavior is what happens when a class passes its stale window ([01
// §3.12.2, §3.12.4] state 3).
//
// The split follows [ADR-0000 P8] exactly: safety configuration FAILS CLOSED,
// enrichment configuration DEGRADES. The only safe default for "what is this
// tenant allowed to do" is nothing; the safe default for "which model does this
// tenant prefer" is the platform's.
type ExpiryBehavior string

const (
	// ExpiryFailClosed denies the turn. Used by every safety class: serving a
	// default for grants, policy, or budgets would grant authority or spend that
	// the consumer has not authorized.
	ExpiryFailClosed ExpiryBehavior = "fail_closed"
	// ExpiryDegrade falls back to platform defaults or last-known-good, with a
	// visible degradation signal — never silently ([ADR-0000 P8]).
	ExpiryDegrade ExpiryBehavior = "degrade"
)

// Policy is one class's complete caching and failure contract ([01 §3.12.2]).
// A value type: immutable, comparable, and safe to copy.
type Policy struct {
	// Class this policy governs.
	Class Class
	// TTL is how long a resolved value is FRESH ([01 §3.12.4] state 1).
	TTL time.Duration
	// StaleWindow is how long past the TTL a value may still be served when the
	// provider is unreachable ([01 §3.12.4] state 2). Zero means a value is NEVER
	// served stale — the Secrets contract.
	StaleWindow time.Duration
	// AtHardExpiry is the behaviour past the stale window ([01 §3.12.4] state 3).
	AtHardExpiry ExpiryBehavior
	// L2Cacheable reports whether a resolved value may be written to the shared
	// L2 cache. False for Secrets: credentials do not go to Redis, so the blast
	// radius of a Redis compromise excludes consumer credentials ([01 §3.12.3],
	// [01 I20]).
	L2Cacheable bool
}

// ServesStale reports whether this class may ever serve a value past its TTL.
func (p Policy) ServesStale() bool { return p.StaleWindow > 0 }

// FailsClosed reports whether hard expiry denies rather than degrades.
func (p Policy) FailsClosed() bool { return p.AtHardExpiry == ExpiryFailClosed }

// policies is [01 §3.12.2]'s table, verbatim. Declared as an ordered slice, not
// a map, so iteration is deterministic ([ADR-0000 P9]) and the reading order
// matches the specification's.
var policies = []Policy{
	{Class: ClassGrants, TTL: 60 * time.Second, StaleWindow: 5 * time.Minute, AtHardExpiry: ExpiryFailClosed, L2Cacheable: true},
	{Class: ClassPolicy, TTL: 60 * time.Second, StaleWindow: 5 * time.Minute, AtHardExpiry: ExpiryFailClosed, L2Cacheable: true},
	// Secrets: 5-minute TTL and NO stale window. A revoked credential must stop
	// working promptly, and this is the bound on how long revocation takes.
	{Class: ClassSecrets, TTL: 5 * time.Minute, StaleWindow: 0, AtHardExpiry: ExpiryFailClosed, L2Cacheable: false},
	{Class: ClassProviders, TTL: 5 * time.Minute, StaleWindow: 30 * time.Minute, AtHardExpiry: ExpiryDegrade, L2Cacheable: true},
	{Class: ClassPrompts, TTL: 5 * time.Minute, StaleWindow: 30 * time.Minute, AtHardExpiry: ExpiryDegrade, L2Cacheable: true},
	{Class: ClassBudgets, TTL: 60 * time.Second, StaleWindow: 5 * time.Minute, AtHardExpiry: ExpiryFailClosed, L2Cacheable: true},
	{Class: ClassComposition, TTL: 5 * time.Minute, StaleWindow: 30 * time.Minute, AtHardExpiry: ExpiryDegrade, L2Cacheable: true},
	{Class: ClassBehaviors, TTL: 5 * time.Minute, StaleWindow: 30 * time.Minute, AtHardExpiry: ExpiryDegrade, L2Cacheable: true},
}

// PolicyFor returns a class's policy. ok is false for an unknown class — the
// caller must NOT invent a default, because guessing a policy could turn a
// safety class into a degrading one ([ADR-0000 P8]).
func PolicyFor(c Class) (Policy, bool) {
	for _, p := range policies { // ordered slice; never a map range
		if p.Class == c {
			return p, true
		}
	}
	return Policy{}, false
}

// Classes returns every class in specification order. The returned slice is
// freshly allocated, so a caller cannot mutate the table.
func Classes() []Class {
	out := make([]Class, len(policies))
	for i, p := range policies {
		out[i] = p.Class
	}
	return out
}

// Policies returns every class policy in specification order, freshly
// allocated.
func Policies() []Policy {
	out := make([]Policy, len(policies))
	copy(out, policies)
	return out
}
