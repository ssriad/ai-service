package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- Test doubles ---

// stubCache is an in-test ResponseCache. It records every key it is asked for,
// so tests can assert on key COMPOSITION (the correctness surface of [14 §3.11])
// and not merely on hit/miss behaviour.
type stubCache struct {
	mu       sync.Mutex
	entries  map[string]model.CompleteResponse
	getKeys  []string
	putKeys  []string
	getErr   error
	putErr   error
	getCalls int
	putCalls int
}

func newStubCache() *stubCache {
	return &stubCache{entries: make(map[string]model.CompleteResponse)}
}

func (c *stubCache) Get(_ context.Context, _ *execctx.ExecutionContext, key string) (model.CompleteResponse, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	c.getKeys = append(c.getKeys, key)
	if c.getErr != nil {
		return model.CompleteResponse{}, false, c.getErr
	}
	r, ok := c.entries[key]
	return r, ok, nil
}

func (c *stubCache) Put(_ context.Context, _ *execctx.ExecutionContext, key string, resp model.CompleteResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putCalls++
	c.putKeys = append(c.putKeys, key)
	if c.putErr != nil {
		return c.putErr
	}
	c.entries[key] = resp
	return nil
}

func (c *stubCache) snapshotPutKeys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.putKeys...)
}

// tenantEC builds an ExecutionContext for a named tenant.
func tenantEC(tenant string) *execctx.ExecutionContext {
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c"})
	if err != nil {
		panic(err)
	}
	return e
}

// cacheableReq is a request that satisfies every admission rule: explicit
// temperature 0, no tools, no passthrough, CacheUse.
func cacheableReq(text string) model.CompleteRequest {
	zero := 0.0
	return model.CompleteRequest{
		Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart(text)}}},
		Common: model.Common{
			Target: model.Target{Model: "m1"},
			Params: model.GenerationParams{Temperature: &zero},
			Cache:  model.CacheUse,
		},
	}
}

// buildCachingRouter wires a router with an explicit-model catalog and a cache.
func buildCachingRouter(t *testing.T, c *stubCache) (*Router, *recordingAdapter) {
	t.Helper()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, err := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return r, a
}

// --- [14 I9] cross-tenant leakage suite ---
//
// The invariant the architecture calls out by name: "Cache keys MUST be
// tenant-composed; responses MUST NOT cross tenants", verified by a
// cross-tenant leakage suite. These are the tests that suite comprises.

// Two tenants issuing BYTE-IDENTICAL requests must never share an entry.
func TestCache_CrossTenantIsolation(t *testing.T) {
	c := newStubCache()
	r, a := buildCachingRouter(t, c)
	req := cacheableReq("identical")

	// Tenant A populates the cache.
	if _, err := r.Complete(context.Background(), tenantEC("tenant_a"), req); err != nil {
		t.Fatal(err)
	}
	if a.completes != 1 {
		t.Fatalf("tenant A should have dispatched once, got %d", a.completes)
	}

	// Tenant B issues the SAME request. It must dispatch — not read A's entry.
	if _, err := r.Complete(context.Background(), tenantEC("tenant_b"), req); err != nil {
		t.Fatal(err)
	}
	if a.completes != 2 {
		t.Fatalf("tenant B was served tenant A's cached response: dispatches=%d, want 2", a.completes)
	}

	keys := c.snapshotPutKeys()
	if len(keys) != 2 {
		t.Fatalf("want 2 stored entries, got %d", len(keys))
	}
	if keys[0] == keys[1] {
		t.Fatal("two tenants composed the SAME cache key for identical requests — cross-tenant leak")
	}
}

// Each tenant reads back its OWN response, repeatedly, with no bleed.
func TestCache_EachTenantServedItsOwnEntry(t *testing.T) {
	c := newStubCache()
	r, a := buildCachingRouter(t, c)
	req := cacheableReq("shared text")

	tenants := []string{"t1", "t2", "t3"}
	for _, tn := range tenants {
		if _, err := r.Complete(context.Background(), tenantEC(tn), req); err != nil {
			t.Fatal(err)
		}
	}
	if a.completes != len(tenants) {
		t.Fatalf("each tenant must dispatch once: got %d want %d", a.completes, len(tenants))
	}
	// Second round: every tenant now hits its own entry, so no new dispatch.
	for _, tn := range tenants {
		if _, err := r.Complete(context.Background(), tenantEC(tn), req); err != nil {
			t.Fatal(err)
		}
	}
	if a.completes != len(tenants) {
		t.Fatalf("second round should be all hits: dispatches=%d want %d", a.completes, len(tenants))
	}
}

