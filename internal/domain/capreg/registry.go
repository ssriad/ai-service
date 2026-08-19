package capreg

import (
	"sort"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/plan"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Registry is an immutable SNAPSHOT of every admitted plugin version
// ([05 §3.3] "A first-class runtime component"). Like M3's model
// registry ([14 §5]), it is a value built fresh from a set of versions and
// swapped as a whole — mutation happens by producing a NEW Registry via
// WithVersion, never in place, so a caller holding a Registry value has a
// stable, unchanging view for exactly one resolution pass ([ADR-0000 P9]
// reproducibility: a query result must not shift mid-query because another
// goroutine mutated shared state).
//
// This is a DOMAIN type — concurrency-safe SWAPPING (an atomic.Pointer, a
// mutex-guarded store) is an adapter concern, exactly as [14 increment 2]
// drew that line for the model registry. This package holds only the
// immutable snapshot and its query logic.
type Registry struct {
	// versions is keyed by (PluginName, Version) conceptually, but stored as
	// an ORDERED slice — never a map — so iteration for resolution is
	// deterministic without needing a separate sort step per query
	// ([ADR-0000 P9], the same discipline model.Catalog uses).
	versions []PluginVersion
}

// NewRegistry builds a snapshot from a set of versions, validating
// referential integrity ONLY (no duplicate (name, version) pairs) — it does
// NOT validate each version's own state machine (that was already enforced
// when each PluginVersion was constructed and transitioned; re-validating
// here would duplicate, not strengthen, that guarantee).
func NewRegistry(versions []PluginVersion) (Registry, error) {
	seen := make(map[string]bool, len(versions))
	for _, v := range versions {
		key := string(v.Name()) + "@" + string(v.Version())
		if seen[key] {
			return Registry{}, perr.New(perr.Invalid, "CAPREG_DUPLICATE_PLUGIN_VERSION",
				perr.P("name", string(v.Name())), perr.P("version", string(v.Version())))
		}
		seen[key] = true
	}
	out := make([]PluginVersion, len(versions))
	copy(out, versions)
	return Registry{versions: out}, nil
}

// WithVersion returns a NEW Registry with the given version added or
// replacing the prior entry of the SAME (name, version) — the mechanism a
// caller uses to apply one lifecycle transition's result. Never mutates the
// receiver.
func (r Registry) WithVersion(v PluginVersion) Registry {
	key := string(v.Name()) + "@" + string(v.Version())
	out := make([]PluginVersion, 0, len(r.versions)+1)
	replaced := false
	for _, existing := range r.versions {
		if string(existing.Name())+"@"+string(existing.Version()) == key {
			out = append(out, v)
			replaced = true
			continue
		}
		out = append(out, existing)
	}
	if !replaced {
		out = append(out, v)
	}
	return Registry{versions: out}
}

// Versions returns every admitted version, regardless of state — a copy.
func (r Registry) Versions() []PluginVersion {
	out := make([]PluginVersion, len(r.versions))
	copy(out, r.versions)
	return out
}

// VersionsOf returns every version of one plugin, in the order they were
// added (which a caller ensures is admission order — this package does not
// itself track admission time, matching the "no clock in domain" rule
// ([25 §9])).
func (r Registry) VersionsOf(name PluginName) []PluginVersion {
	var out []PluginVersion
	for _, v := range r.versions {
		if v.Name() == name {
			out = append(out, v)
		}
	}
	return out
}

// ScopeContext is the caller-supplied authorization input for Resolve —
// [05 §3.3.2]'s "tenant's enabled plugins, grants, ceiling" from
// ConfigurationProvider. This package does NOT fetch it (that is an
// adapter's job, ConfigurationProvider is an app-layer port this domain
// package must not import) — the caller resolves it once per request and
// passes it in, which is also what keeps resolution PURE and testable
// without a fake provider.
type ScopeContext struct {
	// EnabledPlugins is the tenant's enabled-plugin set ([05 §3.3.2] step 1).
	// A nil/empty set is NOT "nothing enabled" by convention here — it is
	// passed as an explicit ALLOW-ALL sentinel via AllPluginsEnabled to avoid
	// a silent "empty means deny" vs "empty means allow" ambiguity; ordinary
	// callers set this from real tenant configuration.
	EnabledPlugins    map[PluginName]bool
	AllPluginsEnabled bool
	GrantedScopes     []string
}

// resolutionRejection names one candidate excluded during resolution, mirroring
// plan.rejectedCandidate's pattern from the M3 gateway — routing decisions
// need to be explainable, and capability resolution is exactly such a
// decision ([08 §3.12] "Capability candidates: what discovery returned, what
// was filtered out and by which rule").
type ResolutionRejection struct {
	CapabilityID capability.ID
	PluginName   PluginName
	Version      Version
	Reason       string
}

// ResolutionResult is Resolve's output: the ranked, authorized candidates
// ([05 §3.3.2] "ranked CapabilityBindings (immutable, pinned)") plus every
// rejection, for explainability. Binding pinning itself (choosing exactly
// one final candidate and recording the pin) is the PLANNER's job at
// Capability Resolution time ([06] stage 5) — this type returns the ranked
// SET; a later increment's stage wiring does the pinning.
type ResolutionResult struct {
	Candidates []Candidate
	Rejected   []ResolutionRejection
}

// Candidate is one capability descriptor that survived structural resolution,
// with the plugin version that offers it.
type Candidate struct {
	Descriptor capability.Descriptor
	PluginName PluginName
	Version    Version
}

// Resolve performs [05 §3.3.2]'s resolution sequence, STRUCTURAL STEPS ONLY:
//
//  1. filter to tenant-enabled plugins
//  2. filter to ACTIVE (routable) versions
//  3. filter by required_scopes ⊆ granted_scopes — "authorization happens
//     HERE, before anything is returned"
//  4. [ABSENT] semantic matching — frozen, spike-gated ([05 §3.3.3])
//  5. [ABSENT] Behavior capability rules — needs [27], a separate milestone
//  6. rank by cost, THEN latency, THEN version — the structural tail of
//     [05 §3.3.2] step 6 ("semantic score → cost → latency → version");
//     semantic score is omitted since step 4 is absent, so cost is the
//     PRIMARY sort key here, not secondary as it will be once semantic
//     scoring exists.
//  7. this method does NOT pin (that is planning-time, done by the
//     consumer using [05 §3.3.4]'s conflict-resolution tiebreak, exposed
//     separately as Pin below).
//
// req filters candidates by kind/side-effect/tags via
// plan.Requirement.SatisfiedBy — the SAME structural predicate the plan
// package itself uses, so a candidate returned here is guaranteed
// re-checkable by the caller without duplicating matching logic.
func (r Registry) Resolve(req plan.Requirement, scope ScopeContext) ResolutionResult {
	var result ResolutionResult

	for _, v := range r.versions {
		// Step 1: tenant-enabled plugins.
		if !scope.AllPluginsEnabled && !scope.EnabledPlugins[v.Name()] {
			result.Rejected = append(result.Rejected, rejectAll(v, "plugin_not_enabled")...)
			continue
		}
		// Step 2: ACTIVE (routable) versions only.
		if !v.State().Routable() {
			result.Rejected = append(result.Rejected, rejectAll(v, "version_not_routable")...)
			continue
		}
		for _, d := range v.Capabilities() {
			if !req.SatisfiedBy(d) {
				result.Rejected = append(result.Rejected, ResolutionRejection{
					CapabilityID: d.ID(), PluginName: v.Name(), Version: v.Version(),
					Reason: "requirement_not_satisfied",
				})
				continue
			}
			// Step 3: authorization BEFORE anything is returned — "the model
			// cannot be talked into calling something it was never shown."
			if !d.HasScopes(scope.GrantedScopes) {
				result.Rejected = append(result.Rejected, ResolutionRejection{
					CapabilityID: d.ID(), PluginName: v.Name(), Version: v.Version(),
					Reason: "insufficient_scope",
				})
				continue
			}
			result.Candidates = append(result.Candidates, Candidate{
				Descriptor: d, PluginName: v.Name(), Version: v.Version(),
			})
		}
	}

	// Step 6 (structural tail): cost ascending, then latency ascending, then
	// version DESCENDING (higher version preferred, [05 §3.3.4] rule 5) —
	// stable sort so equal-key candidates keep the deterministic order they
	// arrived in (versions slice order, itself caller-controlled, never a
	// map range).
	sort.SliceStable(result.Candidates, func(i, j int) bool {
		a, b := result.Candidates[i], result.Candidates[j]
		if a.Descriptor.CostHintMicros() != b.Descriptor.CostHintMicros() {
			return a.Descriptor.CostHintMicros() < b.Descriptor.CostHintMicros()
		}
		if a.Descriptor.LatencyHintP99Ms() != b.Descriptor.LatencyHintP99Ms() {
			return a.Descriptor.LatencyHintP99Ms() < b.Descriptor.LatencyHintP99Ms()
		}
		return a.Version > b.Version // string compare stands in for SemVer precedence — see Version's doc comment
	})

	return result
}

// rejectAll builds a rejection record for every capability a version WOULD
// have offered, when the version itself is excluded before its individual
// capabilities are even considered (steps 1-2). Explainability requires this:
// [08 §3.12] wants to know not just "which capabilities were filtered" but
// which by which rule, and a version-level exclusion is itself a rule.
func rejectAll(v PluginVersion, reason string) []ResolutionRejection {
	caps := v.Capabilities()
	out := make([]ResolutionRejection, len(caps))
	for i, d := range caps {
		out[i] = ResolutionRejection{CapabilityID: d.ID(), PluginName: v.Name(), Version: v.Version(), Reason: reason}
	}
	return out
}

// Pin applies [05 §3.3.4]'s TOTAL, deterministic conflict resolution to a
// candidate SET (typically Resolve's output) and returns exactly one
// winner. tenantPreference, when non-empty, is checked FIRST (rule 1); this
// package has no notion of "the tenant's configuration," so the caller
// resolves that value and passes it in — matching ScopeContext's own
// "caller supplies, this package doesn't fetch" discipline. Behavior-rule
// denial (rule 2, [27 §5]) is NOT implemented here — that milestone doesn't
// exist yet — so Pin implements rules 1 and 3-6 only; a later increment
// layers rule 2 in front of this method without changing its signature,
// since a Behavior denial is exactly an additional pre-filter on the input
// slice.
func Pin(candidates []Candidate, tenantPreference capability.ID) (Candidate, bool) {
	if len(candidates) == 0 {
		return Candidate{}, false
	}
	// Rule 1: tenant preference, if expressed and present in the set.
	if tenantPreference != "" {
		for _, c := range candidates {
			if c.Descriptor.ID() == tenantPreference {
				return c, true
			}
		}
	}
	// Rules 3-6 are already encoded in Resolve's sort (cost → latency →
	// version); rule 6's final tiebreak (capability ID ascending) is applied
	// here since Resolve's sort does not need it (a caller may pass an
	// unsorted slice to Pin directly, so Pin re-sorts defensively rather than
	// assuming Resolve's ordering survived intermediate handling).
	winner := candidates[0]
	for _, c := range candidates[1:] {
		if less(c, winner) {
			winner = c
		}
	}
	return winner, true
}

// less implements [05 §3.3.4]'s total order (rules 3-6, semantic score
// omitted per the freeze): cost ascending, latency ascending, version
// descending, capability ID ascending — the LAST rule is what "guarantees
// totality" per the doc, so it must never be skipped even when every other
// field ties.
func less(a, b Candidate) bool {
	if a.Descriptor.CostHintMicros() != b.Descriptor.CostHintMicros() {
		return a.Descriptor.CostHintMicros() < b.Descriptor.CostHintMicros()
	}
	if a.Descriptor.LatencyHintP99Ms() != b.Descriptor.LatencyHintP99Ms() {
		return a.Descriptor.LatencyHintP99Ms() < b.Descriptor.LatencyHintP99Ms()
	}
	if a.Version != b.Version {
		return a.Version > b.Version
	}
	return a.Descriptor.ID() < b.Descriptor.ID()
}
