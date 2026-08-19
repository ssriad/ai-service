package registry

import (
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/money"
)

func entry(id model.ModelID) model.ModelInfo {
	rate, _ := money.New("USD", 300)
	return model.ModelInfo{
		ID:            id,
		Capabilities:  model.NewCapabilitySet(model.CapStreaming, model.CapToolCalling),
		ContextWindow: 128_000,
		MaxOutput:     8_000,
		Pricing:       model.Pricing{Version: "p1", InputPerMillion: rate},
		Availability:  model.AvailabilityGA,
		Deployments:   []model.DeploymentID{"dep_a"},
	}
}

func catalog(t *testing.T, version string, ids ...model.ModelID) model.Catalog {
	t.Helper()
	entries := make([]model.ModelInfo, len(ids))
	for i, id := range ids {
		entries[i] = entry(id)
	}
	c, err := model.NewCatalog(version, entries)
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	return c
}

// staticSource is a non-provider CatalogSource returning a fixed snapshot. It
// names no provider — it is a test seam, not an adapter.
type staticSource struct {
	c   model.Catalog
	err error
}

func (s staticSource) Load() (model.Catalog, error) { return s.c, s.err }

func TestRegistry_NewLoadsInitialSnapshot(t *testing.T) {
	r, err := New(staticSource{c: catalog(t, "v1", "m1")})
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.Version()
	if err != nil || v != "v1" {
		t.Fatalf("version = %q, err=%v", v, err)
	}
	mi, err := r.Get("m1")
	if err != nil || mi.ID != "m1" {
		t.Fatalf("get m1 = %+v, err=%v", mi, err)
	}
}

func TestRegistry_NewFailsIfSourceFails(t *testing.T) {
	loadErr := perr.New(perr.Unavailable, "SOURCE_DOWN")
	if _, err := New(staticSource{err: loadErr}); err == nil {
		t.Fatal("expected New to fail when source fails")
	}
}

func TestRegistry_UninitializedQueriesError(t *testing.T) {
	r := &Registry{} // zero value, no snapshot installed
	if _, err := r.Version(); perr.AsError(err).Code() != "REGISTRY_NOT_INITIALIZED" {
		t.Fatalf("version code = %s", perr.AsError(err).Code())
	}
	if _, err := r.Get("m1"); perr.AsError(err).Code() != "REGISTRY_NOT_INITIALIZED" {
		t.Fatalf("get code = %s", perr.AsError(err).Code())
	}
	if _, err := r.List(); err == nil {
		t.Fatal("list should error when uninitialized")
	}
	if _, err := r.Match(model.Requirement{}); err == nil {
		t.Fatal("match should error when uninitialized")
	}
}

func TestRegistry_GetMissingIsNotFound(t *testing.T) {
	r := NewFromCatalog(catalog(t, "v1", "m1"))
	if _, err := r.Get("nope"); perr.AsError(err).Class() != perr.NotFound {
		t.Fatalf("class = %s, want NotFound", perr.AsError(err).Class())
	}
	if _, err := r.Deployments("nope"); perr.AsError(err).Class() != perr.NotFound {
		t.Fatalf("deployments class = %s, want NotFound", perr.AsError(err).Class())
	}
}

func TestRegistry_MatchEmptyIsNotError(t *testing.T) {
	r := NewFromCatalog(catalog(t, "v1", "m1"))
	got, err := r.Match(model.Requirement{Capabilities: []model.Capability{model.CapBatch}})
	if err != nil {
		t.Fatalf("match errored on empty result: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty match, got %d", len(got))
	}
}

func TestRegistry_RefreshSwapsSnapshot(t *testing.T) {
	r := NewFromCatalog(catalog(t, "v1", "m1"))
	if err := r.Refresh(staticSource{c: catalog(t, "v2", "m1", "m2")}); err != nil {
		t.Fatal(err)
	}
	v, _ := r.Version()
	if v != "v2" {
		t.Fatalf("version after refresh = %q, want v2", v)
	}
	list, _ := r.List()
	if len(list) != 2 {
		t.Fatalf("expected 2 models after refresh, got %d", len(list))
	}
}

