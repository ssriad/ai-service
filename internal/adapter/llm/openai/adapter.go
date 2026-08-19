package openai

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Compile-time guarantee that the adapter implements the port without modifying
// the interface ([15 §3.2], increment requirement).
var _ ports.LLMPort = (*Adapter)(nil)

// Config is the deployment-scoped configuration for one OpenAI-compatible
// deployment ([15 §3.11], [14 §3.3.1]). It is platform/deployment configuration,
// NOT tenant configuration ([ADR-0000 P19]) — no tenant, credential, or
// per-request field appears here. Credentials and endpoints belong to the
// concrete transport (a later increment), so this config carries only what the
// adapter's TRANSLATION needs.
type Config struct {
	// WireModel is the provider-specific model name the adapter puts on the wire
	// (e.g. a deployment's upstream model id). It is provider-internal and never
	// surfaces above the adapter — the platform routes on logical model ids ([14
	// §3.2]). Empty is invalid.
	WireModel string
	// Deployment is the platform DeploymentID this adapter instance serves. It is
	// recorded on every response and error ([14 I4], [15 §3.10]).
	Deployment model.DeploymentID
	// Capabilities is the deployment's DECLARED capability set ([15 §3.3.1]).
	// Startup verification and runtime demotion (a later increment) narrow it;
	// the adapter reports this as the current advertised set.
	Capabilities model.CapabilitySet
	// SupportedParams declares which canonical generation parameters this
	// deployment honors; unsupported ones are DROPPED, never approximated ([15
	// §3.4, I16]).
	SupportedParams shared.SupportedParams
}

// Adapter is the OpenAI-compatible LLMPort implementation. It holds its
// deployment config, the injected transport seam, and the tool-call ID minter.
// It is immutable after construction and safe for concurrent use: it holds no
// mutable state, and per-request state (stream assemblers, correlators) is
// created per call.
type Adapter struct {
	cfg   Config
	tx    Transport
	// mint produces a platform tool-call id. Injected so the adapter depends on
	// the platform ID authority by function, not by importing a concrete
	// generator, and so tests can mint deterministically ([15 I13]).
	mint func() string
}

// New constructs the adapter. It validates configuration and fails fast, never
// panics ([15 §3.2 Construction]). It requires a transport and a minter — the
// adapter cannot function without a wire seam or an ID source.
//
// SDK-retry-disabled ([15 §3.9.1, I7]) is satisfied structurally here: this
// adapter vendors NO provider SDK, so there is no hidden SDK retry/backoff/
// timeout to disable — resilience is entirely the gateway's ([15 §3.9]), and the
// transport honors (never extends) the caller's deadline. RetryDisabled() makes
// that guarantee explicit and testable for the conformance suite.
func New(cfg Config, tx Transport, mint func() string) (*Adapter, error) {
	if cfg.WireModel == "" {
		return nil, perr.New(perr.Invalid, "OPENAI_WIRE_MODEL_REQUIRED")
	}
	if cfg.Deployment == "" {
		return nil, perr.New(perr.Invalid, "OPENAI_DEPLOYMENT_REQUIRED")
	}
	if tx == nil {
		return nil, perr.New(perr.Invalid, "OPENAI_TRANSPORT_REQUIRED")
	}
	if mint == nil {
		return nil, perr.New(perr.Invalid, "OPENAI_MINT_REQUIRED")
	}
	return &Adapter{cfg: cfg, tx: tx, mint: mint}, nil
}

// RetryDisabled reports that no SDK-level retry/backoff/timeout is in effect ([15
// I7]). Always true for this adapter: it vendors no SDK. The gateway owns all
// resilience ([15 §3.9]).
func (a *Adapter) RetryDisabled() bool { return true }

// Operations returns the operations this adapter implements ([15 §3.2]). The
// OpenAI-compatible surface implements the text/tool/structured operations; the
// media operations are declared unsupported for this deployment shape and are
// omitted rather than stubbed, so the gateway never dispatches them here.
func (a *Adapter) Operations() []model.Operation {
	return []model.Operation{
		model.OpComplete,
		model.OpEmbed,
		model.OpGenerateStructured,
	}
}
