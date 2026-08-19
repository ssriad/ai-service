// Package plan is the Planner's output domain — the Plan IR ([08 §3.4]) and
// the levels that build it ([08 §3.3]: Goal → Tasks → Capability Requirements
// → Execution Graph → optional Workflow).
//
// STRUCTURALLY ENFORCED CONSTRAINT, stated once here: "the planner module has
// no import path to the Tool Registry, the invocation port, the workflow
// executor, or any provider adapter" ([08 §3.1] — "A planner that tried to
// execute could not compile"). This package therefore imports ONLY
// internal/domain/capability (for Kind/requirement vocabulary) and platform
// primitives (errors, money). It does NOT import internal/domain/tool — a
// plan requirement is satisfied by DISCOVERY, never named by tool identity
// ([08 §3.1] "Produce capability requirements... never reference a
// capability, plugin, or provider by name").
//
// Pure domain (L1): no I/O, no context, no clock, no model call. The
// Decomposer is "the only probabilistic component" ([08 §3.5]) and lives
// OUTSIDE this package (it produces the Task/Requirement values this package
// validates and carries) — this package holds the IR and its structural
// rules, strategy-agnostic.
package plan

import (
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// GoalID / TaskID / StepID / RequirementID are opaque identities, scoped to
// one Plan. They are NOT capability IDs or tool IDs — a different namespace
// entirely, matching [08 §3.1]'s "never reference... by name" rule: within a
// plan, only these plan-local identities are named; what satisfies a
// Requirement is discovered, never declared by this package.
type GoalID string
type TaskID string
type StepID string
type RequirementID string

// Goal is level 1 of the hierarchy ([08 §3.3]): normalized intent,
// constraints, and success criteria. Produced by the (deterministic) Goal
// Analyzer, outside this package.
type Goal struct {
	id              GoalID
	intent          string // normalized, natural-language intent — opaque to this package
	constraints     []string
	successCriteria []string
}

// GoalConfig is Goal's constructor input.
type GoalConfig struct {
	ID              GoalID
	Intent          string
	Constraints     []string
	SuccessCriteria []string
}

// NewGoal validates and constructs a Goal.
func NewGoal(cfg GoalConfig) (Goal, error) {
	if cfg.ID == "" {
		return Goal{}, perr.New(perr.Invalid, "PLAN_GOAL_ID_REQUIRED")
	}
	if cfg.Intent == "" {
		return Goal{}, perr.New(perr.Invalid, "PLAN_GOAL_INTENT_REQUIRED", perr.P("goal_id", string(cfg.ID)))
	}
	return Goal{
		id: cfg.ID, intent: cfg.Intent,
		constraints:     cloneStrings(cfg.Constraints),
		successCriteria: cloneStrings(cfg.SuccessCriteria),
	}, nil
}

func (g Goal) ID() GoalID                { return g.id }
func (g Goal) Intent() string            { return g.intent }
func (g Goal) Constraints() []string     { return cloneStrings(g.constraints) }
func (g Goal) SuccessCriteria() []string { return cloneStrings(g.successCriteria) }

// Requirement is level 3 of the hierarchy ([08 §3.3], [05 §3.3.2]'s
// Requirement shape reused verbatim — a Requirement is "kind + semantic
// intent + side-effect constraints + tags. NEVER an id."). This is the type
// [08 §3.1] means by "produce capability requirements": it names NOTHING
// concrete, only shape.
//
// This mirrors internal/domain/capability.Dependency's field shape
// deliberately — both express "what is needed," never "which one" — but is
// kept as a separate type because a plan Requirement additionally carries
// planning-time metadata (which task it serves, budget) that a capability's
// internal dependency does not.
type Requirement struct {
	id   RequirementID
	kind capability.Kind

	// semanticIntent and tags are OPAQUE, matched against capability
	// descriptors by discovery ([05 §3.3.2] step 4) — this package does not
	// interpret them, matching capability.Descriptor's own opacity rule.
	semanticIntent string
	tags           []string

	requiredSideEffect capability.SideEffectClass // "" = unconstrained
	requiredScopes     []string

	// costHintMicros bounds what may be discovered ([08 §3.8] "Capabilities
	// whose cost_hint exceeds the remaining budget are not presented").
	costHintMicros int64
}

// RequirementConfig is NewRequirement's input.
type RequirementConfig struct {
	ID                 RequirementID
	Kind               capability.Kind
	SemanticIntent     string
	Tags               []string
	RequiredSideEffect capability.SideEffectClass
	RequiredScopes     []string
	CostHintMicros     int64
}

func NewRequirement(cfg RequirementConfig) (Requirement, error) {
	if cfg.ID == "" {
		return Requirement{}, perr.New(perr.Invalid, "PLAN_REQUIREMENT_ID_REQUIRED")
	}
	if cfg.Kind == "" {
		return Requirement{}, perr.New(perr.Invalid, "PLAN_REQUIREMENT_KIND_REQUIRED", perr.P("requirement_id", string(cfg.ID)))
	}
	if !kindValid(cfg.Kind) {
		return Requirement{}, perr.New(perr.Invalid, "PLAN_REQUIREMENT_KIND_UNKNOWN",
			perr.P("requirement_id", string(cfg.ID)), perr.P("kind", string(cfg.Kind)))
	}
	if cfg.RequiredSideEffect != "" && !sideEffectValid(cfg.RequiredSideEffect) {
		return Requirement{}, perr.New(perr.Invalid, "PLAN_REQUIREMENT_SIDE_EFFECT_UNKNOWN", perr.P("requirement_id", string(cfg.ID)))
	}
	if cfg.CostHintMicros < 0 {
		return Requirement{}, perr.New(perr.Invalid, "PLAN_REQUIREMENT_COST_HINT_NEGATIVE", perr.P("requirement_id", string(cfg.ID)))
	}
	return Requirement{
		id: cfg.ID, kind: cfg.Kind,
		semanticIntent:     cfg.SemanticIntent,
		tags:               cloneStrings(cfg.Tags),
		requiredSideEffect: cfg.RequiredSideEffect,
		requiredScopes:     cloneStrings(cfg.RequiredScopes),
		costHintMicros:     cfg.CostHintMicros,
	}, nil
}

func (r Requirement) ID() RequirementID                              { return r.id }
func (r Requirement) Kind() capability.Kind                          { return r.kind }
func (r Requirement) SemanticIntent() string                         { return r.semanticIntent }
func (r Requirement) Tags() []string                                 { return cloneStrings(r.tags) }
func (r Requirement) RequiredSideEffect() capability.SideEffectClass { return r.requiredSideEffect }
func (r Requirement) RequiredScopes() []string                       { return cloneStrings(r.requiredScopes) }
func (r Requirement) CostHintMicros() int64                          { return r.costHintMicros }

// SatisfiedBy reports whether a capability descriptor structurally satisfies
// this requirement — kind match, side-effect constraint (if any), and
// required scopes ⊆ the descriptor's declared scopes reversed (a descriptor
// REQUIRES scopes; a requirement carrying RequiredScopes here means "the
// task additionally needs the principal to hold at least these," checked
// against granted scopes at resolution, not against the descriptor).
//
// This performs ONLY the structural checks that are build-now per
// IMPLEMENTATION-PLAN §3.2 (kind, side-effect, tag containment as an
// approximation for scope filtering) — semantic-intent matching against
// descriptor.Semantics() is NOT performed here: that is the frozen,
// spike-gated half ([05 §3.3.3]). A later increment's resolver adds semantic
// scoring on top of this structural gate; it does not replace it.
func (r Requirement) SatisfiedBy(d capability.Descriptor) bool {
	if d.Kind() != r.kind {
		return false
	}
	if r.requiredSideEffect != "" && d.SideEffectClass() != r.requiredSideEffect {
		return false
	}
	if len(r.tags) > 0 && !anyTagMatches(r.tags, d.Tags()) {
		return false
	}
	return true
}

func anyTagMatches(want, have []string) bool {
	haveSet := make(map[string]bool, len(have))
	for _, t := range have {
		haveSet[t] = true
	}
	for _, w := range want {
		if haveSet[w] {
			return true
		}
	}
	return false
}

// Task is level 2 of the hierarchy ([08 §3.3]): an ordered unit of intent
// with dependencies, produced by decomposition (strategy-dependent — Direct
// produces exactly one Task with zero dependencies; Rule-based and
// LLM-assisted may produce many).
type Task struct {
	id           TaskID
	description  string // human-readable, for explainability ([08 §3.12])
	requirements []RequirementID
	dependsOn    []TaskID
}

type TaskConfig struct {
	ID           TaskID
	Description  string
	Requirements []RequirementID
	DependsOn    []TaskID
}

func NewTask(cfg TaskConfig) (Task, error) {
	if cfg.ID == "" {
		return Task{}, perr.New(perr.Invalid, "PLAN_TASK_ID_REQUIRED")
	}
	for _, dep := range cfg.DependsOn {
		if dep == cfg.ID {
			return Task{}, perr.New(perr.Invalid, "PLAN_TASK_SELF_DEPENDENCY", perr.P("task_id", string(cfg.ID)))
		}
	}
	return Task{
		id: cfg.ID, description: cfg.Description,
		requirements: cloneTaskIDsAsReq(cfg.Requirements),
		dependsOn:    cloneTaskIDs(cfg.DependsOn),
	}, nil
}

func (t Task) ID() TaskID                    { return t.id }
func (t Task) Description() string           { return t.description }
func (t Task) Requirements() []RequirementID { return cloneTaskIDsAsReq(t.requirements) }
func (t Task) DependsOn() []TaskID           { return cloneTaskIDs(t.dependsOn) }

func kindValid(k capability.Kind) bool {
	for _, known := range capability.AllKinds() {
		if k == known {
			return true
		}
	}
	return false
}

func sideEffectValid(c capability.SideEffectClass) bool {
	switch c {
	case capability.EffectRead, capability.EffectWrite, capability.EffectDestructive, capability.EffectExternal:
		return true
	default:
		return false
	}
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func cloneTaskIDs(ids []TaskID) []TaskID {
	if ids == nil {
		return nil
	}
	out := make([]TaskID, len(ids))
	copy(out, ids)
	return out
}

func cloneTaskIDsAsReq(ids []RequirementID) []RequirementID {
	if ids == nil {
		return nil
	}
	out := make([]RequirementID, len(ids))
	copy(out, ids)
	return out
}
