package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/money"
	"github.com/airuntime/platform/internal/platform/obs"
)

func usd(minor int64) money.Amount {
	a, _ := money.New("USD", minor)
	return a
}

// costingAdapter returns configurable MEASURED usage and cost on success, or a
// fixed error. It records call count. No tokenizer, no estimation — the usage and
// cost are supplied by the test as if measured by a provider.
type costingAdapter struct {
	tag   string
	usage model.Usage
	cost  model.Cost
	err   error
	mu    sync.Mutex
	n     int
}

func (a *costingAdapter) calls() int { a.mu.Lock(); defer a.mu.Unlock(); return a.n }

func (a *costingAdapter) Complete(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.CompleteResponse, error) {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
	if a.err != nil {
		return model.CompleteResponse{}, a.err
	}
	return model.CompleteResponse{Usage: a.usage, Cost: a.cost, Resolution: model.Resolution{Deployment: model.DeploymentID(a.tag)}}, nil
}
func (a *costingAdapter) CompleteStream(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.StreamReader, error) {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
	return nil, a.err
}
func (a *costingAdapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (a *costingAdapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (a *costingAdapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (a *costingAdapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (a *costingAdapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (a *costingAdapter) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (a *costingAdapter) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (a *costingAdapter) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}
func (a *costingAdapter) Operations() []model.Operation { return model.AllOperations() }

// budgetRouter builds a single-model router over the given costing adapters.
func budgetRouter(t *testing.T, adapters ...*costingAdapter) *Router {
	t.Helper()
	deps := make([]model.DeploymentID, len(adapters))
	regs := make([]Registration, len(adapters))
	for i, a := range adapters {
		deps[i] = model.DeploymentID(a.tag)
		regs[i] = Registration{Provider: model.ProviderID("p_" + a.tag), Adapter: a, Deployments: []model.DeploymentID{model.DeploymentID(a.tag)}}
	}
	mi := model.ModelInfo{ID: "m1", Capabilities: model.NewCapabilitySet(model.CapToolCalling, model.CapStreaming), ContextWindow: 128_000, Availability: model.AvailabilityGA, Deployments: deps}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}, byID: map[model.ModelID]model.ModelInfo{"m1": mi}}
	adr, err := NewAdapterRegistry(regs...)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRouterWithPolicy(cat, adr, DefaultFallbackPolicy(), obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func ecBudget(b execctx.Budget) *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c", Budget: b})
	return e
}

func req() model.CompleteRequest {
	return model.CompleteRequest{
		Common:   model.Common{Target: model.Target{Requirement: &model.Requirement{}}},
		Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
	}
}

// --- TokenLimit (measured) ---

func TestBudget_TokenLimitWithinBudget(t *testing.T) {
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 30, OutputTokens: 20}}
	r := budgetRouter(t, a)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req()); err != nil {
		t.Fatalf("within budget rejected: %v", err)
	}
}

func TestBudget_TokenLimitExceededTerminatesRun(t *testing.T) {
	// Measured 150 tokens > limit 100: BudgetExhausted even though the adapter
	// succeeded.
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 100, OutputTokens: 50}}
	r := budgetRouter(t, a)
	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req())
	assertBudget(t, err, "TOKEN_BUDGET_EXHAUSTED")
}

func TestBudget_TokenLimitBoundaryExactlyAtLimitPasses(t *testing.T) {
	// Exactly at the limit is within budget (limit is inclusive).
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 60, OutputTokens: 40}}
	r := budgetRouter(t, a)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req()); err != nil {
		t.Fatalf("exactly-at-limit rejected: %v", err)
	}
}

func TestBudget_ZeroTokenLimitIsUnbounded(t *testing.T) {
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 1_000_000}}
	r := budgetRouter(t, a)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{}), req()); err != nil {
		t.Fatalf("zero (unset) token limit should be unbounded: %v", err)
	}
}

// --- CostLimitMicros (measured) ---

