package gateway

import (
	"sync"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// ResiliencePolicy bundles [14 §3.18]'s per-deployment resilience controls so
// the composition root configures them as one deployment-scoped unit.
//
// HEDGING IS DELIBERATELY ABSENT, not present-and-disabled. [14 §3.18] makes it
// "optional, policy-gated" and states it "doubles cost for those requests", with
// the tradeoff belonging "to the tenant, not to a platform default" — and the
// tenant policy source ([14 §3.7.1]) is not wired. A disabled flag is a thing a
// configuration mistake can switch on; an absent mechanism is not. The same
// reasoning governs the semantic cache tier and different-model fallback.
//
// Backpressure ([14 §3.18] "bounded queues; rejection with retry-after") is part
// of the bulkhead rather than a separate control: the queue being bounded is what
// makes the rejection happen, so splitting them would let one be configured
// without the other.
type ResiliencePolicy struct {
	Breaker  BreakerPolicy
	Bulkhead BulkheadPolicy
}

// DefaultResiliencePolicy is the composition-root default: breaking and
// bulkheads on, with conservative bounds.
func DefaultResiliencePolicy() ResiliencePolicy {
	return ResiliencePolicy{
		Breaker:  DefaultBreakerPolicy(),
		Bulkhead: DefaultBulkheadPolicy(),
	}
}

// BreakerState is a deployment breaker's state ([14 §3.18]).
//
// The three states are the standard ones, and the reason the middle state exists
// is worth stating: without HalfOpen, recovery requires either a timer that
// blindly restores full traffic (which re-storms a provider that is still down)
// or an operator (which makes recovery manual). HalfOpen admits a BOUNDED number
// of trial requests and decides from their outcome.
type BreakerState string

const (
	// BreakerClosed is the healthy state: traffic flows, failures are counted.
	BreakerClosed BreakerState = "closed"
	// BreakerOpen means the deployment is removed from routing candidates
	// ([14 §3.18], [14 §5] "Breaker opens; deployment removed from candidates").
	BreakerOpen BreakerState = "open"
	// BreakerHalfOpen admits a bounded number of trial requests to test recovery.
	BreakerHalfOpen BreakerState = "half_open"
)

// BreakerPolicy is the per-deployment circuit-breaker configuration ([14 §3.18]).
// It is DEPLOYMENT configuration set by the composition root ([01 §3.12.5]),
// never tenant configuration: a tenant must not be able to influence whether a
// deployment is withdrawn from routing for every other tenant.
//
// The zero value DISABLES breaking, so existing callers keep increment 7/8/9
// behavior exactly. Enabling is a deliberate act ([ADR-0000 P8]).
type BreakerPolicy struct {
	// Enabled turns per-deployment circuit breaking on.
	Enabled bool

	// FailureThreshold is the number of CONSECUTIVE fallback-eligible failures
	// that opens the breaker. Consecutive rather than a rate over a window: a
	// rate needs a window long enough to be statistically meaningful, and during
	// that window every request still pays the full provider timeout. Consecutive
	// failures are also what a genuinely-down provider produces.
	FailureThreshold int

	// OpenDuration is how long the breaker stays open before admitting a trial
	// request. Bounded, never indefinite ([ADR-0000 P6]) — an indefinitely-open
	// breaker turns a transient outage into a permanent one requiring a restart.
	OpenDuration time.Duration

	// HalfOpenProbes is the number of trial requests admitted in HalfOpen. A
	// single success closes the breaker; a single failure re-opens it. Bounding
	// the probes is what keeps a half-open breaker from becoming an unbounded
	// retry storm against a provider that has not actually recovered.
	HalfOpenProbes int
}

// DefaultBreakerPolicy is the composition-root default: breaking enabled with
// bounds chosen to be conservative — slow enough to open that a single blip does
// not withdraw a deployment, fast enough to recover that a transient outage
// self-heals without an operator.
func DefaultBreakerPolicy() BreakerPolicy {
	return BreakerPolicy{
		Enabled:          true,
		FailureThreshold: 5,
		OpenDuration:     30 * time.Second,
		HalfOpenProbes:   1,
	}
}

// valid reports whether the policy's bounds are usable. An enabled policy with
// nonsensical bounds is a configuration error, not something to silently correct:
// defaulting a zero threshold to some number would mean the operator's intent and
// the platform's behavior differ with nothing to signal it.
func (p BreakerPolicy) validate() error {
	if !p.Enabled {
		return nil
	}
	if p.FailureThreshold <= 0 {
		return perr.New(perr.Invalid, "BREAKER_FAILURE_THRESHOLD_INVALID")
	}
	if p.OpenDuration <= 0 {
		return perr.New(perr.Invalid, "BREAKER_OPEN_DURATION_INVALID")
	}
	if p.HalfOpenProbes <= 0 {
		return perr.New(perr.Invalid, "BREAKER_HALF_OPEN_PROBES_INVALID")
	}
	return nil
}

// breaker is one deployment's breaker state. Guarded by its own mutex so one
// deployment's state transitions never contend with another's — the same
// isolation principle as the bulkhead ([14 §3.18]).
type breaker struct {
	mu sync.Mutex

	state BreakerState
	// consecutiveFailures counts fallback-eligible failures since the last
	// success. Reset by any success.
	consecutiveFailures int
	// openedAt is when the breaker last opened. Read from the injected clock,
	// never the wall clock: internal/app is determinism-enforced ([25 §9]).
	openedAt time.Time
	// probesInFlight bounds concurrent trial requests in HalfOpen.
	probesInFlight int
}

// breakerRegistry holds one breaker per deployment ([14 §3.18] "per deployment").
//
// Breakers are created lazily on first use and never removed: the set of
// deployments is bounded by the catalog, so this cannot grow without bound, and
// removing a breaker would discard exactly the failure history that justifies
// keeping a deployment withdrawn.
type breakerRegistry struct {
	policy BreakerPolicy

	mu       sync.Mutex
	breakers map[model.DeploymentID]*breaker
}

func newBreakerRegistry(policy BreakerPolicy) *breakerRegistry {
	return &breakerRegistry{
		policy:   policy,
		breakers: make(map[model.DeploymentID]*breaker),
	}
}

// enabled reports whether breaking is active, so callers can skip work — notably
// reading the clock — that a disabled breaker would not use.
func (r *breakerRegistry) enabled() bool { return r.policy.Enabled }

// get returns the deployment's breaker, creating it on first use.
func (r *breakerRegistry) get(dep model.DeploymentID) *breaker {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.breakers[dep]
	if !ok {
		b = &breaker{state: BreakerClosed}
		r.breakers[dep] = b
	}
	return b
}

// allow reports whether a request may be dispatched to the deployment, and
// transitions Open→HalfOpen once OpenDuration has elapsed.
//
// now is supplied by the caller from the injected clock, so breaker behavior is
// reproducible under replay and testable without sleeping.
func (r *breakerRegistry) allow(dep model.DeploymentID, now time.Time) bool {
	if !r.policy.Enabled {
		return true
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case BreakerOpen:
		// The open window is measured from openedAt. Sub is used rather than
		// time.Since for the same reason the clock is injected at all.
		if now.Sub(b.openedAt) < r.policy.OpenDuration {
			return false
		}
		// Elapsed: admit a bounded set of trial requests.
		b.state = BreakerHalfOpen
		b.probesInFlight = 1
		return true
	case BreakerHalfOpen:
		if b.probesInFlight >= r.policy.HalfOpenProbes {
			return false
		}
		b.probesInFlight++
		return true
	default: // BreakerClosed
		return true
	}
}

// recordSuccess closes a half-open breaker and clears the failure count. A
// success is the only thing that closes a breaker: an elapsed timer alone moves
// it to HalfOpen, never straight to Closed, because time passing is not evidence
// that a provider recovered.
func (r *breakerRegistry) recordSuccess(dep model.DeploymentID) {
	if !r.policy.Enabled {
		return
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()

	b.consecutiveFailures = 0
	b.probesInFlight = 0
	b.state = BreakerClosed
}

// recordFailure counts a failure and opens the breaker at the threshold. In
// HalfOpen a single failure re-opens immediately — the trial request is the
// evidence, so waiting for a further threshold would send more traffic to a
// deployment that just demonstrated it is still failing.
//
// Returns the state after the transition so the caller can observe an opening
// exactly once, rather than re-reading the state and racing another goroutine.
func (r *breakerRegistry) recordFailure(dep model.DeploymentID, now time.Time) (BreakerState, bool) {
	if !r.policy.Enabled {
		return BreakerClosed, false
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == BreakerHalfOpen {
		b.state = BreakerOpen
		b.openedAt = now
		b.probesInFlight = 0
		b.consecutiveFailures = 0
		return BreakerOpen, true
	}

	b.consecutiveFailures++
	if b.state == BreakerClosed && b.consecutiveFailures >= r.policy.FailureThreshold {
		b.state = BreakerOpen
		b.openedAt = now
		b.consecutiveFailures = 0
		return BreakerOpen, true
	}
	return b.state, false
}

// releaseProbe hands back a half-open probe reserved by allow but never spent on
// a provider call — because the request was shed by the bulkhead, or failed for a
// reason that says nothing about the deployment's health.
//
// Without this, a reserved-but-unused probe would be indistinguishable from one
// in flight, and a breaker whose probes were all consumed by shed requests could
// never re-close: recovery would depend on load dropping rather than on the
// provider recovering.
func (r *breakerRegistry) releaseProbe(dep model.DeploymentID) {
	if !r.policy.Enabled {
		return
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == BreakerHalfOpen && b.probesInFlight > 0 {
		b.probesInFlight--
	}
}

// stateOf reports a deployment's current breaker state WITHOUT transitioning it.
// Used for health reporting ([15 §3.2]) and tests. It deliberately does not apply
// the Open→HalfOpen elapse: an inspection must not change routing behavior.
func (r *breakerRegistry) stateOf(dep model.DeploymentID) BreakerState {
	if !r.policy.Enabled {
		return BreakerClosed
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}
