package plan

import (
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Step is one element of the Execution Graph level ([08 §3.3] level 4): a
// capability requirement bound to input bindings, an output shape, a budget
// slice, and gating flags. Steps reference Requirements by ID — never a
// capability or tool directly ([08 §3.1]).
type Step struct {
	id            StepID
	requirementID RequirementID
	taskID        TaskID

	// inputBindings map a step's argument name to the producing step's output
	// (by StepID) or a literal source — opaque here, since a plan is data and
	// this package does not interpret argument shapes ([08 §3.4] "Human
	// readable... never a compact binary IR").
	inputBindings map[string]Binding

	outputSchema []byte // opaque JSON Schema, same opacity convention as capability/tool

	budgetTokens     int64
	budgetCostMicros int64

	requiresApproval bool
	// failurePolicy is a stable, closed-set string naming how a failed step is
	// handled ([08 §3.9] check 6 "safety" implications) — kept as a string
	// rather than importing an execution-layer type, since this package must
	// not import execution/orchestration ([08 §3.1]).
	failurePolicy FailurePolicy
}

// Binding names where a Step's input comes from: either another step's
// output, or a literal value carried in the plan itself.
type Binding struct {
	// FromStep is the producing step, or "" if this binding is a Literal.
	FromStep StepID
	// OutputKey names which part of the producing step's output this binds to
	// — opaque, matched against that step's OutputSchema by a later validator.
	OutputKey string
	// Literal carries a plan-time constant when FromStep is empty.
	Literal []byte
}

// FailurePolicy is the closed set governing what happens when a step fails
// ([08 §3.9] validation check 6, [09 §3.10.3]).
type FailurePolicy string

const (
	FailureAbort      FailurePolicy = "abort"
	FailureRetry      FailurePolicy = "retry"
	FailureFallback   FailurePolicy = "fallback"
	FailureCompensate FailurePolicy = "compensate"
)

func (f FailurePolicy) valid() bool {
	switch f {
	case FailureAbort, FailureRetry, FailureFallback, FailureCompensate:
		return true
	default:
		return false
	}
}

// StepConfig is NewStep's input.
type StepConfig struct {
	ID            StepID
	RequirementID RequirementID
	TaskID        TaskID
	InputBindings map[string]Binding
	OutputSchema  []byte

	BudgetTokens     int64
	BudgetCostMicros int64

	RequiresApproval bool
	FailurePolicy    FailurePolicy
}

func NewStep(cfg StepConfig) (Step, error) {
	if cfg.ID == "" {
		return Step{}, perr.New(perr.Invalid, "PLAN_STEP_ID_REQUIRED")
	}
	if cfg.RequirementID == "" {
		return Step{}, perr.New(perr.Invalid, "PLAN_STEP_REQUIREMENT_REQUIRED", perr.P("step_id", string(cfg.ID)))
	}
	if cfg.BudgetTokens < 0 || cfg.BudgetCostMicros < 0 {
		return Step{}, perr.New(perr.Invalid, "PLAN_STEP_BUDGET_NEGATIVE", perr.P("step_id", string(cfg.ID)))
	}
	if !cfg.FailurePolicy.valid() {
		return Step{}, perr.New(perr.Invalid, "PLAN_STEP_FAILURE_POLICY_UNKNOWN", perr.P("step_id", string(cfg.ID)))
	}
	for arg, b := range cfg.InputBindings {
		if b.FromStep == cfg.ID {
			return Step{}, perr.New(perr.Invalid, "PLAN_STEP_SELF_BINDING",
				perr.P("step_id", string(cfg.ID)), perr.I("arg", arg))
		}
		if b.FromStep == "" && len(b.Literal) == 0 {
			return Step{}, perr.New(perr.Invalid, "PLAN_STEP_BINDING_EMPTY",
				perr.P("step_id", string(cfg.ID)), perr.I("arg", arg))
		}
	}
	return Step{
		id: cfg.ID, requirementID: cfg.RequirementID, taskID: cfg.TaskID,
		inputBindings:    cloneBindings(cfg.InputBindings),
		outputSchema:     cloneBytes(cfg.OutputSchema),
		budgetTokens:     cfg.BudgetTokens,
		budgetCostMicros: cfg.BudgetCostMicros,
		requiresApproval: cfg.RequiresApproval,
		failurePolicy:    cfg.FailurePolicy,
	}, nil
}

func (s Step) ID() StepID                   { return s.id }
func (s Step) RequirementID() RequirementID { return s.requirementID }
func (s Step) TaskID() TaskID               { return s.taskID }
func (s Step) OutputSchema() []byte         { return cloneBytes(s.outputSchema) }
func (s Step) BudgetTokens() int64          { return s.budgetTokens }
func (s Step) BudgetCostMicros() int64      { return s.budgetCostMicros }
func (s Step) RequiresApproval() bool       { return s.requiresApproval }
func (s Step) FailurePolicy() FailurePolicy { return s.failurePolicy }

func (s Step) InputBindings() map[string]Binding { return cloneBindings(s.inputBindings) }

// Edge is a data-flow or control dependency between two steps ([08 §3.4]).
// Kept as an explicit type distinct from Step.InputBindings because a control
// dependency (ordering without data flow — e.g. "run after, for side-effect
// ordering") has no corresponding argument binding.
type Edge struct {
	From StepID
	To   StepID
	Kind EdgeKind
}

type EdgeKind string

const (
	EdgeDataFlow EdgeKind = "data_flow"
	EdgeControl  EdgeKind = "control"
)

func (k EdgeKind) valid() bool {
	switch k {
	case EdgeDataFlow, EdgeControl:
		return true
	default:
		return false
	}
}

// Strategy names which Decomposer produced a plan ([08 §3.7]). A closed set
// at the platform level, plus room for plugin-contributed strategies
// ([08 §3.7] "register as a capability") via StrategyOther + a name.
type Strategy string

const (
	StrategyDirect      Strategy = "direct"
	StrategyRuleBased   Strategy = "rule_based"
	StrategyLLMAssisted Strategy = "llm_assisted"
	StrategyHybrid      Strategy = "hybrid"
	StrategyOther       Strategy = "other"
)

func (s Strategy) valid() bool {
	switch s {
	case StrategyDirect, StrategyRuleBased, StrategyLLMAssisted, StrategyHybrid, StrategyOther:
		return true
	default:
		return false
	}
}

// ValidationCheck names one of the six mandatory checks ([08 §3.9]) —
// structural, closed set, in pipeline order.
type ValidationCheck string

const (
	CheckStructural             ValidationCheck = "structural"
	CheckDependencySatisfaction ValidationCheck = "dependency_satisfaction"
	CheckCapabilityAvailability ValidationCheck = "capability_availability"
	CheckPolicyCompliance       ValidationCheck = "policy_compliance"
	CheckBudget                 ValidationCheck = "budget"
	CheckSafety                 ValidationCheck = "safety"
)

// AllValidationChecks is the six checks IN THE MANDATORY ORDER ([08 §3.9]
// diagram: structural → dependency → capability → policy → budget → safety).
// Order matters: a later check may assume an earlier one already passed
// (e.g. capability-availability assumes the IR is structurally well-formed).
func AllValidationChecks() []ValidationCheck {
	return []ValidationCheck{
		CheckStructural, CheckDependencySatisfaction, CheckCapabilityAvailability,
		CheckPolicyCompliance, CheckBudget, CheckSafety,
	}
}

// CheckResult is one check's outcome, with a STRUCTURED rejection reason
// ([08 §3.9] "Rejection reasons are enumerated and structured, not free
// text — because a rejection is an input to replanning... The planner must
// be able to act on it programmatically").
type CheckResult struct {
	Check  ValidationCheck
	Passed bool
	// Reason is a stable code, populated when Passed is false. Never
	// human-only prose — matches the platform error-taxonomy discipline
	// ([A7]) even though this is not a perr.Error (a rejection is a plan
	// artifact, not a returned error — it is ATTACHED to the plan, not
	// raised).
	Reason string
}

// ValidationReport is the immutable, attached record of validation
// ([08 §3.9] "The validation report is attached to the plan and immutable.
// An auditor can see not just that a plan was valid, but which checks ran
// and what they found").
type ValidationReport struct {
	results []CheckResult
}

// NewValidationReport builds a report from check results IN THE MANDATORY
// ORDER. Rejects an out-of-order or incomplete report — a report that skipped
// a check or ran them out of order would misrepresent what was actually
// verified, which is exactly the failure mode this type exists to prevent.
func NewValidationReport(results []CheckResult) (ValidationReport, error) {
	want := AllValidationChecks()
	if len(results) != len(want) {
		return ValidationReport{}, perr.New(perr.Invalid, "PLAN_VALIDATION_REPORT_INCOMPLETE",
			perr.I("got", itoa(len(results))), perr.I("want", itoa(len(want))))
	}
	for i, r := range results {
		if r.Check != want[i] {
			return ValidationReport{}, perr.New(perr.Invalid, "PLAN_VALIDATION_REPORT_OUT_OF_ORDER",
				perr.I("position", itoa(i)), perr.I("got", string(r.Check)), perr.I("want", string(want[i])))
		}
		if !r.Passed && r.Reason == "" {
			return ValidationReport{}, perr.New(perr.Invalid, "PLAN_VALIDATION_REPORT_REASON_REQUIRED",
				perr.I("check", string(r.Check)))
		}
	}
	out := make([]CheckResult, len(results))
	copy(out, results)
	return ValidationReport{results: out}, nil
}

// Approved reports whether every check passed — the plan may execute only
// when this is true ([08 §3.9] "No plan executes without passing
// validation").
func (v ValidationReport) Approved() bool {
	for _, r := range v.results {
		if !r.Passed {
			return false
		}
	}
	return len(v.results) == len(AllValidationChecks())
}

// FirstFailure returns the first failed check, in mandatory order, and
// whether one exists — the natural input to replanning ([08 §3.11]), which
// acts on the EARLIEST failure since later checks may not have run against a
// plan a checker already rejected.
func (v ValidationReport) FirstFailure() (CheckResult, bool) {
	for _, r := range v.results {
		if !r.Passed {
			return r, true
		}
	}
	return CheckResult{}, false
}

func (v ValidationReport) Results() []CheckResult {
	out := make([]CheckResult, len(v.results))
	copy(out, v.results)
	return out
}

// Plan is the full IR ([08 §3.4]): identity, goal, decomposition,
// requirements, the execution graph, budget, strategy, and its own
// (immutable) validation report. "Once approved for execution, a plan never
// changes" ([08 §3.10]) — enforced structurally: no method on Plan mutates
// its fields; a new Plan value is the only way to represent a change, and
// PlanConfig.Predecessor is how that change is recorded as a version chain.
type Plan struct {
	id      string
	version int // increments on replan ([08 §3.10])

	goal         Goal
	tasks        []Task
	requirements []Requirement
	steps        []Step
	edges        []Edge

	budgetTokens     int64
	budgetCostMicros int64

	strategy        Strategy
	strategyVersion string

	validation ValidationReport

	// predecessor is this plan's prior version's id, empty for the first
	// version — "Each records its predecessor and the reason it was
	// superseded" ([08 §3.10]).
	predecessor      string
	supersededReason string
}

// PlanConfig is NewPlan's input.
type PlanConfig struct {
	ID      string
	Version int // must be 1 for a first version, or Predecessor+1 conceptually — checked by the caller's sequencing, not derivable here without a predecessor lookup

	Goal         Goal
	Tasks        []Task
	Requirements []Requirement
	Steps        []Step
	Edges        []Edge

	BudgetTokens     int64
	BudgetCostMicros int64

	Strategy        Strategy
	StrategyVersion string

	Validation ValidationReport

	Predecessor      string
	SupersededReason string
}

// NewPlan constructs a Plan, enforcing structural well-formedness — this is
// deliberately NOT the same as the six-check ValidationReport (that is a
// SEPARATE, attached record the caller supplies); NewPlan's own checks are
// the bare minimum for the IR to be a well-typed value at all (non-empty
// IDs, acyclic task graph, no dangling references) — the kind of defect the
// validator's OWN "structural" check (CheckStructural) would also catch, but
// checked here too so an invalid Plan value cannot be constructed in the
// first place, independent of whether a caller remembered to validate.
func NewPlan(cfg PlanConfig) (Plan, error) {
	if cfg.ID == "" {
		return Plan{}, perr.New(perr.Invalid, "PLAN_ID_REQUIRED")
	}
	if cfg.Version <= 0 {
		return Plan{}, perr.New(perr.Invalid, "PLAN_VERSION_INVALID", perr.P("plan_id", cfg.ID))
	}
	if cfg.Version == 1 && cfg.Predecessor != "" {
		return Plan{}, perr.New(perr.Invalid, "PLAN_VERSION_ONE_HAS_PREDECESSOR", perr.P("plan_id", cfg.ID))
	}
	if cfg.Version > 1 && cfg.Predecessor == "" {
		return Plan{}, perr.New(perr.Invalid, "PLAN_VERSION_MISSING_PREDECESSOR", perr.P("plan_id", cfg.ID))
	}
	if !cfg.Strategy.valid() {
		return Plan{}, perr.New(perr.Invalid, "PLAN_STRATEGY_UNKNOWN", perr.P("plan_id", cfg.ID))
	}
	if cfg.BudgetTokens < 0 || cfg.BudgetCostMicros < 0 {
		return Plan{}, perr.New(perr.Invalid, "PLAN_BUDGET_NEGATIVE", perr.P("plan_id", cfg.ID))
	}
	if err := checkAcyclic(cfg.Tasks); err != nil {
		return Plan{}, err
	}
	if err := checkTaskReferences(cfg.Tasks, cfg.Requirements); err != nil {
		return Plan{}, err
	}
	if err := checkStepReferences(cfg.Steps, cfg.Requirements, cfg.Tasks); err != nil {
		return Plan{}, err
	}
	if err := checkEdges(cfg.Edges, cfg.Steps); err != nil {
		return Plan{}, err
	}
	// Worst-case budget projection ≤ allocation ([08 §3.9] check 5) — the
	// STRUCTURAL half of that check (sum of declared step slices) belongs
	// here; whether the SUM reflects reality is the validator's job, using
	// live cost data this constructor does not have.
	var stepTokens, stepCost int64
	for _, s := range cfg.Steps {
		stepTokens += s.budgetTokens
		stepCost += s.budgetCostMicros
	}
	if stepTokens > cfg.BudgetTokens {
		return Plan{}, perr.New(perr.Invalid, "PLAN_STEP_BUDGET_EXCEEDS_ALLOCATION",
			perr.P("plan_id", cfg.ID), perr.I("dimension", "tokens"))
	}
	if stepCost > cfg.BudgetCostMicros {
		return Plan{}, perr.New(perr.Invalid, "PLAN_STEP_BUDGET_EXCEEDS_ALLOCATION",
			perr.P("plan_id", cfg.ID), perr.I("dimension", "cost"))
	}

	return Plan{
		id: cfg.ID, version: cfg.Version,
		goal:             cfg.Goal,
		tasks:            cloneTasks(cfg.Tasks),
		requirements:     cloneRequirements(cfg.Requirements),
		steps:            cloneSteps(cfg.Steps),
		edges:            cloneEdges(cfg.Edges),
		budgetTokens:     cfg.BudgetTokens,
		budgetCostMicros: cfg.BudgetCostMicros,
		strategy:         cfg.Strategy,
		strategyVersion:  cfg.StrategyVersion,
		validation:       cfg.Validation,
		predecessor:      cfg.Predecessor,
		supersededReason: cfg.SupersededReason,
	}, nil
}

// checkAcyclic verifies the task dependency graph has no cycle ([08 §3.9]
// check 1 "acyclic"). Plain DFS with a visiting-set; deterministic since
// Tasks is an ordered slice, never a map.
func checkAcyclic(tasks []Task) error {
	byID := make(map[TaskID]Task, len(tasks))
	for _, t := range tasks {
		byID[t.id] = t
	}
	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := make(map[TaskID]int, len(tasks))
	var visit func(TaskID) error
	visit = func(id TaskID) error {
		switch state[id] {
		case done:
			return nil
		case visiting:
			return perr.New(perr.Invalid, "PLAN_TASK_GRAPH_CYCLE", perr.P("task_id", string(id)))
		}
		state[id] = visiting
		t, ok := byID[id]
		if !ok {
			return perr.New(perr.Invalid, "PLAN_TASK_DANGLING_DEPENDENCY", perr.P("task_id", string(id)))
		}
		for _, dep := range t.dependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id] = done
		return nil
	}
	for _, t := range tasks {
		if err := visit(t.id); err != nil {
			return err
		}
	}
	return nil
}