// A failed refresh leaves the current snapshot in place ([14 §5]).
func TestRegistry_FailedRefreshKeepsSnapshot(t *testing.T) {
	r := NewFromCatalog(catalog(t, "v1", "m1"))
	err := r.Refresh(staticSource{err: perr.New(perr.Unavailable, "DOWN")})
	if err == nil {
		t.Fatal("expected refresh error")
	}
	v, _ := r.Version()
	if v != "v1" {
		t.Fatalf("failed refresh changed the snapshot to %q", v)
	}
	if _, gerr := r.Get("m1"); gerr != nil {
		t.Fatalf("failed refresh blanked the registry: %v", gerr)
	}
}

// Atomic refresh under heavy concurrency: readers and refreshers run together;
// every read observes a fully-consistent snapshot (either the old or the new
// version, never a mix), and the race detector stays quiet.
func TestRegistry_AtomicRefreshUnderConcurrency(t *testing.T) {
	r := NewFromCatalog(catalog(t, "v1", "m1"))

	// Two whole catalogs a refresher alternates between; each is internally
	// consistent (its version matches its membership), so a torn read would be
	// detectable as a version/membership mismatch.
	catA := catalog(t, "vA", "m1")
	catB := catalog(t, "vB", "m1", "m2")
	sourceA := staticSource{c: catA}
	sourceB := staticSource{c: catB}

	stop := make(chan struct{})
	var refreshers, readers sync.WaitGroup

	// Refreshers: alternate snapshots rapidly until told to stop.
	for w := 0; w < 4; w++ {
		refreshers.Add(1)
		go func() {
			defer refreshers.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				src := sourceA
				if i%2 == 0 {
					src = sourceB
				}
				if err := r.Refresh(src); err != nil {
					t.Errorf("refresh: %v", err)
					return
				}
			}
		}()
	}

	// Readers: each read must see a consistent snapshot — version vA has exactly
	// {m1}; version vB has exactly {m1,m2}. Any other membership is a torn read.
	for rd := 0; rd < 8; rd++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for i := 0; i < 5000; i++ {
				snap, err := r.snapshot()
				if err != nil {
					t.Errorf("snapshot: %v", err)
					return
				}
				list := snap.List()
				ver := snap.Version()
				// Within ONE snapshot, version and membership always agree. "v1" is
				// the registry's SEED version (set by NewFromCatalog before any
				// refresher has won the race to publish vA/vB) and is a legitimate
				// observation, not a torn read; its membership is the same as vA's.
				switch ver {
				case "v1", "vA":
					if len(list) != 1 || list[0].ID != "m1" {
						t.Errorf("torn read: %s has %v", ver, idsOf(list))
						return
					}
				case "vB":
					if len(list) != 2 || list[0].ID != "m1" || list[1].ID != "m2" {
						t.Errorf("torn read: vB has %v", idsOf(list))
						return
					}
				default:
					t.Errorf("torn read: unexpected version %q", ver)
					return
				}
			}
		}()
	}

	readers.Wait() // readers have bounded loops
	close(stop)    // then stop the refreshers
	refreshers.Wait()
}

func idsOf(entries []model.ModelInfo) []model.ModelID {
	out := make([]model.ModelID, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

// A single reader observing a consistent snapshot value: loading the snapshot
// once and querying it must be internally consistent even if a refresh happens
// concurrently, because the query holds an immutable value.
func TestRegistry_SnapshotConsistencyWithinQuery(t *testing.T) {
	r := NewFromCatalog(catalog(t, "vA", "m1"))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10000; i++ {
			c := catalog(t, "vB", "m1", "m2")
			r.current.Store(&c)
			a := catalog(t, "vA", "m1")
			r.current.Store(&a)
		}
	}()
	for i := 0; i < 10000; i++ {
		// snapshot() loads once; the whole query sees that one immutable value.
		snap, err := r.snapshot()
		if err != nil {
			t.Fatal(err)
		}
		list := snap.List()
		ver := snap.Version()
		// Within one snapshot, version and membership always agree.
		if ver == "vA" && (len(list) != 1 || list[0].ID != "m1") {
			t.Fatalf("vA snapshot inconsistent: %v", list)
		}
		if ver == "vB" && (len(list) != 2) {
			t.Fatalf("vB snapshot inconsistent: %v", list)
		}
	}
	wg.Wait()
}