// The tenant is a distinguishing component of the key even when every other
// component is equal — asserted directly on cacheKey, not merely via behaviour.
func TestCacheKey_TenantComposed(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	req := cacheableReq("x")
	k1 := cacheKey(tenantEC("alpha"), mi, "d1", "complete", req)
	k2 := cacheKey(tenantEC("beta"), mi, "d1", "complete", req)
	if k1 == k2 {
		t.Fatal("cache key is not tenant-composed")
	}
	// And is stable for the same tenant.
	if k1 != cacheKey(tenantEC("alpha"), mi, "d1", "complete", req) {
		t.Fatal("cache key is not stable for one tenant")
	}
}

// --- Key composition ---

// Every component named by [14 §3.11] changes the key.
func TestCacheKey_ComponentsDistinguish(t *testing.T) {
	base := modelInfo("m1", []model.DeploymentID{"d1"})
	baseReq := cacheableReq("hello")
	baseKey := cacheKey(tenantEC("t"), base, "d1", "complete", baseReq)

	otherModel := base
	otherModel.ID = "m2"
	modelVersion := base
	modelVersion.Version = "2024-06"
	pricingVersion := base
	pricingVersion.Pricing.Version = "v2"

	changedText := cacheableReq("hello!")

	maxTok := 100
	changedParams := cacheableReq("hello")
	changedParams.Common.Params.MaxOutputTokens = &maxTok

	table := []struct {
		name string
		key  string
	}{
		{"different model", cacheKey(tenantEC("t"), otherModel, "d1", "complete", baseReq)},
		{"different model version", cacheKey(tenantEC("t"), modelVersion, "d1", "complete", baseReq)},
		{"different pricing version", cacheKey(tenantEC("t"), pricingVersion, "d1", "complete", baseReq)},
		{"different deployment", cacheKey(tenantEC("t"), base, "d2", "complete", baseReq)},
		{"different operation", cacheKey(tenantEC("t"), base, "d1", "structured", baseReq)},
		{"different prompt", cacheKey(tenantEC("t"), base, "d1", "complete", changedText)},
		{"different params", cacheKey(tenantEC("t"), base, "d1", "complete", changedParams)},
	}
	for _, tc := range table {
		if tc.key == baseKey {
			t.Errorf("%s did not change the cache key", tc.name)
		}
	}
}

// Length-prefixing makes the encoding injective: field contents that would
// concatenate to the same byte string must not collide.
func TestCacheKey_NoBoundaryCollision(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	a := cacheableReq("ab")
	a.Messages[0].Parts = append(a.Messages[0].Parts, model.TextPart("c"))
	b := cacheableReq("a")
	b.Messages[0].Parts = append(b.Messages[0].Parts, model.TextPart("bc"))

	if cacheKey(tenantEC("t"), mi, "d1", "complete", a) == cacheKey(tenantEC("t"), mi, "d1", "complete", b) {
		t.Fatal(`("ab","c") collided with ("a","bc") — encoding is not injective`)
	}

	// The same hazard across the tenant/model boundary.
	k1 := cacheKey(tenantEC("aa"), modelInfo("b", nil), "d1", "complete", a)
	k2 := cacheKey(tenantEC("a"), modelInfo("ab", nil), "d1", "complete", a)
	if k1 == k2 {
		t.Fatal("tenant/model boundary collision — encoding is not injective")
	}
}

// An unset pointer parameter is a different request from an explicit value.
func TestCacheKey_UnsetDistinctFromValue(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	unset := cacheableReq("x")
	one := cacheableReq("x")
	v := 1.0
	one.Common.Params.TopP = &v

	if cacheKey(tenantEC("t"), mi, "d1", "complete", unset) == cacheKey(tenantEC("t"), mi, "d1", "complete", one) {
		t.Fatal("unset TopP composed the same key as an explicit TopP")
	}
}

