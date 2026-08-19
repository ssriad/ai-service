// Package capability is the platform's capability-descriptor domain
// ([05 §3.2.2], [05 §3.3], [ADR-0000 P17], [ADR-0019]).
//
// NAMING TRAP, stated once here so it is never repeated by accident: this
// package's Descriptor is UNRELATED to model.Capability in
// internal/domain/model ([14]/[15]) — that is an AI PROVIDER'S declared
// feature (streaming, vision, tool_calling). THIS package is a PLUGIN's
// registered unit of "what the platform can do" (send_email, search_crm). The
// two are different concepts that happen to share an English word; this
// package deliberately does NOT reuse the name model.Capability to keep them
// from colliding at an import site.
//
// Pure domain (L1): no I/O, no context, no clock, no registry, no resolution
// logic. This package holds only the descriptor SHAPE and its structural
// validation — the "build now" half of the Capability Registry per
// IMPLEMENTATION-PLAN.md §3.2. Semantic indexing, ranking/fusion, and
// presentation (the probabilistic half, gated on SPIKE-01) are NOT here and
// must not be added here without the spike returning.
//
// `semantics` and `tags` are OPAQUE strings throughout this package: matched,
// stored, and passed through, never parsed or switched on ([05 §3.2.2]: "A
// core switch over a semantic verb would be a [ADR-0000 P1] violation"). No
// function in this package inspects their content.
package capability

import perr "github.com/airuntime/platform/internal/platform/errors"

// Kind is the closed set of the nine plugin registration surfaces
// ([05 §3.1]). "Adding a tenth kind requires an ADR and must not change
// resolution, authorization, or versioning" — so this set is not designed to
// be extended casually.
type Kind string

const (
	KindTool            Kind = "tool"
	KindKnowledgeSource Kind = "knowledge_source"
	KindPrompt          Kind = "prompt"
	KindAgent           Kind = "agent"
	KindEventHandler    Kind = "event_handler"
	KindMemoryProvider  Kind = "memory_provider"
	KindPolicy          Kind = "policy"
	KindWorkflowNode    Kind = "workflow_node"
	KindValidator       Kind = "validator"
)

// AllKinds is the closed set in a stable order, for deterministic iteration
// (a registry listing, a conformance driver) — never derived from a map range.
func AllKinds() []Kind {
	return []Kind{
		KindTool, KindKnowledgeSource, KindPrompt, KindAgent, KindEventHandler,
		KindMemoryProvider, KindPolicy, KindWorkflowNode, KindValidator,
	}
}

// SideEffectClass is the closed set governing gating, retryability, and
// confirmation ([05 §3.2.2], [09 §1]). Ordered least to most consequential;
// the order itself is not meaningful to code, only to a human reading it.
type SideEffectClass string

const (
	// EffectRead performs no state change.
	EffectRead SideEffectClass = "read"
	// EffectWrite changes state but is not destructive.
	EffectWrite SideEffectClass = "write"
	// EffectDestructive changes state in a way that may not be recoverable —
	// requires approval gating in a plan ([08 §3.9] check 6) and compensation if
	// durable ([07 I8]).
	EffectDestructive SideEffectClass = "destructive"
	// EffectExternal has consequences outside the platform's own state (sending
	// an email, charging a card) — the platform cannot compensate for it by
	// undoing its own records.
	EffectExternal SideEffectClass = "external_effect"
)

func (c SideEffectClass) valid() bool {
	switch c {
	case EffectRead, EffectWrite, EffectDestructive, EffectExternal:
		return true
	default:
		return false
	}
}

// ID is a capability's identity: "<plugin>.<name>", namespaced by the
// plugin's reverse-DNS name so two plugins cannot collide on the same ID
// ([05 §3.3.4]). It is data, never typed into core code as a literal
// ([02 §3.7]) — this package only carries the value, it does not enumerate
// known IDs.
type ID string

func (i ID) String() string { return string(i) }

// Requirement dependency on another capability, expressed as WHAT is needed —
// never a concrete ID — so composition does not couple two plugins together
// ([05 §3.2.2] "Requirements on other capabilities, expressed as requirements
// not IDs"). Deliberately a thin alias of Requirement's shape rather than a
// separate type: a dependency and a top-level requirement are matched by the
// identical resolution pipeline ([05 §3.3.2]).
type Dependency struct {
	Kind            Kind
	RequiredScopes  []string
	SideEffectClass SideEffectClass
}

// Deprecation marks a descriptor for managed migration ([05 §3.2.2]).
// ReplacementRequirement is a Requirement, not a concrete ID — the same
// "never couple by identity" rule that governs Dependency.
type Deprecation struct {
	// ReplacementKind + ReplacementTags describe what should be used instead, in
	// requirement shape (never a literal ID, for the same reason as Dependency).
	ReplacementKind Kind
	ReplacementTags []string
	// SunsetAt is a date string (RFC 3339 date), opaque to this package — display
	// only. Not a time.Time: this is domain data, not a decision input, and
	// internal/domain is determinism-enforced ([25 §9]) with no use here for a
	// parsed clock value.
	SunsetAt string
	Reason   string
}

