package model

import "github.com/airuntime/platform/internal/platform/money"

// This file is the canonical request contract ([14 §3.4]). A request names a
// model requirement OR an explicit model (requirement preferred, explicit
// recorded); it carries structured components, generation parameters, a cache
// directive, and a passthrough escape hatch — never a rendered prompt string and
// never a provider format. The shared Target/Params/CacheDirective/Passthrough
// are embedded by every operation so all of them inherit the same routing,
// caching, and escape-hatch semantics.

// Target selects what model a request runs against ([14 §3.4]). A Requirement is
// preferred (the caller states needs, the registry resolves); an explicit
// ModelID is permitted and recorded. Exactly one is expected; when both are set,
// the explicit ModelID pins and the Requirement further constrains acceptable
// deployments of it.
type Target struct {
	// Requirement expresses model needs without naming one ([14 I3]).
	Requirement *Requirement
	// Model pins an explicit logical model ([14 §3.4]). Still a LOGICAL id — never
	// a provider deployment name ([14 §3.2]).
	Model ModelID
}

// GenerationParams are normalized, provider-neutral generation controls ([14
// §3.4]). Pointer fields distinguish "unset" (use the deployment default) from a
// deliberately-zero value (e.g. temperature 0 for determinism) — a distinction
// that matters for caching and reproducibility ([14 §3.11]).
type GenerationParams struct {
	Temperature     *float64
	TopP            *float64
	MaxOutputTokens *int
	StopSequences   []string
	// ReasoningEffort requests extended reasoning where the capability exists;
	// empty = provider default. A neutral ordinal, not a provider knob.
	ReasoningEffort ReasoningEffort
	// Seed requests deterministic sampling where supported; nil = unset.
	Seed *int64
}

// ReasoningEffort is a neutral ordinal for extended-reasoning requests ([14 §3.3
// capabilities], [15 §3.4]). Adapters map it to each provider's mechanism.
type ReasoningEffort string

const (
	ReasoningDefault ReasoningEffort = ""
	ReasoningLow     ReasoningEffort = "low"
	ReasoningMedium  ReasoningEffort = "medium"
	ReasoningHigh    ReasoningEffort = "high"
)

// CacheMode is a request's cache directive ([14 §3.4, §3.11]).
type CacheMode string

const (
	// CacheUse permits reading and writing the cache where policy allows.
	CacheUse CacheMode = "use"
	// CacheBypass skips the cache for this request but does not forbid others.
	CacheBypass CacheMode = "bypass"
	// CacheForbid forbids caching this request entirely (some data must not be
	// reused, [14 §3.11]).
	CacheForbid CacheMode = "forbid"
)

// Passthrough is the escape hatch ([14 §3.14], [ADR-0000 P11]): provider-specific
// parameters passed through unchanged. Its presence DISABLES fallback and caching
// for the request ([14 I12]) — a fallback deployment may not understand the
// parameters, and non-portable parameters may change semantics unpredictably. The
// gateway does not validate the contents.
type Passthrough struct {
	// Deployment scopes the block to the provider it targets, so the gateway can
	// refuse to apply it if routing lands elsewhere. Empty = any (still disables
	// fallback/caching).
	Deployment DeploymentID
	// Params is opaque provider-specific data, carried and forwarded unchanged.
	Params []byte
}

// Present reports whether a passthrough block is set (non-nil Params).
func (p *Passthrough) Present() bool { return p != nil && len(p.Params) > 0 }

// Common is the request envelope every operation shares ([14 §3.4]). Embedding
// it in each operation's request gives all operations identical routing, budget,
// caching, and escape-hatch handling — "what is genuinely shared is
// infrastructure" ([14 §3.5]).
type Common struct {
	Target      Target
	Params      GenerationParams
	Cache       CacheMode
	Passthrough *Passthrough
	// CostCeiling optionally bounds this call's cost; zero-valued = no ceiling.
	// The budget slice and deadline themselves travel in the ExecutionContext
	// ([14 §3.4], [ADR-0000 P18]) at the port boundary, not in this value.
	CostCeiling money.Amount
}