func checkTaskReferences(tasks []Task, requirements []Requirement) error {
	reqIDs := make(map[RequirementID]bool, len(requirements))
	for _, r := range requirements {
		reqIDs[r.id] = true
	}
	for _, t := range tasks {
		for _, rid := range t.requirements {
			if !reqIDs[rid] {
				return perr.New(perr.Invalid, "PLAN_TASK_DANGLING_REQUIREMENT",
					perr.P("task_id", string(t.id)), perr.P("requirement_id", string(rid)))
			}
		}
	}
	return nil
}

func checkStepReferences(steps []Step, requirements []Requirement, tasks []Task) error {
	reqIDs := make(map[RequirementID]bool, len(requirements))
	for _, r := range requirements {
		reqIDs[r.id] = true
	}
	taskIDs := make(map[TaskID]bool, len(tasks))
	for _, t := range tasks {
		taskIDs[t.id] = true
	}
	stepIDs := make(map[StepID]bool, len(steps))
	for _, s := range steps {
		if stepIDs[s.id] {
			return perr.New(perr.Invalid, "PLAN_STEP_ID_DUPLICATE", perr.P("step_id", string(s.id)))
		}
		stepIDs[s.id] = true
	}
	for _, s := range steps {
		if !reqIDs[s.requirementID] {
			return perr.New(perr.Invalid, "PLAN_STEP_DANGLING_REQUIREMENT",
				perr.P("step_id", string(s.id)), perr.P("requirement_id", string(s.requirementID)))
		}
		if s.taskID != "" && !taskIDs[s.taskID] {
			return perr.New(perr.Invalid, "PLAN_STEP_DANGLING_TASK",
				perr.P("step_id", string(s.id)), perr.P("task_id", string(s.taskID)))
		}
		for arg, b := range s.inputBindings {
			if b.FromStep != "" && !stepIDs[b.FromStep] {
				return perr.New(perr.Invalid, "PLAN_STEP_DANGLING_BINDING",
					perr.P("step_id", string(s.id)), perr.I("arg", arg), perr.P("from_step", string(b.FromStep)))
			}
		}
	}
	return nil
}

