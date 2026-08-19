package cache

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// movableClock is a test clock whose time advances only when a test moves it,
// so expiry is exercised without sleeping.
type movableClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *movableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *movableClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func testEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func resp(text string) model.CompleteResponse {
	return model.CompleteResponse{Content: []model.ContentPart{model.TextPart(text)}}
}

// --- Construction: bounds are mandatory ---

func TestNew_RequiresBounds(t *testing.T) {
	if _, err := New(Config{MaxEntries: 10}); perr.AsError(err).Code() != "CACHE_TTL_REQUIRED" {
		t.Fatalf("a cache without a TTL must be refused, got %v", err)
	}
	if _, err := New(Config{TTL: time.Minute}); perr.AsError(err).Code() != "CACHE_MAX_ENTRIES_REQUIRED" {
		t.Fatalf("an unbounded cache must be refused, got %v", err)
	}
	if _, err := New(Config{TTL: time.Minute, MaxEntries: 1}); err != nil {
		t.Fatal(err)
	}
}

// --- Store and retrieve ---

func TestPutGet_RoundTrip(t *testing.T) {
	c, err := New(Config{TTL: time.Minute, MaxEntries: 4})
	if err != nil {
		t.Fatal(err)
	}
	ctx, ec := context.Background(), testEC(t)

	if err := c.Put(ctx, ec, "k1", resp("value")); err != nil {
		t.Fatal(err)
	}
	got, found, err := c.Get(ctx, ec, "k1")
	if err != nil || !found {
		t.Fatalf("expected a hit, got found=%v err=%v", found, err)
	}
	if len(got.Content) != 1 || got.Content[0].Text != "value" {
		t.Fatalf("round-trip corrupted the response: %+v", got)
	}
}

func TestGet_MissIsNotAnError(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4})
	_, found, err := c.Get(context.Background(), testEC(t), "absent")
	if err != nil {
		t.Fatalf("a miss must not be an error: %v", err)
	}
	if found {
		t.Fatal("found an entry that was never stored")
	}
}

func TestPut_ReplacesExistingKey(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "k", resp("first"))
	_ = c.Put(ctx, ec, "k", resp("second"))

	got, found, _ := c.Get(ctx, ec, "k")
	if !found || got.Content[0].Text != "second" {
		t.Fatalf("replacement failed: found=%v %+v", found, got)
	}
	if c.Len() != 1 {
		t.Fatalf("replacement leaked an entry: len=%d", c.Len())
	}
}

// --- Expiry ---

func TestGet_ExpiredEntryIsAMiss(t *testing.T) {
	clk := &movableClock{t: time.Unix(1_700_000_000, 0)}
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, Clock: clk})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "k", resp("v"))
	if _, found, _ := c.Get(ctx, ec, "k"); !found {
		t.Fatal("entry should be live before the TTL elapses")
	}

	clk.advance(time.Minute) // exactly at expiry: no longer before expiresAt
	if _, found, _ := c.Get(ctx, ec, "k"); found {
		t.Fatal("an entry at its expiry instant must not be served")
	}
	// The expired entry is reclaimed, not merely hidden.
	if c.Len() != 0 {
		t.Fatalf("expired entry was not reclaimed: len=%d", c.Len())
	}
}

func TestGet_LiveJustBeforeExpiry(t *testing.T) {
	clk := &movableClock{t: time.Unix(1_700_000_000, 0)}
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, Clock: clk})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "k", resp("v"))
	clk.advance(time.Minute - time.Nanosecond)
	if _, found, _ := c.Get(ctx, ec, "k"); !found {
		t.Fatal("entry expired one nanosecond early")
	}
}

// --- Bounds and eviction ---

func TestPut_EvictsLeastRecentlyUsed(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 2})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "a", resp("a"))
	_ = c.Put(ctx, ec, "b", resp("b"))
	// Touch "a" so "b" becomes the least recently used.
	if _, found, _ := c.Get(ctx, ec, "a"); !found {
		t.Fatal("a should be present")
	}
	_ = c.Put(ctx, ec, "c", resp("c"))

	if c.Len() != 2 {
		t.Fatalf("cache exceeded its bound: len=%d", c.Len())
	}
	if _, found, _ := c.Get(ctx, ec, "b"); found {
		t.Fatal("least-recently-used entry was not evicted")
	}
	if _, found, _ := c.Get(ctx, ec, "a"); !found {
		t.Fatal("recently-used entry was evicted instead")
	}
	if _, found, _ := c.Get(ctx, ec, "c"); !found {
		t.Fatal("newest entry missing")
	}
}

