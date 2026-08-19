// Package cache is the in-process implementation of the gateway's exact-tier
// response cache port ([03 §3.1] L4, [14 §3.11]).
//
// It is a BOUNDED store: both a per-entry time-to-live and a maximum entry
// count are required at construction ([ADR-0000 P6] "everything bounded" —
// [14 §2] lists cache size explicitly). An unbounded cache is a memory leak
// that presents as a slow crash under exactly the traffic it was added to help.
//
// The key is composed by the gateway and is opaque here ([14 I9] is enforced
// there, in one place). This store therefore performs NO tenant reasoning of its
// own: it neither parses the key nor partitions by ec.Tenant(). That is
// deliberate — a second, independent tenant-scoping mechanism could disagree
// with the composed key, and two disagreeing isolation rules are worse than one.
package cache

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/clock"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Config is the cache's DEPLOYMENT configuration ([ADR-0000 P19]: bounds are
// deployment reference data, never tenant configuration). Every bound is
// injected by the composition root — nothing here is hardcoded in the adapter,
// so an operator tunes the cache without a code change.
//
// TTL and MaxEntries are required; there is no default that silently makes the
// cache unbounded.
type Config struct {
	// TTL is how long an entry remains servable after it is written.
	TTL time.Duration
	// MaxEntries caps the number of live entries. On overflow the
	// least-recently-used entry is evicted.
	MaxEntries int
	// MaxEntrySizeBytes caps the approximate size of a SINGLE cached response.
	// A response larger than this is not stored: without the cap, one oversized
	// response could occupy the memory of many ordinary ones, so the entry bound
	// alone would not bound memory. Zero means no per-entry cap.
	MaxEntrySizeBytes int
	// Clock is the time source; nil uses the system clock. Injected so expiry is
	// testable without sleeping ([ADR-0000 P9]).
	Clock clock.Clock
	// Metrics optionally receives cache lifecycle counts. Nil disables them.
	Metrics Metrics
	// KeyVersion labels entries with the cache-key format they were written
	// under. It is INJECTED rather than referenced from the gateway: the key
	// format is the gateway's concern ([14 §3.11] assigns key composition there),
	// and this adapter must not import the application layer ([03 §9.1]). The
	// composition root passes gateway.CacheKeyVersion, binding the two in the one
	// place that legitimately knows both. Empty is permitted; it records only that
	// the writer declared no version.
	KeyVersion string
}

// Metrics receives the cache's internal lifecycle events — the ones the gateway
// cannot observe from outside, because they happen inside the store. Stores and
// evictions in particular are invisible at the port. Implementations must be
// safe for concurrent use.
type Metrics interface {
	// Stored is called when an entry is written.
	Stored()
	// Evicted is called when an entry is removed to honour the size bound.
	Evicted()
	// Expired is called when an entry is reclaimed because its TTL elapsed.
	Expired()
	// Rejected is called when an entry is not stored because it exceeds the
	// per-entry size cap.
	Rejected()
}

// entry is one cached response together with its lightweight metadata. The
// metadata is carried so an entry is self-describing: its key version records
// the format it was written under, and its timestamps make its lifecycle
// inspectable without inferring it from the store's structure. This is what
// makes a future format or eviction-policy change tractable — an entry can be
// reasoned about on its own terms.
type entry struct {
	key string
	// keyVersion is the cache-key format this entry was written under.
	keyVersion string
	resp       model.CompleteResponse
	createdAt  time.Time
	expiresAt  time.Time
	// sizeBytes is the approximate stored size, retained so accounting does not
	// have to recompute it on eviction.
	sizeBytes int
	// elem is this entry's node in the recency list, so eviction is O(1).
	elem *list.Element
}

// Cache is a bounded, TTL-expiring, LRU-evicting response cache. Safe for
// concurrent use.
type Cache struct {
	ttl          time.Duration
	maxSize      int
	maxEntrySize int
	keyVersion   string
	clk          clock.Clock
	metrics      Metrics

	mu sync.Mutex
	// entries and recency are maintained together under mu; recency's front is
	// the most recently used.
	entries map[string]*entry
	recency *list.List
}

// compile-time proof the adapter satisfies the port.
var _ ports.ResponseCache = (*Cache)(nil)

// New constructs the cache. It fails closed on an unbounded configuration
// rather than substituting a default, so a misconfiguration is a startup error
// and never a silent memory leak.
func New(cfg Config) (*Cache, error) {
	if cfg.TTL <= 0 {
		return nil, perr.New(perr.Invalid, "CACHE_TTL_REQUIRED")
	}
	if cfg.MaxEntries <= 0 {
		return nil, perr.New(perr.Invalid, "CACHE_MAX_ENTRIES_REQUIRED")
	}
	if cfg.MaxEntrySizeBytes < 0 {
		return nil, perr.New(perr.Invalid, "CACHE_MAX_ENTRY_SIZE_INVALID")
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.System{}
	}
	return &Cache{
		ttl:          cfg.TTL,
		maxSize:      cfg.MaxEntries,
		maxEntrySize: cfg.MaxEntrySizeBytes,
		keyVersion:   cfg.KeyVersion,
		clk:          clk,
		metrics:      cfg.Metrics,
		entries:      make(map[string]*entry, cfg.MaxEntries),
		recency:      list.New(),
	}, nil
}

