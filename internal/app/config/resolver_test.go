package config

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	domcfg "github.com/airuntime/platform/internal/domain/config"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- Test doubles ---

// fakeProvider is a scriptable ConfigurationProvider.
type fakeProvider struct {
	mu        sync.Mutex
	calls     int
	grants    int
	err       error
	display   string
	blockCh   chan struct{}
	lastGrant ports.PrincipalGrant
}

func (p *fakeProvider) Config(ctx context.Context, ec *execctx.ExecutionContext) (ports.TenantConfig, error) {
	p.mu.Lock()
	p.calls++
	block, err, display := p.blockCh, p.err, p.display
	p.mu.Unlock()

	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ports.TenantConfig{}, ctx.Err()
		}
	}
	if err != nil {
		return ports.TenantConfig{}, err
	}
	return ports.TenantConfig{TenantID: ec.Tenant().String(), DisplayName: display}, nil
}

func (p *fakeProvider) Grant(ctx context.Context, ec *execctx.ExecutionContext, subject string) (ports.PrincipalGrant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.grants++
	if p.err != nil {
		return ports.PrincipalGrant{}, p.err
	}
	return ports.PrincipalGrant{Subject: subject, Scopes: []string{"read"}}, nil
}

func (p *fakeProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *fakeProvider) setErr(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
}

func (p *fakeProvider) setDisplay(s string) {
	p.mu.Lock()
	p.display = s
	p.mu.Unlock()
}

// fakeProviderWithBehaviors returns configuration carrying a sizeable Behaviors
// payload, so the BYTE budget binds before the entry count does.
type fakeProviderWithBehaviors struct {
	behaviorValue string
}

func (p *fakeProviderWithBehaviors) Config(_ context.Context, ec *execctx.ExecutionContext) (ports.TenantConfig, error) {
	return ports.TenantConfig{
		TenantID:  ec.Tenant().String(),
		Behaviors: map[string]string{"tone": p.behaviorValue},
	}, nil
}

func (p *fakeProviderWithBehaviors) Grant(_ context.Context, _ *execctx.ExecutionContext, subject string) (ports.PrincipalGrant, error) {
	return ports.PrincipalGrant{Subject: subject}, nil
}

// movableClock advances only when a test moves it.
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