// The size bound holds under sustained writes — the property that makes the
// cache safe to run indefinitely ([ADR-0000 P6]).
func TestPut_BoundHoldsUnderManyWrites(t *testing.T) {
	const maxEntries = 8
	c, _ := New(Config{TTL: time.Hour, MaxEntries: maxEntries})
	ctx, ec := context.Background(), testEC(t)

	for i := 0; i < 1000; i++ {
		if err := c.Put(ctx, ec, strconv.Itoa(i), resp("v")); err != nil {
			t.Fatal(err)
		}
		if c.Len() > maxEntries {
			t.Fatalf("bound exceeded at write %d: len=%d", i, c.Len())
		}
	}
	if c.Len() != maxEntries {
		t.Fatalf("final size = %d, want %d", c.Len(), maxEntries)
	}
}

// --- Per-entry size cap ---

// countingMetrics records lifecycle callbacks.
type countingMetrics struct {
	mu                                      sync.Mutex
	stored, evicted, expired, rejectedCount int
}

func (m *countingMetrics) Stored()   { m.mu.Lock(); m.stored++; m.mu.Unlock() }
func (m *countingMetrics) Evicted()  { m.mu.Lock(); m.evicted++; m.mu.Unlock() }
func (m *countingMetrics) Expired()  { m.mu.Lock(); m.expired++; m.mu.Unlock() }
func (m *countingMetrics) Rejected() { m.mu.Lock(); m.rejectedCount++; m.mu.Unlock() }

func (m *countingMetrics) counts() (int, int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stored, m.evicted, m.expired, m.rejectedCount
}

// bigResp builds a response whose payload is n bytes of text.
func bigResp(n int) model.CompleteResponse {
	return model.CompleteResponse{Content: []model.ContentPart{model.TextPart(strings.Repeat("x", n))}}
}

func TestPut_RejectsOversizedEntry(t *testing.T) {
	m := &countingMetrics{}
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, MaxEntrySizeBytes: 100, Metrics: m})
	ctx, ec := context.Background(), testEC(t)

	if err := c.Put(ctx, ec, "big", bigResp(101)); err != nil {
		t.Fatalf("rejecting an oversized entry must not be an error: %v", err)
	}
	if _, found, _ := c.Get(ctx, ec, "big"); found {
		t.Fatal("an oversized response was stored")
	}
	if _, _, _, rejected := m.counts(); rejected != 1 {
		t.Fatalf("rejection not counted: %d", rejected)
	}
}

func TestPut_AcceptsEntryAtExactCap(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, MaxEntrySizeBytes: 100})
	ctx, ec := context.Background(), testEC(t)

	if err := c.Put(ctx, ec, "exact", bigResp(100)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := c.Get(ctx, ec, "exact"); !found {
		t.Fatal("an entry exactly at the cap must be stored")
	}
}

// An oversized response must not leave an older, smaller entry in place: that
// stale entry would be served in preference to the response just produced.
func TestPut_OversizedRemovesStaleEntry(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, MaxEntrySizeBytes: 100})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "k", bigResp(10))
	_ = c.Put(ctx, ec, "k", bigResp(500))

	if _, found, _ := c.Get(ctx, ec, "k"); found {
		t.Fatal("a stale smaller entry survived an oversized replacement")
	}
}

func TestNew_RejectsNegativeEntrySize(t *testing.T) {
	if _, err := New(Config{TTL: time.Minute, MaxEntries: 1, MaxEntrySizeBytes: -1}); perr.AsError(err).Code() != "CACHE_MAX_ENTRY_SIZE_INVALID" {
		t.Fatalf("expected size validation, got %v", err)
	}
}

// Zero means no per-entry cap.
func TestPut_ZeroCapMeansUnlimitedEntrySize(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4})
	ctx, ec := context.Background(), testEC(t)
	if err := c.Put(ctx, ec, "k", bigResp(1_000_000)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := c.Get(ctx, ec, "k"); !found {
		t.Fatal("with no per-entry cap, any size must be stored")
	}
}

// --- Entry metadata ---

