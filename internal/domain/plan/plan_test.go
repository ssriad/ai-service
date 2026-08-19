package plan

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validGoal(t *testing.T) Goal {
	t.Helper()
	g, err := NewGoal(GoalConfig{ID: "g1", Intent: "send a welcome email"})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func validRequirement(t *testing.T, id RequirementID) Requirement {
	t.Helper()
	r, err := NewRequirement(RequirementConfig{ID: id, Kind: capability.KindTool, SemanticIntent: "send email"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func validTask(t *testing.T, id TaskID, reqs ...RequirementID) Task {
	t.Helper()
	tk, err := NewTask(TaskConfig{ID: id, Requirements: reqs})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func validStep(t *testing.T, id StepID, reqID RequirementID, taskID TaskID) Step {
	t.Helper()
	s, err := NewStep(StepConfig{ID: id, RequirementID: reqID, TaskID: taskID, FailurePolicy: FailureAbort})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func allPassedValidation(t *testing.T) ValidationReport {
	t.Helper()
	var results []CheckResult
	for _, c := range AllValidationChecks() {
		results = append(results, CheckResult{Check: c, Passed: true})
	}
	v, err := NewValidationReport(results)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func minimalValidPlanConfig(t *testing.T) PlanConfig {
	t.Helper()
	req := validRequirement(t, "r1")
	task := validTask(t, "t1", "r1")
	step := validStep(t, "s1", "r1", "t1")
	return PlanConfig{
		ID: "p1", Version: 1,
		Goal:         validGoal(t),
		Tasks:        []Task{task},
		Requirements: []Requirement{req},
		Steps:        []Step{step},
		Strategy:     StrategyDirect,
		Validation:   allPassedValidation(t),
	}
}

func TestNewPlan_ValidConfigSucceeds(t *testing.T) {
	p, err := NewPlan(minimalValidPlanConfig(t))
	if err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	if p.ID() != "p1" || p.Version() != 1 || p.Strategy() != StrategyDirect {
		t.Fatal("fields not populated")
	}
	if !p.Approved() {
		t.Fatal("a plan with an all-passed validation report should be Approved")
	}
}

func TestNewPlan_RequiredFields(t *testing.T) {
	table := []struct {
		name string
		mut  func(*PlanConfig)
		code string
	}{
		{"missing_id", func(c *PlanConfig) { c.ID = "" }, "PLAN_ID_REQUIRED"},
		{"zero_version", func(c *PlanConfig) { c.Version = 0 }, "PLAN_VERSION_INVALID"},
		{"negative_version", func(c *PlanConfig) { c.Version = -1 }, "PLAN_VERSION_INVALID"},
		{"unknown_strategy", func(c *PlanConfig) { c.Strategy = "bogus" }, "PLAN_STRATEGY_UNKNOWN"},
		{"negative_budget_tokens", func(c *PlanConfig) { c.BudgetTokens = -1 }, "PLAN_BUDGET_NEGATIVE"},
		{"negative_budget_cost", func(c *PlanConfig) { c.BudgetCostMicros = -1 }, "PLAN_BUDGET_NEGATIVE"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := minimalValidPlanConfig(t)
			tc.mut(&cfg)
			_, err := NewPlan(cfg)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if code := perr.AsError(err).Code(); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

// --- Version chaining ([08 §3.10] "Each records its predecessor") ---

func TestNewPlan_VersionOneMustNotHavePredecessor(t *testing.T) {
	cfg := minimalValidPlanConfig(t)
	cfg.Predecessor = "p0"
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_VERSION_ONE_HAS_PREDECESSOR" {
		t.Fatalf("expected version-one-has-predecessor rejection, got %v", err)
	}
}

func TestNewPlan_LaterVersionRequiresPredecessor(t *testing.T) {
	cfg := minimalValidPlanConfig(t)
	cfg.Version = 2
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_VERSION_MISSING_PREDECESSOR" {
		t.Fatalf("expected missing-predecessor rejection, got %v", err)
	}

	cfg.Predecessor = "p1"
	cfg.SupersededReason = "capability became unavailable"
	p, err := NewPlan(cfg)
	if err != nil {
		t.Fatalf("version 2 with predecessor should be admissible: %v", err)
	}
	if p.Predecessor() != "p1" || p.SupersededReason() != "capability became unavailable" {
		t.Fatal("predecessor/reason not recorded")
	}
}

// --- Acyclicity ([08 §3.9] check 1 "structural... acyclic") ---

func TestNewPlan_CyclicTaskGraphRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	// t1 -> t2 -> t1: a cycle.
	t1, err := NewTask(TaskConfig{ID: "t1", DependsOn: []TaskID{"t2"}})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := NewTask(TaskConfig{ID: "t2", DependsOn: []TaskID{"t1"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Tasks: []Task{t1, t2}, Requirements: []Requirement{req},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err = NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_TASK_GRAPH_CYCLE" {
		t.Fatalf("expected a cycle rejection, got %v", err)
	}
}

func TestNewTask_SelfDependencyRejected(t *testing.T) {
	_, err := NewTask(TaskConfig{ID: "t1", DependsOn: []TaskID{"t1"}})
	if err == nil || perr.AsError(err).Code() != "PLAN_TASK_SELF_DEPENDENCY" {
		t.Fatalf("expected self-dependency rejection, got %v", err)
	}
}

func TestNewPlan_DanglingTaskDependencyRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	t1, _ := NewTask(TaskConfig{ID: "t1", DependsOn: []TaskID{"ghost"}})
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Tasks: []Task{t1}, Requirements: []Requirement{req},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_TASK_DANGLING_DEPENDENCY" {
		t.Fatalf("expected dangling-dependency rejection, got %v", err)
	}
}

// --- Dangling references ([08 §3.9] check 2 "no dangling reference") ---

func TestNewPlan_TaskDanglingRequirementRejected(t *testing.T) {
	task := validTask(t, "t1", "ghost")
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Tasks: []Task{task}, Requirements: nil,
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_TASK_DANGLING_REQUIREMENT" {
		t.Fatalf("expected dangling-requirement rejection, got %v", err)
	}
}

func TestNewPlan_StepDanglingRequirementRejected(t *testing.T) {
	step := validStep(t, "s1", "ghost", "")
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Steps:    []Step{step},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_DANGLING_REQUIREMENT" {
		t.Fatalf("expected step dangling-requirement rejection, got %v", err)
	}
}

func TestNewPlan_StepDanglingTaskRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	step := validStep(t, "s1", "r1", "ghost")
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Requirements: []Requirement{req}, Steps: []Step{step},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_DANGLING_TASK" {
		t.Fatalf("expected step dangling-task rejection, got %v", err)
	}
}

func TestNewPlan_DuplicateStepIDRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	s1 := validStep(t, "s1", "r1", "")
	s2 := validStep(t, "s1", "r1", "") // same ID
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Requirements: []Requirement{req}, Steps: []Step{s1, s2},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err := NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_ID_DUPLICATE" {
		t.Fatalf("expected duplicate-step-id rejection, got %v", err)
	}
}

// --- Step input bindings ---

func TestNewStep_BindingValidation(t *testing.T) {
	_, err := NewStep(StepConfig{
		ID: "s1", RequirementID: "r1", FailurePolicy: FailureAbort,
		InputBindings: map[string]Binding{"arg": {FromStep: "s1"}}, // self-binding
	})
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_SELF_BINDING" {
		t.Fatalf("expected self-binding rejection, got %v", err)
	}

	_, err = NewStep(StepConfig{
		ID: "s1", RequirementID: "r1", FailurePolicy: FailureAbort,
		InputBindings: map[string]Binding{"arg": {}}, // neither FromStep nor Literal
	})
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_BINDING_EMPTY" {
		t.Fatalf("expected empty-binding rejection, got %v", err)
	}
}

