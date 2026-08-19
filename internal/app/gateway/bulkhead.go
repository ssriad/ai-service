package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// BulkheadPolicy bounds concurrency PER DEPLOYMENT ([14 §3.18] "Separate pools
// per deployment; one provider's slowness cannot exhaust another's capacity").
//
// The property being bought is isolation, and it only exists if the limit is
// per-deployment. A single global concurrency limit would let one slow provider
// occupy every slot, which is exactly the failure this prevents: requests to a
// healthy deployment would queue behind requests to a sick one.
//
// This is DEPLOYMENT configuration ([01 §3.12.5]). The zero value DISABLES the
// bulkhead, preserving prior increments' behavior for existing callers.
type BulkheadPolicy struct {
	// Enabled turns per-deployment concurrency limiting on.
	Enabled bool

	// MaxConcurrent is the number of simultaneous in-flight requests permitted
	// per deployment.
	MaxConcurrent int

	// MaxQueueDepth is the number of requests that may WAIT for a slot
	// ([14 §3.18] "Bounded queues"). Zero means no queueing: a request that
	// cannot get a slot immediately is rejected. The queue is bounded because an
	// unbounded one converts a throughput problem into a memory problem and
	// defers the rejection until after the caller's deadline has passed — at
	// which point the work is wasted rather than shed.
	MaxQueueDepth int

	// AcquireTimeout bounds how long a queued request waits for a slot. It never
	// EXTENDS the caller's deadline ([14 §3.18] "Timeouts: derived from the
	// caller's remaining deadline; never extended") — the effective wait is the
	// sooner of this and the caller's remaining deadline.
	AcquireTimeout time.Duration
}

// DefaultBulkheadPolicy is the composition-root default.
func DefaultBulkheadPolicy() BulkheadPolicy {
	return BulkheadPolicy{
		Enabled:        true,
		MaxConcurrent:  64,
		MaxQueueDepth:  128,
		AcquireTimeout: 5 * time.Second,
	}
}

// validate rejects nonsensical bounds rather than silently correcting them.
func (p BulkheadPolicy) validate() error {
	if !p.Enabled {
		return nil
	}
	if p.MaxConcurrent <= 0 {
		return perr.New(perr.Invalid, "BULKHEAD_MAX_CONCURRENT_INVALID")
	}
	if p.MaxQueueDepth < 0 {
		return perr.New(perr.Invalid, "BULKHEAD_MAX_QUEUE_DEPTH_INVALID")
	}
	if p.AcquireTimeout < 0 {
		return perr.New(perr.Invalid, "BULKHEAD_ACQUIRE_TIMEOUT_INVALID")
	}
	return nil
}

// bulkhead is one deployment's concurrency pool: a buffered channel used as a
// counting semaphore, plus a bounded waiter count.
//
// The waiter count is tracked separately from the semaphore because "queue full"
// and "no slot free" are different rejections: the first sheds load immediately
// (the correct response to saturation), while the second is the normal case that
// waits.
type bulkhead struct {
	slots chan struct{}

	mu      sync.Mutex
	waiting int
}

func newBulkhead(maxConcurrent int) *bulkhead {
	return &bulkhead{slots: make(chan struct{}, maxConcurrent)}
}

// bulkheadRegistry holds one pool per deployment. Pools are created lazily and
// never removed; the deployment set is bounded by the catalog.
type bulkheadRegistry struct {
	policy BulkheadPolicy

	mu   sync.Mutex
	pool map[model.DeploymentID]*bulkhead
}

func newBulkheadRegistry(policy BulkheadPolicy) *bulkheadRegistry {
	return &bulkheadRegistry{
		policy: policy,
		pool:   make(map[model.DeploymentID]*bulkhead),
	}
}

func (r *bulkheadRegistry) get(dep model.DeploymentID) *bulkhead {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.pool[dep]
	if !ok {
		b = newBulkhead(r.policy.MaxConcurrent)
		r.pool[dep] = b
	}
	return b
}

// acquire takes a concurrency slot for the deployment, returning a release
// function. It returns a typed Overloaded error when the bounded queue is full
// or the wait times out — backpressure surfaced as a REJECTION rather than an
// unbounded wait ([14 §3.18]).
//
// The wait is bounded by the sooner of AcquireTimeout and the caller's remaining
// deadline: a timeout that outlived the caller's deadline would hold a slot for
// work whose result can no longer be delivered.
func (r *bulkheadRegistry) acquire(ctx context.Context, dep model.DeploymentID) (func(), error) {
	if !r.policy.Enabled {
		return func() {}, nil
	}
	b := r.get(dep)

	// Fast path: a slot is free right now, no queueing and no timer.
	select {
	case b.slots <- struct{}{}:
		return func() { <-b.slots }, nil
	default:
	}

	// Shed load when the bounded queue is already full ([14 §3.18]).
	b.mu.Lock()
	if b.waiting >= r.policy.MaxQueueDepth {
		b.mu.Unlock()
		return nil, overloaded("BULKHEAD_QUEUE_FULL", r.policy.AcquireTimeout)
	}
	b.waiting++
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		b.waiting--
		b.mu.Unlock()
	}()

	// The acquire timeout NEVER extends the caller's deadline: deriving the wait
	// from ctx means an already-expired caller is rejected immediately.
	waitCtx, cancel := context.WithTimeout(ctx, r.policy.AcquireTimeout)
	defer cancel()

	select {
	case b.slots <- struct{}{}:
		return func() { <-b.slots }, nil
	case <-waitCtx.Done():
		// Distinguish the caller giving up from the platform shedding load: the
		// first is the caller's deadline, the second is our capacity decision.
		if ctx.Err() != nil {
			return nil, perr.New(perr.DeadlineExceeded, "BULKHEAD_CALLER_DEADLINE_EXCEEDED")
		}
		return nil, overloaded("BULKHEAD_ACQUIRE_TIMEOUT", r.policy.AcquireTimeout)
	}
}

// overloaded builds the typed backpressure error carrying a RETRY-AFTER hint
// ([14 §3.18] "rejection with retry-after").
//
// The hint is Public: it tells a caller when to come back, which is actionable
// and discloses nothing about the tenant, the provider, or platform internals.
// The retry-after is the acquire timeout — the timescale on which contention for
// this pool actually resolves.
func overloaded(code string, retryAfter time.Duration) error {
	return perr.New(perr.Overloaded, code,
		perr.P("retry_after_ms", itoa(int(retryAfter.Milliseconds()))))
}

// inFlight reports the current in-flight count for a deployment. Used by tests
// and health reporting; it never blocks and never changes state.
func (r *bulkheadRegistry) inFlight(dep model.DeploymentID) int {
	if !r.policy.Enabled {
		return 0
	}
	return len(r.get(dep).slots)
}

// queued reports how many requests are waiting for a slot — the bounded queue's
// current depth ([14 §3.18]). Never blocks and never changes state.
func (r *bulkheadRegistry) queued(dep model.DeploymentID) int {
	if !r.policy.Enabled {
		return 0
	}
	b := r.get(dep)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}
