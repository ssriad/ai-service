package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func testBulkheadPolicy(maxConcurrent, queueDepth int, acquire time.Duration) ResiliencePolicy {
	return ResiliencePolicy{
		Bulkhead: BulkheadPolicy{
			Enabled:        true,
			MaxConcurrent:  maxConcurrent,
			MaxQueueDepth:  queueDepth,
			AcquireTimeout: acquire,
		},
	}
}

// --- The bound itself ---

// The property [14 §3.18] buys: concurrent in-flight requests to a deployment
// never exceed MaxConcurrent. Asserted against the high-water mark the PROVIDER
// observed, not against the pool's own bookkeeping — a bulkhead that believes it
// is bounding while the provider sees more is exactly the failure worth catching.
func TestBulkhead_BoundsConcurrentInFlight(t *testing.T) {
	const maxConcurrent = 4
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	// A generous queue and timeout so requests WAIT rather than shed: this test is
	// about the concurrency bound, not about rejection.
	r := routerForAdapter(t, testBulkheadPolicy(maxConcurrent, 64, 5*time.Second), blocking)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.Complete(context.Background(), ec(), anyReq())
		}()
	}
	// Let the pool fill, then confirm it never exceeded the bound.
	waitFor(t, func() bool { return blocking.inFlight() == maxConcurrent })
	time.Sleep(20 * time.Millisecond) // give any over-admission a chance to appear
	if got := blocking.maxObserved(); got > maxConcurrent {
		t.Fatalf("in-flight high-water mark = %d, exceeds MaxConcurrent %d", got, maxConcurrent)
	}
	close(blocking.release)
	wg.Wait()
	if got := blocking.maxObserved(); got > maxConcurrent {
		t.Fatalf("in-flight high-water mark = %d, exceeds MaxConcurrent %d", got, maxConcurrent)
	}
	if blocking.calls() != 32 {
		t.Fatalf("provider calls = %d, want all 32 eventually served", blocking.calls())
	}
}

// --- Backpressure ---

// [14 §3.18] "Bounded queues; rejection with retry-after". Once the queue is full
// the request is SHED — the alternative, an unbounded queue, converts a throughput
// problem into a memory problem and defers rejection until the work is wasted.
func TestBulkhead_QueueFullShedsWithRetryAfter(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	// One slot, one queue place: the third concurrent request must be shed.
	r := routerForAdapter(t, testBulkheadPolicy(1, 1, 5*time.Second), blocking)

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ { // occupy the slot and the queue place
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.Complete(context.Background(), ec(), anyReq())
		}()
	}
	waitFor(t, func() bool { return blocking.inFlight() == 1 })
	waitFor(t, func() bool { return r.pools.queued("d1") == 1 })

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected the request to be shed with the queue full")
	}
	e := perr.AsError(err)
	if e.Class() != perr.Overloaded {
		t.Fatalf("error class = %q, want Overloaded", e.Class())
	}
	if e.Code() != "BULKHEAD_QUEUE_FULL" {
		t.Fatalf("error code = %q, want BULKHEAD_QUEUE_FULL", e.Code())
	}
	// The retry-after hint must be present and PUBLIC: it tells a caller when to
	// come back, and discloses nothing about the tenant or the provider.
	var retryAfter string
	for _, a := range e.Attrs(perr.Public) {
		if a.Key == "retry_after_ms" {
			retryAfter = a.Value
		}
	}
	if retryAfter == "" {
		t.Fatal("shed response carried no public retry_after_ms hint ([14 §3.18])")
	}
	close(blocking.release)
	wg.Wait()
}

// A queued request that waits longer than AcquireTimeout is shed rather than
// waiting indefinitely.
func TestBulkhead_AcquireTimeoutSheds(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	r := routerForAdapter(t, testBulkheadPolicy(1, 8, 20*time.Millisecond), blocking)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}()
	waitFor(t, func() bool { return blocking.inFlight() == 1 })

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected a shed after the acquire timeout")
	}
	if code := perr.AsError(err).Code(); code != "BULKHEAD_ACQUIRE_TIMEOUT" {
		t.Fatalf("error code = %q, want BULKHEAD_ACQUIRE_TIMEOUT", code)
	}
	close(blocking.release)
	wg.Wait()
}

