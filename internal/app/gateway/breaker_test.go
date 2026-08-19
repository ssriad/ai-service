package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// steppableClock is a clock the test advances explicitly. Breaker transitions are
// time-dependent, and a test that slept to cross the open window would be both
// slow and flaky; advancing a clock makes the transition exact.
type steppableClock struct {
	mu sync.Mutex
	t  time.Time
}

func newSteppableClock() *steppableClock { return &steppableClock{t: time.Unix(0, 0)} }

func (c *steppableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *steppableClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func ecWithClock(c *steppableClock) *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c", Clock: c})
	return e
}

// resilientRouter builds a single-model router over the given adapters with an
// explicit resilience policy. Fallback is DISABLED so each Complete makes exactly
// one dispatch attempt — isolating breaker behavior from the failover ladder.
func resilientRouter(t *testing.T, res ResiliencePolicy, adapters ...*scriptedAdapter) (*Router, *recordingFacilities) {
	t.Helper()
	return resilientRouterWithPolicy(t, FallbackPolicy{}, res, adapters...)
}

func resilientRouterWithPolicy(t *testing.T, fp FallbackPolicy, res ResiliencePolicy, adapters ...*scriptedAdapter) (*Router, *recordingFacilities) {
	t.Helper()
	deps := make([]model.DeploymentID, len(adapters))
	regs := make([]Registration, len(adapters))
	for i, a := range adapters {
		deps[i] = model.DeploymentID(a.tag)
		regs[i] = Registration{
			Provider:    model.ProviderID("p_" + a.tag),
			Adapter:     a,
			Deployments: []model.DeploymentID{model.DeploymentID(a.tag)},
		}
	}
	mi := model.ModelInfo{
		ID:            "m1",
		Capabilities:  model.NewCapabilitySet(model.CapStreaming, model.CapToolCalling),
		ContextWindow: 128_000,
		Availability:  model.AvailabilityGA,
		Deployments:   deps,
	}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}, byID: map[model.ModelID]model.ModelInfo{"m1": mi}}
	adr, err := NewAdapterRegistry(regs...)
	if err != nil {
		t.Fatal(err)
	}
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithResilience(cat, adr, fp, nil, res, facilities)
	if err != nil {
		t.Fatal(err)
	}
	return r, rec
}

func testBreakerPolicy() ResiliencePolicy {
	return ResiliencePolicy{
		Breaker: BreakerPolicy{
			Enabled:          true,
			FailureThreshold: 3,
			OpenDuration:     30 * time.Second,
			HalfOpenProbes:   1,
		},
	}
}

// --- Opening ---

// The core [14 §5] behavior: consecutive failures open the breaker and the
// deployment is REMOVED FROM ROUTING CANDIDATES, not merely failed faster.
func TestBreaker_OpensAfterThresholdAndRemovesFromCandidates(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	clk := newSteppableClock()
	r, _ := resilientRouter(t, testBreakerPolicy(), failing)

	// Three consecutive failures reach the provider and open the breaker.
	for i := 0; i < 3; i++ {
		if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err == nil {
			t.Fatalf("attempt %d: expected provider error", i)
		}
	}
	if failing.calls() != 3 {
		t.Fatalf("provider calls before open = %d, want 3", failing.calls())
	}
	if got := r.breakers.stateOf("d1"); got != BreakerOpen {
		t.Fatalf("breaker state = %q, want open", got)
	}

	// The next request must NOT reach the provider: the only deployment is gone
	// from the candidate set, so the model is unroutable.
	_, err := r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if err == nil {
		t.Fatal("expected an unroutable error with the breaker open")
	}
	if failing.calls() != 3 {
		t.Fatalf("provider was called with the breaker OPEN: %d calls", failing.calls())
	}
	if code := perr.AsError(err).Code(); code != "DEPLOYMENT_BREAKER_OPEN" {
		t.Fatalf("error code = %q, want DEPLOYMENT_BREAKER_OPEN", code)
	}
}

// A success must reset the consecutive-failure count, so intermittent failures
// spread over time never accumulate into an open breaker. Without the reset, a
// deployment failing 1-in-10 would eventually be withdrawn despite being healthy.
func TestBreaker_SuccessResetsConsecutiveFailures(t *testing.T) {
	flaky := &alternatingAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	clk := newSteppableClock()
	r := routerForAdapter(t, testBreakerPolicy(), flaky)

	// fail, succeed, fail, succeed, fail, succeed — 6 attempts, never 3 in a row.
	for i := 0; i < 6; i++ {
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}
	if got := r.breakers.stateOf("d1"); got != BreakerClosed {
		t.Fatalf("breaker state = %q, want closed (successes must reset the count)", got)
	}
}

