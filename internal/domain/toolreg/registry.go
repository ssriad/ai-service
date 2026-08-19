// Package toolreg is the Tool Registry domain ([09 §3.2], [09 §3.6.1]) —
// DELIBERATELY SEPARATE from internal/domain/capreg (the Capability
// Registry): "their inputs differ in KIND. Capability resolution is a
// function of intent and authorization — stable, cacheable, reproducible.
// Tool resolution is a function of LIVE SYSTEM STATE — health, load, cache
// warmth — which is deliberately NOT reproducible, and must not contaminate
// planning" ([09 §3.2]). Merging them would make planning depend on
// transient conditions, breaking [ADR-0000 P9]'s reproducibility
// requirement for non-LLM decisions.
//
// Consequently this package's Resolve takes RUNTIME SIGNALS (health,
// remaining budget, remaining deadline) as explicit CALLER-SUPPLIED input —
// exactly the same "this package doesn't fetch, the caller resolves and
// passes in" discipline capreg.ScopeContext uses, but here it matters even
// more: these signals are non-deterministic by nature, and the only way to
// keep THIS package pure and testable is to never let it read a clock, a
// health monitor, or a budget ledger itself.
//
// The policy gate ([09 §3.8] — allow/deny/require_approval) is EXPLICITLY
// NOT part of resolution: "5 · rank... TR-->>EX: ordered ToolBinding
// candidates" happens BEFORE "EX->>PG: evaluate" in [09 §3.6.1]'s sequence.
// This package ranks; a separate, later increment gates.
//
// Pure domain (L1): no I/O, no context, no clock.
package toolreg