// The acquire timeout must NEVER extend the caller's deadline ([14 §3.18]
// "Timeouts: derived from the caller's remaining deadline; never extended"). A
// caller whose deadline has already passed is rejected immediately, and as a
// DEADLINE error — the caller gave up, the platform did not shed.
func TestBulkhead_NeverExtendsCallerDeadline(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	// A 10s acquire timeout that must not be honoured past the caller's 30ms.
	r := routerForAdapter(t, testBulkheadPolicy(1, 8, 10*time.Second), blocking)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}()
	waitFor(t, func() bool { return blocking.inFlight() == 1 })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	// Bound the wait WITHOUT reading the wall clock (this package is
	// determinism-enforced, [ADR-0000 P9]): run the call on a goroutine and
	// assert it reports back well inside a generous bound, via a channel rather
	// than a duration measurement.
	done := make(chan error, 1)
	go func() {
		_, err := r.Complete(ctx, ec(), anyReq())
		done <- err
	}()

	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Complete did not return — the acquire timeout extended the caller's deadline")
	}

	if err == nil {
		t.Fatal("expected the caller's deadline to end the wait")
	}
	if code := perr.AsError(err).Code(); code != "BULKHEAD_CALLER_DEADLINE_EXCEEDED" {
		t.Fatalf("error code = %q, want BULKHEAD_CALLER_DEADLINE_EXCEEDED", code)
	}
	close(blocking.release)
	wg.Wait()
}

// --- Isolation: the reason the pool is per-deployment ---

// [14 §3.18] "one provider's slowness cannot exhaust another's capacity". With a
// single global pool, saturating the slow deployment would block the healthy one;
// per-deployment pools mean it does not.
func TestBulkhead_SlowDeploymentDoesNotExhaustAnother(t *testing.T) {
	slow := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	slow.block(true)
	fast := &blockingAdapter{tag: "d2", release: make(chan struct{})}
	close(fast.release) // never blocks

	// Fallback OFF and two separate models would complicate routing; instead route
	// explicitly by saturating d1's pool and confirming d2 still serves. Both
	// deployments belong to one model, so d2 is reachable only via failover — which
	// is exactly the [14 §5] "rate-limited → failover" path.
	r, _ := routerForPorts(t, testBulkheadPolicy(2, 0, time.Second), DefaultFallbackPolicy(),
		namedPort{"d1", slow}, namedPort{"d2", fast})

	// Saturate d1's pool (2 slots, no queue).
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.Complete(context.Background(), ec(), anyReq())
		}()
	}
	waitFor(t, func() bool { return slow.inFlight() == 2 })

	// A further request finds d1 saturated, is shed there, and — because shedding
	// is not terminal for the ladder — falls over to d2, which serves it.
	resp, err := r.Complete(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatalf("d2 should have served while d1 was saturated: %v", err)
	}
	if resp.Resolution.Deployment != "d2" {
		t.Fatalf("dispatched to %q, want d2", resp.Resolution.Deployment)
	}
	close(slow.release)
	wg.Wait()
}

// Shedding must NOT count toward the breaker: a saturated pool means the
// deployment is popular, not unhealthy. If it counted, load would withdraw a
// healthy deployment precisely when it is busiest.
func TestBulkhead_SheddingDoesNotOpenTheBreaker(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	res := testBulkheadPolicy(1, 0, time.Millisecond)
	res.Breaker = BreakerPolicy{Enabled: true, FailureThreshold: 2, OpenDuration: time.Second, HalfOpenProbes: 1}
	r := routerForAdapter(t, res, blocking)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}()
	waitFor(t, func() bool { return blocking.inFlight() == 1 })

	// Many sheds, well past the breaker's threshold.
	for i := 0; i < 10; i++ {
		_, err := r.Complete(context.Background(), ec(), anyReq())
		if err == nil {
			t.Fatal("expected a shed")
		}
	}
	if got := r.breakers.stateOf("d1"); got != BreakerClosed {
		t.Fatalf("breaker = %q, want closed — backpressure must not count as provider failure", got)
	}
	close(blocking.release)
	wg.Wait()
}

// --- Slot lifetime ---

// The slot must be released when a buffered completion returns, or the pool would
// leak a slot per request and wedge after MaxConcurrent requests.
func TestBulkhead_SlotReleasedAfterCompletion(t *testing.T) {
	adapter := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	close(adapter.release)
	r := routerForAdapter(t, testBulkheadPolicy(2, 0, time.Second), adapter)

	// Far more sequential requests than there are slots: each must return its slot.
	for i := 0; i < 20; i++ {
		if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
			t.Fatalf("request %d failed — a slot was leaked: %v", i, err)
		}
	}
	if got := r.pools.inFlight("d1"); got != 0 {
		t.Fatalf("in-flight = %d after all requests returned, want 0", got)
	}
}

