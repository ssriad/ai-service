// Package model is the AI Gateway's canonical, provider-agnostic domain (L1,
// [14 §3.4], [15]). It defines the request/response contracts, the operation
// set, the capability model, the error taxonomy, and the value objects that
// cross the gateway boundary — with NO provider name and NO orchestration
// dependency ([14 I1, I2], [03 §9.1]). Every provider adapter translates to and
// from these types; nothing above the adapter ever sees a provider format.
//
// Pure domain: no I/O, no context, no clock, no vendor SDK. The types here are
// immutable value objects — the intent is that this contract stays stable for
// the lifetime of the platform, so adapters and callers never need it to change.
package model

// ModelID is a platform-owned LOGICAL model identifier ([14 §3.2, locked
// decision 2026-07-23]). Routing, tenant policy, and caller requests reference
// only this — never a provider-specific deployment name, alias, or tag, which
// exist solely inside a Deployment's adapter configuration ([15 §3.11]). Keeping
// routing logical is what makes failover between deployments of the same model
// semantically transparent ([14 §3.8.1]).
type ModelID string

func (m ModelID) String() string { return string(m) }
func (m ModelID) Empty() bool    { return m == "" }

// ProviderID identifies a provider (infrastructure: transport, auth, limits,
// error shapes — [14 §3.2]). It labels registry/deployment reference data and
// telemetry; it is NEVER part of a routing decision or a caller request. The
// value is an opaque platform identifier, not a vendor brand string.
type ProviderID string

func (p ProviderID) String() string { return string(p) }

// DeploymentID identifies one concrete way to reach one model through one
// provider ([14 §3.2]). Deployments are what routing selects; a caller never
// names one. Recorded on every response ([14 I4]) so a deployment-specific
// problem is visible, not hidden behind a model-level view.
type DeploymentID string

func (d DeploymentID) String() string { return string(d) }

// QualityTier is an ordinal the platform maintains for quality-based routing
// ([14 §3.3]). Higher is better; the zero value means unspecified. It is an
// ordering, not a score — comparisons are meaningful, arithmetic is not.
type QualityTier int

// Operation is one typed gateway operation ([14 §3.5]). It is a closed set: a
// new modality is a new operation behind an ADR ([14 §7]), never a new field on
// a polymorphic call. Adapters declare which operations they support ([15 §3.2]).
type Operation string

const (
	OpComplete           Operation = "complete"            // chat/text completion, streaming or buffered
	OpEmbed              Operation = "embed"               // text or multimodal embeddings
	OpGenerateImage      Operation = "generate_image"      // image generation
	OpTranscribe         Operation = "transcribe"          // audio -> text
	OpSynthesize         Operation = "synthesize"          // text -> audio
	OpAnalyze            Operation = "analyze"             // vision / document understanding
	OpGenerateStructured Operation = "generate_structured" // constrained output against a schema
)

// AllOperations is the closed operation set, in a stable order. It exists so a
// registry or conformance driver can iterate operations deterministically
// without hardcoding the list.
func AllOperations() []Operation {
	return []Operation{
		OpComplete, OpEmbed, OpGenerateImage, OpTranscribe,
		OpSynthesize, OpAnalyze, OpGenerateStructured,
	}
}