func TestBudget_CostLimitExceeded(t *testing.T) {
	// Measured cost 5 cents = 50_000 micros > limit 40_000 micros.
	a := &costingAdapter{tag: "d1", cost: model.Cost{Amount: usd(5)}}
	r := budgetRouter(t, a)
	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{CostLimitMicros: 40_000}), req())
	assertBudget(t, err, "COST_BUDGET_EXHAUSTED")
}

func TestBudget_CostLimitWithinBudget(t *testing.T) {
	// 3 cents = 30_000 micros <= 40_000 limit.
	a := &costingAdapter{tag: "d1", cost: model.Cost{Amount: usd(3)}}
	r := budgetRouter(t, a)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{CostLimitMicros: 40_000}), req()); err != nil {
		t.Fatalf("within cost budget rejected: %v", err)
	}
}

// --- Request CostCeiling (measured) ---

func TestBudget_CostCeilingExceeded(t *testing.T) {
	a := &costingAdapter{tag: "d1", cost: model.Cost{Amount: usd(10)}}
	r := budgetRouter(t, a)
	rq := req()
	rq.Common.CostCeiling = usd(5)
	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{}), rq)
	assertBudget(t, err, "COST_CEILING_EXCEEDED")
}

func TestBudget_CostCeilingWithinBounds(t *testing.T) {
	a := &costingAdapter{tag: "d1", cost: model.Cost{Amount: usd(4)}}
	r := budgetRouter(t, a)
	rq := req()
	rq.Common.CostCeiling = usd(5)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{}), rq); err != nil {
		t.Fatalf("within cost ceiling rejected: %v", err)
	}
}

func TestBudget_CostCeilingCurrencyMismatch(t *testing.T) {
	eur, _ := money.New("EUR", 5)
	a := &costingAdapter{tag: "d1", cost: model.Cost{Amount: usd(4)}}
	r := budgetRouter(t, a)
	rq := req()
	rq.Common.CostCeiling = eur
	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{}), rq)
	if perr.AsError(err).Code() != "BUDGET_COST_CURRENCY_MISMATCH" {
		t.Fatalf("expected currency mismatch, got %v", err)
	}
}

// --- WallClock (deterministic via a fixed-advancing clock) ---

// scriptedClock returns a scripted sequence of times, so wall-clock elapsed is
// deterministic and reproducible without real sleeping. The router reads Now()
// once at start, then once per attempt for elapsed; the script supplies those.
type scriptedClock struct {
	mu    sync.Mutex
	times []time.Time
	i     int
}

func (c *scriptedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.i >= len(c.times) {
		return c.times[len(c.times)-1] // hold the last time
	}
	t := c.times[c.i]
	c.i++
	return t
}

func TestBudget_WallClockExhaustedStopsFailover(t *testing.T) {
	// Primary fails (eligible). Clock script: start=0, first-attempt elapsed=0 (so
	// the primary RUNS), second-attempt elapsed=100ms > 50ms budget (so the backup
	// must NOT start).
	primary := &costingAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &costingAdapter{tag: "d2"}
	r := budgetRouter(t, primary, backup)

	base := time.Unix(0, 0)
	clk := &scriptedClock{times: []time.Time{
		base,                             // start
		base,                             // attempt 1 elapsed = 0ms
		base.Add(100 * time.Millisecond), // attempt 2 elapsed = 100ms > 50ms budget
	}}
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c", Budget: execctx.Budget{WallClockMillis: 50}, Clock: clk})

	_, err := r.Complete(context.Background(), ec, req())
	if err == nil {
		t.Fatal("expected wall-clock termination")
	}
	// The primary must have run; the failover must not have started.
	if primary.calls() != 1 {
		t.Fatalf("primary should run once: %d", primary.calls())
	}
	if backup.calls() != 0 {
		t.Fatalf("failover started past wall-clock budget: backup=%d", backup.calls())
	}
	if perr.AsError(err).Code() != "WALLCLOCK_BUDGET_EXHAUSTED" {
		t.Fatalf("expected wall-clock exhaustion, got %v", err)
	}
}

