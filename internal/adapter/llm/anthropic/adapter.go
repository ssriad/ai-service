package anthropic

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Compile-time guarantee the adapter implements the port without modifying it
// ([15 §3.2], increment requirement).
var _ ports.LLMPort = (*Adapter)(nil)

// Config is the deployment-scoped configuration for one Anthropic-compatible
// deployment ([15 §3.11], [14 §3.3.1]). It is platform/deployment configuration,
// NOT tenant configuration ([ADR-0000 P19]). Credentials and endpoints belong to
// the concrete transport; this config carries only what translation needs.
type Config struct {
	// WireModel is the provider-specific model name put on the wire. Empty is
	// invalid. Provider-internal — the platform routes on logical ids ([14 §3.2]).
	WireModel string
	// Deployment is the platform DeploymentID this instance serves ([14 I4]).
	Deployment model.DeploymentID
	// Capabilities is the deployment's DECLARED capability set ([15 §3.3.1]).
	Capabilities model.CapabilitySet
	// SupportedParams declares which canonical generation parameters this
	// deployment honors; unsupported ones are DROPPED, never approximated ([15
	// I16]).
	SupportedParams shared.SupportedParams
	// DefaultMaxTokens is the max_tokens the adapter supplies when the caller sets
	// none — Anthropic REQUIRES max_tokens, so a sensible deployment default is
	// needed. Must be > 0.
	DefaultMaxTokens int
}

// Adapter is the Anthropic-compatible LLMPort implementation. Immutable after
// construction and safe for concurrent use: no mutable state; per-request state
// (stream assemblers, correlators) is created per call.
type Adapter struct {
	cfg  Config
	tx   Transport
	mint func() string
}

// New constructs the adapter, validating configuration and failing fast, never
// panicking ([15 §3.2]). SDK-retry-disabled ([15 I7]) is structural: this adapter
// vendors no provider SDK, so there is no hidden retry to disable.
func New(cfg Config, tx Transport, mint func() string) (*Adapter, error) {
	if cfg.WireModel == "" {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_WIRE_MODEL_REQUIRED")
	}
	if cfg.Deployment == "" {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_DEPLOYMENT_REQUIRED")
	}
	if tx == nil {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_TRANSPORT_REQUIRED")
	}
	if mint == nil {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_MINT_REQUIRED")
	}
	if cfg.DefaultMaxTokens <= 0 {
		return nil, perr.New(perr.Invalid, "ANTHROPIC_DEFAULT_MAX_TOKENS_REQUIRED")
	}
	return &Adapter{cfg: cfg, tx: tx, mint: mint}, nil
}

// RetryDisabled reports that no SDK-level retry/backoff/timeout is in effect ([15
// I7]). Always true: the adapter vendors no SDK.
func (a *Adapter) RetryDisabled() bool { return true }

// Operations returns the operations this adapter implements ([15 §3.2]). The
// Anthropic surface implements text completion and structured output; it does NOT
// offer embeddings (Anthropic has no embeddings endpoint, [15 §3.11]) or the
// media operations, which are honestly reported unsupported rather than stubbed.
func (a *Adapter) Operations() []model.Operation {
	return []model.Operation{
		model.OpComplete,
		model.OpGenerateStructured,
	}
}