func tenantEC(t *testing.T, tenant string) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// build wires a resolver with a movable clock and generous bounds.
func build(t *testing.T, p ports.ConfigurationProvider, clk *movableClock) *Resolver {
	t.Helper()
	r, err := NewResolver(p, Config{
		MaxEntries:  16,
		L1TTLCap:    30 * time.Second,
		NegativeTTL: 5 * time.Second,
		Clock:       clk,
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newClock() *movableClock { return &movableClock{t: time.Unix(1_700_000_000, 0)} }

// --- Construction ---

func TestNewResolver_ValidatesConfig(t *testing.T) {
	p := &fakeProvider{}
	base := Config{MaxEntries: 1, L1TTLCap: time.Second, NegativeTTL: time.Second}

	if _, err := NewResolver(nil, base, obs.NewNoop()); perr.AsError(err).Code() != "CONFIG_PROVIDER_REQUIRED" {
		t.Error("a nil provider must be refused")
	}

	noEntries := base
	noEntries.MaxEntries = 0
	if _, err := NewResolver(p, noEntries, obs.NewNoop()); perr.AsError(err).Code() != "CONFIG_MAX_ENTRIES_REQUIRED" {
		t.Error("an unbounded cache must be refused")
	}

	noCap := base
	noCap.L1TTLCap = 0
	if _, err := NewResolver(p, noCap, obs.NewNoop()); perr.AsError(err).Code() != "CONFIG_L1_TTL_CAP_REQUIRED" {
		t.Error("a missing L1 TTL cap must be refused")
	}

	noNeg := base
	noNeg.NegativeTTL = 0
	if _, err := NewResolver(p, noNeg, obs.NewNoop()); perr.AsError(err).Code() != "CONFIG_NEGATIVE_TTL_REQUIRED" {
		t.Error("a missing negative TTL must be refused")
	}

	badJitter := base
	badJitter.JitterFraction = 1.0
	if _, err := NewResolver(p, badJitter, obs.NewNoop()); perr.AsError(err).Code() != "CONFIG_JITTER_FRACTION_INVALID" {
		t.Error("an out-of-range jitter fraction must be refused")
	}
}

// --- State 1: fresh ---

func TestResolve_FreshServesFromCache(t *testing.T) {
	p := &fakeProvider{display: "acme"}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")

	first, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders)
	if err != nil {
		t.Fatal(err)
	}
	if first.Config.DisplayName != "acme" || first.Freshness != FreshnessFresh {
		t.Fatalf("unexpected first resolution: %+v", first)
	}

	// A second resolution within TTL must not call the provider again.
	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 1 {
		t.Fatalf("provider called %d times; a fresh entry must serve from cache", p.callCount())
	}
}

// [ADR-0000 P14]: keys are tenant-composed, so one tenant's configuration can
// never be served to another.
func TestResolve_TenantIsolation(t *testing.T) {
	p := &fakeProvider{display: "shared"}
	r := build(t, p, newClock())

	a, err := r.Resolve(context.Background(), tenantEC(t, "tenant_a"), domcfg.ClassProviders)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Resolve(context.Background(), tenantEC(t, "tenant_b"), domcfg.ClassProviders)
	if err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 2 {
		t.Fatalf("tenant B was served tenant A's cached configuration: calls=%d", p.callCount())
	}
	if a.Config.TenantID == b.Config.TenantID {
		t.Fatal("both tenants resolved to the same configuration")
	}
}

// Classes are cached independently.
func TestResolve_ClassesCachedIndependently(t *testing.T) {
	p := &fakeProvider{}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")

	for _, c := range []domcfg.Class{domcfg.ClassProviders, domcfg.ClassPrompts} {
		if _, err := r.Resolve(context.Background(), ec, c); err != nil {
			t.Fatal(err)
		}
	}
	if p.callCount() != 2 {
		t.Fatalf("classes shared a cache entry: calls=%d", p.callCount())
	}
}

func TestResolve_UnknownClassRejected(t *testing.T) {
	r := build(t, &fakeProvider{}, newClock())
	_, err := r.Resolve(context.Background(), tenantEC(t, "t1"), "invented")
	if perr.AsError(err).Code() != "CONFIG_UNKNOWN_CLASS" {
		t.Fatalf("got %v", err)
	}
}

func TestResolve_RequiresTenant(t *testing.T) {
	r := build(t, &fakeProvider{}, newClock())
	_, err := r.Resolve(context.Background(), nil, domcfg.ClassProviders)
	if perr.AsError(err).Code() != "CONFIG_TENANT_REQUIRED" {
		t.Fatalf("got %v", err)
	}
}

// --- State 2: stale-but-serving ---

// Past TTL with the provider unreachable, an enrichment class serves the last
// known good value WITH a degradation signal ([01 §3.12.4] state 2).
func TestResolve_StaleServedWithinWindow(t *testing.T) {
	p := &fakeProvider{display: "original"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}

	// Move past the TTL (capped at 30s) and break the provider.
	clk.advance(31 * time.Second)
	p.setErr(perr.New(perr.Unavailable, "PROVIDER_DOWN"))

	got, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders)
	if err != nil {
		t.Fatalf("a value within the stale window must still be served: %v", err)
	}
	if !got.Stale() {
		t.Fatal("a stale value must be flagged stale — degradation is never silent")
	}
	if got.Config.DisplayName != "original" {
		t.Fatalf("stale value not preserved: %+v", got.Config)
	}
}

// The stale signal is emitted, not merely flagged on the value.
func TestResolve_StaleEmitsSignal(t *testing.T) {
	p := &fakeProvider{display: "x"}
	clk := newClock()
	rec, facilities := newRecordingFacilities()
	r, err := NewResolver(p, Config{
		MaxEntries: 8, L1TTLCap: 30 * time.Second, NegativeTTL: 5 * time.Second, Clock: clk,
	}, facilities)
	if err != nil {
		t.Fatal(err)
	}
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	clk.advance(31 * time.Second)
	p.setErr(perr.New(perr.Unavailable, "DOWN"))
	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}

	if !rec.hasLog("config.stale") {
		t.Error("no config.stale signal emitted ([01 §3.12.4])")
	}
	if !rec.hasMetric("config_stale_total") {
		t.Error("no config_stale_total metric emitted")
	}
}