// The key is deterministic across many computations ([ADR-0000 P9]).
func TestCacheKey_Deterministic(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	req := cacheableReq("determinism")
	req.System = []model.ContentPart{model.TextPart("sys")}
	want := cacheKey(tenantEC("t"), mi, "d1", "complete", req)
	for i := 0; i < 100; i++ {
		if got := cacheKey(tenantEC("t"), mi, "d1", "complete", req); got != want {
			t.Fatalf("cache key not deterministic at iteration %d", i)
		}
	}
}

// Fields that cannot change the response must NOT change the key — otherwise
// the cache would never hit for requests that differ only in a budget bound.
func TestCacheKey_IgnoresNonSemanticFields(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	a := cacheableReq("x")
	b := cacheableReq("x")
	b.Common.Cache = model.CacheBypass // directive is not part of the identity

	if cacheKey(tenantEC("t"), mi, "d1", "complete", a) != cacheKey(tenantEC("t"), mi, "d1", "complete", b) {
		t.Fatal("cache directive changed the key; it is not part of request identity")
	}
}

// The key-format version participates in the key, so bumping it confines old
// entries to a dead key space instead of letting them be reinterpreted.
func TestCacheKey_VersionParticipates(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	req := cacheableReq("x")
	got := cacheKey(tenantEC("t"), mi, "d1", "complete", req)

	// Recompute with a different version prefix by hashing the same components
	// under a substitute version, proving the prefix is load-bearing.
	h := sha256.New()
	writeField(h, "v2")
	writeField(h, "t")
	writeField(h, "complete")
	writeField(h, mi.ID.String())
	writeField(h, mi.Version)
	writeField(h, mi.Pricing.Version)
	writeField(h, "d1")
	writeRequest(h, req)
	other := hex.EncodeToString(h.Sum(nil))

	if got == other {
		t.Fatal("the key-format version does not participate in the key")
	}
}

// The key is a fixed-length hex digest, never the canonical encoding itself —
// so it carries no recoverable request content.
func TestCacheKey_IsFixedLengthDigest(t *testing.T) {
	mi := modelInfo("m1", []model.DeploymentID{"d1"})
	short := cacheKey(tenantEC("t"), mi, "d1", "complete", cacheableReq("x"))
	long := cacheKey(tenantEC("t"), mi, "d1", "complete", cacheableReq(strings.Repeat("y", 10_000)))

	if len(short) != sha256.Size*2 || len(long) != sha256.Size*2 {
		t.Fatalf("key is not a fixed-length sha256 digest: %d / %d", len(short), len(long))
	}
	if strings.Contains(long, "yyyy") {
		t.Fatal("request content is recoverable from the key")
	}
}

// Explicit per-outcome counters are emitted alongside the generic one ([14
// §3.17] names hit, miss, and bypass as the outcomes an operator reads).
func TestCache_ExplicitOutcomeMetrics(t *testing.T) {
	c := newStubCache()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, facilities)
	if err != nil {
		t.Fatal(err)
	}
	req := cacheableReq("metrics")

	// First call misses, second hits.
	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	// A bypass request exercises the third counter.
	bypass := cacheableReq("metrics")
	bypass.Common.Cache = model.CacheBypass
	if _, err := r.Complete(context.Background(), tenantEC("t"), bypass); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"gateway_cache_misses_total",
		"gateway_cache_hits_total",
		"gateway_cache_bypasses_total",
	} {
		if !rec.has(rec.metrics, name) {
			t.Errorf("explicit counter %s not emitted", name)
		}
	}
	// The generic labelled counter remains.
	if !rec.hasMetricLabel("gateway_cache_total", "outcome", "hit") {
		t.Error("generic cache counter lost its hit outcome")
	}
}

// An admission REASON is a property of the request, not a cache lifecycle
// event, so it gets no dedicated counter — only the labelled generic one.
func TestCache_AdmissionReasonHasNoExplicitCounter(t *testing.T) {
	c := newStubCache()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	rec, facilities := newRecordingFacilities()
	r, _ := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, facilities)

	req := cacheableReq("x")
	req.Tools = []model.ToolDefinition{{Name: "t"}}
	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	if !rec.hasMetricLabel("gateway_cache_total", "outcome", "tools") {
		t.Fatal("admission reason not recorded on the generic counter")
	}
	if len(rec.labelled["gateway_cache_tools_total"]) != 0 {
		t.Fatal("an admission reason must not mint its own counter")
	}
}

