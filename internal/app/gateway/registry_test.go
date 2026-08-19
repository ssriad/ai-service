package gateway

import (
	"context"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// recordingAdapter is a minimal non-provider ports.LLMPort recording the calls it
// receives. It names no provider — a test double over the canonical types.
type recordingAdapter struct {
	mu        sync.Mutex
	completes int
	streams   int
	tag       string // identifies which adapter was dispatched
}

func (a *recordingAdapter) Complete(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.CompleteResponse, error) {
	a.mu.Lock()
	a.completes++
	a.mu.Unlock()
	return model.CompleteResponse{Resolution: model.Resolution{Deployment: model.DeploymentID(a.tag)}}, nil
}
func (a *recordingAdapter) CompleteStream(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.StreamReader, error) {
	a.mu.Lock()
	a.streams++
	a.mu.Unlock()
	return nil, nil
}
func (a *recordingAdapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (a *recordingAdapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (a *recordingAdapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (a *recordingAdapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (a *recordingAdapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (a *recordingAdapter) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (a *recordingAdapter) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (a *recordingAdapter) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}
func (a *recordingAdapter) Operations() []model.Operation { return model.AllOperations() }

// --- AdapterRegistry validation ---

func TestAdapterRegistry_Valid(t *testing.T) {
	r, err := NewAdapterRegistry(
		Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d1", "d2"}},
		Registration{Provider: "p2", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d3"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := r.ProviderFor("d2"); p != "p1" {
		t.Fatalf("d2 provider = %q, want p1", p)
	}
	if !r.Serves("d3") || r.Serves("nope") {
		t.Fatal("Serves wrong")
	}
}

func TestAdapterRegistry_RejectsEmptyProvider(t *testing.T) {
	_, err := NewAdapterRegistry(Registration{Adapter: &recordingAdapter{}})
	assertCode(t, err, "ADAPTER_PROVIDER_ID_REQUIRED")
}

func TestAdapterRegistry_RejectsNilAdapter(t *testing.T) {
	_, err := NewAdapterRegistry(Registration{Provider: "p1", Adapter: nil})
	assertCode(t, err, "ADAPTER_NIL")
}

func TestAdapterRegistry_RejectsDuplicateProvider(t *testing.T) {
	_, err := NewAdapterRegistry(
		Registration{Provider: "p1", Adapter: &recordingAdapter{}},
		Registration{Provider: "p1", Adapter: &recordingAdapter{}},
	)
	assertCode(t, err, "ADAPTER_PROVIDER_DUPLICATE")
}

func TestAdapterRegistry_RejectsEmptyDeployment(t *testing.T) {
	_, err := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{""}})
	assertCode(t, err, "ADAPTER_DEPLOYMENT_ID_EMPTY")
}

func TestAdapterRegistry_RejectsDeploymentConflict(t *testing.T) {
	_, err := NewAdapterRegistry(
		Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"shared"}},
		Registration{Provider: "p2", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"shared"}},
	)
	assertCode(t, err, "ADAPTER_DEPLOYMENT_CONFLICT")
}

func TestAdapterRegistry_MissingProviderAndDeployment(t *testing.T) {
	r, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d1"}})
	if _, err := r.Adapter("nope"); perr.AsError(err).Code() != "PROVIDER_NOT_REGISTERED" {
		t.Fatalf("missing provider: %v", err)
	}
	if _, err := r.ProviderFor("nope"); perr.AsError(err).Code() != "DEPLOYMENT_NO_PROVIDER" {
		t.Fatalf("missing deployment: %v", err)
	}
	if _, err := r.AdapterForDeployment("nope"); perr.AsError(err).Code() != "DEPLOYMENT_NO_PROVIDER" {
		t.Fatalf("missing deployment adapter: %v", err)
	}
}

// The registry is immutable after construction: mutating a caller's registration
// slice afterward cannot change it.
func TestAdapterRegistry_Immutable(t *testing.T) {
	deps := []model.DeploymentID{"d1"}
	regs := []Registration{{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: deps}}
	r, _ := NewAdapterRegistry(regs...)
	// Mutate caller state.
	deps[0] = "hacked"
	regs[0].Provider = "hacked"
	if p, err := r.ProviderFor("d1"); err != nil || p != "p1" {
		t.Fatalf("registry mutated via caller state: p=%q err=%v", p, err)
	}
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || perr.AsError(err).Code() != code {
		t.Fatalf("got %v, want code %s", err, code)
	}
}