// --- State 3: hard expiry, per class ([01 I22]) ---

// A safety class DENIES past its stale window.
func TestResolve_SafetyClassFailsClosedAtHardExpiry(t *testing.T) {
	for _, class := range []domcfg.Class{domcfg.ClassGrants, domcfg.ClassPolicy, domcfg.ClassBudgets} {
		t.Run(string(class), func(t *testing.T) {
			p := &fakeProvider{}
			clk := newClock()
			r := build(t, p, clk)
			ec := tenantEC(t, "t1")

			if _, err := r.Resolve(context.Background(), ec, class); err != nil {
				t.Fatal(err)
			}
			// Past TTL + stale window (5 min for these classes).
			clk.advance(31*time.Second + 6*time.Minute)
			p.setErr(perr.New(perr.Unavailable, "DOWN"))

			_, err := r.Resolve(context.Background(), ec, class)
			if perr.AsError(err).Code() != "CONFIG_UNAVAILABLE_FAIL_CLOSED" {
				t.Fatalf("safety class %q must deny at hard expiry, got %v", class, err)
			}
		})
	}
}

// An enrichment class DEGRADES past its stale window, with a typed error so the
// caller falls back deliberately.
func TestResolve_EnrichmentClassDegradesAtHardExpiry(t *testing.T) {
	for _, class := range []domcfg.Class{domcfg.ClassProviders, domcfg.ClassPrompts, domcfg.ClassComposition, domcfg.ClassBehaviors} {
		t.Run(string(class), func(t *testing.T) {
			p := &fakeProvider{}
			clk := newClock()
			r := build(t, p, clk)
			ec := tenantEC(t, "t1")

			if _, err := r.Resolve(context.Background(), ec, class); err != nil {
				t.Fatal(err)
			}
			clk.advance(31*time.Second + 31*time.Minute)
			p.setErr(perr.New(perr.Unavailable, "DOWN"))

			_, err := r.Resolve(context.Background(), ec, class)
			if perr.AsError(err).Code() != "CONFIG_UNAVAILABLE_DEGRADED" {
				t.Fatalf("enrichment class %q must degrade at hard expiry, got %v", class, err)
			}
		})
	}
}

// Secrets are NEVER served stale: their hard expiry coincides with their TTL, so
// a revoked credential stops working promptly.
func TestResolve_SecretsNeverServedStale(t *testing.T) {
	p := &fakeProvider{display: "credential"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassSecrets); err != nil {
		t.Fatal(err)
	}
	// One second past the TTL (capped to 30s) is already hard expiry for secrets.
	clk.advance(31 * time.Second)
	p.setErr(perr.New(perr.Unavailable, "DOWN"))

	_, err := r.Resolve(context.Background(), ec, domcfg.ClassSecrets)
	if perr.AsError(err).Code() != "CONFIG_UNAVAILABLE_FAIL_CLOSED" {
		t.Fatalf("secrets must never be served stale, got %v", err)
	}
}

// A first-ever resolution failure denies for a safety class — there is no
// last-known-good to fall back on.
func TestResolve_NoLastKnownGoodFailsClosed(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	r := build(t, p, newClock())

	_, err := r.Resolve(context.Background(), tenantEC(t, "t1"), domcfg.ClassGrants)
	if perr.AsError(err).Code() != "CONFIG_UNAVAILABLE_FAIL_CLOSED" {
		t.Fatalf("got %v", err)
	}
}

// --- Negative caching ---

