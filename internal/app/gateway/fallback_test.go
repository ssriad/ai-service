package gateway

import (
	"context"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// scriptedAdapter returns a fixed error (or nil for success) on Complete. Each is
// bound to one deployment via the tag, so a router walking deployments hits a
// deterministic sequence of outcomes.
type scriptedAdapter struct {
	tag string
	err error // nil = success
	mu  sync.Mutex
	n   int
}

func (a *scriptedAdapter) calls() int { a.mu.Lock(); defer a.mu.Unlock(); return a.n }

func (a *scriptedAdapter) Complete(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.CompleteResponse, error) {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
	if a.err != nil {
		return model.CompleteResponse{}, a.err
	}
	return model.CompleteResponse{Resolution: model.Resolution{Deployment: model.DeploymentID(a.tag)}}, nil
}
func (a *scriptedAdapter) CompleteStream(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.StreamReader, error) {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
	if a.err != nil {
		return nil, a.err
	}
	return nil, nil
}
func (a *scriptedAdapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (a *scriptedAdapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (a *scriptedAdapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (a *scriptedAdapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (a *scriptedAdapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (a *scriptedAdapter) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (a *scriptedAdapter) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (a *scriptedAdapter) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}
func (a *scriptedAdapter) Operations() []model.Operation { return model.AllOperations() }

func provErr(class model.ProviderErrorClass, code string) error {
	return model.ProviderError{Class: class, Code: code, Original: []byte(code)}
}

// oneModelRouter builds a router for a single model with N deployments, each
// served by its own scripted adapter, under the given policy.
func oneModelRouter(t *testing.T, policy FallbackPolicy, ctxWindow int, adapters ...*scriptedAdapter) (*Router, obs.Facilities) {
	t.Helper()
	deps := make([]model.DeploymentID, len(adapters))
	regs := make([]Registration, len(adapters))
	for i, a := range adapters {
		deps[i] = model.DeploymentID(a.tag)
		regs[i] = Registration{Provider: model.ProviderID("p_" + a.tag), Adapter: a, Deployments: []model.DeploymentID{model.DeploymentID(a.tag)}}
	}
	mi := model.ModelInfo{ID: "m1", Capabilities: model.NewCapabilitySet(model.CapStreaming, model.CapToolCalling), ContextWindow: ctxWindow, Availability: model.AvailabilityGA, Deployments: deps}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}, byID: map[model.ModelID]model.ModelInfo{"m1": mi}}
	adr, err := NewAdapterRegistry(regs...)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRouterWithPolicy(cat, adr, policy, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return r, obs.NewNoop()
}

func anyReq() model.CompleteRequest {
	return model.CompleteRequest{
		Common:   model.Common{Target: model.Target{Requirement: &model.Requirement{}}},
		Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
	}
}

// --- Same-model failover on a fallback-eligible error ---

func TestFailover_SucceedsOnSecondDeployment(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &scriptedAdapter{tag: "d2"} // success
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	resp, err := r.Complete(context.Background(), ec(), anyReq())
	if err != nil {
		t.Fatalf("failover did not recover: %v", err)
	}
	if resp.Resolution.Deployment != "d2" {
		t.Fatalf("dispatched to %q, want d2 (failover)", resp.Resolution.Deployment)
	}
	if primary.calls() != 1 || backup.calls() != 1 {
		t.Fatalf("call counts: primary=%d backup=%d", primary.calls(), backup.calls())
	}
}

// Failover is deterministic: the SAME error sequence always fails over the same
// way, every run.
func TestFailover_Deterministic(t *testing.T) {
	for run := 0; run < 50; run++ {
		p := &scriptedAdapter{tag: "d1", err: provErr(model.ErrOverloaded, "overloaded")}
		b := &scriptedAdapter{tag: "d2"}
		r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, p, b)
		resp, err := r.Complete(context.Background(), ec(), anyReq())
		if err != nil || resp.Resolution.Deployment != "d2" {
			t.Fatalf("run %d: non-deterministic failover: dep=%q err=%v", run, resp.Resolution.Deployment, err)
		}
	}
}

// --- Non-eligible errors are NEVER worked around ---

func TestFailover_ContentPolicyNeverFallsOver(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrContentPolicy, "content_filter")}
	backup := &scriptedAdapter{tag: "d2"}
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("content policy must not be worked around")
	}
	var pe model.ProviderError
	if !asProvErr(err, &pe) || pe.Class != model.ErrContentPolicy {
		t.Fatalf("error not propagated as content policy: %v", err)
	}
	if backup.calls() != 0 {
		t.Fatalf("backup was tried on a non-fallback error: %d", backup.calls())
	}
}

func TestFailover_NonEligibleClassesPropagate(t *testing.T) {
	for _, class := range []model.ProviderErrorClass{
		model.ErrInvalidRequest, model.ErrAuthenticationFailed, model.ErrAuthorizationFailed, model.ErrCancelled,
	} {
		primary := &scriptedAdapter{tag: "d1", err: provErr(class, string(class))}
		backup := &scriptedAdapter{tag: "d2"}
		r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)
		_, err := r.Complete(context.Background(), ec(), anyReq())
		if err == nil {
			t.Fatalf("%s: expected propagation", class)
		}
		if backup.calls() != 0 {
			t.Fatalf("%s: backup tried on non-eligible error", class)
		}
	}
}

