package ports

import "github.com/airuntime/platform/internal/domain/model"

// CatalogSource is the outbound seam supplying model catalog snapshots to the
// registry ([14 §3.3.1]). It is the ONLY mechanism for catalog loading — the
// concrete source (embedded reference data, a file, a gRPC feed) is a deployment
// concern behind this port. This keeps the platform from committing to a catalog
// file format the architecture does not specify.
//
// Load takes NO context.Context and NO ExecutionContext, deliberately. The
// catalog is platform reference data, identical across tenants ([14 I19]) — it
// is neither tenant-scoped nor request-scoped, so an ExecutionContext would
// misrepresent its scope (and the signature analyzer, [ADR-0000 P18], correctly
// forbids a context-taking method without one). Catalog refresh is a background
// lifecycle operation, not a request; a concrete source needing cancellation
// binds its own context at construction. "Versioned and refreshable" ([14
// §3.3.1]) means each Load returns a new immutable snapshot the registry swaps in.
type CatalogSource interface {
	Load() (model.Catalog, error)
}