// An error is cached briefly so a consumer outage does not amplify request rate
// against them ([01 §3.12.3]).
func TestResolve_NegativeCachingLimitsProviderCalls(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	for i := 0; i < 5; i++ {
		if _, err := r.Resolve(context.Background(), ec, domcfg.ClassGrants); err == nil {
			t.Fatal("expected failure")
		}
	}
	if p.callCount() != 1 {
		t.Fatalf("provider called %d times; the negative result must be cached", p.callCount())
	}
}

// A cached error must NOT outlive the provider's recovery.
func TestResolve_NegativeCacheExpires(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassGrants); err == nil {
		t.Fatal("expected failure")
	}
	// Provider recovers; past the negative TTL the resolver must retry.
	p.setErr(nil)
	p.setDisplay("recovered")
	clk.advance(6 * time.Second)

	got, err := r.Resolve(context.Background(), ec, domcfg.ClassGrants)
	if err != nil {
		t.Fatalf("resolver did not retry after the negative TTL: %v", err)
	}
	if got.Config.DisplayName != "recovered" {
		t.Fatalf("stale negative result served: %+v", got.Config)
	}
}

// --- Single flight ([01 §3.12.3] stampede control) ---

// A popular tenant's expiry must produce ONE provider call, not N.
func TestResolve_SingleFlight(t *testing.T) {
	block := make(chan struct{})
	p := &fakeProvider{display: "x", blockCh: block}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")

	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
				errs <- err
			}
		}()
	}
	// Let every goroutine reach the fetch, then release the provider.
	time.Sleep(50 * time.Millisecond)
	close(block)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if got := p.callCount(); got != 1 {
		t.Fatalf("provider called %d times under a stampede; single-flight must collapse them to 1", got)
	}
}