func TestNewPlan_StepDanglingBindingRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	step, err := NewStep(StepConfig{
		ID: "s1", RequirementID: "r1", FailurePolicy: FailureAbort,
		InputBindings: map[string]Binding{"arg": {FromStep: "ghost", OutputKey: "x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Requirements: []Requirement{req}, Steps: []Step{step},
		Strategy: StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err = NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_DANGLING_BINDING" {
		t.Fatalf("expected dangling-binding rejection, got %v", err)
	}
}

// --- Edges ---

func TestNewPlan_EdgeValidation(t *testing.T) {
	req := validRequirement(t, "r1")
	s1 := validStep(t, "s1", "r1", "")
	s2 := validStep(t, "s2", "r1", "")
	base := func() PlanConfig {
		return PlanConfig{
			ID: "p1", Version: 1, Goal: validGoal(t),
			Requirements: []Requirement{req}, Steps: []Step{s1, s2},
			Strategy: StrategyDirect, Validation: allPassedValidation(t),
		}
	}

	cfg := base()
	cfg.Edges = []Edge{{From: "s1", To: "ghost", Kind: EdgeDataFlow}}
	if _, err := NewPlan(cfg); err == nil || perr.AsError(err).Code() != "PLAN_EDGE_DANGLING" {
		t.Fatalf("expected dangling edge rejection")
	}

	cfg = base()
	cfg.Edges = []Edge{{From: "s1", To: "s1", Kind: EdgeDataFlow}}
	if _, err := NewPlan(cfg); err == nil || perr.AsError(err).Code() != "PLAN_EDGE_SELF_REFERENCE" {
		t.Fatalf("expected self-reference edge rejection")
	}

	cfg = base()
	cfg.Edges = []Edge{{From: "s1", To: "s2", Kind: "bogus"}}
	if _, err := NewPlan(cfg); err == nil || perr.AsError(err).Code() != "PLAN_EDGE_KIND_UNKNOWN" {
		t.Fatalf("expected unknown edge kind rejection")
	}

	cfg = base()
	cfg.Edges = []Edge{{From: "s1", To: "s2", Kind: EdgeDataFlow}}
	if _, err := NewPlan(cfg); err != nil {
		t.Fatalf("a valid edge should be admissible: %v", err)
	}
}

// --- Budget: worst-case step sum ≤ allocation ([08 §3.9] check 5) ---

func TestNewPlan_StepBudgetExceedsAllocationRejected(t *testing.T) {
	req := validRequirement(t, "r1")
	step, err := NewStep(StepConfig{
		ID: "s1", RequirementID: "r1", FailurePolicy: FailureAbort,
		BudgetTokens: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := PlanConfig{
		ID: "p1", Version: 1, Goal: validGoal(t),
		Requirements: []Requirement{req}, Steps: []Step{step},
		BudgetTokens: 500, // less than the step's own slice
		Strategy:     StrategyDirect, Validation: allPassedValidation(t),
	}
	_, err = NewPlan(cfg)
	if err == nil || perr.AsError(err).Code() != "PLAN_STEP_BUDGET_EXCEEDS_ALLOCATION" {
		t.Fatalf("expected budget-exceeds-allocation rejection, got %v", err)
	}
}

// --- ValidationReport: mandatory order and completeness ([08 §3.9]) ---

func TestNewValidationReport_MandatorySequence(t *testing.T) {
	// Out of order.
	_, err := NewValidationReport([]CheckResult{
		{Check: CheckBudget, Passed: true},
		{Check: CheckStructural, Passed: true},
		{Check: CheckDependencySatisfaction, Passed: true},
		{Check: CheckCapabilityAvailability, Passed: true},
		{Check: CheckPolicyCompliance, Passed: true},
		{Check: CheckSafety, Passed: true},
	})
	if err == nil || perr.AsError(err).Code() != "PLAN_VALIDATION_REPORT_OUT_OF_ORDER" {
		t.Fatalf("expected out-of-order rejection, got %v", err)
	}
}

func TestNewValidationReport_IncompleteRejected(t *testing.T) {
	_, err := NewValidationReport([]CheckResult{{Check: CheckStructural, Passed: true}})
	if err == nil || perr.AsError(err).Code() != "PLAN_VALIDATION_REPORT_INCOMPLETE" {
		t.Fatalf("expected incomplete rejection, got %v", err)
	}
}

func TestNewValidationReport_FailureRequiresReason(t *testing.T) {
	results := make([]CheckResult, 0, 6)
	for _, c := range AllValidationChecks() {
		results = append(results, CheckResult{Check: c, Passed: true})
	}
	results[2] = CheckResult{Check: CheckCapabilityAvailability, Passed: false} // no reason
	_, err := NewValidationReport(results)
	if err == nil || perr.AsError(err).Code() != "PLAN_VALIDATION_REPORT_REASON_REQUIRED" {
		t.Fatalf("expected reason-required rejection, got %v", err)
	}
}

func TestValidationReport_ApprovedRequiresEveryCheckToPass(t *testing.T) {
	results := make([]CheckResult, 0, 6)
	for i, c := range AllValidationChecks() {
		if i == 3 {
			results = append(results, CheckResult{Check: c, Passed: false, Reason: "denied"})
			continue
		}
		results = append(results, CheckResult{Check: c, Passed: true})
	}
	v, err := NewValidationReport(results)
	if err != nil {
		t.Fatal(err)
	}
	if v.Approved() {
		t.Fatal("a report with any failed check must not be Approved")
	}
	first, ok := v.FirstFailure()
	if !ok || first.Check != CheckPolicyCompliance {
		t.Fatalf("FirstFailure = %+v ok=%v, want the policy_compliance check (index 3)", first, ok)
	}
}

func TestPlan_ApprovedReflectsValidation(t *testing.T) {
	cfg := minimalValidPlanConfig(t)
	// Replace with a report that has one failure.
	results := make([]CheckResult, 0, 6)
	for i, c := range AllValidationChecks() {
		if i == 5 {
			results = append(results, CheckResult{Check: c, Passed: false, Reason: "unsafe"})
			continue
		}
		results = append(results, CheckResult{Check: c, Passed: true})
	}
	v, err := NewValidationReport(results)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Validation = v
	p, err := NewPlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p.Approved() {
		t.Fatal("Plan.Approved() must reflect a failed validation report")
	}
}

// --- Requirement.SatisfiedBy: structural-only matching ([05 §3.3.2] steps 1-3) ---

func TestRequirement_SatisfiedBy(t *testing.T) {
	req, err := NewRequirement(RequirementConfig{
		ID: "r1", Kind: capability.KindTool,
		RequiredSideEffect: capability.EffectRead,
		Tags:               []string{"crm"},
	})
	if err != nil {
		t.Fatal(err)
	}

	matching, err := capability.New(capability.Config{
		ID: "crm.search", Kind: capability.KindTool, Version: "1.0.0",
		Summary: "search", SideEffectClass: capability.EffectRead, Tags: []string{"crm", "search"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !req.SatisfiedBy(matching) {
		t.Fatal("a descriptor matching kind, side-effect, and a tag should satisfy the requirement")
	}

	wrongKind, err := capability.New(capability.Config{
		ID: "x", Kind: capability.KindKnowledgeSource, Version: "1.0.0",
		Summary: "x", SideEffectClass: capability.EffectRead, Tags: []string{"crm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.SatisfiedBy(wrongKind) {
		t.Fatal("a descriptor of the wrong kind must not satisfy the requirement")
	}

	wrongEffect, err := capability.New(capability.Config{
		ID: "x", Kind: capability.KindTool, Version: "1.0.0",
		Summary: "x", SideEffectClass: capability.EffectDestructive, Tags: []string{"crm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.SatisfiedBy(wrongEffect) {
		t.Fatal("a descriptor with a mismatched side-effect class must not satisfy a constrained requirement")
	}

	noTagMatch, err := capability.New(capability.Config{
		ID: "x", Kind: capability.KindTool, Version: "1.0.0",
		Summary: "x", SideEffectClass: capability.EffectRead, Tags: []string{"unrelated"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.SatisfiedBy(noTagMatch) {
		t.Fatal("a descriptor with no overlapping tag must not satisfy a tag-constrained requirement")
	}
}

func TestRequirement_SatisfiedBy_NoTagConstraintMatchesAnyTags(t *testing.T) {
	req, err := NewRequirement(RequirementConfig{ID: "r1", Kind: capability.KindTool})
	if err != nil {
		t.Fatal(err)
	}
	d, err := capability.New(capability.Config{
		ID: "x", Kind: capability.KindTool, Version: "1.0.0",
		Summary: "x", SideEffectClass: capability.EffectRead, Tags: []string{"anything"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !req.SatisfiedBy(d) {
		t.Fatal("a requirement with no tag/side-effect constraint should be satisfied by any matching-kind descriptor")
	}
}

// --- Immutability against caller-held slices ---

func TestPlan_ImmutableAgainstInputMutation(t *testing.T) {
	cfg := minimalValidPlanConfig(t)
	tasks := cfg.Tasks
	p, err := NewPlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tasks[0] = Task{} // mutate the caller's slice
	if got := p.Tasks(); got[0].ID() != "t1" {
		t.Fatalf("plan's tasks mutated via caller's input slice: %+v", got)
	}
}

// Requirements() must return an independent copy on each call — two calls
// sharing backing storage would let a caller mutate one "read-only" result
// and see it reflected in another caller's independent read.
func TestPlan_OutputSlicesAreCopies(t *testing.T) {
	p, err := NewPlan(minimalValidPlanConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	reqs1 := p.Requirements()
	reqs2 := p.Requirements()
	if len(reqs1) > 0 {
		reqs1[0] = Requirement{}
		if reqs2[0].ID() != "r1" {
			t.Fatal("two calls to Requirements() shared backing storage")
		}
	}
}