// --- Multi-attempt accounting: budget accrues across failover ---

func TestBudget_AccruesAcrossFailover(t *testing.T) {
	// Primary FAILS (eligible) — a failed attempt accrues nothing (no measured
	// result). Backup succeeds with 60 tokens; limit 100 => within budget.
	primary := &costingAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &costingAdapter{tag: "d2", usage: model.Usage{InputTokens: 40, OutputTokens: 20}}
	r := budgetRouter(t, primary, backup)
	if _, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req()); err != nil {
		t.Fatalf("failover within budget rejected: %v", err)
	}
	if backup.calls() != 1 {
		t.Fatalf("backup not dispatched: %d", backup.calls())
	}
}

func TestBudget_NeverStartsAttemptWithoutBudget(t *testing.T) {
	// A pre-exhausted token budget (0 remaining but a positive limit reached by a
	// prior conceptual spend) — model it by a limit that the FIRST attempt's guard
	// sees as already met. We simulate "already spent" by driving the tracker
	// through a first success that hits the limit, then a fallback that must NOT
	// start. Here: primary succeeds AT the limit with a non-eligible followup is
	// not applicable; instead verify preAttempt directly.
	tr := newBudgetTracker(ecBudget(execctx.Budget{TokenLimit: 50}), money.Amount{})
	tr.spentTokens = 50 // already at the limit
	if err := tr.preAttempt(); err == nil {
		t.Fatal("preAttempt must refuse when token budget is already spent")
	}
}

// --- Typed error + observability ---

func TestBudget_EmitsObservability(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 200}}
	mi := model.ModelInfo{ID: "m1", Capabilities: model.NewCapabilitySet(model.CapToolCalling), ContextWindow: 128_000, Availability: model.AvailabilityGA, Deployments: []model.DeploymentID{"d1"}}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}}
	adr, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	r, _ := NewRouterWithPolicy(cat, adr, DefaultFallbackPolicy(), facilities)

	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req())
	assertBudget(t, err, "TOKEN_BUDGET_EXHAUSTED")
	if !rec.has(rec.logs, "gateway.budget_exhausted") {
		t.Fatalf("no budget log: %v", rec.logs)
	}
	if !rec.has(rec.metrics, "gateway_budget_exhausted_total") {
		t.Fatalf("no budget metric: %v", rec.metrics)
	}
}

// --- Determinism ---

func TestBudget_Deterministic(t *testing.T) {
	for i := 0; i < 100; i++ {
		a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 150}}
		r := budgetRouter(t, a)
		_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req())
		assertBudget(t, err, "TOKEN_BUDGET_EXHAUSTED")
	}
}

// --- Concurrency ---

func TestBudget_Concurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 150}}
				r := budgetRouter(t, a)
				_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req())
				if perr.AsError(err).Code() != "TOKEN_BUDGET_EXHAUSTED" {
					t.Errorf("concurrent budget nondeterministic: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// --- Budget never bypassed by a successful primary ---

func TestBudget_SuccessfulPrimaryStillEnforced(t *testing.T) {
	// The adapter succeeds; the budget check runs AFTER on measured usage.
	a := &costingAdapter{tag: "d1", usage: model.Usage{InputTokens: 500}}
	r := budgetRouter(t, a)
	_, err := r.Complete(context.Background(), ecBudget(execctx.Budget{TokenLimit: 100}), req())
	assertBudget(t, err, "TOKEN_BUDGET_EXHAUSTED")
	if a.calls() != 1 {
		t.Fatalf("adapter should be called once: %d", a.calls())
	}
}

func assertBudget(t *testing.T, err error, code string) {
	t.Helper()
	e := perr.AsError(err)
	if e.Code() != code {
		t.Fatalf("error code = %q, want %q (err=%v)", e.Code(), code, err)
	}
	if e.Class() != perr.ResourceExhausted {
		t.Fatalf("budget error class = %q, want ResourceExhausted", e.Class())
	}
}