// --- Admission rules ([14 §3.11], [14 I12]) ---

func TestCacheable_AdmissionRules(t *testing.T) {
	zero := 0.0
	hot := 0.7

	withTemp := func(f func(*model.CompleteRequest)) model.CompleteRequest {
		r := cacheableReq("x")
		f(&r)
		return r
	}

	table := []struct {
		name        string
		req         model.CompleteRequest
		read, write bool
		reason      string
	}{
		{"eligible", cacheableReq("x"), true, true, "eligible"},
		{"passthrough disables both", withTemp(func(r *model.CompleteRequest) {
			r.Common.Passthrough = &model.Passthrough{Params: []byte(`{"a":1}`)}
		}), false, false, "passthrough"},
		{"tools disable both", withTemp(func(r *model.CompleteRequest) {
			r.Tools = []model.ToolDefinition{{Name: "t"}}
		}), false, false, "tools"},
		{"nonzero temperature", withTemp(func(r *model.CompleteRequest) {
			r.Common.Params.Temperature = &hot
		}), false, false, "nondeterministic_params"},
		{"unset temperature", withTemp(func(r *model.CompleteRequest) {
			r.Common.Params.Temperature = nil
		}), false, false, "nondeterministic_params"},
		{"explicit zero temperature is eligible", withTemp(func(r *model.CompleteRequest) {
			r.Common.Params.Temperature = &zero
		}), true, true, "eligible"},
		{"nonunit topP", withTemp(func(r *model.CompleteRequest) {
			p := 0.5
			r.Common.Params.TopP = &p
		}), false, false, "nondeterministic_params"},
		{"forbid disables both", withTemp(func(r *model.CompleteRequest) {
			r.Common.Cache = model.CacheForbid
		}), false, false, "forbidden"},
		{"bypass writes but does not read", withTemp(func(r *model.CompleteRequest) {
			r.Common.Cache = model.CacheBypass
		}), false, true, "bypass"},
		{"unset directive caches nothing", withTemp(func(r *model.CompleteRequest) {
			r.Common.Cache = ""
		}), false, false, "not_requested"},
	}

	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			d := cacheable(tc.req, tenantEC("t"))
			if d.read != tc.read || d.write != tc.write || d.reason != tc.reason {
				t.Fatalf("got read=%v write=%v reason=%q, want read=%v write=%v reason=%q",
					d.read, d.write, d.reason, tc.read, tc.write, tc.reason)
			}
		})
	}
}

// A context without a tenant cannot compose a key, so it is not cacheable
// ([14 I9]) — the fail-closed direction.
func TestCacheable_RequiresTenant(t *testing.T) {
	d := cacheable(cacheableReq("x"), nil)
	if d.read || d.write || d.reason != "no_tenant" {
		t.Fatalf("a tenantless context must not be cacheable: %+v", d)
	}
}

// The admission decision is a pure function of the request.
func TestCacheable_Deterministic(t *testing.T) {
	req := cacheableReq("x")
	want := cacheable(req, tenantEC("t"))
	for i := 0; i < 100; i++ {
		if got := cacheable(req, tenantEC("t")); got != want {
			t.Fatalf("admission decision not deterministic at %d", i)
		}
	}
}

// --- Request-path behaviour ---

// A hit skips the provider entirely.
func TestCache_HitSkipsAdapter(t *testing.T) {
	c := newStubCache()
	r, a := buildCachingRouter(t, c)
	req := cacheableReq("hit me")

	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	resp, err := r.Complete(context.Background(), tenantEC("t"), req)
	if err != nil {
		t.Fatal(err)
	}
	if a.completes != 1 {
		t.Fatalf("cache hit still dispatched: completes=%d, want 1", a.completes)
	}
	if !resp.Resolution.CacheHit {
		t.Fatal("a cache hit must be flagged CacheHit ([14 I10])")
	}
}

