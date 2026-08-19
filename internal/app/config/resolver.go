// Package config is the configuration resolution layer ([01 §3.12]).
//
// The runtime is configuration-driven and configuration-STATELESS ([ADR-0000
// P19]): every per-tenant setting is pulled from the consuming application
// through the ConfigurationProvider port and held in a bounded cache. Nothing
// here is ever persisted ([01 I17]) — flushing the cache must cost latency and
// nothing else.
//
// This package owns the caching, staleness, and failure contract of [01 §3.12.3]
// and [01 §3.12.4]. It is the ONLY place tenant configuration is obtained from,
// so the per-class failure policy cannot be bypassed ([01 I19]).
//
// Scope note: [01 §3.12.3] specifies TWO cache tiers — L1 in-process and L2
// shared Redis. Only L1 is implemented here. L2's correctness depends on the
// invalidation fan-out ([01 §3.12.1] arrow: "L2-->>L1: invalidation via
// JetStream"), which is not wired; a shared cache that cannot be invalidated is
// worse than no shared cache, because a stale value would outlive its tenant's
// change with no mechanism to clear it. The tier seam is explicit (Policy
// carries L2Cacheable, honouring [01 I20] for Secrets) so L2 lands without
// reworking this layer.
package config

import (
	"context"
	"sync"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	domcfg "github.com/airuntime/platform/internal/domain/config"
	"github.com/airuntime/platform/internal/platform/clock"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// Freshness is which of [01 §3.12.4]'s three states a resolution was served in.
type Freshness string

const (
	// FreshnessFresh is within TTL: normal operation, no signal.
	FreshnessFresh Freshness = "fresh"
	// FreshnessStale is past TTL but within the stale window, with the provider
	// unreachable. Served WITH a degradation signal — visible, never silent.
	FreshnessStale Freshness = "stale"
)

// Snapshot is an immutable resolved configuration, pinned for a turn ([01
// §3.12.3] snapshot semantics, [01 I21]).
//
// Pinning is why this is a VALUE the caller holds rather than a lookup the
// caller repeats: a mid-turn refresh must not change the model between two calls
// in the same turn. A caller resolves once at turn start and uses the snapshot
// throughout; a refresh that lands mid-turn affects the NEXT turn.
//
// [01 I21] describes the snapshot as travelling "via ExecutionContext". It is
// returned as an explicit value instead, because ExecutionContext ([ADR-0012])
// has no configuration field and adding one would widen a core platform type
// that every layer depends on — a canonical-contract change requiring an ADR.
// The pinning REQUIREMENT is satisfied either way; only the carrier differs.
type Snapshot struct {
	// Class this snapshot resolves.
	Class domcfg.Class
	// Config is the tenant configuration as the provider returned it.
	Config ports.TenantConfig
	// Freshness records which state served this value.
	Freshness Freshness
	// ResolvedAt is when the underlying value was fetched from the provider, not
	// when it was served — so a stale snapshot reports its true age.
	ResolvedAt time.Time
}

// Stale reports whether this snapshot was served past its TTL.
func (s Snapshot) Stale() bool { return s.Freshness == FreshnessStale }

// entry is one cached resolution. Immutable once stored: a refresh replaces the
// entry rather than mutating it, so a snapshot already handed to a caller can
// never change underneath them.
type entry struct {
	config     ports.TenantConfig
	resolvedAt time.Time
	// freshUntil is resolvedAt + jittered TTL.
	freshUntil time.Time
	// hardExpiry is freshUntil + the class stale window. Equal to freshUntil for
	// a class with no stale window (Secrets), which is what makes "never served
	// stale" fall out of the same comparison rather than needing a special case.
	hardExpiry time.Time
	// err, when set, is a cached NEGATIVE result ([01 §3.12.3] negative caching).
	err error
	// schemaVersion is the payload format this entry was resolved under. An entry
	// written under a different version is treated as absent rather than
	// reinterpreted, so an incompatible future provider payload invalidates
	// naturally instead of being decoded under the wrong rules.
	schemaVersion int
	// sizeBytes is the approximate memory this entry occupies, retained so the
	// memory budget can be maintained incrementally rather than recomputed.
	sizeBytes int
	// elem is this entry's node in the recency list, for O(1) LRU eviction.
	elem *listElem
}

// SchemaVersion is the tenant-configuration payload format this resolver
// understands.
//
// It participates in cache validity, not in the wire contract: an entry cached
// under a different version is discarded rather than served, so a future payload
// change cannot be silently reinterpreted under today's assumptions. Bumping it
// invalidates every cached entry naturally — they age out and are re-fetched —
// with no migration step to get wrong.
const SchemaVersion = 1

// configSize approximates an entry's memory footprint from its variable-length
// content. Fixed-size scalar fields are ignored: they are identical for every
// entry and bounded, so they cannot cause the pathological case the budget
// exists to prevent. An approximation is the right instrument — the budget
// rejects runaway growth, it does not do precise accounting, and an exact figure
// is not obtainable without reflection.
func configSize(c ports.TenantConfig) int {
	total := len(c.TenantID) + len(c.DisplayName)
	for k, v := range c.Behaviors {
		total += len(k) + len(v)
	}
	return total
}

// cacheKey is the tenant-composed key ([01 §3.12.3], [ADR-0000 P14]). A struct
// rather than a formatted string: the components cannot run together, so no
// tenant/class boundary ambiguity can produce a cross-tenant hit.
type cacheKey struct {
	tenant string
	class  domcfg.Class
}

// Config bounds the resolver. Every value is DEPLOYMENT configuration ([01
// §3.12.5]) — operator-owned, never tenant-owned, since a tenant must not be
// able to influence how its own configuration is cached.
type Config struct {
	// MaxEntries bounds the L1 cache ([01 §3.12.3] bounds, [ADR-0000 P6]): a
	// large tenant count must not become unbounded memory. Required.
	MaxEntries int
	// MaxBytes bounds the cache's total approximate memory. It exists because an
	// entry COUNT is not a memory bound: a tenant whose configuration carries a
	// large Behaviors map occupies far more than a small one, so many small
	// entries and a few enormous ones both fit under the same count while
	// occupying wildly different memory. Zero disables the byte budget, leaving
	// the entry count as the only bound.
	MaxBytes int
	// L1TTLCap caps every class TTL in L1, bounding the window in which two pods
	// disagree ([01 §3.12.3] "class TTL, capped at 30 s"). Required.
	L1TTLCap time.Duration
	// NegativeTTL is how long an error is cached ([01 §3.12.3]: "errors cached
	// briefly (5 s), separately from values") so a consumer outage does not become
	// a request-rate amplifier against them. Required.
	NegativeTTL time.Duration
	// JitterFraction spreads expiry across keys so a popular tenant's TTL does
	// not produce a synchronized stampede ([01 §3.12.3] jittered TTLs). 0 disables
	// jitter; values are in [0, 1).
	JitterFraction float64
	// Clock is the time source; nil uses the system clock. Injected so staleness
	// is testable without sleeping ([ADR-0000 P9]).
	Clock clock.Clock
}

// Resolver caches tenant configuration under the [01 §3.12] contract. Safe for
// concurrent use.
type Resolver struct {
	provider ports.ConfigurationProvider
	cfg      Config
	clk      clock.Clock
	obs      obs.Facilities

	mu      sync.Mutex
	entries map[cacheKey]*entry
	recency *lruList
	// inflight is the single-flight table ([01 §3.12.3] stampede control): one
	// fetch per key, with every other caller waiting on its result.
	inflight map[cacheKey]*call
	// bytes is the running total of entry sizes, maintained incrementally so the
	// budget never requires a full scan.
	bytes int
	// stats are cumulative counters for operational visibility.
	stats Stats
}

// Stats are the resolver's cumulative cache counters, for operational
// visibility ([01 §3.12] — the staleness contract is only observable if its
// outcomes are counted).
//
// They are CUMULATIVE since construction, never reset: a monitoring system
// derives rates by differencing, and a counter that reset itself would make a
// scrape gap look like a drop in traffic.
type Stats struct {
	// Hits are resolutions served from a fresh cached value.
	Hits int64
	// Misses are resolutions with no usable cached value, requiring a fetch.
	Misses int64
	// Refreshes are successful provider fetches.
	Refreshes int64
	// NegativeHits are resolutions served from a cached error, which is what
	// stops a consumer outage from amplifying request rate against them.
	NegativeHits int64
	// StaleServed counts values served past their TTL within the stale window —
	// the visible-degradation signal of [01 §3.12.4] state 2.
	StaleServed int64
	// Evictions are entries dropped to honour the entry or byte bound. A steady
	// eviction rate means the cache is too small for its tenant count.
	Evictions int64
}

// Stats returns a snapshot of the cumulative counters.
func (r *Resolver) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// The counter helpers each take the lock themselves rather than requiring the
// caller to hold it, because they are called from paths that are otherwise
// lock-free. Eviction is the exception: it happens inside storeLocked, which
// already holds the lock, so it increments the field directly.
func (r *Resolver) countHit()         { r.mu.Lock(); r.stats.Hits++; r.mu.Unlock() }
func (r *Resolver) countMiss()        { r.mu.Lock(); r.stats.Misses++; r.mu.Unlock() }
func (r *Resolver) countRefresh()     { r.mu.Lock(); r.stats.Refreshes++; r.mu.Unlock() }
func (r *Resolver) countNegativeHit() { r.mu.Lock(); r.stats.NegativeHits++; r.mu.Unlock() }
func (r *Resolver) countStaleServed() { r.mu.Lock(); r.stats.StaleServed++; r.mu.Unlock() }

// call is one in-flight fetch other callers join rather than duplicate.
type call struct {
	done   chan struct{}
	config ports.TenantConfig
	err    error
}

// NewResolver constructs the resolver. It fails closed on an unbounded or
// unconfigured cache rather than substituting a default, so a misconfiguration
// is a startup error instead of a silent memory leak or an unbounded staleness
// window.
func NewResolver(provider ports.ConfigurationProvider, cfg Config, o obs.Facilities) (*Resolver, error) {
	if provider == nil {
		return nil, perr.New(perr.Invalid, "CONFIG_PROVIDER_REQUIRED")
	}
	if cfg.MaxEntries <= 0 {
		return nil, perr.New(perr.Invalid, "CONFIG_MAX_ENTRIES_REQUIRED")
	}
	if cfg.L1TTLCap <= 0 {
		return nil, perr.New(perr.Invalid, "CONFIG_L1_TTL_CAP_REQUIRED")
	}
	if cfg.NegativeTTL <= 0 {
		return nil, perr.New(perr.Invalid, "CONFIG_NEGATIVE_TTL_REQUIRED")
	}
	if cfg.JitterFraction < 0 || cfg.JitterFraction >= 1 {
		return nil, perr.New(perr.Invalid, "CONFIG_JITTER_FRACTION_INVALID")
	}
	if cfg.MaxBytes < 0 {
		return nil, perr.New(perr.Invalid, "CONFIG_MAX_BYTES_INVALID")
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.System{}
	}
	return &Resolver{
		provider: provider,
		cfg:      cfg,
		clk:      clk,
		obs:      o,
		entries:  make(map[cacheKey]*entry, cfg.MaxEntries),
		recency:  newLRUList(),
		inflight: make(map[cacheKey]*call),
	}, nil
}

// Resolve returns the tenant's configuration for a class, applying the full [01
// §3.12.4] staleness contract.
//
// The three states, in order:
//
//  1. FRESH — within TTL. Served with no signal.
//  2. STALE-BUT-SERVING — past TTL, within the stale window, provider
//     unreachable. Served WITH a config.stale signal and the turn proceeds:
//     visible degradation, never silent.
//  3. HARD EXPIRY — past the stale window. Per class: a safety class DENIES,
//     an enrichment class returns a typed degradation error for the caller to
//     fall back on.
//
// A class with no stale window (Secrets) never reaches state 2 — its hard expiry
// coincides with its TTL, so a revoked credential stops working promptly.
func (r *Resolver) Resolve(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) (Snapshot, error) {
	policy, ok := domcfg.PolicyFor(class)
	if !ok {
		// An unknown class must NOT get a guessed policy: guessing could turn a
		// safety class into a degrading one ([ADR-0000 P8]).
		return Snapshot{}, perr.New(perr.Invalid, "CONFIG_UNKNOWN_CLASS",
			perr.I("class", string(class)))
	}
	if ec == nil || ec.Tenant().Empty() {
		// Keys are tenant-composed ([01 §3.12.3], [ADR-0000 P14]); without a tenant
		// there is no key to compose and no configuration to resolve.
		return Snapshot{}, perr.New(perr.FailedPrecondition, "CONFIG_TENANT_REQUIRED")
	}
	key := cacheKey{tenant: ec.Tenant().String(), class: class}
	now := r.clk.Now()

	// A FRESH entry short-circuits at zero network hops — the common path.
	if cached, found := r.lookup(key, now); found {
		if cached.err != nil {
			// A cached negative result. Re-derived per class so a fail-closed class
			// still denies rather than returning a bare error.
			r.countNegativeHit()
			return Snapshot{}, r.onUnavailable(ctx, ec, policy, cached.err)
		}
		r.countHit()
		r.observe(ctx, ec, class, "hit_fresh")
		return Snapshot{
			Class: class, Config: cached.config,
			Freshness: FreshnessFresh, ResolvedAt: cached.resolvedAt,
		}, nil
	}

	// Miss or expired: fetch, with single-flight so a popular tenant's expiry
	// produces ONE call to the consumer rather than N ([01 §3.12.3]).
	r.countMiss()
	cfg, err := r.fetch(ctx, ec, key)
	if err == nil {
		r.countRefresh()
		r.observe(ctx, ec, class, "fetched")
		return Snapshot{
			Class: class, Config: cfg,
			Freshness: FreshnessFresh, ResolvedAt: r.clk.Now(),
		}, nil
	}

	// The provider is unreachable. Serve stale if the class permits and a
	// last-known-good value is within the stale window ([01 §3.12.4] state 2).
	if stale, ok := r.lastKnownGood(key, r.clk.Now()); ok && policy.ServesStale() {
		r.countStaleServed()
		r.observeStale(ctx, ec, class)
		return Snapshot{
			Class: class, Config: stale.config,
			Freshness: FreshnessStale, ResolvedAt: stale.resolvedAt,
		}, nil
	}

	return Snapshot{}, r.onUnavailable(ctx, ec, policy, err)
}

// ResolveGrant returns the scopes a consumer asserts for a subject ([18 §3.4]),
// under the Grants class contract.
//
// Grants are a SAFETY class: at hard expiry they deny rather than degrade, and
// they are never served from a platform default, because the only safe default
// for "what is this principal allowed to do" is nothing ([ADR-0000 P8], [01
// §3.12.2]).
//
// It deliberately does not share Resolve's value cache. A grant is keyed by
// SUBJECT as well as tenant and class, so caching it in the same table would
// either collide across subjects or multiply cache cardinality by the user count
// — which [01 Q8] flags as the open question about per-principal caching. Until
// that is settled, grants are resolved through the provider each time and the
// per-class failure policy is still applied, so the fail-closed guarantee holds
// without prejudging the caching decision.
func (r *Resolver) ResolveGrant(ctx context.Context, ec *execctx.ExecutionContext, subject string) (ports.PrincipalGrant, error) {
	policy, ok := domcfg.PolicyFor(domcfg.ClassGrants)
	if !ok {
		return ports.PrincipalGrant{}, perr.New(perr.Internal, "CONFIG_UNKNOWN_CLASS")
	}
	if ec == nil || ec.Tenant().Empty() {
		return ports.PrincipalGrant{}, perr.New(perr.FailedPrecondition, "CONFIG_TENANT_REQUIRED")
	}
	if subject == "" {
		return ports.PrincipalGrant{}, perr.New(perr.Invalid, "CONFIG_SUBJECT_REQUIRED")
	}

	grant, err := r.provider.Grant(ctx, ec, subject)
	if err != nil {
		// A provider failure is not distinguished from "no such grant": both mean
		// the platform cannot establish what this principal may do, and the answer
		// to that is denial.
		return ports.PrincipalGrant{}, r.onUnavailable(ctx, ec, policy, err)
	}
	r.observe(ctx, ec, domcfg.ClassGrants, "fetched")
	return grant, nil
}

// onUnavailable applies the class's hard-expiry behaviour ([01 §3.12.2], [01
// I22]). This is the single place the fail-closed / degrade split is decided, so
// it cannot drift between classes.
func (r *Resolver) onUnavailable(ctx context.Context, ec *execctx.ExecutionContext, policy domcfg.Policy, cause error) error {
	if policy.FailsClosed() {
		r.observe(ctx, ec, policy.Class, "denied")
		// A safety class denies the turn. The only safe default for "what is this
		// tenant allowed to do" is nothing.
		return perr.New(perr.FailedPrecondition, "CONFIG_UNAVAILABLE_FAIL_CLOSED",
			perr.T("class", string(policy.Class)))
	}
	r.observeDegraded(ctx, ec, policy.Class)
	// An enrichment class degrades to platform defaults. The error is TYPED so the
	// caller falls back deliberately rather than by mistaking it for a hard
	// failure — degradation is always visible ([ADR-0000 P8]).
	return perr.New(perr.Unavailable, "CONFIG_UNAVAILABLE_DEGRADED",
		perr.T("class", string(policy.Class)))
}

// lookup returns a FRESH entry, or reports not-found. An entry past its
// freshness is not returned here; whether it may still serve is the stale path's
// decision.
func (r *Resolver) lookup(key cacheKey, now time.Time) (entry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[key]
	if !ok {
		return entry{}, false
	}
	// An entry written under a different payload format is treated as absent, so
	// a version bump invalidates naturally rather than being reinterpreted.
	if e.schemaVersion != SchemaVersion {
		r.removeLocked(key, e)
		return entry{}, false
	}
	if !now.Before(e.freshUntil) {
		return entry{}, false
	}
	r.recency.moveToFront(e.elem)
	return *e, true
}

// lastKnownGood returns a non-error entry that is past its TTL but still within
// its hard expiry ([01 §3.12.4] state 2). An entry past hard expiry is dropped:
// keeping it would let a value outlive the window the contract bounds it to.
func (r *Resolver) lastKnownGood(key cacheKey, now time.Time) (entry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[key]
	if !ok || e.err != nil {
		return entry{}, false
	}
	// A value from a superseded payload format is not a usable last-known-good.
	if e.schemaVersion != SchemaVersion {
		r.removeLocked(key, e)
		return entry{}, false
	}
	if !now.Before(e.hardExpiry) {
		r.removeLocked(key, e)
		return entry{}, false
	}
	return *e, true
}

// fetch performs one provider call per key, joining any in-flight call rather
// than issuing a duplicate ([01 §3.12.3] single-flight).
func (r *Resolver) fetch(ctx context.Context, ec *execctx.ExecutionContext, key cacheKey) (ports.TenantConfig, error) {
	r.mu.Lock()
	if c, ok := r.inflight[key]; ok {
		r.mu.Unlock()
		// Wait for the leader, but honour this caller's own cancellation: a slow
		// provider must not pin a cancelled request to another caller's deadline.
		select {
		case <-c.done:
			return c.config, c.err
		case <-ctx.Done():
			return ports.TenantConfig{}, perr.New(perr.DeadlineExceeded, "CONFIG_FETCH_CANCELLED")
		}
	}
	c := &call{done: make(chan struct{})}
	r.inflight[key] = c
	r.mu.Unlock()

	cfg, err := r.provider.Config(ctx, ec)

	r.mu.Lock()
	delete(r.inflight, key)
	r.storeLocked(key, cfg, err)
	r.mu.Unlock()

	c.config, c.err = cfg, err
	close(c.done)
	return cfg, err
}

// storeLocked writes a positive or negative result. The caller holds mu.
//
// Negative results are cached SEPARATELY and briefly ([01 §3.12.3]): an error
// gets the short negative TTL and no stale window, so a provider outage neither
// amplifies request rate against the consumer nor persists past its recovery.
//
// "Separately" is load-bearing, and getting it wrong is subtle: a failure must
// NOT overwrite a still-usable last-known-good value, because that value is
// exactly what the stale window exists to serve ([01 §3.12.4] state 2). If a
// provider outage erased it, the first failed refresh would collapse the whole
// staleness contract into an immediate hard expiry — the outage would break the
// tenant instantly rather than after the stale window, which is the coupling
// bound [01 §3.12.4] promises.
func (r *Resolver) storeLocked(key cacheKey, cfg ports.TenantConfig, err error) {
	now := r.clk.Now()
	policy, ok := domcfg.PolicyFor(key.class)
	if !ok {
		return
	}

	var e *entry
	if err != nil {
		// Preserve a last-known-good value that is still within its hard expiry;
		// the caller's stale path will serve it. Only once it is genuinely past its
		// window does the negative entry replace it.
		if existing, found := r.entries[key]; found && existing.err == nil && now.Before(existing.hardExpiry) {
			return
		}
		e = &entry{
			err: err, resolvedAt: now,
			freshUntil:    now.Add(r.cfg.NegativeTTL),
			hardExpiry:    now.Add(r.cfg.NegativeTTL),
			schemaVersion: SchemaVersion,
		}
	} else {
		ttl := r.effectiveTTL(key, policy)
		e = &entry{
			config: cfg, resolvedAt: now,
			freshUntil: now.Add(ttl),
			// Stale window extends from the END of freshness. A zero window makes
			// hardExpiry equal freshUntil, so Secrets are never served stale without
			// a special case.
			hardExpiry:    now.Add(ttl + policy.StaleWindow),
			schemaVersion: SchemaVersion,
			sizeBytes:     configSize(cfg),
		}
	}

	if existing, found := r.entries[key]; found {
		r.removeLocked(key, existing)
	}
	e.elem = r.recency.pushFront(key)
	r.entries[key] = e
	r.bytes += e.sizeBytes

	r.evictLocked()
}

// evictLocked drops least-recently-used entries until BOTH bounds hold: the
// entry count and, when configured, the byte budget. The caller holds mu.
//
// Two bounds rather than one because neither implies the other: a count bound
// alone permits a few enormous entries, and a byte bound alone permits
// unbounded bookkeeping for tiny ones. The loop always makes progress — it
// removes an entry per iteration — and stops when the cache is empty, so an
// entry larger than the whole budget cannot spin.
func (r *Resolver) evictLocked() {
	for len(r.entries) > 0 {
		overCount := len(r.entries) > r.cfg.MaxEntries
		overBytes := r.cfg.MaxBytes > 0 && r.bytes > r.cfg.MaxBytes
		if !overCount && !overBytes {
			return
		}
		oldest := r.recency.back()
		if oldest == nil {
			return
		}
		if victim, found := r.entries[oldest.key]; found {
			r.removeLocked(oldest.key, victim)
			r.stats.Evictions++ // already under mu
		} else {
			r.recency.remove(oldest)
		}
	}
}

// effectiveTTL applies the L1 cap and per-key jitter ([01 §3.12.3]).
func (r *Resolver) effectiveTTL(key cacheKey, policy domcfg.Policy) time.Duration {
	ttl := policy.TTL
	if ttl > r.cfg.L1TTLCap {
		ttl = r.cfg.L1TTLCap
	}
	return r.jitteredTTL(key, ttl)
}

// jitteredTTL spreads expiry deterministically across keys.
//
// The jitter is derived from the KEY, not from a random source: a random TTL
// would make replay non-reproducible ([ADR-0000 P9], and the determinism
// analyzer forbids rand here). Deriving it from the key still achieves the goal
// — different tenants expire at different moments, so no synchronized stampede
// forms — while keeping one key's behaviour reproducible.
func (r *Resolver) jitteredTTL(key cacheKey, ttl time.Duration) time.Duration {
	if r.cfg.JitterFraction <= 0 {
		return ttl
	}
	h := fnv64(key.tenant + string(key.class))
	// Map the hash onto [0, JitterFraction) and SHORTEN the TTL by that fraction.
	// Shortening rather than lengthening keeps every TTL within its specified
	// bound — a jitter that extended it would exceed the contract's freshness.
	frac := float64(h%10_000) / 10_000.0 * r.cfg.JitterFraction
	return ttl - time.Duration(float64(ttl)*frac)
}

// fnv64 is the FNV-1a hash, used for deterministic jitter only — never for
// security and never for a cache key.
func fnv64(s string) uint64 {
	const (
		offset = 14695981039346656037
		prime  = 1099511628211
	)
	h := uint64(offset)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime
	}
	return h
}