func checkEdges(edges []Edge, steps []Step) error {
	stepIDs := make(map[StepID]bool, len(steps))
	for _, s := range steps {
		stepIDs[s.id] = true
	}
	for i, e := range edges {
		if !e.Kind.valid() {
			return perr.New(perr.Invalid, "PLAN_EDGE_KIND_UNKNOWN", perr.I("edge_index", itoa(i)))
		}
		if !stepIDs[e.From] || !stepIDs[e.To] {
			return perr.New(perr.Invalid, "PLAN_EDGE_DANGLING", perr.I("edge_index", itoa(i)))
		}
		if e.From == e.To {
			return perr.New(perr.Invalid, "PLAN_EDGE_SELF_REFERENCE", perr.P("step_id", string(e.From)))
		}
	}
	return nil
}

// --- accessors ---

func (p Plan) ID() string                   { return p.id }
func (p Plan) Version() int                 { return p.version }
func (p Plan) Goal() Goal                   { return p.goal }
func (p Plan) Tasks() []Task                { return cloneTasks(p.tasks) }
func (p Plan) Requirements() []Requirement  { return cloneRequirements(p.requirements) }
func (p Plan) Steps() []Step                { return cloneSteps(p.steps) }
func (p Plan) Edges() []Edge                { return cloneEdges(p.edges) }
func (p Plan) BudgetTokens() int64          { return p.budgetTokens }
func (p Plan) BudgetCostMicros() int64      { return p.budgetCostMicros }
func (p Plan) Strategy() Strategy           { return p.strategy }
func (p Plan) StrategyVersion() string      { return p.strategyVersion }
func (p Plan) Validation() ValidationReport { return p.validation }
func (p Plan) Predecessor() string          { return p.predecessor }
func (p Plan) SupersededReason() string     { return p.supersededReason }

