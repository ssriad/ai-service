package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// sawLog / sawMetric are readable wrappers over the recorder's has().
func (r *recordingFacilities) sawLog(event string) bool   { return r.has(r.logs, event) }
func (r *recordingFacilities) sawMetric(name string) bool { return r.has(r.metrics, name) }

// waitFor polls a condition with a bounded number of attempts. Used where a test
// must observe a state another goroutine establishes: a fixed sleep is either
// slower than necessary or flaky under load, whereas polling is neither.
//
// It counts attempts rather than reading a wall-clock deadline: this package is
// determinism-enforced ([ADR-0000 P9], [25 §9]) — even in tests, go vet's
// vettool runs over _test.go files too — so time.Now() is unavailable here. A
// generous fixed attempt budget at a 1ms poll interval (2s worth) serves the
// same purpose without it.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	const attempts = 2000
	for i := 0; i < attempts; i++ {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not reached within the deadline")
}

// llmAdapter is the subset of behavior the resilience tests vary. Each fake below
// implements ports.LLMPort; the unused operations are inert.
type inertOps struct{}

func (inertOps) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (inertOps) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (inertOps) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (inertOps) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (inertOps) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (inertOps) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (inertOps) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (inertOps) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}
func (inertOps) Operations() []model.Operation { return model.AllOperations() }

// alternatingAdapter fails its first failFirst calls, then alternates
// failure/success (or always succeeds once failFirst is consumed and alternate is
// false). It exists to drive breaker recovery paths, where the outcome must change
// between calls.
type alternatingAdapter struct {
	inertOps
	tag       string
	err       error
	failFirst int // fail exactly this many leading calls; 0 = alternate from the start

	mu sync.Mutex
	n  int
}

func (a *alternatingAdapter) calls() int { a.mu.Lock(); defer a.mu.Unlock(); return a.n }

func (a *alternatingAdapter) outcome() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	if a.failFirst > 0 {
		if a.n <= a.failFirst {
			return a.err
		}
		return nil
	}
	if a.n%2 == 1 { // fail on odd calls, succeed on even
		return a.err
	}
	return nil
}

func (a *alternatingAdapter) Complete(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.CompleteResponse, error) {
	if err := a.outcome(); err != nil {
		return model.CompleteResponse{}, err
	}
	return model.CompleteResponse{Resolution: model.Resolution{Deployment: model.DeploymentID(a.tag)}}, nil
}

func (a *alternatingAdapter) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	if err := a.outcome(); err != nil {
		return nil, err
	}
	return &fakeStream{}, nil
}

// blockingAdapter holds each call inside the provider until released, so a test
// can observe genuine CONCURRENCY: bulkhead slots and half-open probes are only
// meaningfully bounded while calls are actually in flight.
type blockingAdapter struct {
	inertOps
	tag     string
	release chan struct{}

	mu        sync.Mutex
	err       error
	blocking  bool
	n         int
	inflight  int
	maxInFlgt int
}

func (a *blockingAdapter) setErr(err error) { a.mu.Lock(); a.err = err; a.mu.Unlock() }
func (a *blockingAdapter) block(b bool)     { a.mu.Lock(); a.blocking = b; a.mu.Unlock() }
func (a *blockingAdapter) calls() int       { a.mu.Lock(); defer a.mu.Unlock(); return a.n }
func (a *blockingAdapter) inFlight() int    { a.mu.Lock(); defer a.mu.Unlock(); return a.inflight }

// maxObserved is the high-water mark of concurrent in-flight calls — the value a
// bulkhead's MaxConcurrent must bound.
func (a *blockingAdapter) maxObserved() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.maxInFlgt
}

func (a *blockingAdapter) enter() (error, bool) {
	a.mu.Lock()
	a.n++
	a.inflight++
	if a.inflight > a.maxInFlgt {
		a.maxInFlgt = a.inflight
	}
	err, blocking := a.err, a.blocking
	a.mu.Unlock()
	return err, blocking
}

func (a *blockingAdapter) exit() {
	a.mu.Lock()
	a.inflight--
	a.mu.Unlock()
}

func (a *blockingAdapter) Complete(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.CompleteResponse, error) {
	err, blocking := a.enter()
	defer a.exit()
	if blocking {
		<-a.release
	}
	if err != nil {
		return model.CompleteResponse{}, err
	}
	return model.CompleteResponse{Resolution: model.Resolution{Deployment: model.DeploymentID(a.tag)}}, nil
}

func (a *blockingAdapter) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	err, blocking := a.enter()
	defer a.exit()
	if blocking {
		<-a.release
	}
	if err != nil {
		return nil, err
	}
	return &fakeStream{}, nil
}

// fakeStream is an immediately-exhausted reader. Enough to exercise the pooled
// reader's release-on-exhaustion and release-on-Close paths.
type fakeStream struct {
	mu     sync.Mutex
	closed bool
	chunks int
}

func (s *fakeStream) Recv() (model.StreamChunk, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.chunks > 0 {
		s.chunks--
		return model.StreamChunk{Kind: model.ChunkContentDelta}, true, nil
	}
	return model.StreamChunk{}, false, nil
}

func (s *fakeStream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *fakeStream) isClosed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }

// namedPort is an adapter together with the deployment it serves.
type namedPort struct {
	deployment model.DeploymentID
	port       ports.LLMPort
}

// routerForPorts builds a single-model router over arbitrary LLMPort fakes, in the
// given deployment order, with explicit fallback and resilience policies.
func routerForPorts(t *testing.T, res ResiliencePolicy, fp FallbackPolicy, plist ...namedPort) (*Router, *recordingFacilities) {
	t.Helper()
	deps := make([]model.DeploymentID, len(plist))
	regs := make([]Registration, len(plist))
	for i, p := range plist {
		deps[i] = p.deployment
		regs[i] = Registration{
			Provider:    model.ProviderID("p_" + string(p.deployment)),
			Adapter:     p.port,
			Deployments: []model.DeploymentID{p.deployment},
		}
	}
	mi := model.ModelInfo{
		ID:            "m1",
		Capabilities:  model.NewCapabilitySet(model.CapStreaming, model.CapToolCalling),
		ContextWindow: 128_000,
		Availability:  model.AvailabilityGA,
		Deployments:   deps,
	}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}, byID: map[model.ModelID]model.ModelInfo{"m1": mi}}
	adr, err := NewAdapterRegistry(regs...)
	if err != nil {
		t.Fatal(err)
	}
	rec, facilities := newRecordingFacilities()
	r, err := NewRouterWithResilience(cat, adr, fp, nil, res, facilities)
	if err != nil {
		t.Fatal(err)
	}
	return r, rec
}

// routerForAdapter is the common single-deployment case, fallback off.
func routerForAdapter(t *testing.T, res ResiliencePolicy, port ports.LLMPort) *Router {
	t.Helper()
	r, _ := routerForPorts(t, res, FallbackPolicy{}, namedPort{"d1", port})
	return r
}