// Only FALLBACK-ELIGIBLE failures count. A content-policy refusal or an invalid
// request says nothing about deployment health — and if it counted, a tenant
// sending malformed requests could withdraw a deployment for every other tenant.
func TestBreaker_IneligibleErrorsDoNotOpen(t *testing.T) {
	table := []struct {
		name  string
		class model.ProviderErrorClass
	}{
		{"content_policy", model.ErrContentPolicy},
		{"invalid_request", model.ErrInvalidRequest},
		{"authentication", model.ErrAuthorizationFailed},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			failing := &scriptedAdapter{tag: "d1", err: provErr(tc.class, "x")}
			clk := newSteppableClock()
			r, _ := resilientRouter(t, testBreakerPolicy(), failing)

			for i := 0; i < 10; i++ {
				_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
			}
			if got := r.breakers.stateOf("d1"); got != BreakerClosed {
				t.Fatalf("breaker opened on an ineligible error class %q", tc.class)
			}
			if failing.calls() != 10 {
				t.Fatalf("provider calls = %d, want 10 (never withdrawn)", failing.calls())
			}
		})
	}
}

// --- Recovery ---

// Time alone must move the breaker only to HALF-OPEN, never straight to closed:
// elapsed time is not evidence that a provider recovered. A trial request is.
func TestBreaker_HalfOpenAfterOpenDurationThenClosesOnSuccess(t *testing.T) {
	adapter := &alternatingAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429"), failFirst: 3}
	clk := newSteppableClock()
	r := routerForAdapter(t, testBreakerPolicy(), adapter)

	for i := 0; i < 3; i++ {
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}
	if r.breakers.stateOf("d1") != BreakerOpen {
		t.Fatal("precondition: breaker should be open")
	}

	// Before the window elapses, still open and still not dispatching.
	clk.advance(29 * time.Second)
	if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err == nil {
		t.Fatal("breaker should still be open before OpenDuration elapses")
	}
	if adapter.calls() != 3 {
		t.Fatalf("provider called during the open window: %d", adapter.calls())
	}

	// Past the window, one trial request is admitted; it succeeds and closes.
	clk.advance(2 * time.Second)
	if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err != nil {
		t.Fatalf("half-open trial should have been admitted and succeeded: %v", err)
	}
	if adapter.calls() != 4 {
		t.Fatalf("provider calls = %d, want 4 (one trial admitted)", adapter.calls())
	}
	if got := r.breakers.stateOf("d1"); got != BreakerClosed {
		t.Fatalf("breaker state = %q, want closed after a successful trial", got)
	}
}

// A failing trial re-opens immediately rather than waiting for the threshold
// again: the trial IS the evidence, so sending more traffic would be pointless.
func TestBreaker_HalfOpenFailureReopensImmediately(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	clk := newSteppableClock()
	r, _ := resilientRouter(t, testBreakerPolicy(), failing)

	for i := 0; i < 3; i++ {
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}
	clk.advance(31 * time.Second)

	// One trial admitted, fails, breaker re-opens.
	_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if failing.calls() != 4 {
		t.Fatalf("provider calls = %d, want 4", failing.calls())
	}
	if got := r.breakers.stateOf("d1"); got != BreakerOpen {
		t.Fatalf("breaker state = %q, want open after a failed trial", got)
	}
	// And it is withdrawn again without a further provider call.
	_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if failing.calls() != 4 {
		t.Fatalf("provider called after re-open: %d", failing.calls())
	}
}

// HalfOpenProbes bounds the trial traffic. Without the bound, crossing the open
// window would release every queued request at once — a thundering herd against a
// provider that has not been shown to have recovered.
func TestBreaker_HalfOpenProbesAreBounded(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	clk := newSteppableClock()
	policy := testBreakerPolicy()
	r := routerForAdapter(t, policy, blocking)

	// Open the breaker.
	blocking.setErr(provErr(model.ErrRateLimited, "429"))
	for i := 0; i < 3; i++ {
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}
	blocking.setErr(nil)
	blocking.block(true)
	clk.advance(31 * time.Second)

	// One goroutine takes the single probe and blocks inside the provider call.
	started := make(chan struct{})
	go func() {
		close(started)
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}()
	<-started
	waitFor(t, func() bool { return blocking.inFlight() == 1 })

	// A concurrent request must be refused: the single probe is taken.
	_, err := r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if err == nil {
		t.Fatal("a second concurrent half-open probe was admitted")
	}
	if code := perr.AsError(err).Code(); code != "DEPLOYMENT_BREAKER_OPEN" {
		t.Fatalf("error code = %q, want DEPLOYMENT_BREAKER_OPEN", code)
	}
	close(blocking.release)
}

// --- Isolation between deployments ---

// A breaker is PER DEPLOYMENT ([14 §3.18]). One deployment failing must not
// withdraw another — that is the entire point of the per-deployment scope.
func TestBreaker_IsolatedPerDeployment(t *testing.T) {
	bad := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	good := &scriptedAdapter{tag: "d2"}
	clk := newSteppableClock()
	r, _ := resilientRouterWithPolicy(t, DefaultFallbackPolicy(), testBreakerPolicy(), bad, good)

	// Each request fails over d1 → d2 and succeeds. After 3, d1's breaker opens.
	for i := 0; i < 3; i++ {
		if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err != nil {
			t.Fatalf("request %d should have failed over to d2: %v", i, err)
		}
	}
	if r.breakers.stateOf("d1") != BreakerOpen {
		t.Fatal("d1 breaker should be open")
	}
	if got := r.breakers.stateOf("d2"); got != BreakerClosed {
		t.Fatalf("d2 breaker = %q, want closed — one deployment must not withdraw another", got)
	}

	// With d1 withdrawn, traffic goes straight to d2 without touching d1.
	before := bad.calls()
	resp, err := r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if err != nil {
		t.Fatalf("d2 should still serve: %v", err)
	}
	if resp.Resolution.Deployment != "d2" {
		t.Fatalf("dispatched to %q, want d2", resp.Resolution.Deployment)
	}
	if bad.calls() != before {
		t.Fatal("open deployment was contacted")
	}
}

