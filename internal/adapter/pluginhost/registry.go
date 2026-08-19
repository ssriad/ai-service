package pluginhost

import (
	"sync/atomic"

	"github.com/airuntime/platform/internal/domain/capreg"
)

// CapabilityRegistryHolder serves internal/app/pluginhost.CapabilityRegistrySource
// (and this package's own CapabilityRegistrySource) over an atomically
// swappable capreg.Registry snapshot — the same "immutable snapshot, swap
// the whole thing on refresh, lock-free reads via atomic.Pointer" shape
// internal/adapter/registry.Registry already established for the Model
// Registry, applied here to the Capability Registry
// ([05 §3.3.1]: "an immutable snapshot... built fresh, swapped as a whole;
// concurrency-safe atomic swapping is an ADAPTER concern," per increment
// 2's own note — this is that adapter).
type CapabilityRegistryHolder struct {
	current atomic.Pointer[capreg.Registry]
}

// NewCapabilityRegistryHolder builds a holder from an initial snapshot.
func NewCapabilityRegistryHolder(initial capreg.Registry) *CapabilityRegistryHolder {
	h := &CapabilityRegistryHolder{}
	h.current.Store(&initial)
	return h
}

// Snapshot returns the current registry snapshot — implements both
// internal/app/pluginhost.CapabilityRegistrySource and this package's own
// CapabilityRegistrySource (dispatcher.go), which are structurally
// identical by design.
func (h *CapabilityRegistryHolder) Snapshot() capreg.Registry { return *h.current.Load() }

// Refresh atomically installs a new snapshot. An in-flight query holds its
// own already-loaded value, so it completes against the old-or-new
// snapshot consistently, never a half-updated one.
func (h *CapabilityRegistryHolder) Refresh(next capreg.Registry) { h.current.Store(&next) }
