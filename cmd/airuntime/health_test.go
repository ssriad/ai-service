package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func overallStatus(t *testing.T, hs *health.Server) healthpb.HealthCheckResponse_ServingStatus {
	t.Helper()
	resp, err := hs.Check(context.Background(), &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("health check: %v", err)
	}
	return resp.Status
}

func ok(context.Context) error { return nil }
func fail(context.Context) error {
	return errors.New("dependency unreachable")
}

// waitFor polls a condition with a bounded number of attempts, for observing a
// state a background goroutine (runLoop) establishes asynchronously.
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

// --- Required vs optional ([01 §5]: Postgres fails closed, Redis degrades) ---

func TestChecker_NoDependenciesConfigured_Serving(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second)
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING (nothing required is configured)", got)
	}
}

func TestChecker_RequiredDependencyDown_NotServing(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second, dependency{name: "store", required: true, check: fail})
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("status = %v, want NOT_SERVING — a required dependency failed ([01 §5] fail closed)", got)
	}
}

func TestChecker_RequiredDependencyUp_Serving(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second, dependency{name: "store", required: true, check: ok})
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", got)
	}
}

// The core [01 §5] distinction: an OPTIONAL dependency failing (Redis, one
// provider) must NOT withdraw the whole deployment — it degrades, it does not
// fail closed. If it did, losing Redis (an accelerator, [ADR-0042]) would take
// the entire platform out of rotation for a correctness-neutral cache miss.
func TestChecker_OptionalDependencyDown_StillServing(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second,
		dependency{name: "store", required: true, check: ok},
		dependency{name: "redis", required: false, check: fail},
	)
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING — an optional dependency must degrade, not withdraw ([01 §5])", got)
	}
}

func TestChecker_MultipleRequired_AnyFailureIsNotServing(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second,
		dependency{name: "a", required: true, check: ok},
		dependency{name: "b", required: true, check: fail},
		dependency{name: "c", required: true, check: ok},
	)
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("status = %v, want NOT_SERVING — one required failure must fail the whole aggregate", got)
	}
}

// --- Per-check isolation: a hung dependency must not hang the others ---

func TestChecker_SlowDependencyDoesNotBlockOthers(t *testing.T) {
	hs := health.NewServer()
	hang := func(ctx context.Context) error {
		<-ctx.Done() // only returns when the per-check timeout fires
		return ctx.Err()
	}
	c := newChecker(hs, 20*time.Millisecond,
		dependency{name: "slow", required: false, check: hang},
		dependency{name: "fast", required: true, check: ok},
	)

	done := make(chan struct{})
	go func() {
		c.runOnce(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runOnce did not return — a hung dependency blocked the whole probe")
	}
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING — the required dependency was fine, only the optional one hung", got)
	}
}

// --- Recovery: readiness must reflect the LATEST probe, not stick to NOT_SERVING ---

func TestChecker_RecoversAfterDependencyReturns(t *testing.T) {
	hs := health.NewServer()
	failing := true
	flaky := func(context.Context) error {
		if failing {
			return errors.New("down")
		}
		return nil
	}
	c := newChecker(hs, time.Second, dependency{name: "store", required: true, check: flaky})

	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("status = %v, want NOT_SERVING before recovery", got)
	}

	failing = false
	c.runOnce(context.Background())
	if got := overallStatus(t, hs); got != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING after the dependency recovered", got)
	}
}

// --- runLoop probes immediately, not only after the first interval ---

func TestChecker_RunLoopProbesImmediately(t *testing.T) {
	hs := health.NewServer()
	c := newChecker(hs, time.Second, dependency{name: "store", required: true, check: ok})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.runLoop(ctx, time.Hour) // an interval far longer than this test's budget

	waitFor(t, func() bool { return overallStatus(t, hs) == healthpb.HealthCheckResponse_SERVING })
}

// --- Provider deployment health feeds readiness as an OPTIONAL dependency ---

// fakeHealthAdapter implements only the ports.LLMPort methods this test
// exercises; the rest are unreachable through providerDeploymentHealth, which
// calls only Health.
type fakeHealthAdapter struct {
	h   model.Health
	err error
}

func (a fakeHealthAdapter) Complete(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.CompleteResponse, error) {
	return model.CompleteResponse{}, nil
}
func (a fakeHealthAdapter) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	return nil, nil
}
func (a fakeHealthAdapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (a fakeHealthAdapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (a fakeHealthAdapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (a fakeHealthAdapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (a fakeHealthAdapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (a fakeHealthAdapter) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (a fakeHealthAdapter) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (a fakeHealthAdapter) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return a.h, a.err
}
func (a fakeHealthAdapter) Operations() []model.Operation { return model.AllOperations() }

func TestProviderDeploymentHealth_UnroutableIsAFailure(t *testing.T) {
	dep := providerDeploymentHealth("provider_x", fakeHealthAdapter{h: model.Health{Live: true, Ready: false, Detail: "verification_failed"}}, "d1")
	if err := dep.check(context.Background()); err == nil {
		t.Fatal("an unroutable (Live but not Ready) deployment reported healthy")
	}
	if dep.required {
		t.Fatal("a provider deployment must be OPTIONAL — one provider down must not withdraw the whole platform")
	}
}

func TestProviderDeploymentHealth_RoutableIsHealthy(t *testing.T) {
	dep := providerDeploymentHealth("provider_x", fakeHealthAdapter{h: model.Health{Live: true, Ready: true}}, "d1")
	if err := dep.check(context.Background()); err != nil {
		t.Fatalf("a routable deployment reported unhealthy: %v", err)
	}
}

func TestProviderDeploymentHealth_AdapterErrorPropagates(t *testing.T) {
	dep := providerDeploymentHealth("provider_x", fakeHealthAdapter{err: errors.New("transport down")}, "d1")
	if err := dep.check(context.Background()); err == nil {
		t.Fatal("an adapter Health() error was swallowed")
	}
}
