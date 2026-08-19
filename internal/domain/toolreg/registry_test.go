package toolreg

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func toolWithCost(t *testing.T, id tool.ID, fulfils capability.ID, fixedMicros int64, timeoutMs int64) tool.Tool {
	t.Helper()
	tl, err := tool.New(tool.Config{
		ID: id, Source: tool.SourcePlugin, Fulfils: []capability.ID{fulfils},
		InputSchema: []byte(`{}`), OutputSchema: []byte(`{}`),
		SideEffectClass: capability.EffectRead,
		Cost:            tool.CostMetadata{Basis: tool.CostBasisFixed, FixedMicros: fixedMicros, Currency: "USD"},
		Timeout:         tool.TimeoutPolicy{DefaultMillis: timeoutMs},
		Streaming:       tool.StreamingNone,
		Execution: tool.ExecutionCharacteristics{
			Mode: tool.ExecSync, Determinism: tool.NonDeterministic,
			Cacheability: tool.CacheNever, Concurrency: tool.ConcurrencyParallelSafe,
			PartialFailure: tool.FailureAtomic,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func healthyReg(t *testing.T, id tool.ID, fulfils capability.ID, fixedMicros, timeoutMs int64) Registration {
	t.Helper()
	return Registration{Tool: toolWithCost(t, id, fulfils, fixedMicros, timeoutMs), Health: HealthHealthy}
}

func generousConditions() RuntimeConditions {
	return RuntimeConditions{RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 60_000}
}

// --- NewRegistry ---

func TestNewRegistry_RejectsDuplicateToolID(t *testing.T) {
	r1 := healthyReg(t, "crm.send_email.v1", "crm.send_email", 10, 1000)
	r2 := healthyReg(t, "crm.send_email.v1", "crm.send_email", 20, 2000) // same tool ID
	_, err := NewRegistry([]Registration{r1, r2})
	if err == nil || perr.AsError(err).Code() != "TOOLREG_DUPLICATE_TOOL_ID" {
		t.Fatalf("expected duplicate rejection, got %v", err)
	}
}

func TestRegistry_WithRegistration_AddsOrReplaces(t *testing.T) {
	r1 := healthyReg(t, "crm.send_email.v1", "crm.send_email", 10, 1000)
	reg, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg = reg.WithRegistration(r1)
	if len(reg.Registrations()) != 1 {
		t.Fatal("expected 1 registration after add")
	}

	unhealthy := r1
	unhealthy.Health = HealthBreakerOpen
	reg2 := reg.WithRegistration(unhealthy)
	if len(reg2.Registrations()) != 1 {
		t.Fatal("expected replacement not addition")
	}
	if reg2.Registrations()[0].Health != HealthBreakerOpen {
		t.Fatal("WithRegistration did not apply the updated health signal")
	}
	if reg.Registrations()[0].Health != HealthHealthy {
		t.Fatal("WithRegistration mutated the receiver's snapshot")
	}
}

// --- Step 1: fulfils ---

func TestResolve_OnlyReturnsCandidatesFulfillingTheCapability(t *testing.T) {
	matches := healthyReg(t, "crm.send_email.v1", "crm.send_email", 10, 1000)
	other := healthyReg(t, "crm.search.v1", "crm.search", 10, 1000)
	reg, _ := NewRegistry([]Registration{matches, other})

	result := reg.Resolve("crm.send_email", generousConditions())
	if len(result.Candidates) != 1 || result.Candidates[0].Tool.ID() != "crm.send_email.v1" {
		t.Fatalf("expected exactly the fulfilling tool, got %+v", result.Candidates)
	}
	// A tool for a DIFFERENT capability is out of scope entirely — not a
	// rejection, since it was never a candidate.
	if len(result.Rejected) != 0 {
		t.Fatalf("a non-matching tool must not appear as a rejection, got %+v", result.Rejected)
	}
}

// --- Step 2: health ---

func TestResolve_ExcludesUnhealthyAndBreakerOpen(t *testing.T) {
	unhealthy := healthyReg(t, "a", "cap", 10, 1000)
	unhealthy.Health = HealthUnhealthy
	breakerOpen := healthyReg(t, "b", "cap", 10, 1000)
	breakerOpen.Health = HealthBreakerOpen
	reg, _ := NewRegistry([]Registration{unhealthy, breakerOpen})

	result := reg.Resolve("cap", generousConditions())
	if len(result.Candidates) != 0 {
		t.Fatalf("expected 0 candidates, got %d", len(result.Candidates))
	}
	if len(result.Rejected) != 2 {
		t.Fatalf("expected 2 rejections, got %d", len(result.Rejected))
	}
	for _, rej := range result.Rejected {
		if rej.Reason != "unhealthy" {
			t.Fatalf("reason = %q, want unhealthy", rej.Reason)
		}
	}
}

// --- Step 3: budget ---

func TestResolve_ExcludesToolsExceedingRemainingBudget(t *testing.T) {
	expensive := healthyReg(t, "a", "cap", 5000, 1000)
	reg, _ := NewRegistry([]Registration{expensive})

	result := reg.Resolve("cap", RuntimeConditions{RemainingCostMicros: 1000, RemainingDeadlineMs: 60_000})
	if len(result.Candidates) != 0 {
		t.Fatal("a tool exceeding remaining budget must be excluded")
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "budget_exceeded" {
		t.Fatalf("expected budget_exceeded rejection, got %+v", result.Rejected)
	}
}

func TestResolve_NonFixedBasisPassesBudgetStepUnconditionally(t *testing.T) {
	tl, err := tool.New(tool.Config{
		ID: "a", Source: tool.SourcePlugin, Fulfils: []capability.ID{"cap"},
		InputSchema: []byte(`{}`), OutputSchema: []byte(`{}`),
		SideEffectClass: capability.EffectRead,
		Cost:            tool.CostMetadata{Basis: tool.CostBasisTokens, PerUnitMicros: 999_999_999}, // absurdly high per-unit
		Timeout:         tool.TimeoutPolicy{DefaultMillis: 1000},
		Streaming:       tool.StreamingNone,
		Execution: tool.ExecutionCharacteristics{
			Mode: tool.ExecSync, Determinism: tool.NonDeterministic,
			Cacheability: tool.CacheNever, Concurrency: tool.ConcurrencyParallelSafe,
			PartialFailure: tool.FailureAtomic,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := NewRegistry([]Registration{{Tool: tl, Health: HealthHealthy}})

	result := reg.Resolve("cap", RuntimeConditions{RemainingCostMicros: 1, RemainingDeadlineMs: 60_000})
	if len(result.Candidates) != 1 {
		t.Fatal("a token-basis tool must not be excluded by the fixed-cost budget check — this package cannot know the unit count")
	}
}

// --- Step 4: deadline ---

func TestResolve_ExcludesToolsExceedingRemainingDeadline(t *testing.T) {
	slow := healthyReg(t, "a", "cap", 10, 5000) // 5s default timeout
	reg, _ := NewRegistry([]Registration{slow})

	result := reg.Resolve("cap", RuntimeConditions{RemainingCostMicros: 1_000_000, RemainingDeadlineMs: 1000})
	if len(result.Candidates) != 0 {
		t.Fatal("a tool whose default timeout exceeds the remaining deadline must be excluded")
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "deadline_exceeded" {
		t.Fatalf("expected deadline_exceeded rejection, got %+v", result.Rejected)
	}
}

// --- Step 5: ranking ---

func TestResolve_RanksCacheWarmthFirst(t *testing.T) {
	cold := healthyReg(t, "a", "cap", 5, 100) // cheaper, but cold
	warm := healthyReg(t, "b", "cap", 50, 100)
	warm.CacheWarm = true
	reg, _ := NewRegistry([]Registration{cold, warm})

	result := reg.Resolve("cap", generousConditions())
	if result.Candidates[0].Tool.ID() != "b" {
		t.Fatalf("first candidate = %q, want the warm one (b) despite higher cost", result.Candidates[0].Tool.ID())
	}
}

func TestResolve_RanksByCostAfterWarmthTie(t *testing.T) {
	cheap := healthyReg(t, "a", "cap", 5, 100)
	expensive := healthyReg(t, "b", "cap", 50, 100)
	reg, _ := NewRegistry([]Registration{expensive, cheap})

	result := reg.Resolve("cap", generousConditions())
	if result.Candidates[0].Tool.ID() != "a" {
		t.Fatalf("first candidate = %q, want the cheaper one (a)", result.Candidates[0].Tool.ID())
	}
}

func TestResolve_LatencyBreaksCostTie(t *testing.T) {
	slow := healthyReg(t, "a", "cap", 10, 5000)
	fast := healthyReg(t, "b", "cap", 10, 500)
	reg, _ := NewRegistry([]Registration{slow, fast})

	result := reg.Resolve("cap", generousConditions())
	if result.Candidates[0].Tool.ID() != "b" {
		t.Fatalf("first candidate = %q, want the lower-latency one (b) on a cost tie", result.Candidates[0].Tool.ID())
	}
}

// --- Determinism / concurrency ---

func TestResolve_ConcurrentCallsDoNotRaceOrCorrupt(t *testing.T) {
	a := healthyReg(t, "a", "cap", 30, 100)
	b := healthyReg(t, "b", "cap", 10, 100)
	reg, _ := NewRegistry([]Registration{a, b})

	done := make(chan bool, 16)
	for i := 0; i < 16; i++ {
		go func() {
			result := reg.Resolve("cap", generousConditions())
			done <- len(result.Candidates) == 2 && result.Candidates[0].Tool.ID() == "b"
		}()
	}
	for i := 0; i < 16; i++ {
		if !<-done {
			t.Fatal("concurrent Resolve calls produced an inconsistent result")
		}
	}
}
