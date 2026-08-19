package catalog

import (
	"embed"
	"os"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

//go:embed data/catalog.yaml
var embedded embed.FS

// embeddedPath is the single embedded document. A constant rather than a
// parameter: the embedded catalog is what ships WITH the binary, so there is
// exactly one and it cannot be selected at runtime.
const embeddedPath = "data/catalog.yaml"

// EmbeddedSource serves the catalog compiled into the binary ([14 §3.3.1]:
// "shipping it with the platform means a consumer does not have to describe what
// a model can do"). It is the default source, so a deployment always boots with
// valid reference data and no external dependency — a platform that could not
// start without an operator supplying a catalog would fail closed on its own
// reference data, which is not what [ADR-0000 P8] asks for.
//
// It holds no state and performs no I/O beyond reading the embedded bytes, so it
// is safe for concurrent use.
type EmbeddedSource struct{}

var _ ports.CatalogSource = EmbeddedSource{}

// NewEmbedded returns the embedded catalog source.
func NewEmbedded() EmbeddedSource { return EmbeddedSource{} }

// Load decodes the embedded document. A failure here is a BUILD defect, not an
// operational one: the bytes are fixed at compile time, so if they do not decode
// the binary itself is wrong — which is why the embedded catalog is covered by a
// test that decodes it.
func (EmbeddedSource) Load() (model.Catalog, error) {
	data, err := embedded.ReadFile(embeddedPath)
	if err != nil {
		return model.Catalog{}, perr.New(perr.Internal, "CATALOG_EMBEDDED_UNREADABLE")
	}
	return Decode(data)
}

// FileSource serves the catalog from a file on disk, which is what makes the
// catalog "versioned and refreshable without a deployment" ([14 §3.3.1]) —
// prices and availability change on a provider's schedule, not on ours, so
// correcting them must not require a rebuild.
//
// Each Load re-reads the file, so the registry's Refresh picks up an edited
// catalog. This type deliberately provides no polling or watching: [14 §3.16]
// makes every catalog change a configuration act, and inventing a refresh
// schedule the architecture does not specify would be invented behavior. When a
// refresh happens is the operator's decision, driven through Registry.Refresh.
type FileSource struct {
	path string
}

var _ ports.CatalogSource = (*FileSource)(nil)

// NewFile roots a file source at path. The path is deployment configuration
// ([ADR-0000 P19]) — never tenant configuration, since the catalog does not vary
// by tenant ([14 I19]).
func NewFile(path string) (*FileSource, error) {
	if path == "" {
		return nil, perr.New(perr.Invalid, "CATALOG_PATH_REQUIRED")
	}
	return &FileSource{path: path}, nil
}

// Load reads and decodes the file.
//
// A read or decode failure returns an error and NO catalog. That is deliberate
// and safe: Registry.Refresh keeps the current snapshot when a load fails, so a
// bad edit leaves the running platform on its last valid catalog rather than
// blanking it ([14 §5] — a stale-but-valid catalog beats none). Returning a
// partial catalog instead would be the dangerous option, because a model missing
// from it becomes unroutable without anything reporting a fault.
func (s *FileSource) Load() (model.Catalog, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		// The OS message can contain the filesystem path — operator detail, not
		// tenant-facing ([A7 §3.8]).
		return model.Catalog{}, perr.New(perr.Unavailable, "CATALOG_FILE_UNREADABLE",
			perr.I("origin", err.Error()))
	}
	return Decode(data)
}