// [14 I10]: a cached response is still a recorded invocation — the routing
// decision is observed on a hit exactly as on a miss.
func TestCache_HitIsStillRecordedInvocation(t *testing.T) {
	c := newStubCache()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, facilities)
	if err != nil {
		t.Fatal(err)
	}
	req := cacheableReq("record me")

	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	rec.reset()
	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	if !rec.has(rec.logs, "gateway.routed") {
		t.Fatal("a cache hit did not record the routing decision — it must still be a recorded invocation ([14 I10])")
	}
	if !rec.hasMetricLabel("gateway_cache_total", "outcome", "hit") {
		t.Fatal("cache hit not recorded as a cache outcome ([14 §3.17])")
	}
}

// With no cache configured there is no cache outcome to report, so no cache
// signal is emitted at all.
func TestCache_NoCacheEmitsNoCacheSignal(t *testing.T) {
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, nil, facilities)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("x")); err != nil {
		t.Fatal(err)
	}
	if rec.has(rec.metrics, "gateway_cache_total") {
		t.Fatal("emitted a cache metric with no cache configured")
	}
}

// The cache key is derived from request CONTENT, so it must never reach a log
// field or a metric label ([ADR-0033], [20 §7] privacy zones).
func TestCache_KeyNeverObserved(t *testing.T) {
	c := newStubCache()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, facilities)
	if err != nil {
		t.Fatal(err)
	}
	req := cacheableReq("secret content")
	for i := 0; i < 2; i++ {
		if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
			t.Fatal(err)
		}
	}
	keys := c.snapshotPutKeys()
	if len(keys) == 0 {
		t.Fatal("expected a stored key to check against")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, sets := range rec.labelled {
		for _, set := range sets {
			for _, v := range set {
				if v == keys[0] {
					t.Fatal("the cache key reached a metric label")
				}
			}
		}
	}
	for _, v := range rec.attrs {
		if v == keys[0] {
			t.Fatal("the cache key reached a span attribute")
		}
	}
}

// A miss records the outcome and then stores the response.
func TestCache_MissStoresResponse(t *testing.T) {
	c := newStubCache()
	r, _ := buildCachingRouter(t, c)

	if _, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("store me")); err != nil {
		t.Fatal(err)
	}
	if c.putCalls != 1 {
		t.Fatalf("miss did not store the response: puts=%d", c.putCalls)
	}
}

// A stored entry never carries CacheHit — the flag belongs to the serving path.
func TestCache_StoredEntryIsNotPreFlagged(t *testing.T) {
	c := newStubCache()
	r, _ := buildCachingRouter(t, c)
	if _, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("flag")); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.entries {
		if v.Resolution.CacheHit {
			t.Fatal("stored entry was pre-flagged CacheHit")
		}
	}
}

// [14 I12]: a passthrough request is neither read from nor written to the cache.
func TestCache_PassthroughNeverCached(t *testing.T) {
	c := newStubCache()
	r, a := buildCachingRouter(t, c)
	req := cacheableReq("pt")
	req.Common.Passthrough = &model.Passthrough{Params: []byte(`{"x":1}`)}

	for i := 0; i < 2; i++ {
		if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
			t.Fatal(err)
		}
	}
	if c.getCalls != 0 || c.putCalls != 0 {
		t.Fatalf("passthrough touched the cache: gets=%d puts=%d ([14 I12])", c.getCalls, c.putCalls)
	}
	if a.completes != 2 {
		t.Fatalf("passthrough requests must always dispatch: %d", a.completes)
	}
}

// CacheForbid neither reads nor writes.
func TestCache_ForbidNeitherReadsNorWrites(t *testing.T) {
	c := newStubCache()
	r, _ := buildCachingRouter(t, c)
	req := cacheableReq("forbidden")
	req.Common.Cache = model.CacheForbid

	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
		t.Fatal(err)
	}
	if c.getCalls != 0 || c.putCalls != 0 {
		t.Fatalf("CacheForbid touched the cache: gets=%d puts=%d", c.getCalls, c.putCalls)
	}
}