// removeLocked drops an entry and its recency node, keeping the byte total in
// step. The caller holds mu.
func (r *Resolver) removeLocked(key cacheKey, e *entry) {
	r.recency.remove(e.elem)
	delete(r.entries, key)
	r.bytes -= e.sizeBytes
}

// Bytes reports the cache's current approximate memory use, so the byte budget
// is directly assertable rather than inferred.
func (r *Resolver) Bytes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes
}

// EntryInfo is a cached entry's metadata, WITHOUT its configuration payload.
//
// Omitting the value is the point: configuration may contain credentials ([01
// I20]), so a diagnostic API that returned it would be a way to read secrets out
// of the cache. Timings and sizes answer the operational questions — "why is
// this tenant seeing stale configuration?", "when does this expire?" — without
// exposing anything sensitive.
type EntryInfo struct {
	Class         domcfg.Class
	SchemaVersion int
	ResolvedAt    time.Time
	FreshUntil    time.Time
	HardExpiry    time.Time
	SizeBytes     int
	// Negative reports that this entry caches an ERROR rather than a value.
	Negative bool
}

// Inspect returns the metadata for one tenant's cached class, for
// troubleshooting. ok is false when nothing is cached.
//
// It reports entries that have expired but not yet been reclaimed, so it
// describes what is actually resident rather than what is servable — the
// distinction that matters when diagnosing memory or staleness.
func (r *Resolver) Inspect(tenant string, class domcfg.Class) (EntryInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[cacheKey{tenant: tenant, class: class}]
	if !ok {
		return EntryInfo{}, false
	}
	return EntryInfo{
		Class:         class,
		SchemaVersion: e.schemaVersion,
		ResolvedAt:    e.resolvedAt,
		FreshUntil:    e.freshUntil,
		HardExpiry:    e.hardExpiry,
		SizeBytes:     e.sizeBytes,
		Negative:      e.err != nil,
	}, true
}