// Approved reports whether this plan's attached validation report passed
// every check — the gate [08 §3.9] requires before execution.
func (p Plan) Approved() bool { return p.validation.Approved() }

func cloneTasks(t []Task) []Task {
	if t == nil {
		return nil
	}
	out := make([]Task, len(t))
	for i, x := range t {
		out[i] = Task{id: x.id, description: x.description,
			requirements: cloneTaskIDsAsReq(x.requirements), dependsOn: cloneTaskIDs(x.dependsOn)}
	}
	return out
}

func cloneRequirements(r []Requirement) []Requirement {
	if r == nil {
		return nil
	}
	out := make([]Requirement, len(r))
	for i, x := range r {
		out[i] = Requirement{
			id: x.id, kind: x.kind, semanticIntent: x.semanticIntent,
			tags: cloneStrings(x.tags), requiredSideEffect: x.requiredSideEffect,
			requiredScopes: cloneStrings(x.requiredScopes), costHintMicros: x.costHintMicros,
		}
	}
	return out
}

func cloneSteps(s []Step) []Step {
	if s == nil {
		return nil
	}
	out := make([]Step, len(s))
	for i, x := range s {
		out[i] = Step{
			id: x.id, requirementID: x.requirementID, taskID: x.taskID,
			inputBindings: cloneBindings(x.inputBindings), outputSchema: cloneBytes(x.outputSchema),
			budgetTokens: x.budgetTokens, budgetCostMicros: x.budgetCostMicros,
			requiresApproval: x.requiresApproval, failurePolicy: x.failurePolicy,
		}
	}
	return out
}

func cloneEdges(e []Edge) []Edge {
	if e == nil {
		return nil
	}
	out := make([]Edge, len(e))
	copy(out, e)
	return out
}

func cloneBindings(b map[string]Binding) map[string]Binding {
	if b == nil {
		return nil
	}
	out := make(map[string]Binding, len(b))
	for k, v := range b {
		cp := v
		cp.Literal = cloneBytes(v.Literal)
		out[k] = cp
	}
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