// Example is one input/output exemplar, used for selection quality and eval
// fixtures ([05 §3.2.2], deferred consumer: [24 §6] — that document does not
// exist in this repository; this type only carries the data it would need).
type Example struct {
	Input  []byte // opaque JSON, validated against InputSchema at admission
	Output []byte // opaque JSON, validated against OutputSchema at admission
	Note   string
}

// Descriptor is a plugin's declared unit of capability ([05 §3.2.2] — "The
// single most important schema in the platform"). It is immutable once
// constructed via New: a capability that could change after admission would
// let a plugin's behavior drift from what was validated.
//
// Every field here is DATA — none of it is interpreted, branched on, or
// pattern-matched by this package or by anything importing it for anything
// beyond structural comparison. Semantics/tags matching for discovery is a
// LATER, spike-gated concern; this type only carries the shape.
type Descriptor struct {
	id      ID
	kind    Kind
	version string // SemVer of the CONTRACT ([ADR-0000 V6]), not the plugin build

	summary   string
	semantics string   // opaque structured-intent string ([05 §3.2.2])
	tags      []string // opaque, plugin-defined

	inputSchema  []byte // JSON Schema, opaque to this package
	outputSchema []byte

	sideEffectClass SideEffectClass
	idempotent      bool

	requiredScopes []string

	costHintMicros   int64 // cost_hint, in the same micros unit as budget.CostLimitMicros ([14 §3.9])
	latencyHintP50Ms int64
	latencyHintP99Ms int64

	dependencies []Dependency
	examples     []Example
	deprecation  *Deprecation // nil = not deprecated
}

// New constructs a Descriptor, running EVERY structural admission check
// ([05 §3.2.1] "all must pass or none are admitted" — applied here at the
// single-descriptor level; manifest-wide atomicity across multiple
// descriptors is the Plugin Host's responsibility, a later increment).
//
// Deliberately does NOT validate InputSchema/OutputSchema as JSON Schema
// documents — schema-DIALECT validation is a registration-time concern for
// the concrete schema validator, not this domain constructor (the same
// separation [14 increment 10] drew for the gateway: this type treats schema
// bytes as opaque, never Unmarshal'd).
func New(cfg Config) (Descriptor, error) {
	if cfg.ID == "" {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_ID_REQUIRED")
	}
	if cfg.Kind == "" {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_KIND_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	if !kindValid(cfg.Kind) {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_KIND_UNKNOWN",
			perr.P("id", cfg.ID.String()), perr.P("kind", string(cfg.Kind)))
	}
	if cfg.Version == "" {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_VERSION_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	if cfg.Summary == "" {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_SUMMARY_REQUIRED", perr.P("id", cfg.ID.String()))
	}
	if !cfg.SideEffectClass.valid() {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_SIDE_EFFECT_CLASS_UNKNOWN",
			perr.P("id", cfg.ID.String()), perr.P("side_effect_class", string(cfg.SideEffectClass)))
	}
	if cfg.CostHintMicros < 0 {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_COST_HINT_NEGATIVE", perr.P("id", cfg.ID.String()))
	}
	if cfg.LatencyHintP50Ms < 0 || cfg.LatencyHintP99Ms < 0 {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_LATENCY_HINT_NEGATIVE", perr.P("id", cfg.ID.String()))
	}
	if cfg.LatencyHintP99Ms > 0 && cfg.LatencyHintP50Ms > cfg.LatencyHintP99Ms {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_LATENCY_HINT_P50_EXCEEDS_P99", perr.P("id", cfg.ID.String()))
	}
	for i, d := range cfg.Dependencies {
		if !d.SideEffectClass.valid() && d.SideEffectClass != "" {
			return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_DEPENDENCY_SIDE_EFFECT_CLASS_UNKNOWN",
				perr.P("id", cfg.ID.String()), perr.I("dependency_index", itoa(i)))
		}
		if d.Kind != "" && !kindValid(d.Kind) {
			return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_DEPENDENCY_KIND_UNKNOWN",
				perr.P("id", cfg.ID.String()), perr.I("dependency_index", itoa(i)))
		}
	}
	if cfg.Deprecation != nil && cfg.Deprecation.ReplacementKind != "" && !kindValid(cfg.Deprecation.ReplacementKind) {
		return Descriptor{}, perr.New(perr.Invalid, "CAPABILITY_DEPRECATION_REPLACEMENT_KIND_UNKNOWN", perr.P("id", cfg.ID.String()))
	}

	// Every slice is copied so the returned Descriptor cannot be mutated via the
	// caller's input slice after construction — the immutability the doc
	// comment promises has to hold structurally, not by convention.
	return Descriptor{
		id: cfg.ID, kind: cfg.Kind, version: cfg.Version,
		summary: cfg.Summary, semantics: cfg.Semantics, tags: cloneStrings(cfg.Tags),
		inputSchema: cloneBytes(cfg.InputSchema), outputSchema: cloneBytes(cfg.OutputSchema),
		sideEffectClass: cfg.SideEffectClass, idempotent: cfg.Idempotent,
		requiredScopes:   cloneStrings(cfg.RequiredScopes),
		costHintMicros:   cfg.CostHintMicros,
		latencyHintP50Ms: cfg.LatencyHintP50Ms, latencyHintP99Ms: cfg.LatencyHintP99Ms,
		dependencies: cloneDependencies(cfg.Dependencies),
		examples:     cloneExamples(cfg.Examples),
		deprecation:  cloneDeprecation(cfg.Deprecation),
	}, nil
}