// A STREAM holds the provider connection until Close ([15 §3.6]), so its slot must
// outlive CompleteStream. Releasing at establishment would leave concurrent live
// streams unbounded — the case where provider slowness actually consumes capacity.
func TestBulkhead_StreamHoldsSlotUntilClose(t *testing.T) {
	adapter := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	close(adapter.release)
	r := routerForAdapter(t, testBulkheadPolicy(1, 0, time.Millisecond), adapter)

	reader, err := r.CompleteStream(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatalf("establish stream: %v", err)
	}
	if got := r.pools.inFlight("d1"); got != 1 {
		t.Fatalf("in-flight = %d while a stream is live, want 1 (slot must be held)", got)
	}
	// With the only slot held by the live stream, a second request is shed.
	if _, err := r.Complete(context.Background(), ec(), anyReq()); err == nil {
		t.Fatal("a live stream did not hold its bulkhead slot")
	}

	if err := reader.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := r.pools.inFlight("d1"); got != 0 {
		t.Fatalf("in-flight = %d after Close, want 0", got)
	}
	// And the slot is genuinely reusable.
	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatalf("slot not reusable after stream Close: %v", err)
	}
}

// A caller that reads a stream to exhaustion has no obligation to Close it, so
// waiting for Close alone would leak a slot on every fully-consumed stream — the
// common case, which would exhaust the pool under entirely normal traffic.
func TestBulkhead_StreamReleasesSlotOnExhaustion(t *testing.T) {
	adapter := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	close(adapter.release)
	r := routerForAdapter(t, testBulkheadPolicy(1, 0, time.Millisecond), adapter)

	reader, err := r.CompleteStream(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatalf("establish stream: %v", err)
	}
	// Drain without closing.
	for {
		_, ok, err := reader.Recv()
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		if !ok {
			break
		}
	}
	if got := r.pools.inFlight("d1"); got != 0 {
		t.Fatalf("in-flight = %d after exhaustion, want 0 (slot must be released)", got)
	}
}

// Double release would return a slot the stream never held, permanently inflating
// capacity — a bulkhead that silently stops bounding while still looking
// configured.
func TestBulkhead_DoubleCloseReleasesSlotOnce(t *testing.T) {
	adapter := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	close(adapter.release)
	r := routerForAdapter(t, testBulkheadPolicy(2, 0, time.Millisecond), adapter)

	reader, err := r.CompleteStream(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatalf("establish stream: %v", err)
	}
	// Exhaust (releases), then Close twice more.
	for {
		if _, ok, _ := reader.Recv(); !ok {
			break
		}
	}
	_ = reader.Close()
	_ = reader.Close()

	// Capacity must still be exactly 2, not inflated by the extra releases.
	first, err := r.CompleteStream(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.CompleteStream(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Complete(context.Background(), ec(), anyReq()); err == nil {
		t.Fatal("pool capacity was inflated by a repeated release")
	}
	_ = first.Close()
	_ = second.Close()
}

// A failed dispatch must release its slot too, or a persistently failing
// deployment would wedge its own pool.
func TestBulkhead_SlotReleasedOnDispatchFailure(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	r, _ := resilientRouter(t, testBulkheadPolicy(1, 0, time.Millisecond), failing)

	for i := 0; i < 10; i++ {
		if _, err := r.Complete(context.Background(), ec(), anyReq()); err == nil {
			t.Fatal("expected the provider error")
		}
	}
	if got := r.pools.inFlight("d1"); got != 0 {
		t.Fatalf("in-flight = %d after failures, want 0", got)
	}
	if failing.calls() != 10 {
		t.Fatalf("provider calls = %d, want 10 — a slot was leaked on failure", failing.calls())
	}
}

// --- Policy gating and observability ---

func TestBulkhead_DisabledPolicyDoesNotBound(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	r := routerForAdapter(t, ResiliencePolicy{}, blocking)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = r.Complete(context.Background(), ec(), anyReq())
		}()
	}
	waitFor(t, func() bool { return blocking.inFlight() == 16 })
	if got := blocking.maxObserved(); got != 16 {
		t.Fatalf("in-flight = %d with the bulkhead disabled, want all 16 admitted", got)
	}
	close(blocking.release)
	wg.Wait()
}

// Shedding is a capacity decision, and counted separately from provider failure so
// an operator can tell "the provider is failing" from "we are refusing to send".
func TestBulkhead_SheddingIsObserved(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	r, rec := routerForPorts(t, testBulkheadPolicy(1, 0, time.Millisecond), FallbackPolicy{},
		namedPort{"d1", blocking})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}()
	waitFor(t, func() bool { return blocking.inFlight() == 1 })
	_, _ = r.Complete(context.Background(), ec(), anyReq())

	if !rec.sawLog("gateway.backpressure") {
		t.Error("shedding was not logged")
	}
	if !rec.sawMetric("gateway_backpressure_total") {
		t.Error("backpressure metric not emitted")
	}
	close(blocking.release)
	wg.Wait()
}
