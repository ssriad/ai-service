// Package policygate is the Tool System's policy gate domain ([09 §3.8],
// [18 §3.4]) — the FIVE-STAGE pipeline every tool invocation passes through:
// "No exceptions, no fast path, no trusted tools" ([09 §3.8]).
//
// "The gate is structural, not a decorator. It lives inside the only
// dispatch path, so it cannot be omitted by wiring" ([09 §3.8] property 5) —
// this package cannot enforce THAT property by itself (it is an architecture
// constraint on where this gate is CALLED FROM, a later increment's
// concern); what it CAN and does enforce structurally is that Evaluate
// always runs all five stages in order and returns a total, typed decision
// — there is no partial-evaluation return path.
//
// Pure domain (L1): no I/O, no context, no clock. Every stage's SOURCE OF
// TRUTH — verified claims, ConfigurationProvider budgets/policy classes, the
// run's budget ledger, tenant policy capabilities — is caller-supplied
// input, exactly like capreg/toolreg's "this package doesn't fetch"
// discipline. This package decides; it does not go get the facts.
package policygate

import (
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
)

// Stage is the closed, ORDERED set of five gate stages ([09 §3.8] diagram).
// "Ordering is by decisiveness and cost" — authorization first (cheapest,
// most decisive), compliance last (may need a plugin call) — so the order
// below IS the mandatory evaluation order, not an arbitrary listing.
type Stage string

const (
	StageAuthorization Stage = "authorization"
	StageTenantLimits  Stage = "tenant_limits"
	StageBudget        Stage = "budget"
	StageSafety        Stage = "safety"
	StageCompliance    Stage = "compliance"
)

// AllStages returns the five stages IN MANDATORY EVALUATION ORDER.
func AllStages() []Stage {
	return []Stage{StageAuthorization, StageTenantLimits, StageBudget, StageSafety, StageCompliance}
}

// Outcome is the closed set of per-stage and overall results.
// RequireApproval is legal ONLY as the Compliance stage's outcome
// ([09 §3.8] diagram: "F -->|require approval| H" — only stage 5's arrow
// branches to human-in-the-loop; every earlier stage is deny-or-pass).
type Outcome string

const (
	OutcomePass            Outcome = "pass"
	OutcomeDeny            Outcome = "deny"
	OutcomeRequireApproval Outcome = "require_approval"
)

// DenyReason is a stable, closed-set code — [09 §3.8] property 3: "The model
// is told THAT an invocation was denied and its category... It is never
// told the policy that produced the denial." A free-text reason would leak
// exactly what this property forbids, so this package has no free-text
// reason field anywhere.
type DenyReason string

const (
	DenyInsufficientScope  DenyReason = "insufficient_scope"
	DenyRateLimited        DenyReason = "rate_limited"
	DenyConcurrencyLimited DenyReason = "concurrency_limited"
	DenyQuotaExceeded      DenyReason = "quota_exceeded"
	DenyBudgetExhausted    DenyReason = "budget_exhausted"
	DenyUnsafeArguments    DenyReason = "unsafe_arguments"
	DenyDestructiveBlocked DenyReason = "destructive_blocked"
	DenyComplianceBlocked  DenyReason = "compliance_blocked"
	DenyResidencyBlocked   DenyReason = "residency_blocked"
)

// StageResult is one stage's outcome, attached to the overall Decision for
// audit — [09 §3.8] property 4: "Every decision is audited — allow and deny
// alike."
type StageResult struct {
	Stage   Stage
	Outcome Outcome
	// Reason is populated only when Outcome is Deny; omitted for Pass and for
	// RequireApproval (approval carries its own request, built by a later
	// increment's approval-flow package, not a deny reason).
	Reason DenyReason
}

// Decision is the gate's total, immutable output — every stage's result,
// attached ([09 §3.8] property 4 "every decision is audited"), plus the
// overall verdict derived from them.
type Decision struct {
	stages []StageResult
}

// Overall reports the gate's final verdict: the FIRST non-Pass outcome
// ([09 §3.8] diagram — evaluation stops at the first deny/require-approval,
// "no point paying for a compliance check on a request that fails
// authorization"). Pass only when every stage passed.
func (d Decision) Overall() Outcome {
	for _, s := range d.stages {
		if s.Outcome != OutcomePass {
			return s.Outcome
		}
	}
	return OutcomePass
}

// DenyReason returns the reason for the FIRST denying stage, if the overall
// outcome is Deny.
func (d Decision) DenyReason() (DenyReason, bool) {
	for _, s := range d.stages {
		if s.Outcome == OutcomeDeny {
			return s.Reason, true
		}
	}
	return "", false
}

// Stages returns every stage's result, in evaluation order, up to and
// including the first non-Pass (the gate does not evaluate further stages
// after a stop — [09 §3.8] property 1 — so later stages simply are not
// present in this slice, not present-but-skipped).
func (d Decision) Stages() []StageResult {
	out := make([]StageResult, len(d.stages))
	copy(out, d.stages)
	return out
}