// Config is the input to New — a plain struct rather than functional options,
// matching the constructor style used throughout this codebase's domain
// packages (e.g. model.Requirement, model.ModelInfo).
type Config struct {
	ID      ID
	Kind    Kind
	Version string

	Summary   string
	Semantics string
	Tags      []string

	InputSchema  []byte
	OutputSchema []byte

	SideEffectClass SideEffectClass
	Idempotent      bool

	RequiredScopes []string

	CostHintMicros   int64
	LatencyHintP50Ms int64
	LatencyHintP99Ms int64

	Dependencies []Dependency
	Examples     []Example
	Deprecation  *Deprecation
}

func kindValid(k Kind) bool {
	for _, known := range AllKinds() {
		if k == known {
			return true
		}
	}
	return false
}

// --- accessors: read-only, so a Descriptor cannot be mutated through a query ---

func (d Descriptor) ID() ID                           { return d.id }
func (d Descriptor) Kind() Kind                       { return d.kind }
func (d Descriptor) Version() string                  { return d.version }
func (d Descriptor) Summary() string                  { return d.summary }
func (d Descriptor) Semantics() string                { return d.semantics }
func (d Descriptor) SideEffectClass() SideEffectClass { return d.sideEffectClass }
func (d Descriptor) Idempotent() bool                 { return d.idempotent }
func (d Descriptor) CostHintMicros() int64            { return d.costHintMicros }
func (d Descriptor) LatencyHintP50Ms() int64          { return d.latencyHintP50Ms }
func (d Descriptor) LatencyHintP99Ms() int64          { return d.latencyHintP99Ms }

// Tags returns a copy — callers cannot mutate the descriptor's stored slice.
func (d Descriptor) Tags() []string { return cloneStrings(d.tags) }

// InputSchema / OutputSchema return copies of the opaque schema bytes.
func (d Descriptor) InputSchema() []byte  { return cloneBytes(d.inputSchema) }
func (d Descriptor) OutputSchema() []byte { return cloneBytes(d.outputSchema) }

// RequiredScopes returns a copy, in the order declared — resolution's
// authorization step ([05 §3.3.2] step 3) reads this as a set, but the stored
// order is preserved for deterministic display/audit.
func (d Descriptor) RequiredScopes() []string { return cloneStrings(d.requiredScopes) }

// Dependencies returns a copy of the requirement list.
func (d Descriptor) Dependencies() []Dependency { return cloneDependencies(d.dependencies) }

// Examples returns a copy.
func (d Descriptor) Examples() []Example { return cloneExamples(d.examples) }

// Deprecated reports whether this descriptor carries a deprecation.
func (d Descriptor) Deprecated() bool { return d.deprecation != nil }

// Deprecation returns the deprecation record and whether one is present.
func (d Descriptor) Deprecation() (Deprecation, bool) {
	if d.deprecation == nil {
		return Deprecation{}, false
	}
	return *d.deprecation, true
}

// HasScopes reports whether granted is a superset of this descriptor's
// required scopes — the exact structural check [05 §3.3.2] step 3 performs
// ("required_scopes ⊆ granted_scopes"). A pure set-membership function: no
// I/O, no registry lookup, callable directly by a resolver.
func (d Descriptor) HasScopes(granted []string) bool {
	grantedSet := make(map[string]bool, len(granted))
	for _, s := range granted {
		grantedSet[s] = true
	}
	for _, req := range d.requiredScopes {
		if !grantedSet[req] {
			return false
		}
	}
	return true
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func cloneDependencies(d []Dependency) []Dependency {
	if d == nil {
		return nil
	}
	out := make([]Dependency, len(d))
	for i, dep := range d {
		out[i] = Dependency{Kind: dep.Kind, RequiredScopes: cloneStrings(dep.RequiredScopes), SideEffectClass: dep.SideEffectClass}
	}
	return out
}

func cloneExamples(e []Example) []Example {
	if e == nil {
		return nil
	}
	out := make([]Example, len(e))
	for i, ex := range e {
		out[i] = Example{Input: cloneBytes(ex.Input), Output: cloneBytes(ex.Output), Note: ex.Note}
	}
	return out
}

func cloneDeprecation(dep *Deprecation) *Deprecation {
	if dep == nil {
		return nil
	}
	cp := *dep
	cp.ReplacementTags = cloneStrings(dep.ReplacementTags)
	return &cp
}

// itoa avoids importing strconv solely for error attribute formatting,
// matching the small-helper convention used elsewhere in this codebase's
// domain/app packages.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