// responseSize approximates a response's memory footprint from its payload
// bytes. It counts the variable-length content — text, media, structured, and
// tool payloads — and ignores fixed-size scalar fields, which are bounded and
// identical for every entry. An approximation is the right instrument here: the
// cap exists to reject the pathological entry, not to account for memory
// precisely, and an exact figure is not obtainable without reflection.
func responseSize(resp model.CompleteResponse) int {
	total := 0
	for _, p := range resp.Content {
		total += partSize(p)
	}
	return total
}

func partSize(p model.ContentPart) int {
	total := len(p.Text) + len(p.Reasoning) + len(p.Structured)
	if p.Media != nil {
		total += len(p.Media.Data) + len(p.Media.URI) + len(p.Media.MIMEType)
	}
	if p.ToolCall != nil {
		total += len(p.ToolCall.ID) + len(p.ToolCall.Name) + len(p.ToolCall.Arguments)
	}
	if p.ToolResult != nil {
		total += len(p.ToolResult.CallID)
		for _, c := range p.ToolResult.Content {
			total += partSize(c)
		}
	}
	return total
}

// Get returns a live entry for key. An expired entry is removed and reported as
// a miss, so expiry is indistinguishable from absence to the caller.
func (c *Cache) Get(ctx context.Context, ec *execctx.ExecutionContext, key string) (model.CompleteResponse, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[key]
	if !ok {
		return model.CompleteResponse{}, false, nil
	}
	if !c.clk.Now().Before(e.expiresAt) {
		c.removeLocked(e)
		c.report(func(m Metrics) { m.Expired() })
		return model.CompleteResponse{}, false, nil
	}
	c.recency.MoveToFront(e.elem)
	return e.resp, true, nil
}

// Put stores resp under key, replacing any existing entry and evicting the
// least-recently-used entries until the size bound holds.
func (c *Cache) Put(ctx context.Context, ec *execctx.ExecutionContext, key string, resp model.CompleteResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Reject an oversized response rather than storing it. Not an error: the
	// caller already holds a valid response, and refusing to memoize it is a
	// capacity decision, not a failure ([14 §3.11] — a cache is an optimization).
	size := responseSize(resp)
	if c.maxEntrySize > 0 && size > c.maxEntrySize {
		// Any previously-stored entry for this key is now stale with respect to the
		// response just produced, so it must not survive as a smaller impostor.
		if existing, ok := c.entries[key]; ok {
			c.removeLocked(existing)
		}
		c.report(func(m Metrics) { m.Rejected() })
		return nil
	}

	if existing, ok := c.entries[key]; ok {
		c.removeLocked(existing)
	}
	now := c.clk.Now()
	e := &entry{
		key:        key,
		keyVersion: c.keyVersion,
		resp:       resp,
		createdAt:  now,
		expiresAt:  now.Add(c.ttl),
		sizeBytes:  size,
	}
	e.elem = c.recency.PushFront(e)
	c.entries[key] = e
	c.report(func(m Metrics) { m.Stored() })

	// Evict from the back (least recently used) until within bounds. A loop, not
	// a single eviction, so a reduced bound is honoured immediately.
	for len(c.entries) > c.maxSize {
		oldest := c.recency.Back()
		if oldest == nil {
			break
		}
		c.removeLocked(oldest.Value.(*entry))
		c.report(func(m Metrics) { m.Evicted() })
	}
	return nil
}

// report invokes a metrics callback when metrics are configured. The callback
// runs while the caller holds mu, so an implementation must not call back into
// the cache — stated here because the alternative (releasing the lock to
// report) would let counts drift from the state they describe.
func (c *Cache) report(fn func(Metrics)) {
	if c.metrics == nil {
		return
	}
	fn(c.metrics)
}

// Len reports the number of entries currently held, including any that have
// expired but not yet been reclaimed. It exists so the size bound — the
// property that makes this cache safe to run indefinitely — is directly
// assertable; without it the bound could only be inferred from behaviour.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// EntryInfo is an entry's metadata, without its response payload. Returning
// metadata separately from content means an operator or test can inspect what
// the cache holds — and under which key format — without handling cached
// response bodies.
type EntryInfo struct {
	KeyVersion string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	SizeBytes  int
}

// Inspect returns the metadata for a key without disturbing recency and without
// returning the payload. It reports entries that have expired but not yet been
// reclaimed, so it describes what is actually resident rather than what is
// servable — the distinction that matters when reasoning about memory.
func (c *Cache) Inspect(key string) (EntryInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return EntryInfo{}, false
	}
	return EntryInfo{
		KeyVersion: e.keyVersion,
		CreatedAt:  e.createdAt,
		ExpiresAt:  e.expiresAt,
		SizeBytes:  e.sizeBytes,
	}, true
}

// removeLocked drops an entry from both structures. The caller holds mu.
func (c *Cache) removeLocked(e *entry) {
	c.recency.Remove(e.elem)
	delete(c.entries, e.key)
}
