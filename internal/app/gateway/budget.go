package gateway

import (
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/money"
)

// This file is the gateway's DETERMINISTIC budget enforcement ([14 §3.9, §3.10]).
// It uses ONLY canonical types, MEASURED usage/cost, existing pricing, and the
// ExecutionContext's per-run budget dimensions. It invents NO token estimate,
// approximates NO cost, and introduces NO tokenizer, ledger, rate limiter, or
// period/concurrency budget. Every decision is a pure function of its inputs, so
// it is reproducible.
//
// The three ExecutionContext.Budget dimensions map to [14 §3.10]:
//   - TokenLimit      -> "tokens per run", enforced on MEASURED usage
//   - CostLimitMicros -> "cost per run", enforced on MEASURED cost
//   - WallClockMillis -> the deadline half of the fallback ladder bound ([14 §3.8.1])
//
// Plus the request-level CostCeiling ([14 §3.4]) enforced on MEASURED cost.
//
// Pre-flight ESTIMATION ([14 §3.9]) — rejecting a request before dispatch by a
// tokenizer-computed estimate — is deliberately NOT implemented: it requires a
// per-model tokenizer that does not exist and must not be invented. It remains a
// documented extension point behind this same seam.

// microsPerMinorUnit converts a money minor unit (a cent, for the 2-decimal
// currencies the pricing model uses) to micros (10^-6 of the currency unit), the
// unit of Budget.CostLimitMicros. This is an EXACT fixed-point conversion, not an
// approximation of cost. It assumes a 2-decimal currency; a general
// currency-exponent table is deferred with the catalog/pricing work and is the
// one documented limitation of CostLimitMicros enforcement (see review).
const microsPerMinorUnit int64 = 10_000

// budgetTracker accumulates MEASURED consumption across the attempts of one
// request (the primary plus any fallover attempts) and enforces the run budget
// deterministically. It is per-request state, created once per Complete/Stream
// call and used by a single goroutine — the router owns exactly one per request.
type budgetTracker struct {
	budget      execctx.Budget
	costCeiling money.Amount // request-level, zero-valued = no ceiling

	// accumulated MEASURED consumption so far this request.
	spentTokens int64
	spentCost   money.Amount // zero-valued until the first measured cost accrues
}

// newBudgetTracker builds a tracker from the ExecutionContext's run budget and
// the request's optional cost ceiling. Both are read once; neither is mutated.
func newBudgetTracker(ec *execctx.ExecutionContext, costCeiling money.Amount) *budgetTracker {
	return &budgetTracker{budget: ec.Budget(), costCeiling: costCeiling}
}

// preAttempt reports whether another dispatch attempt may START given the budget
// already consumed by prior attempts ([14 §3.8.1]: "never begin a fallback
// attempt once the remaining budget is insufficient"). It fails CLOSED: if a
// token or cost limit is set and already reached, the attempt is refused with a
// typed BudgetExhausted error before any work.
//
// It does NOT check wall-clock here — that is a context-deadline concern the
// router checks via ctxExpired against WallClockMillis, so the two bounds stay in
// their natural homes. preAttempt covers the token and cost dimensions, which are
// accounted from measured results only.
func (t *budgetTracker) preAttempt() error {
	if t.budget.TokenLimit > 0 && t.spentTokens >= t.budget.TokenLimit {
		return budgetExhausted("tokens", "TOKEN_BUDGET_EXHAUSTED")
	}
	if t.budget.CostLimitMicros > 0 && t.spentMicros() >= t.budget.CostLimitMicros {
		return budgetExhausted("cost", "COST_BUDGET_EXHAUSTED")
	}
	return nil
}

// accrue folds one attempt's MEASURED usage and cost into the running totals and
// then enforces the run limits. A limit BREACH after accrual terminates the run
// as BudgetExhausted ([14 §3.10]: "run terminates as BudgetExhausted"). Cost with
// a mismatched currency is a configuration fault surfaced as a typed error rather
// than silently ignored.
//
// It returns the enforcement error (nil when within budget). The caller decides
// whether a within-budget result proceeds to another attempt (on adapter failure)
// or returns (on success).
func (t *budgetTracker) accrue(u model.Usage, c model.Cost) error {
	t.spentTokens += int64(u.TotalTokens())

	if !c.Amount.IsZero() {
		if t.spentCost.Currency() == "" {
			t.spentCost = c.Amount
		} else {
			sum, err := t.spentCost.Add(c.Amount)
			if err != nil {
				return perr.New(perr.Invalid, "BUDGET_COST_CURRENCY_MISMATCH")
			}
			t.spentCost = sum
		}
	}

	// Run token budget on measured usage.
	if t.budget.TokenLimit > 0 && t.spentTokens > t.budget.TokenLimit {
		return budgetExhausted("tokens", "TOKEN_BUDGET_EXHAUSTED")
	}
	// Run cost budget on measured cost.
	if t.budget.CostLimitMicros > 0 && t.spentMicros() > t.budget.CostLimitMicros {
		return budgetExhausted("cost", "COST_BUDGET_EXHAUSTED")
	}
	// Request-level cost ceiling on measured cost ([14 §3.4]).
	if err := t.checkCostCeiling(); err != nil {
		return err
	}
	return nil
}

// checkCostCeiling enforces the request's CostCeiling against accumulated
// measured cost. A zero-valued ceiling imposes no bound. A currency mismatch
// between the ceiling and the measured cost is a typed configuration error.
func (t *budgetTracker) checkCostCeiling() error {
	if t.costCeiling.IsZero() || t.spentCost.Currency() == "" {
		return nil
	}
	cmp, err := t.spentCost.Compare(t.costCeiling)
	if err != nil {
		return perr.New(perr.Invalid, "BUDGET_COST_CURRENCY_MISMATCH")
	}
	if cmp > 0 {
		return budgetExhausted("cost_ceiling", "COST_CEILING_EXCEEDED")
	}
	return nil
}

// spentMicros converts accumulated measured cost (money minor units) to micros
// for comparison with CostLimitMicros. Exact fixed-point; no approximation.
func (t *budgetTracker) spentMicros() int64 {
	return t.spentCost.Minor() * microsPerMinorUnit
}

// wallClockExceedsBudget reports whether a run-level WallClockMillis budget is
// set and already exhausted. The router also honors the context deadline; this
// covers an explicit run wall-clock cap that may be tighter than (or set without)
// a context deadline. remainingMillis <= 0 means exhausted.
func (t *budgetTracker) wallClockExceedsBudget(elapsedMillis int64) bool {
	return t.budget.WallClockMillis > 0 && elapsedMillis >= t.budget.WallClockMillis
}

// budgetExhausted builds the typed, canonical budget-exhaustion error. It is
// ResourceExhausted-classed ([A7]) with a stable code and a public-safe dimension
// attribute, so it is observable and reproducible without leaking internals.
func budgetExhausted(dimension, code string) error {
	return perr.New(perr.ResourceExhausted, code, perr.T("dimension", dimension))
}