// A caller's own cancellation must not be pinned to another caller's in-flight
// provider call.
func TestResolve_WaiterHonoursOwnCancellation(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	p := &fakeProvider{blockCh: block}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")

	// Leader occupies the single-flight slot.
	go func() { _, _ = r.Resolve(context.Background(), ec, domcfg.ClassProviders) }()
	time.Sleep(50 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.Resolve(ctx, ec, domcfg.ClassProviders)
	if err == nil {
		t.Fatal("a cancelled waiter must not block on the leader")
	}
}

// --- Bounds ([ADR-0000 P6]) ---

func TestResolve_BoundedWithLRUEviction(t *testing.T) {
	p := &fakeProvider{}
	clk := newClock()
	r, err := NewResolver(p, Config{
		MaxEntries: 4, L1TTLCap: 30 * time.Second, NegativeTTL: 5 * time.Second, Clock: clk,
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 50; i++ {
		ec := tenantEC(t, "tenant_"+strconv.Itoa(i))
		if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
			t.Fatal(err)
		}
		if r.Len() > 4 {
			t.Fatalf("bound exceeded at %d: len=%d", i, r.Len())
		}
	}
	if r.Len() != 4 {
		t.Fatalf("final size = %d, want 4", r.Len())
	}
	// The recency list must not diverge from the entry map — a divergence would
	// be a leak the entry count alone would not reveal.
	if r.recency.len() != r.Len() {
		t.Fatalf("recency list (%d) diverged from entries (%d)", r.recency.len(), r.Len())
	}
}

// --- Jitter (deterministic) ---

// Jitter must be deterministic: a random TTL would make replay non-reproducible.
func TestJitteredTTL_DeterministicAndBounded(t *testing.T) {
	p := &fakeProvider{}
	r, err := NewResolver(p, Config{
		MaxEntries: 4, L1TTLCap: 30 * time.Second, NegativeTTL: 5 * time.Second,
		JitterFraction: 0.1, Clock: newClock(),
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	key := cacheKey{tenant: "t1", class: domcfg.ClassProviders}
	base := 60 * time.Second
	first := r.jitteredTTL(key, base)
	for i := 0; i < 100; i++ {
		if got := r.jitteredTTL(key, base); got != first {
			t.Fatalf("jitter is not deterministic: %v vs %v", got, first)
		}
	}
	// Jitter SHORTENS, never extends — an extended TTL would exceed the contract.
	if first > base {
		t.Fatalf("jitter extended the TTL: %v > %v", first, base)
	}
	if first < base-time.Duration(float64(base)*0.1) {
		t.Fatalf("jitter exceeded its fraction: %v", first)
	}

	// Different keys get different jitter, which is the point.
	other := r.jitteredTTL(cacheKey{tenant: "t2", class: domcfg.ClassProviders}, base)
	if other == first {
		t.Log("note: two keys hashed to the same jitter; acceptable but weakens spreading")
	}
}

// --- Snapshot pinning ([01 I21]) ---

// A snapshot handed to a caller must not change when the underlying
// configuration is refreshed — a mid-turn refresh must not change the model
// between two calls in the same turn.
func TestSnapshot_PinnedAgainstRefresh(t *testing.T) {
	p := &fakeProvider{display: "before"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	pinned, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders)
	if err != nil {
		t.Fatal(err)
	}

	// Configuration changes and the cache expires.
	p.setDisplay("after")
	clk.advance(31 * time.Second)
	refreshed, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders)
	if err != nil {
		t.Fatal(err)
	}

	if pinned.Config.DisplayName != "before" {
		t.Fatalf("the pinned snapshot changed underneath its holder: %q", pinned.Config.DisplayName)
	}
	if refreshed.Config.DisplayName != "after" {
		t.Fatalf("the refreshed resolution did not observe the change: %q", refreshed.Config.DisplayName)
	}
}

// --- Grants ---

func TestResolveGrant_ReturnsScopes(t *testing.T) {
	p := &fakeProvider{}
	r := build(t, p, newClock())

	grant, err := r.ResolveGrant(context.Background(), tenantEC(t, "t1"), "subject-1")
	if err != nil {
		t.Fatal(err)
	}
	if grant.Subject != "subject-1" || len(grant.Scopes) != 1 {
		t.Fatalf("unexpected grant: %+v", grant)
	}
}

// Grants are a safety class: a provider failure denies rather than degrading.
func TestResolveGrant_FailsClosed(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	r := build(t, p, newClock())

	_, err := r.ResolveGrant(context.Background(), tenantEC(t, "t1"), "subject-1")
	if perr.AsError(err).Code() != "CONFIG_UNAVAILABLE_FAIL_CLOSED" {
		t.Fatalf("a grant failure must deny, got %v", err)
	}
}

func TestResolveGrant_Validates(t *testing.T) {
	r := build(t, &fakeProvider{}, newClock())
	if _, err := r.ResolveGrant(context.Background(), tenantEC(t, "t1"), ""); perr.AsError(err).Code() != "CONFIG_SUBJECT_REQUIRED" {
		t.Error("an empty subject must be refused")
	}
	if _, err := r.ResolveGrant(context.Background(), nil, "s"); perr.AsError(err).Code() != "CONFIG_TENANT_REQUIRED" {
		t.Error("a tenantless context must be refused")
	}
}

// --- Concurrency ---

func TestResolve_Concurrent(t *testing.T) {
	p := &fakeProvider{display: "x"}
	clk := newClock()
	r := build(t, p, clk)

	classes := domcfg.Classes()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			ec := tenantEC(t, "tenant_"+strconv.Itoa(n%4))
			class := classes[n%len(classes)]
			for j := 0; j < 25; j++ {
				if _, err := r.Resolve(context.Background(), ec, class); err != nil {
					t.Error(err)
					return
				}
			}
		}(i)
	}
	wg.Wait()

	if r.Len() > 16 {
		t.Fatalf("bound violated under concurrency: %d", r.Len())
	}
	if r.recency.len() != r.Len() {
		t.Fatalf("recency list diverged under concurrency: %d vs %d", r.recency.len(), r.Len())
	}
}

// --- Cache statistics ---

func TestStats_CountsEveryOutcome(t *testing.T) {
	p := &fakeProvider{display: "x"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")
	ctx := context.Background()

	// Miss + refresh.
	if _, err := r.Resolve(ctx, ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	// Hit.
	if _, err := r.Resolve(ctx, ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	// Stale served: past TTL with the provider down.
	clk.advance(31 * time.Second)
	p.setErr(perr.New(perr.Unavailable, "DOWN"))
	if _, err := r.Resolve(ctx, ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}

	got := r.Stats()
	if got.Hits != 1 {
		t.Errorf("hits = %d, want 1", got.Hits)
	}
	if got.Misses != 2 {
		t.Errorf("misses = %d, want 2", got.Misses)
	}
	if got.Refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", got.Refreshes)
	}
	if got.StaleServed != 1 {
		t.Errorf("stale_served = %d, want 1", got.StaleServed)
	}
}

func TestStats_CountsNegativeHitsAndEvictions(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")
	ctx := context.Background()

	// First call fetches and caches the error; the next three are negative hits.
	for i := 0; i < 4; i++ {
		if _, err := r.Resolve(ctx, ec, domcfg.ClassGrants); err == nil {
			t.Fatal("expected failure")
		}
	}
	if got := r.Stats().NegativeHits; got != 3 {
		t.Errorf("negative_hits = %d, want 3", got)
	}

	// Force evictions by exceeding the entry bound.
	p.setErr(nil)
	small, err := NewResolver(&fakeProvider{}, Config{
		MaxEntries: 2, L1TTLCap: 30 * time.Second, NegativeTTL: 5 * time.Second, Clock: newClock(),
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := small.Resolve(ctx, tenantEC(t, "tenant_"+strconv.Itoa(i)), domcfg.ClassProviders); err != nil {
			t.Fatal(err)
		}
	}
	if got := small.Stats().Evictions; got != 4 {
		t.Errorf("evictions = %d, want 4", got)
	}
}

// --- Memory budget ---

// An entry COUNT is not a memory bound: the byte budget is what stops a few
// large entries from occupying unbounded memory.
func TestResolve_ByteBudgetEvicts(t *testing.T) {
	// Each config carries a large Behaviors payload.
	big := strings.Repeat("v", 500)
	p := &fakeProviderWithBehaviors{behaviorValue: big}
	r, err := NewResolver(p, Config{
		MaxEntries:  1000, // deliberately generous: the BYTE budget must bind
		MaxBytes:    2000,
		L1TTLCap:    30 * time.Second,
		NegativeTTL: 5 * time.Second,
		Clock:       newClock(),
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 40; i++ {
		ec := tenantEC(t, "tenant_"+strconv.Itoa(i))
		if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
			t.Fatal(err)
		}
		if r.Bytes() > 2000 {
			t.Fatalf("byte budget exceeded at %d: %d bytes", i, r.Bytes())
		}
	}
	if r.Len() >= 40 {
		t.Fatalf("byte budget never evicted: %d entries", r.Len())
	}
	if r.Stats().Evictions == 0 {
		t.Fatal("evictions not counted under the byte budget")
	}
}

// Byte accounting must stay exact across replacement and eviction, or the budget
// drifts and eventually stops binding.
func TestResolve_ByteAccountingStaysExact(t *testing.T) {
	p := &fakeProviderWithBehaviors{behaviorValue: "abc"}
	clk := newClock()
	r, err := NewResolver(p, Config{
		MaxEntries: 8, MaxBytes: 1 << 20, L1TTLCap: 30 * time.Second,
		NegativeTTL: 5 * time.Second, Clock: clk,
	}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	ec := tenantEC(t, "t1")

	// Repeated refresh of the SAME key must not accumulate bytes.
	for i := 0; i < 10; i++ {
		if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
			t.Fatal(err)
		}
		clk.advance(31 * time.Second)
	}
	if r.Len() != 1 {
		t.Fatalf("entries = %d, want 1", r.Len())
	}
	info, ok := r.Inspect("t1", domcfg.ClassProviders)
	if !ok {
		t.Fatal("entry missing")
	}
	if r.Bytes() != info.SizeBytes {
		t.Fatalf("byte total %d does not match the single entry's %d — accounting drifted",
			r.Bytes(), info.SizeBytes)
	}
}

func TestNewResolver_RejectsNegativeMaxBytes(t *testing.T) {
	_, err := NewResolver(&fakeProvider{}, Config{
		MaxEntries: 1, MaxBytes: -1, L1TTLCap: time.Second, NegativeTTL: time.Second,
	}, obs.NewNoop())
	if perr.AsError(err).Code() != "CONFIG_MAX_BYTES_INVALID" {
		t.Fatalf("got %v", err)
	}
}

// --- Schema version ---

// An entry cached under a different payload format must be treated as absent,
// so an incompatible future payload invalidates naturally.
func TestResolve_SchemaVersionMismatchInvalidates(t *testing.T) {
	p := &fakeProvider{display: "x"}
	r := build(t, p, newClock())
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 1 {
		t.Fatalf("calls = %d", p.callCount())
	}

	// Simulate an entry written by a previous format version.
	r.mu.Lock()
	for _, e := range r.entries {
		e.schemaVersion = SchemaVersion - 1
	}
	r.mu.Unlock()

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	if p.callCount() != 2 {
		t.Fatal("a superseded entry was served instead of being re-fetched")
	}
}

// A superseded entry is not a usable last-known-good either.
func TestResolve_SchemaMismatchNotServedStale(t *testing.T) {
	p := &fakeProvider{display: "x"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	for _, e := range r.entries {
		e.schemaVersion = SchemaVersion - 1
	}
	r.mu.Unlock()

	clk.advance(31 * time.Second)
	p.setErr(perr.New(perr.Unavailable, "DOWN"))

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err == nil {
		t.Fatal("a superseded entry must not be served as last-known-good")
	}
}

// --- Debug inspection ---

func TestInspect_ReportsFreshnessWithoutValues(t *testing.T) {
	p := &fakeProvider{display: "sensitive-value"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	info, ok := r.Inspect("t1", domcfg.ClassProviders)
	if !ok {
		t.Fatal("expected metadata")
	}
	if info.Class != domcfg.ClassProviders {
		t.Errorf("class = %q", info.Class)
	}
	if info.SchemaVersion != SchemaVersion {
		t.Errorf("schema version = %d", info.SchemaVersion)
	}
	if !info.ResolvedAt.Equal(clk.Now()) {
		t.Errorf("resolved_at = %v", info.ResolvedAt)
	}
	if !info.FreshUntil.After(info.ResolvedAt) {
		t.Error("fresh_until must be after resolved_at")
	}
	// Providers has a 30-minute stale window, so hard expiry is well past
	// freshness.
	if !info.HardExpiry.After(info.FreshUntil) {
		t.Error("hard_expiry must be after fresh_until")
	}
	if info.Negative {
		t.Error("a successful resolution is not a negative entry")
	}
}

func TestInspect_NegativeEntryFlagged(t *testing.T) {
	p := &fakeProvider{err: perr.New(perr.Unavailable, "DOWN")}
	r := build(t, p, newClock())

	if _, err := r.Resolve(context.Background(), tenantEC(t, "t1"), domcfg.ClassGrants); err == nil {
		t.Fatal("expected failure")
	}
	info, ok := r.Inspect("t1", domcfg.ClassGrants)
	if !ok {
		t.Fatal("expected metadata for the negative entry")
	}
	if !info.Negative {
		t.Fatal("a cached error must be flagged negative")
	}
}

func TestInspect_AbsentKey(t *testing.T) {
	r := build(t, &fakeProvider{}, newClock())
	if _, ok := r.Inspect("nobody", domcfg.ClassProviders); ok {
		t.Fatal("reported metadata for an absent key")
	}
}

// --- Stress: last-known-good survives contention ---

// Under heavy concurrent load with the provider flapping between failure and
// recovery, a last-known-good value must NEVER be lost: an enrichment class must
// keep resolving (fresh or stale) for the whole run. This is the property the
// storeLocked bug broke, and it is the one worth stressing.
func TestResolve_LastKnownGoodSurvivesFlappingProvider(t *testing.T) {
	p := &fakeProvider{display: "good"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")
	ctx := context.Background()

	// Seed a known-good value.
	if _, err := r.Resolve(ctx, ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}

	// The provider is DOWN for the whole contended phase, and the clock is already
	// past the TTL. Both are established BEFORE any worker starts, so every
	// resolution in the phase must take the stale path — there is no race in which
	// workers finish before the failure window opens. That determinism is what
	// makes this a real guard rather than a timing coincidence.
	p.setErr(perr.New(perr.Unavailable, "DOWN"))
	clk.advance(31 * time.Second)

	var failures int64
	var mu sync.Mutex
	var wg sync.WaitGroup

	// A clock-advancing goroutine keeps entries aging through the stale window
	// (but never past the 30-minute hard expiry) while workers contend.
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			clk.advance(10 * time.Millisecond)
		}
	}()

	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				// Recover the provider periodically so refreshes interleave with
				// failures — the interleaving is what stresses the store path.
				if worker == 0 && j%10 == 0 {
					p.setErr(nil)
				} else if worker == 0 && j%10 == 5 {
					p.setErr(perr.New(perr.Unavailable, "DOWN"))
				}
				if _, err := r.Resolve(ctx, ec, domcfg.ClassProviders); err != nil {
					mu.Lock()
					failures++
					mu.Unlock()
				}
			}
		}(i)
	}

	// Workers are bounded by their own loops; wait for them, then stop the clock.
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	close(stop)
	<-done

	mu.Lock()
	defer mu.Unlock()
	if failures > 0 {
		t.Fatalf("%d resolutions failed; a last-known-good value must always be servable "+
			"within the stale window, even while the provider flaps", failures)
	}
}

// --- Clock discipline ---

// Every time read must come from the injected clock ([ADR-0000 P9]): with a
// frozen clock, nothing may appear to age. A stray time.Now() would make expiry
// advance despite the clock standing still.
func TestResolver_UsesOnlyInjectedClock(t *testing.T) {
	p := &fakeProvider{display: "x"}
	clk := newClock()
	r := build(t, p, clk)
	ec := tenantEC(t, "t1")

	if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
		t.Fatal(err)
	}
	before, _ := r.Inspect("t1", domcfg.ClassProviders)

	// Real time passes; the injected clock does not move.
	time.Sleep(20 * time.Millisecond)

	for i := 0; i < 50; i++ {
		if _, err := r.Resolve(context.Background(), ec, domcfg.ClassProviders); err != nil {
			t.Fatal(err)
		}
	}
	if p.callCount() != 1 {
		t.Fatalf("provider called %d times with a frozen clock; something read wall time", p.callCount())
	}
	after, _ := r.Inspect("t1", domcfg.ClassProviders)
	if !after.ResolvedAt.Equal(before.ResolvedAt) || !after.FreshUntil.Equal(before.FreshUntil) {
		t.Fatal("entry timings moved while the injected clock stood still")
	}
}

// --- Observability hygiene ---

// Configuration values may contain credentials, so no configuration VALUE may
// reach a log field or metric label ([01 I20]).
func TestResolve_NeverLogsConfigurationValues(t *testing.T) {
	const secretish = "super-secret-display-name"
	p := &fakeProvider{display: secretish}
	rec, facilities := newRecordingFacilities()
	r, err := NewResolver(p, Config{
		MaxEntries: 8, L1TTLCap: 30 * time.Second, NegativeTTL: 5 * time.Second, Clock: newClock(),
	}, facilities)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), tenantEC(t, "t1"), domcfg.ClassSecrets); err != nil {
		t.Fatal(err)
	}

	for _, v := range rec.fieldValues() {
		if v == secretish {
			t.Fatal("a configuration value reached observability output")
		}
	}
}
