package toolexec

import (
	"sync/atomic"

	"github.com/airuntime/platform/internal/domain/toolreg"
)

// ToolRegistryHolder serves internal/app/toolexec.ToolRegistrySource over
// an atomically swappable toolreg.Registry snapshot — the same
// atomic-snapshot shape internal/adapter/registry.Registry established for
// the Model Registry and internal/adapter/pluginhost.CapabilityRegistryHolder
// mirrors for the Capability Registry, applied here to the Tool Registry
// ([09 §3.2]: tool resolution is a function of LIVE system state, so this
// snapshot is expected to refresh far more often than the Capability
// Registry's — still an atomic swap, never an in-place mutation, so a
// resolution in flight never observes a half-updated candidate set).
type ToolRegistryHolder struct {
	current atomic.Pointer[toolreg.Registry]
}

// NewToolRegistryHolder builds a holder from an initial snapshot.
func NewToolRegistryHolder(initial toolreg.Registry) *ToolRegistryHolder {
	h := &ToolRegistryHolder{}
	h.current.Store(&initial)
	return h
}

// Snapshot returns the current registry snapshot — implements
// internal/app/toolexec.ToolRegistrySource.
func (h *ToolRegistryHolder) Snapshot() toolreg.Registry { return *h.current.Load() }

// Refresh atomically installs a new snapshot.
func (h *ToolRegistryHolder) Refresh(next toolreg.Registry) { h.current.Store(&next) }