// CacheBypass skips the read but still populates for later requests.
func TestCache_BypassSkipsReadStillWrites(t *testing.T) {
	c := newStubCache()
	r, a := buildCachingRouter(t, c)
	req := cacheableReq("bypass")
	req.Common.Cache = model.CacheBypass

	for i := 0; i < 2; i++ {
		if _, err := r.Complete(context.Background(), tenantEC("t"), req); err != nil {
			t.Fatal(err)
		}
	}
	if c.getCalls != 0 {
		t.Fatalf("bypass performed a read: %d", c.getCalls)
	}
	if a.completes != 2 {
		t.Fatalf("bypass must always dispatch: %d", a.completes)
	}
	if c.putCalls != 2 {
		t.Fatalf("bypass must still write: %d", c.putCalls)
	}
}

// A failing dispatch is never memoized.
func TestCache_FailedDispatchNotStored(t *testing.T) {
	c := newStubCache()
	failing := &scriptedAdapter{tag: "d1", err: perr.New(perr.Internal, "BOOM")}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: failing, Deployments: []model.DeploymentID{"d1"}})
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("fail")); err == nil {
		t.Fatal("expected dispatch error")
	}
	if c.putCalls != 0 {
		t.Fatalf("a failed dispatch was cached: puts=%d", c.putCalls)
	}
}

// A cache store failure must not fail the request — the cache is an
// optimization, never a dependency.
func TestCache_StoreFailureDoesNotFailRequest(t *testing.T) {
	c := newStubCache()
	c.getErr = perr.New(perr.Unavailable, "CACHE_DOWN")
	c.putErr = perr.New(perr.Unavailable, "CACHE_DOWN")
	r, a := buildCachingRouter(t, c)

	resp, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("resilient"))
	if err != nil {
		t.Fatalf("cache failure propagated to the caller: %v", err)
	}
	if a.completes != 1 {
		t.Fatalf("expected dispatch on cache error, got %d", a.completes)
	}
	if resp.Resolution.CacheHit {
		t.Fatal("a cache error must not be reported as a hit")
	}
}

// Validation still precedes the cache: an invalid request is rejected whether or
// not an entry could exist, and never consults the cache.
func TestCache_InvalidRequestNeverReachesCache(t *testing.T) {
	c := newStubCache()
	r, _ := buildCachingRouter(t, c)
	req := cacheableReq("x")
	req.Messages = nil // no input at all

	if _, err := r.Complete(context.Background(), tenantEC("t"), req); err == nil {
		t.Fatal("expected validation rejection")
	}
	if c.getCalls != 0 || c.putCalls != 0 {
		t.Fatalf("invalid request touched the cache: gets=%d puts=%d", c.getCalls, c.putCalls)
	}
}

// Streaming is never served from the exact cache.
func TestCache_StreamingNotCached(t *testing.T) {
	c := newStubCache()
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapStreaming),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, c, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := r.CompleteStream(context.Background(), tenantEC("t"), cacheableReq("stream")); err != nil {
			t.Fatal(err)
		}
	}
	if c.getCalls != 0 || c.putCalls != 0 {
		t.Fatalf("streaming touched the exact cache: gets=%d puts=%d", c.getCalls, c.putCalls)
	}
	if a.streams != 2 {
		t.Fatalf("every stream must establish against the provider: %d", a.streams)
	}
}

// A nil cache leaves the request path exactly as it was before this increment.
func TestCache_NilCacheDispatchesNormally(t *testing.T) {
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling),
	}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	r, err := NewRouterWithCache(cat, adapters, FallbackPolicy{}, nil, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := r.Complete(context.Background(), tenantEC("t"), cacheableReq("x")); err != nil {
			t.Fatal(err)
		}
	}
	if a.completes != 3 {
		t.Fatalf("nil cache must dispatch every time: %d", a.completes)
	}
}

// Concurrent identical requests are race-free and consistent.
func TestCache_Concurrent(t *testing.T) {
	c := newStubCache()
	r, _ := buildCachingRouter(t, c)
	req := cacheableReq("concurrent")

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			// Alternate tenants so isolation is exercised under concurrency too.
			tn := "t_even"
			if n%2 == 1 {
				tn = "t_odd"
			}
			if _, err := r.Complete(context.Background(), tenantEC(tn), req); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// Exactly two distinct keys were ever written — one per tenant.
	seen := make(map[string]struct{})
	for _, k := range c.snapshotPutKeys() {
		seen[k] = struct{}{}
	}
	if len(seen) != 2 {
		t.Fatalf("want 2 distinct tenant keys under concurrency, got %d", len(seen))
	}
}
