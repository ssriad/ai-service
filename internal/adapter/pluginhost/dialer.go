// dialer.go is the REAL, deployment-grade connection path to a plugin
// instance — cert-file-based mutual TLS ([05 §3.5]'s enforcement table:
// "mTLS with plugin identity"). It is the counterpart LocalSource's own
// package doc comment names as still-missing: LocalSource dials
// INSECURELY and is explicitly dev-only; Dialer is what a real
// PluginSource (a later OCISource/MarketplaceSource, or LocalSource
// upgraded to a real deployment mode) uses instead.
//
// What this file does NOT decide: how certificates get onto disk. Loading
// a CA cert, a client cert, and a client key from configured file paths is
// as far as this codebase's authority reaches — issuance, rotation, and
// distribution (cert-manager, Vault, a manual process) are deployment
// tooling choices outside a Go composition root's scope, exactly as
// [05 §3.5]'s enforcement table treats mTLS as one layer among several
// (NetworkPolicy, service account, resource limits) that together are a
// DEPLOYMENT posture, not something this package alone can guarantee.
package pluginhost

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// TLSConfig names the three files real mTLS needs — the CA that verifies a
// plugin's presented server certificate, and this runtime's own client
// certificate + key, presented so the plugin side can verify the RUNTIME's
// identity too ("mutual"). All three are required together: a dialer that
// verified the plugin without presenting its own identity would only be
// half of mTLS.
type TLSConfig struct {
	CAFile   string
	CertFile string
	KeyFile  string
}

// Dialer constructs real, mTLS-secured connections to plugin instances.
// One Dialer serves every instance a deployment connects to — the
// certificate material is loaded once at construction, not per dial, so a
// misconfigured cert fails fast at startup rather than on the first
// admission attempt.
type Dialer struct {
	creds          credentials.TransportCredentials
	requestTimeout time.Duration
}

// NewDialer loads the CA and client certificate material and constructs a
// Dialer. Fails closed: any file that cannot be read or parsed is a
// construction error, never a degraded "dial without verification" mode —
// [ADR-0000 P8] fail-closed on safety applies to transport identity the
// same as everywhere else this platform enforces it.
func NewDialer(cfg TLSConfig, requestTimeout time.Duration) (*Dialer, error) {
	if cfg.CAFile == "" {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_CA_FILE_REQUIRED")
	}
	if cfg.CertFile == "" {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_CERT_FILE_REQUIRED")
	}
	if cfg.KeyFile == "" {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_KEY_FILE_REQUIRED")
	}
	if requestTimeout <= 0 {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_REQUEST_TIMEOUT_REQUIRED")
	}

	caPEM, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_CA_FILE_UNREADABLE")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_CA_FILE_INVALID")
	}

	clientCert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, perr.New(perr.Invalid, "PLUGINDIALER_CLIENT_CERT_INVALID")
	}

	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{clientCert},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS13,
	}
	return &Dialer{creds: credentials.NewTLS(tlsCfg), requestTimeout: requestTimeout}, nil
}

// Dial constructs an mTLS-secured connection to addr and wraps it as a
// ports.PluginInstancePort. Like LocalSource's own insecure dial,
// grpc.NewClient does not connect eagerly — a target that is unreachable
// or presents an untrusted certificate fails at the first RPC (the
// Lifecycle Manager's own Handshake call), not here.
func (d *Dialer) Dial(ctx context.Context, addr string) (ports.PluginInstancePort, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(d.creds))
	if err != nil {
		return nil, perr.New(perr.Unavailable, "PLUGINDIALER_DIAL_FAILED")
	}
	return New(Config{RequestTimeout: d.requestTimeout}, airuntimepluginv1.NewPluginServiceClient(conn))
}