// Input bundles everything Evaluate needs — every field is CALLER-RESOLVED
// fact, never fetched by this package. This is deliberately a flat struct of
// pre-computed booleans/values rather than raw ConfigurationProvider-shaped
// data: this package must not import an app-layer port ([03 §9.1] domain
// cannot import app), so the caller (a later increment's app-layer
// evaluator) does the fetching and reduces it to these facts.
type Input struct {
	// Authorization stage.
	RequiredScopes []string
	GrantedScopes  []string

	// Tenant limits stage — [01 §3.12.2] "safety-class configuration fails
	// closed": each bool is already the FAIL-CLOSED verdict of comparing a
	// live counter against a ConfigurationProvider-sourced limit; this
	// package does not know the counters or the limits, only whether the
	// bound was exceeded.
	RateLimitExceeded        bool
	ConcurrencyLimitExceeded bool
	QuotaExceeded            bool

	// Budget stage.
	ProjectedCostMicros int64
	RemainingCostMicros int64

	// Safety stage.
	ArgumentsFlaggedUnsafe bool
	// DestructiveWithoutApproval is true when the tool's side-effect class is
	// destructive AND the invocation has not already been through an
	// approval (a later increment's HITL package sets this false once
	// Approved — this package only reads the flag, it doesn't drive HITL).
	DestructiveWithoutApproval bool

	// Compliance stage.
	ComplianceBlocked bool
	ResidencyBlocked  bool
	// RequiresApproval is the tool's OWN declaration ([09 §3.3] declaration
	// 12, tool.ApprovalPolicy.Required) — surfaced here as a plain bool
	// because policygate must not import the tool-resolution runtime state,
	// only the fact this one field represents.
	RequiresApproval bool
}

// Evaluate runs the five-stage pipeline in MANDATORY ORDER, stopping at the
// first Deny or RequireApproval ([09 §3.8] "Ordering is by decisiveness and
// cost... No point paying for a compliance check on a request that fails
// authorization").
func Evaluate(in Input) Decision {
	var stages []StageResult

	// Stage 1: Authorization — "required scopes ⊆ granted scopes" ([18
	// §3.4.2] "Deny by default... an absent scope is a denial, never a
	// permission").
	if !scopesSatisfied(in.RequiredScopes, in.GrantedScopes) {
		stages = append(stages, StageResult{Stage: StageAuthorization, Outcome: OutcomeDeny, Reason: DenyInsufficientScope})
		return Decision{stages: stages}
	}
	stages = append(stages, StageResult{Stage: StageAuthorization, Outcome: OutcomePass})

	// Stage 2: Tenant limits — rate, concurrency, per-tool quota. "Safety-class
	// configuration fails closed" ([01 §3.12.2]): each sub-check is
	// independently denying.
	if in.RateLimitExceeded {
		stages = append(stages, StageResult{Stage: StageTenantLimits, Outcome: OutcomeDeny, Reason: DenyRateLimited})
		return Decision{stages: stages}
	}
	if in.ConcurrencyLimitExceeded {
		stages = append(stages, StageResult{Stage: StageTenantLimits, Outcome: OutcomeDeny, Reason: DenyConcurrencyLimited})
		return Decision{stages: stages}
	}
	if in.QuotaExceeded {
		stages = append(stages, StageResult{Stage: StageTenantLimits, Outcome: OutcomeDeny, Reason: DenyQuotaExceeded})
		return Decision{stages: stages}
	}
	stages = append(stages, StageResult{Stage: StageTenantLimits, Outcome: OutcomePass})

	// Stage 3: Budget — "projected cost ≤ remaining."
	if in.ProjectedCostMicros > in.RemainingCostMicros {
		stages = append(stages, StageResult{Stage: StageBudget, Outcome: OutcomeDeny, Reason: DenyBudgetExhausted})
		return Decision{stages: stages}
	}
	stages = append(stages, StageResult{Stage: StageBudget, Outcome: OutcomePass})

	// Stage 4: Safety — argument inspection, injection heuristics,
	// destructive gating.
	if in.ArgumentsFlaggedUnsafe {
		stages = append(stages, StageResult{Stage: StageSafety, Outcome: OutcomeDeny, Reason: DenyUnsafeArguments})
		return Decision{stages: stages}
	}
	if in.DestructiveWithoutApproval {
		stages = append(stages, StageResult{Stage: StageSafety, Outcome: OutcomeDeny, Reason: DenyDestructiveBlocked})
		return Decision{stages: stages}
	}
	stages = append(stages, StageResult{Stage: StageSafety, Outcome: OutcomePass})

	// Stage 5: Compliance — tenant policy capabilities, residency, PII
	// rules. The ONLY stage that may branch to RequireApproval rather than
	// Pass/Deny.
	if in.ComplianceBlocked {
		stages = append(stages, StageResult{Stage: StageCompliance, Outcome: OutcomeDeny, Reason: DenyComplianceBlocked})
		return Decision{stages: stages}
	}
	if in.ResidencyBlocked {
		stages = append(stages, StageResult{Stage: StageCompliance, Outcome: OutcomeDeny, Reason: DenyResidencyBlocked})
		return Decision{stages: stages}
	}
	if in.RequiresApproval {
		stages = append(stages, StageResult{Stage: StageCompliance, Outcome: OutcomeRequireApproval})
		return Decision{stages: stages}
	}
	stages = append(stages, StageResult{Stage: StageCompliance, Outcome: OutcomePass})

	return Decision{stages: stages}
}

func scopesSatisfied(required, granted []string) bool {
	grantedSet := make(map[string]bool, len(granted))
	for _, s := range granted {
		grantedSet[s] = true
	}
	for _, req := range required {
		if !grantedSet[req] {
			return false
		}
	}
	return true
}

// InputFromDescriptorAndTool is a convenience constructor deriving the
// Authorization-stage and RequiresApproval fields from a resolved
// capability.Descriptor and tool.Tool — the two "static declaration" facts
// this package's caller will almost always have on hand. Every LIVE fact
// (limits exceeded, projected cost, argument safety, compliance) is still
// the caller's to supply; this helper only saves re-deriving the two facts
// that are already fully determined by the pinned descriptor and resolved
// tool.
func InputFromDescriptorAndTool(d capability.Descriptor, t tool.Tool, grantedScopes []string) Input {
	approval := t.Approval()
	return Input{
		RequiredScopes:   d.RequiredScopes(),
		GrantedScopes:    grantedScopes,
		RequiresApproval: approval.Required,
	}
}