// --- ContextLengthExceeded: larger-context-only means NO same-model failover ---

func TestFailover_ContextLengthExceededTerminatesWithinModel(t *testing.T) {
	// All deployments of one model share the model's context window, so a
	// larger-context requirement can never be met by a sibling deployment.
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrContextLengthExceeded, "context_length_exceeded")}
	backup := &scriptedAdapter{tag: "d2"}
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected propagation (no larger-context sibling)")
	}
	if backup.calls() != 0 {
		t.Fatalf("backup tried for larger-context-only within one model: %d", backup.calls())
	}
}

// --- Ladder exhaustion returns the LAST error ---

func TestFailover_AllDeploymentsFailReturnsLastError(t *testing.T) {
	d1 := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	d2 := &scriptedAdapter{tag: "d2", err: provErr(model.ErrTransient, "timeout")}
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, d1, d2)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	var pe model.ProviderError
	if !asProvErr(err, &pe) || pe.Code != "timeout" {
		t.Fatalf("expected the LAST error (timeout), got %v", err)
	}
	if d1.calls() != 1 || d2.calls() != 1 {
		t.Fatalf("both deployments should be tried once: d1=%d d2=%d", d1.calls(), d2.calls())
	}
}

// --- Attempt bound ---

func TestFailover_AttemptBoundStops(t *testing.T) {
	d1 := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	d2 := &scriptedAdapter{tag: "d2", err: provErr(model.ErrRateLimited, "429")}
	d3 := &scriptedAdapter{tag: "d3"} // would succeed, but bound is 2
	r, _ := oneModelRouter(t, FallbackPolicy{SameModelFailover: true, MaxFailoverAttempts: 2}, 128_000, d1, d2, d3)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected failure at attempt bound")
	}
	if d3.calls() != 0 {
		t.Fatalf("attempt bound exceeded: d3 was tried (%d)", d3.calls())
	}
	if d1.calls() != 1 || d2.calls() != 1 {
		t.Fatalf("bound=2 should try exactly d1,d2: d1=%d d2=%d", d1.calls(), d2.calls())
	}
}

// --- Deadline exhaustion terminates the ladder ---

func TestFailover_DeadlineExhaustionTerminates(t *testing.T) {
	d1 := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	d2 := &scriptedAdapter{tag: "d2"} // would succeed
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, d1, d2)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already-expired context
	_, err := r.Complete(ctx, ec(), anyReq())
	if err == nil {
		t.Fatal("expected termination on an expired deadline")
	}
	// The primary is attempted (deadline checked before each attempt; the first
	// attempt runs, then the ladder refuses to start a second).
	if d2.calls() != 0 {
		t.Fatalf("failover proceeded past an exhausted deadline: d2=%d", d2.calls())
	}
}

// --- Policy disabled preserves increment-7 behavior (no failover) ---

func TestFailover_DisabledPolicyDoesNotFailOver(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &scriptedAdapter{tag: "d2"}
	// Zero policy: failover off.
	r, _ := oneModelRouter(t, FallbackPolicy{}, 128_000, primary, backup)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected the primary error to propagate")
	}
	if backup.calls() != 0 {
		t.Fatalf("failover happened with policy disabled: backup=%d", backup.calls())
	}
}

// --- Streaming failover on establishment (before first token) ---

func TestFailover_StreamEstablishmentFailsOver(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &scriptedAdapter{tag: "d2"} // establishes
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	_, err := r.CompleteStream(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{Capabilities: []model.Capability{model.CapStreaming}}}}})
	if err != nil {
		t.Fatalf("stream failover did not recover: %v", err)
	}
	if primary.calls() != 1 || backup.calls() != 1 {
		t.Fatalf("stream failover call counts: primary=%d backup=%d", primary.calls(), backup.calls())
	}
}

// --- Success on primary does not touch backups ---

func TestFailover_PrimarySuccessNoFailover(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1"} // success
	backup := &scriptedAdapter{tag: "d2"}
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatal(err)
	}
	if primary.calls() != 1 || backup.calls() != 0 {
		t.Fatalf("primary success should not fail over: primary=%d backup=%d", primary.calls(), backup.calls())
	}
}

// --- Non-provider (programming) error never fails over ---

func TestFailover_NonProviderErrorPropagates(t *testing.T) {
	primary := &scriptedAdapter{tag: "d1", err: perr.New(perr.Internal, "BUG")}
	backup := &scriptedAdapter{tag: "d2"}
	r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, primary, backup)

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if perr.AsError(err).Code() != "BUG" {
		t.Fatalf("non-provider error not propagated: %v", err)
	}
	if backup.calls() != 0 {
		t.Fatalf("failover on a non-provider error: backup=%d", backup.calls())
	}
}

// --- Concurrency / race ---

func TestFailover_Concurrent(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				p := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
				b := &scriptedAdapter{tag: "d2"}
				r, _ := oneModelRouter(t, DefaultFallbackPolicy(), 128_000, p, b)
				resp, err := r.Complete(context.Background(), ec(), anyReq())
				if err != nil || resp.Resolution.Deployment != "d2" {
					t.Errorf("concurrent failover wrong: dep=%q err=%v", resp.Resolution.Deployment, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func asProvErr(err error, out *model.ProviderError) bool {
	pe, ok := err.(model.ProviderError)
	if ok {
		*out = pe
	}
	return ok
}