// Len reports the number of cached entries, so the bound is directly assertable.
func (r *Resolver) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// observe records a resolution outcome. The class and outcome are bounded
// labels; no tenant identity reaches a metric label ([ADR-0033]), and no
// configuration VALUE is ever logged — configuration may contain credentials
// ([01 I20]).
func (r *Resolver) observe(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class, outcome string) {
	r.obs.Meter.Count("config_resolve_total", obs.F("class", string(class)), obs.F("outcome", outcome))
}

// observeStale emits the config.stale signal [01 §3.12.4] state 2 requires:
// degradation is visible, never silent.
func (r *Resolver) observeStale(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) {
	r.obs.Log.Info(ctx, ec, "config.stale", obs.F("class", string(class)))
	r.obs.Meter.Count("config_resolve_total", obs.F("class", string(class)), obs.F("outcome", "stale"))
	r.obs.Meter.Count("config_stale_total", obs.F("class", string(class)))
}

// observeDegraded records an enrichment class falling back to platform defaults.
func (r *Resolver) observeDegraded(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) {
	r.obs.Log.Info(ctx, ec, "config.degraded", obs.F("class", string(class)))
	r.obs.Meter.Count("config_resolve_total", obs.F("class", string(class)), obs.F("outcome", "degraded"))
}
