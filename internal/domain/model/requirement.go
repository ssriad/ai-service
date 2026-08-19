package model

import "github.com/airuntime/platform/internal/platform/money"

// Requirement expresses what a caller NEEDS from a model without naming one
// ([14 §3.4, I3], [ADR-0000 P11]). The registry resolves a Requirement to a
// logical ModelID and routing resolves that to a Deployment; the caller never
// participates in either. A Requirement is a value object — immutable once
// built, safe to share.
//
// Every field is optional and additive: an unset field imposes no constraint, so
// the zero Requirement matches anything. This is what lets the contract stay
// stable — a new routing input is a new optional field, never a breaking change.
type Requirement struct {
	// Capabilities the deployment must support (e.g. tool calling, ≥ vision).
	Capabilities []Capability
	// MinContextWindow is the minimum total context window in tokens; 0 = no min.
	MinContextWindow int
	// MinOutputTokens is the minimum separately-limited output budget; 0 = no min.
	MinOutputTokens int
	// MinQualityTier is the lowest acceptable quality tier; 0 = unspecified.
	MinQualityTier QualityTier
	// MaxCostPerCall bounds the estimated cost of a single call; zero-valued
	// (empty currency) means no ceiling. Enforcement is the gateway's ([14
	// §3.10]); this only carries the constraint.
	MaxCostPerCall money.Amount
	// Region constrains where inference may happen, for residency policy ([14
	// §3.7.1]). Empty = unconstrained. An opaque platform region code.
	Region string
	// DataHandling constrains retention / training-use posture for compliance
	// routing ([14 §3.3 data_handling]). Empty = unconstrained.
	DataHandling DataHandling
}

// DataHandling is a compliance-routing constraint on how a deployment may treat
// request data ([14 §3.3, §3.7.1]). A closed set so routing can filter on it
// deterministically.
type DataHandling string

const (
	DataHandlingUnspecified DataHandling = ""
	// DataHandlingNoRetention requires the deployment not retain request content.
	DataHandlingNoRetention DataHandling = "no_retention"
	// DataHandlingNoTraining requires request content not be used for training.
	DataHandlingNoTraining DataHandling = "no_training"
)

// Pricing is the published price of a model per unit of usage ([14 §3.3
// pricing]), as reference data owned by the platform catalog ([14 §3.3.1]). All
// rates are money.Amount per one million tokens, so integer minor-unit
// arithmetic stays exact for realistic token counts; the effective-date and
// version fields make a cost figure reconcilable ([14 §3.9], [23 §6]).
type Pricing struct {
	// Version identifies this pricing revision; recorded on every response so a
	// cost figure is traceable to the rate that produced it ([14 §3.4]).
	Version string
	// Per-million-token rates. CachedInput and Reasoning are separate where a
	// provider distinguishes them ([14 §3.9]); zero-valued means not distinguished.
	InputPerMillion       money.Amount
	OutputPerMillion      money.Amount
	CachedInputPerMillion money.Amount
	ReasoningPerMillion   money.Amount
}

// ModelInfo is the platform-owned catalog entry for one logical model ([14
// §3.3]). It is REFERENCE DATA, identical across tenants ([14 I19, §3.3.1]);
// which models a tenant may use is tenant configuration and lives elsewhere. A
// value object: the registry hands out copies, callers never mutate it.
type ModelInfo struct {
	ID             ModelID
	Family         string
	Version        string
	Capabilities   CapabilitySet
	ContextWindow  int // total tokens
	MaxOutput      int // separate output limit where one exists; 0 = same as context
	Tokenizer      string
	Pricing        Pricing
	QualityTier    QualityTier
	Availability   Availability
	Region         string
	DataHandling   DataHandling
	// Deployments serving this model. Reference to platform-operated endpoints;
	// selection among them is routing's job ([14 §3.2]).
	Deployments []DeploymentID
}

// Availability is a model's lifecycle status in the catalog ([14 §3.3]).
type Availability string

const (
	AvailabilityGA         Availability = "generally_available"
	AvailabilityPreview    Availability = "preview"
	AvailabilityDeprecated Availability = "deprecated"
	AvailabilityRetired    Availability = "retired"
)

// Satisfies reports whether a model meets a requirement's structural
// constraints: capabilities, context window, output budget, quality tier,
// region, and data handling. Cost is NOT checked here — a per-call cost ceiling
// depends on the request's token estimate, which is the gateway's to compute
// ([14 §3.9]); this pure check covers only what a ModelInfo alone can decide.
func (mi ModelInfo) Satisfies(r Requirement) bool {
	if !mi.Capabilities.HasAll(r.Capabilities...) {
		return false
	}
	if r.MinContextWindow > 0 && mi.ContextWindow < r.MinContextWindow {
		return false
	}
	if r.MinOutputTokens > 0 && mi.effectiveMaxOutput() < r.MinOutputTokens {
		return false
	}
	if r.MinQualityTier != 0 && mi.QualityTier < r.MinQualityTier {
		return false
	}
	if r.Region != "" && mi.Region != r.Region {
		return false
	}
	if r.DataHandling != DataHandlingUnspecified && mi.DataHandling != r.DataHandling {
		return false
	}
	return true
}

// effectiveMaxOutput is MaxOutput when a separate output limit exists, otherwise
// the full context window.
func (mi ModelInfo) effectiveMaxOutput() int {
	if mi.MaxOutput > 0 {
		return mi.MaxOutput
	}
	return mi.ContextWindow
}
