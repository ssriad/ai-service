// Package httptransport is the concrete HTTP/SSE transport for the
// Anthropic-compatible adapter ([15 §3.6]). It is the ONE place networking, HTTP,
// SSE decoding, and API-key auth appear — the adapter core
// (internal/adapter/llm/anthropic) stays free of net/http ([15 §60]).
//
// It implements anthropic.Transport, dealing only in the adapter's
// provider-shaped types — no canonical model.* type crosses this boundary.
// Deployment configuration (endpoint, API key, version, timeout) is supplied at
// construction by the composition root ([ADR-0000 P19]); nothing tenant-scoped
// appears here.
//
// Resilience is the GATEWAY's ([15 §3.9]): NO retry, NO backoff, NO client-level
// timeout (which would cut streaming); per-request deadlines come from the
// caller's context plus a deployment hard cap. RetryDisabled() makes that
// explicit ([15 I7]).
package httptransport

import (
	"net/http"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Compile-time guarantee this transport satisfies the adapter's seam.
var _ anthropic.Transport = (*Transport)(nil)

// defaultAnthropicVersion is the anthropic-version header value used when the
// deployment config does not override it. Anthropic requires this header.
const defaultAnthropicVersion = "2023-06-01"

// Config is the deployment-scoped transport configuration ([15 §3.11], [ADR-0000
// P19]). Endpoint, APIKey, and Version are deployment settings from the
// composition root — never tenant configuration.
type Config struct {
	// BaseURL is the API root. Required.
	BaseURL string
	// APIKey authenticates the caller, sent as the x-api-key header ([15 §3.3]).
	// Deployment configuration, memory-only, never logged ([18 §3.5]).
	APIKey string
	// Version is the anthropic-version header; defaults to defaultAnthropicVersion
	// when empty.
	Version string
	// RequestTimeout is a HARD per-request cap on top of the caller's deadline; it
	// never EXTENDS the caller's deadline ([15 I8]). Zero means caller's deadline
	// only.
	RequestTimeout time.Duration
}

// Transport executes Anthropic-compatible requests over HTTP/SSE.
type Transport struct {
	cfg    Config
	client *http.Client
}

// New constructs the transport, validating configuration and building an
// http.Client with NO automatic retries and NO client-level timeout.
func New(cfg Config) (*Transport, error) {
	if cfg.BaseURL == "" {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_HTTP_BASE_URL_REQUIRED")
	}
	if cfg.APIKey == "" {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_HTTP_API_KEY_REQUIRED")
	}
	if cfg.Version == "" {
		cfg.Version = defaultAnthropicVersion
	}
	return &Transport{
		cfg: cfg,
		client: &http.Client{
			Transport:     http.DefaultTransport,
			CheckRedirect: noRedirectRetry,
		},
	}, nil
}

// RetryDisabled reports that the transport performs no automatic retry/backoff
// ([15 I7]). Always true.
func (t *Transport) RetryDisabled() bool { return true }

func noRedirectRetry(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}
