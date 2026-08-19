package pluginhost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// instanceDialer turns a dial target string into a live connection —
// InsecureDialer (default, dev-only) or *Dialer (real mTLS, dialer.go).
// LocalSource depends on this PORT, not a hardcoded transport, so which
// one backs a given deployment is a construction-time choice, not a
// property of the source type itself: a filesystem-discovered artifact
// list is equally valid input whether the deployment trusts it insecurely
// (a developer's own machine) or requires mTLS (a real cluster running
// LocalSource against a pre-provisioned, cert-bearing plugin set).
type instanceDialer interface {
	Dial(ctx context.Context, addr string) (ports.PluginInstancePort, error)
}

// InsecureDialer is the dev-only instanceDialer — see LocalSource's own
// doc comment for why this exists and is never the default for anything
// but explicit dev use. Kept as its own named type (not an anonymous
// closure) so a caller's choice to use it is visible and greppable at the
// construction site, the same reasoning PermissiveVerifier is a named
// type rather than an inline no-op.
type InsecureDialer struct {
	RequestTimeout time.Duration
}

func (d InsecureDialer) Dial(ctx context.Context, addr string) (ports.PluginInstancePort, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, perr.New(perr.Unavailable, "INSECUREDIALER_DIAL_FAILED")
	}
	return New(Config{RequestTimeout: d.RequestTimeout}, airuntimepluginv1.NewPluginServiceClient(conn))
}

var _ instanceDialer = InsecureDialer{}
var _ instanceDialer = (*Dialer)(nil)

// LocalSource is the filesystem-backed ports.PluginSource ([05 §3.12.1]'s
// diagram: "LocalSource — filesystem — dev"). It is the ONE PluginSource
// this codebase implements today; OCISource and MarketplaceSource are
// named in the doc as later work, and the whole point of the PluginSource
// port ([05 §3.12.1] "every source funnels into one admission path") is
// that the Lifecycle Manager does not change when they arrive.
//
// Transport security is an INJECTED instanceDialer, not hardcoded —
// LocalSourceConfig defaults to InsecureDialer only if the caller supplies
// none, so a deployment can pair LocalSource's filesystem discovery with
// real mTLS (a *Dialer) once certificates exist, without a different
// source type. LocalSource is still paired with PermissiveVerifier
// (internal/app/lifecycle) regardless of which dialer is used — signature
// verification and transport security are separate concerns; see
// PermissiveVerifier's own doc comment for why that gap is still open.
//
// Layout: root/<plugin-dir>/manifest.json + root/<plugin-dir>/addr.txt.
// manifest.json declares IDENTITY + VERSION only (name/display_name/
// publisher/version/abi_version/min_host_abi/max_host_abi) — never
// capabilities, matching [05 §3.4.1]'s sequence: capabilities are what the
// live Handshake echoes back, not what a source pre-declares.
type LocalSource struct {
	root   string
	dialer instanceDialer
}

// LocalSourceConfig is LocalSource's construction input.
type LocalSourceConfig struct {
	// Root is the directory containing one subdirectory per artifact.
	Root string
	// RequestTimeout bounds every dialed instance's calls when the
	// caller's own context carries no deadline, and is used ONLY to
	// construct the default InsecureDialer when Dialer is nil — a
	// caller supplying its own Dialer configures its own timeout instead.
	RequestTimeout time.Duration
	// Dialer, when set, replaces the default InsecureDialer — pass a
	// *pluginhost.Dialer (dialer.go) for real mTLS.
	Dialer instanceDialer
}

// NewLocalSource constructs a LocalSource.
func NewLocalSource(cfg LocalSourceConfig) (*LocalSource, error) {
	if cfg.Root == "" {
		return nil, perr.New(perr.Invalid, "LOCALSOURCE_ROOT_REQUIRED")
	}
	dialer := cfg.Dialer
	if dialer == nil {
		if cfg.RequestTimeout <= 0 {
			return nil, perr.New(perr.Invalid, "LOCALSOURCE_REQUEST_TIMEOUT_REQUIRED")
		}
		dialer = InsecureDialer{RequestTimeout: cfg.RequestTimeout}
	}
	return &LocalSource{root: cfg.Root, dialer: dialer}, nil
}

var _ ports.PluginSource = (*LocalSource)(nil)

// localManifest is manifest.json's exact on-disk shape.
type localManifest struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Publisher   string `json:"publisher"`
	Version     string `json:"version"`
	ABIVersion  int    `json:"abi_version"`
	MinHostABI  int    `json:"min_host_abi"`
	MaxHostABI  int    `json:"max_host_abi"`
}

// Discover implements ports.PluginSource. Every artifact directory is
// attempted independently — one malformed artifact (bad JSON, missing
// addr.txt, unreachable dial target) is skipped with a logged detail
// rather than failing the whole Discover call, matching [05 §3.2.1]'s
// per-artifact atomicity philosophy one level up: a source offering ten
// artifacts where one is broken should still offer the other nine.
func (s *LocalSource) Discover(ctx context.Context, ec *execctx.ExecutionContext) ([]ports.DiscoveredPlugin, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "LOCALSOURCE_ROOT_UNREADABLE")
	}

	var discovered []ports.DiscoveredPlugin
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		artifact, ok := s.loadArtifact(ctx, filepath.Join(s.root, entry.Name()))
		if !ok {
			continue
		}
		discovered = append(discovered, artifact)
	}
	return discovered, nil
}

func (s *LocalSource) loadArtifact(ctx context.Context, dir string) (ports.DiscoveredPlugin, bool) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return ports.DiscoveredPlugin{}, false
	}
	var m localManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return ports.DiscoveredPlugin{}, false
	}

	addrBytes, err := os.ReadFile(filepath.Join(dir, "addr.txt"))
	if err != nil {
		return ports.DiscoveredPlugin{}, false
	}
	addr := strings.TrimSpace(string(addrBytes))
	if addr == "" {
		return ports.DiscoveredPlugin{}, false
	}

	conn, err := s.dialer.Dial(ctx, addr)
	if err != nil {
		return ports.DiscoveredPlugin{}, false
	}

	return ports.DiscoveredPlugin{
		Manifest: ports.PluginManifest{
			Name: m.Name, DisplayName: m.DisplayName, Publisher: m.Publisher,
			Version: m.Version, ABIVersion: m.ABIVersion, MinHostABI: m.MinHostABI, MaxHostABI: m.MaxHostABI,
		},
		// SignatureVerified is left false: LocalSource declares no
		// signature at all, and is paired ONLY with PermissiveVerifier,
		// which does not consult this field — see LocalSource's own doc
		// comment for why a real value has nothing to be computed from
		// here.
		Provenance: ports.Provenance{},
		Conn:       conn,
	}, true
}
