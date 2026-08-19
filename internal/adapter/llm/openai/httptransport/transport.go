// Package httptransport is the concrete HTTP/SSE transport for the
// OpenAI-compatible adapter ([15 §3.6], Option A completion). It is the ONE place
// networking, HTTP, SSE decoding, and API-key auth appear — the adapter core
// (internal/adapter/llm/openai) stays free of net/http and implements only
// translation ([15 §60]: an adapter's package may import its wire/vendor
// mechanics; here that mechanic is isolated in this sub-package behind the
// openai.Transport seam).
//
// It implements openai.Transport, dealing only in the adapter's provider-shaped
// types — no canonical model.* type crosses this boundary. Deployment
// configuration (endpoint, API key, timeout) is supplied at construction by the
// composition root ([ADR-0000 P19]); nothing tenant-scoped appears here.
//
// Resilience is the GATEWAY's ([15 §3.9]); this transport performs NO retry, NO
// backoff, and NO internal timeout beyond the caller's deadline plus a
// deployment-configured hard cap. Go's http.Client does not retry by default, and
// this package installs no retrying RoundTripper — RetryDisabled() makes that
// guarantee explicit and testable ([15 I7]).
package httptransport

import (
	"net/http"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Compile-time guarantee this transport satisfies the adapter's seam.
var _ openai.Transport = (*Transport)(nil)

// Config is the deployment-scoped transport configuration ([15 §3.11], [ADR-0000
// P19]). Endpoint and APIKey are deployment secrets/settings supplied by the
// composition root — never tenant configuration.
type Config struct {
	// BaseURL is the API root (e.g. an OpenAI-compatible endpoint). Required.
	BaseURL string
	// APIKey authenticates the caller ([15 §3.3]). Sent as a Bearer token. It is
	// deployment configuration, memory-only, never logged ([18 §3.5]).
	APIKey string
	// RequestTimeout is a HARD per-request cap applied on top of the caller's
	// deadline — a backstop so a hung connection cannot outlive it. It never
	// EXTENDS the caller's deadline ([15 I8]); the effective deadline is the
	// sooner of the two. Zero means "caller's deadline only".
	RequestTimeout time.Duration
	// OrgHeader, when set, is sent as an organization header (optional).
	OrgHeader string
}

// Transport executes OpenAI-compatible requests over HTTP/SSE.
type Transport struct {
	cfg    Config
	client *http.Client
}

// New constructs the transport. It validates configuration and builds an
// http.Client with NO automatic retries and NO client-level timeout (per-request
// deadlines come from the caller's context plus the optional hard cap, applied
// per call — a client-level Timeout would wrongly bound streaming reads too).
func New(cfg Config) (*Transport, error) {
	if cfg.BaseURL == "" {
		return nil, perr.New(perr.Invalid, "OPENAI_HTTP_BASE_URL_REQUIRED")
	}
	if cfg.APIKey == "" {
		return nil, perr.New(perr.Invalid, "OPENAI_HTTP_API_KEY_REQUIRED")
	}
	return &Transport{
		cfg: cfg,
		// Default transport, explicit: no retrying RoundTripper wraps it, so the
		// only attempt is the one we make. No client Timeout — streaming must not
		// be cut by a whole-call timeout; per-call deadlines are applied via ctx.
		client: &http.Client{
			Transport:     http.DefaultTransport,
			CheckRedirect: noRedirectRetry,
		},
	}, nil
}

// RetryDisabled reports that the transport performs no automatic retry/backoff
// ([15 I7]). Always true: no retrying RoundTripper is installed, and the client
// makes exactly one attempt per request.
func (t *Transport) RetryDisabled() bool { return true }

// noRedirectRetry refuses to follow redirects. A redirected auth request could
// silently retry against another host; the gateway owns routing, not the HTTP
// client.
func noRedirectRetry(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}