func TestInspect_ReportsMetadata(t *testing.T) {
	clk := &movableClock{t: time.Unix(1_700_000_000, 0)}
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4, Clock: clk, KeyVersion: "v1"})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "k", bigResp(42))

	info, ok := c.Inspect("k")
	if !ok {
		t.Fatal("expected metadata for a stored entry")
	}
	if info.KeyVersion != "v1" {
		t.Fatalf("key version = %q, want v1", info.KeyVersion)
	}
	if !info.CreatedAt.Equal(clk.Now()) {
		t.Fatalf("created_at = %v, want %v", info.CreatedAt, clk.Now())
	}
	if !info.ExpiresAt.Equal(clk.Now().Add(time.Minute)) {
		t.Fatalf("expires_at = %v", info.ExpiresAt)
	}
	if info.SizeBytes != 42 {
		t.Fatalf("size = %d, want 42", info.SizeBytes)
	}
}

func TestInspect_AbsentKey(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 4})
	if _, ok := c.Inspect("nope"); ok {
		t.Fatal("reported metadata for an absent key")
	}
}

// --- Lifecycle metrics ---

func TestMetrics_StoreEvictExpire(t *testing.T) {
	clk := &movableClock{t: time.Unix(1_700_000_000, 0)}
	m := &countingMetrics{}
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 1, Clock: clk, Metrics: m})
	ctx, ec := context.Background(), testEC(t)

	_ = c.Put(ctx, ec, "a", bigResp(1))
	_ = c.Put(ctx, ec, "b", bigResp(1)) // evicts "a"

	stored, evicted, _, _ := m.counts()
	if stored != 2 || evicted != 1 {
		t.Fatalf("stored=%d evicted=%d, want 2/1", stored, evicted)
	}

	clk.advance(time.Minute)
	if _, found, _ := c.Get(ctx, ec, "b"); found {
		t.Fatal("expected expiry")
	}
	if _, _, expired, _ := m.counts(); expired != 1 {
		t.Fatalf("expiry not counted: %d", expired)
	}
}

// A nil Metrics must be inert, not a panic.
func TestMetrics_NilIsInert(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 1})
	ctx, ec := context.Background(), testEC(t)
	_ = c.Put(ctx, ec, "a", bigResp(1))
	_ = c.Put(ctx, ec, "b", bigResp(1))
	if _, _, err := c.Get(ctx, ec, "b"); err != nil {
		t.Fatal(err)
	}
}

// NewObsMetrics with no meter must yield a genuinely nil interface — a typed
// nil pointer would pass the cache's nil check and panic on first report.
func TestNewObsMetrics_NilMeterIsUntypedNil(t *testing.T) {
	if m := NewObsMetrics(nil, "exact"); m != nil {
		t.Fatal("NewObsMetrics(nil) must return an untyped nil interface")
	}
	c, err := New(Config{TTL: time.Minute, MaxEntries: 1, Metrics: NewObsMetrics(nil, "exact")})
	if err != nil {
		t.Fatal(err)
	}
	// Must not panic.
	if err := c.Put(context.Background(), testEC(t), "k", bigResp(1)); err != nil {
		t.Fatal(err)
	}
}

// --- Concurrency ---

func TestCache_ConcurrentAccess(t *testing.T) {
	c, _ := New(Config{TTL: time.Minute, MaxEntries: 16})
	ctx, ec := context.Background(), testEC(t)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key := strconv.Itoa(n % 8)
			for j := 0; j < 50; j++ {
				if err := c.Put(ctx, ec, key, resp("v")); err != nil {
					t.Error(err)
					return
				}
				if _, _, err := c.Get(ctx, ec, key); err != nil {
					t.Error(err)
					return
				}
			}
		}(i)
	}
	wg.Wait()

	if c.Len() > 16 {
		t.Fatalf("bound violated under concurrency: len=%d", c.Len())
	}
}

// Concurrent expiry and access must not race or double-remove.
func TestCache_ConcurrentExpiry(t *testing.T) {
	clk := &movableClock{t: time.Unix(1_700_000_000, 0)}
	c, _ := New(Config{TTL: time.Millisecond, MaxEntries: 16, Clock: clk})
	ctx, ec := context.Background(), testEC(t)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key := strconv.Itoa(n % 4)
			for j := 0; j < 50; j++ {
				_ = c.Put(ctx, ec, key, resp("v"))
				clk.advance(time.Microsecond)
				_, _, _ = c.Get(ctx, ec, key)
			}
		}(i)
	}
	wg.Wait()
}
