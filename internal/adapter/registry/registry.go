// Package registry is the runtime Model Registry adapter (L4, [14 §3.3]). It
// holds the current, immutable model.Catalog snapshot and serves the platform's
// queries against it. It is provider-agnostic: it names no provider and embeds
// no provider metadata — everything it serves comes from a validated catalog
// snapshot ([14 I19]).
//
// The registry owns exactly two responsibilities: atomic snapshot management
// (swap one immutable Catalog for another on refresh) and query delegation to
// the current snapshot. It contains no routing, cost, budget, or fallback logic
// — those consume the registry, they do not live in it ([14 §3.7] is a later
// increment).
//
// Reads are LOCK-FREE ([increment requirement]): the current snapshot lives in
// an atomic.Pointer, so a query loads the pointer once and operates on an
// immutable value with no lock. A Refresh publishes a new snapshot by a single
// atomic store, so a query in flight during a refresh sees a fully-consistent
// old-or-new snapshot, never a half-updated one.
package registry

import (
	"sync/atomic"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Registry serves queries against the current model catalog snapshot, swappable
// atomically. The zero value is not usable; construct with New.
type Registry struct {
	// current holds the active *model.Catalog. atomic.Pointer gives lock-free
	// reads and a single-store publish on refresh.
	current atomic.Pointer[model.Catalog]
}

// New builds a registry from an initial catalog source, loading and installing
// the first snapshot. It fails if the source cannot supply a valid catalog: a
// registry with no catalog would answer every query with "not found", which
// hides a misconfiguration rather than surfacing it.
func New(src ports.CatalogSource) (*Registry, error) {
	r := &Registry{}
	if err := r.Refresh(src); err != nil {
		return nil, err
	}
	return r, nil
}

// NewFromCatalog builds a registry from an already-built snapshot. Useful for
// tests and for a composition root that constructs the catalog directly.
func NewFromCatalog(c model.Catalog) *Registry {
	r := &Registry{}
	r.current.Store(&c)
	return r
}

// Refresh loads a new snapshot from the source and atomically installs it. The
// old snapshot keeps serving in-flight queries until they complete (they hold
// their own loaded value); the store is a single atomic operation, so no query
// ever observes a partially-applied catalog. A load or validation failure leaves
// the current snapshot in place — a refresh that cannot produce a valid catalog
// must not blank the registry ([14 §5]: a stale-but-valid catalog beats none).
func (r *Registry) Refresh(src ports.CatalogSource) error {
	c, err := src.Load()
	if err != nil {
		return err
	}
	r.current.Store(&c)
	return nil
}

// snapshot returns the current catalog, or an error if none is installed. Every
// query goes through this single lock-free load.
func (r *Registry) snapshot() (*model.Catalog, error) {
	c := r.current.Load()
	if c == nil {
		return nil, perr.New(perr.FailedPrecondition, "REGISTRY_NOT_INITIALIZED")
	}
	return c, nil
}

// Version returns the current catalog's revision, or an error if uninitialized.
func (r *Registry) Version() (string, error) {
	c, err := r.snapshot()
	if err != nil {
		return "", err
	}
	return c.Version(), nil
}

// Get returns a model by logical ID from the current snapshot. A missing model
// is a typed NotFound, not a zero value — a caller must be able to distinguish
// "no such model" from "a model with empty fields".
func (r *Registry) Get(id model.ModelID) (model.ModelInfo, error) {
	c, err := r.snapshot()
	if err != nil {
		return model.ModelInfo{}, err
	}
	mi, ok := c.Get(id)
	if !ok {
		return model.ModelInfo{}, perr.New(perr.NotFound, "MODEL_NOT_FOUND",
			perr.I("model_id", id.String()))
	}
	return mi, nil
}

// List returns every model in the current snapshot, in stable order.
func (r *Registry) List() ([]model.ModelInfo, error) {
	c, err := r.snapshot()
	if err != nil {
		return nil, err
	}
	return c.List(), nil
}

// Match returns the models satisfying a requirement, in stable order — the
// registry's deterministic requirement→candidate resolution ([14 §3.14, I3]). An
// empty result is a valid answer (no model satisfies the requirement), NOT an
// error: the caller decides whether that is a routing failure ([14 §5]).
func (r *Registry) Match(req model.Requirement) ([]model.ModelInfo, error) {
	c, err := r.snapshot()
	if err != nil {
		return nil, err
	}
	return c.Match(req), nil
}

// Deployments returns the deployment IDs serving a model. A missing model is a
// typed NotFound.
func (r *Registry) Deployments(id model.ModelID) ([]model.DeploymentID, error) {
	c, err := r.snapshot()
	if err != nil {
		return nil, err
	}
	deps, ok := c.Deployments(id)
	if !ok {
		return nil, perr.New(perr.NotFound, "MODEL_NOT_FOUND",
			perr.I("model_id", id.String()))
	}
	return deps, nil
}