// --- Policy gating ---

// The zero policy must leave the request path exactly as it was before this
// increment: no withdrawal, no clock read, no behavior change.
func TestBreaker_DisabledPolicyNeverWithdraws(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	r, _ := resilientRouter(t, ResiliencePolicy{}, failing)

	for i := 0; i < 20; i++ {
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}
	if failing.calls() != 20 {
		t.Fatalf("provider calls = %d, want 20 (breaking disabled)", failing.calls())
	}
}

// An enabled policy with nonsensical bounds is a CONFIGURATION error caught at
// construction — which in production is startup ([01 §3.12.5] fail fast) — not
// silently corrected to some default the operator never chose.
func TestBreakerPolicy_InvalidBoundsRejectedAtConstruction(t *testing.T) {
	table := []struct {
		name string
		res  ResiliencePolicy
		code string
	}{
		{"zero_threshold", ResiliencePolicy{Breaker: BreakerPolicy{Enabled: true, OpenDuration: time.Second, HalfOpenProbes: 1}}, "BREAKER_FAILURE_THRESHOLD_INVALID"},
		{"zero_duration", ResiliencePolicy{Breaker: BreakerPolicy{Enabled: true, FailureThreshold: 1, HalfOpenProbes: 1}}, "BREAKER_OPEN_DURATION_INVALID"},
		{"zero_probes", ResiliencePolicy{Breaker: BreakerPolicy{Enabled: true, FailureThreshold: 1, OpenDuration: time.Second}}, "BREAKER_HALF_OPEN_PROBES_INVALID"},
		{"zero_concurrency", ResiliencePolicy{Bulkhead: BulkheadPolicy{Enabled: true}}, "BULKHEAD_MAX_CONCURRENT_INVALID"},
		{"negative_queue", ResiliencePolicy{Bulkhead: BulkheadPolicy{Enabled: true, MaxConcurrent: 1, MaxQueueDepth: -1}}, "BULKHEAD_MAX_QUEUE_DEPTH_INVALID"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			mi := model.ModelInfo{ID: "m1", ContextWindow: 1000, Availability: model.AvailabilityGA, Deployments: []model.DeploymentID{"d1"}}
			cat := &fakeCatalog{ordered: []model.ModelInfo{mi}, byID: map[model.ModelID]model.ModelInfo{"m1": mi}}
			adr, _ := NewAdapterRegistry(Registration{Provider: "p", Adapter: &scriptedAdapter{tag: "d1"}, Deployments: []model.DeploymentID{"d1"}})
			_, err := NewRouterWithResilience(cat, adr, FallbackPolicy{}, nil, tc.res, obs.NewNoop())
			if err == nil {
				t.Fatal("invalid resilience bounds were accepted")
			}
			if code := perr.AsError(err).Code(); code != tc.code {
				t.Fatalf("error code = %q, want %q", code, tc.code)
			}
		})
	}
}

// --- Observability ---

// [14 §5] lists breaker state as an operator signal. An opening must be visible.
func TestBreaker_OpeningIsObserved(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	clk := newSteppableClock()
	r, rec := resilientRouter(t, testBreakerPolicy(), failing)

	for i := 0; i < 3; i++ {
		_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	}
	if !rec.sawLog("gateway.breaker_open") {
		t.Error("breaker opening was not logged")
	}
	if !rec.sawMetric("gateway_breaker_transitions_total") {
		t.Error("breaker transition metric not emitted")
	}
	// And the subsequent withdrawal is counted separately from a dispatch failure:
	// no provider was contacted, so it must not inflate the provider error rate.
	_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
	if !rec.sawMetric("gateway_breaker_rejected_total") {
		t.Error("breaker rejection metric not emitted")
	}
}

// --- Concurrency ---

func TestBreaker_ConcurrentUpdatesAreRaceFree(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	clk := newSteppableClock()
	r, _ := resilientRouter(t, testBreakerPolicy(), failing)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				_, _ = r.Complete(context.Background(), ecWithClock(clk), anyReq())
			}
		}()
	}
	wg.Wait()
	// The invariant under concurrency is that the breaker ends in a legal state,
	// not a particular count: interleaving decides how many calls land before it
	// opens.
	switch r.breakers.stateOf("d1") {
	case BreakerOpen, BreakerHalfOpen, BreakerClosed:
	default:
		t.Fatal("breaker reached an illegal state under concurrency")
	}
}