import (
	"sort"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// HealthState is the caller-supplied liveness signal for one registered tool
// ([09 §3.6.1] step 2 "drop unhealthy / breaker-open"). This package does
// not compute it — a later increment's adapter layer (mirroring the M3
// gateway's per-deployment breaker, internal/app/gateway/breaker.go) feeds
// it in per resolution call.
type HealthState string

const (
	HealthHealthy     HealthState = "healthy"
	HealthUnhealthy   HealthState = "unhealthy"
	HealthBreakerOpen HealthState = "breaker_open"
)

func (h HealthState) routable() bool { return h == HealthHealthy }

// Registration is one tool's entry in the registry, paired with the LIVE
// signals resolution needs — deliberately NOT baked into tool.Tool itself
// (tool.Tool is the immutable CONTRACT; these fields change continuously,
// which is exactly why [09 §3.2] keeps them out of the contract type).
type Registration struct {
	Tool   tool.Tool
	Health HealthState
	// CacheWarm is a coarse, caller-supplied warmth signal ([09 §3.6.1] step
	// 5 "rank: cache warmth → cost → latency → version") — this package does
	// not implement a cache itself (that is the M3 gateway's exact-tier
	// cache pattern, reusable but not duplicated here); it only ranks by
	// whatever warmth the caller reports.
	CacheWarm bool
}

// Registry is an immutable snapshot of registered tools — same "swap the
// whole snapshot, never mutate in place" pattern as capreg.Registry and
// M3's model.Catalog, for the same reproducibility reason ([ADR-0000 P9]):
// a resolution pass must see one consistent view.
type Registry struct {
	registrations []Registration
}

// NewRegistry builds a snapshot, rejecting duplicate tool IDs — a tool
// registered twice would make resolution ambiguous about which live-signal
// pair applies.
func NewRegistry(regs []Registration) (Registry, error) {
	seen := make(map[tool.ID]bool, len(regs))
	for _, r := range regs {
		if seen[r.Tool.ID()] {
			return Registry{}, perr.New(perr.Invalid, "TOOLREG_DUPLICATE_TOOL_ID", perr.P("tool_id", r.Tool.ID().String()))
		}
		seen[r.Tool.ID()] = true
	}
	out := make([]Registration, len(regs))
	copy(out, regs)
	return Registry{registrations: out}, nil
}

// WithRegistration returns a NEW Registry with the given registration added
// or replacing the prior entry for the same tool ID — the mechanism a
// caller uses to apply a live-signal update (e.g. a breaker opening)
// without waiting for a full re-registration.
func (r Registry) WithRegistration(reg Registration) Registry {
	out := make([]Registration, 0, len(r.registrations)+1)
	replaced := false
	for _, existing := range r.registrations {
		if existing.Tool.ID() == reg.Tool.ID() {
			out = append(out, reg)
			replaced = true
			continue
		}
		out = append(out, existing)
	}
	if !replaced {
		out = append(out, reg)
	}
	return Registry{registrations: out}
}

func (r Registry) Registrations() []Registration {
	out := make([]Registration, len(r.registrations))
	copy(out, r.registrations)
	return out
}

// RuntimeConditions is the caller-supplied live state Resolve filters
// against ([09 §3.6.1] steps 3-4): remaining budget and remaining deadline.
// Named distinctly from capreg.ScopeContext (which is authorization/scoping
// input) because these are RESOURCE inputs — a different kind of signal,
// per this package's whole reason for existing separately.
type RuntimeConditions struct {
	RemainingCostMicros int64
	RemainingDeadlineMs int64
}

// rejection mirrors capreg.ResolutionRejection and the M3 gateway's
// rejectedCandidate — the same explainability pattern repeated a third time
// in this codebase, now clearly a platform convention rather than a
// one-off: routing/resolution decisions are recorded with WHY a candidate
// was excluded, not just that it was.
type Rejection struct {
	ToolID tool.ID
	Reason string
}

// ResolutionResult is Resolve's output: ranked ToolBinding candidates plus
// every rejection.
type ResolutionResult struct {
	Candidates []Registration
	Rejected   []Rejection
}

// Resolve implements [09 §3.6.1]'s 5-step sequence:
//
//  1. candidates fulfilling the pinned capability
//  2. drop unhealthy / breaker-open
//  3. drop those exceeding remaining budget (cost_metadata)
//  4. drop those exceeding remaining deadline (latency)
//  5. rank: cache warmth → cost → latency → version
//
// capabilityID is the PINNED capability from planning-time Capability
// Resolution ([06] stage 5) — never a Requirement here, because by the time
// Tool Resolution runs the capability is already fixed; only which
// IMPLEMENTATION serves it is still open ([09 §3.2] "Capability Resolution:
// pinned... Tool Resolution: execution time").
func (r Registry) Resolve(capabilityID capability.ID, cond RuntimeConditions) ResolutionResult {
	var result ResolutionResult

	for _, reg := range r.registrations {
		// Step 1: fulfils the pinned capability.
		if !reg.Tool.FulfilsCapability(capabilityID) {
			continue // not a candidate at all; not a REJECTION — it was never in scope
		}
		// Step 2: health / breaker.
		if !reg.Health.routable() {
			result.Rejected = append(result.Rejected, Rejection{ToolID: reg.Tool.ID(), Reason: "unhealthy"})
			continue
		}
		// Step 3: budget. Only the FIXED-cost portion is checkable without a
		// unit count the caller hasn't supplied (per-unit/token costs need a
		// projected quantity this package has no way to know — that
		// projection is the execution engine's job, a later increment); a
		// fixed-basis tool is checked exactly, others pass this step and are
		// re-checked with real projected cost at dispatch time.
		if reg.Tool.Cost().Basis == tool.CostBasisFixed && reg.Tool.Cost().FixedMicros > cond.RemainingCostMicros {
			result.Rejected = append(result.Rejected, Rejection{ToolID: reg.Tool.ID(), Reason: "budget_exceeded"})
			continue
		}
		// Step 4: deadline, using the tool's DEFAULT timeout as the
		// worst-case latency estimate — the same "known metadata only, never
		// an estimate we invented" discipline the M3 gateway used for
		// context-length validation (increment 10).
		if reg.Tool.Timeout().DefaultMillis > cond.RemainingDeadlineMs {
			result.Rejected = append(result.Rejected, Rejection{ToolID: reg.Tool.ID(), Reason: "deadline_exceeded"})
			continue
		}
		result.Candidates = append(result.Candidates, reg)
	}

	// Step 5: cache warmth (warm first) → cost → latency → version.
	sort.SliceStable(result.Candidates, func(i, j int) bool {
		a, b := result.Candidates[i], result.Candidates[j]
		if a.CacheWarm != b.CacheWarm {
			return a.CacheWarm // true (warm) sorts before false
		}
		if ac, bc := rankCostMicros(a.Tool.Cost()), rankCostMicros(b.Tool.Cost()); ac != bc {
			return ac < bc
		}
		if a.Tool.Timeout().DefaultMillis != b.Tool.Timeout().DefaultMillis {
			return a.Tool.Timeout().DefaultMillis < b.Tool.Timeout().DefaultMillis
		}
		return a.Tool.ID() > b.Tool.ID() // stand-in for version precedence; see capreg's identical note
	})

	return result
}

// rankCostMicros reduces a tool's declared cost to a single comparable value
// for ranking ([09 §3.6.1] step 5 "cost"). Fixed cost is exact; per-unit and
// token costs rank by their PER-UNIT rate — an approximation stated
// explicitly, since ranking by total cost would need a unit count this
// package does not have (the same limitation the budget check above states).
func rankCostMicros(c tool.CostMetadata) int64 {
	if c.Basis == tool.CostBasisFixed {
		return c.FixedMicros
	}
	return c.PerUnitMicros
}
