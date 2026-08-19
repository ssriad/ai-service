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

// fakeCatalog is an in-test ModelCatalog. The app-layer test depends on the
// ModelCatalog PORT, not on the concrete adapter/registry ([03 §9.1]).
type fakeCatalog struct {
	byID    map[model.ModelID]model.ModelInfo
	ordered []model.ModelInfo // stable order for Match
	getErr  error
}

func (c *fakeCatalog) Get(id model.ModelID) (model.ModelInfo, error) {
	if c.getErr != nil {
		return model.ModelInfo{}, c.getErr
	}
	mi, ok := c.byID[id]
	if !ok {
		return model.ModelInfo{}, perr.New(perr.NotFound, "MODEL_NOT_FOUND")
	}
	return mi, nil
}

func (c *fakeCatalog) Match(req model.Requirement) ([]model.ModelInfo, error) {
	var out []model.ModelInfo
	for _, mi := range c.ordered { // stable order
		if mi.Availability != model.AvailabilityRetired && mi.Satisfies(req) {
			out = append(out, mi)
		}
	}
	return out, nil
}

func modelInfo(id model.ModelID, deps []model.DeploymentID, caps ...model.Capability) model.ModelInfo {
	return model.ModelInfo{
		ID:            id,
		Capabilities:  model.NewCapabilitySet(caps...),
		ContextWindow: 128_000,
		Availability:  model.AvailabilityGA,
		Deployments:   deps,
	}
}

func ec() *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c"})
	return e
}

// buildRouter wires a router with a fake catalog + adapter registry.
func buildRouter(t *testing.T, cat *fakeCatalog, regs ...Registration) (*Router, obs.Facilities) {
	t.Helper()
	adapters, err := NewAdapterRegistry(regs...)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRouter(cat, adapters, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return r, obs.NewNoop()
}

// --- Construction validation ---

func TestNewRouter_ValidatesDeps(t *testing.T) {
	adapters, _ := NewAdapterRegistry()
	if _, err := NewRouter(nil, adapters, obs.NewNoop()); perr.AsError(err).Code() != "ROUTER_CATALOG_REQUIRED" {
		t.Fatal("expected catalog-required")
	}
	if _, err := NewRouter(&fakeCatalog{}, nil, obs.NewNoop()); perr.AsError(err).Code() != "ROUTER_ADAPTERS_REQUIRED" {
		t.Fatal("expected adapters-required")
	}
}

// --- Requirement resolution + deterministic selection ---

func TestRoute_RequirementMatchDispatches(t *testing.T) {
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{
		ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)},
	}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})

	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{Capabilities: []model.Capability{model.CapToolCalling}}}}}
	resp, err := r.Complete(context.Background(), ec(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Resolution.Deployment != "d1" || a.completes != 1 {
		t.Fatalf("did not dispatch to d1: %+v completes=%d", resp.Resolution, a.completes)
	}
}

// Stable-order tie-break: with multiple satisfying deployments, the FIRST in the
// model's declared deployment order is selected, deterministically ([ruling A]).
func TestRoute_StableSequenceTieBreak(t *testing.T) {
	a := &recordingAdapter{tag: "route"}
	cat := &fakeCatalog{
		ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d_first", "d_second", "d_third"}, model.CapToolCalling)},
	}
	r, _ := buildRouter(t, cat,
		Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d_first", "d_second", "d_third"}})

	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}}}
	// Repeat: identical input must always select d_first.
	for i := 0; i < 100; i++ {
		resp, err := r.Complete(context.Background(), ec(), req)
		if err != nil {
			t.Fatal(err)
		}
		// The recording adapter reports its own tag, but selection determinism is
		// asserted via the router's chosen deployment through a probe below.
		_ = resp
	}
	// Probe selection directly.
	pl, err := r.route(context.Background(), ec(), model.Target{Requirement: &model.Requirement{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sel := pl.primary()
	if sel.deployment != "d_first" {
		t.Fatalf("tie-break selected %q, want d_first (stable order)", sel.deployment)
	}
	// The full candidate set is preserved internally.
	if len(sel.candidates) != 3 {
		t.Fatalf("candidate set not preserved: %v", sel.candidates)
	}
	// The plan carries all three routable deployments in stable order.
	if len(pl.deployments) != 3 || pl.deployments[0].deployment != "d_first" {
		t.Fatalf("plan deployments = %+v", pl.deployments)
	}
}

// Identical input → identical selection across many runs (determinism).
func TestRoute_DeterministicAcrossModels(t *testing.T) {
	cat := &fakeCatalog{ordered: []model.ModelInfo{
		modelInfo("m_a", []model.DeploymentID{"da"}, model.CapToolCalling),
		modelInfo("m_b", []model.DeploymentID{"db"}, model.CapToolCalling),
	}}
	r, _ := buildRouter(t, cat,
		Registration{Provider: "pa", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"da"}},
		Registration{Provider: "pb", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"db"}})

	firstPlan, _ := r.route(context.Background(), ec(), model.Target{Requirement: &model.Requirement{}}, nil)
	first := firstPlan.primary()
	for i := 0; i < 100; i++ {
		pl, err := r.route(context.Background(), ec(), model.Target{Requirement: &model.Requirement{}}, nil)
		got := pl.primary()
		if err != nil || got.deployment != first.deployment || got.model.ID != first.model.ID {
			t.Fatalf("non-deterministic model selection: %+v vs %+v", got, first)
		}
	}
	// Stable order: m_a comes before m_b, so da is chosen.
	if first.deployment != "da" {
		t.Fatalf("selected %q, want da (first model in stable order)", first.deployment)
	}
}

// --- Explicit model resolution ---

func TestRoute_ExplicitModel(t *testing.T) {
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m_explicit": modelInfo("m_explicit", []model.DeploymentID{"dx"}, model.CapToolCalling),
	}}
	a := &recordingAdapter{tag: "dx"}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"dx"}})

	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Model: "m_explicit"}}}
	resp, err := r.Complete(context.Background(), ec(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Resolution.Deployment != "dx" {
		t.Fatalf("explicit model not dispatched: %+v", resp.Resolution)
	}
}

func TestRoute_ExplicitModelUnknown(t *testing.T) {
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{}}
	r, _ := buildRouter(t, cat)
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Model: "ghost"}}}
	_, err := r.Complete(context.Background(), ec(), req)
	if perr.AsError(err).Class() != perr.NotFound {
		t.Fatalf("unknown model class = %s, want NotFound", perr.AsError(err).Class())
	}
}

func TestRoute_ExplicitModelFailsRequirement(t *testing.T) {
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapStreaming), // no tool calling
	}}
	a := &recordingAdapter{}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})

	// Explicit model + a requirement it does not satisfy (tools imply tool_calling).
	req := model.CompleteRequest{
		Common: model.Common{Target: model.Target{Model: "m1"}},
		Tools:  []model.ToolDefinition{{Name: "search"}},
	}
	_, err := r.Complete(context.Background(), ec(), req)
	assertCode(t, err, "MODEL_DOES_NOT_SATISFY_REQUIREMENT")
}

// --- Capability filtering ---

func TestRoute_CapabilityFilterExcludesNonMatching(t *testing.T) {
	// Only m_tool supports tool calling; a tool request must route there, not m_plain.
	cat := &fakeCatalog{ordered: []model.ModelInfo{
		modelInfo("m_plain", []model.DeploymentID{"d_plain"}, model.CapStreaming),
		modelInfo("m_tool", []model.DeploymentID{"d_tool"}, model.CapStreaming, model.CapToolCalling),
	}}
	r, _ := buildRouter(t, cat,
		Registration{Provider: "pp", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d_plain"}},
		Registration{Provider: "pt", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d_tool"}})

	req := model.CompleteRequest{Tools: []model.ToolDefinition{{Name: "search"}}}
	pl, err := r.route(context.Background(), ec(), req.Common.Target, requiredCapabilities(req))
	if err != nil {
		t.Fatal(err)
	}
	sel := pl.primary()
	if sel.deployment != "d_tool" {
		t.Fatalf("capability filter chose %q, want d_tool", sel.deployment)
	}
}

func TestRoute_NoModelSatisfies(t *testing.T) {
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapStreaming)}}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d1"}})
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{Capabilities: []model.Capability{model.CapBatch}}}}}
	_, err := r.Complete(context.Background(), ec(), req)
	assertCode(t, err, "NO_MODEL_SATISFIES_REQUIREMENT")
}

// --- Missing provider / deployment at dispatch ---

func TestRoute_MatchedDeploymentHasNoAdapter(t *testing.T) {
	// The catalog offers a deployment no provider serves — a config fault.
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"orphan"}, model.CapToolCalling)}}
	r, _ := buildRouter(t, cat) // no registrations
	_, err := r.Complete(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}}})
	if perr.AsError(err).Code() != "DEPLOYMENT_NO_PROVIDER" {
		t.Fatalf("orphan deployment err = %v", err)
	}
}

func TestRoute_FirstOrphanDeploymentFallsToNextWithAdapter(t *testing.T) {
	// A model with two deployments: the first has no adapter, the second does.
	// Deterministic stable order still applies: the first ROUTABLE one is chosen.
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"orphan", "served"}, model.CapToolCalling)}}
	a := &recordingAdapter{tag: "served"}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"served"}})
	pl, err := r.route(context.Background(), ec(), model.Target{Requirement: &model.Requirement{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sel := pl.primary()
	if sel.deployment != "served" {
		t.Fatalf("selected %q, want served (first routable in order)", sel.deployment)
	}
}

// --- Streaming capability enforcement ---

func TestRoute_StreamRequiresStreamingCapability(t *testing.T) {
	// Explicit model without streaming capability: CompleteStream must reject.
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling), // no streaming
	}}
	a := &recordingAdapter{}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	_, err := r.CompleteStream(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Model: "m1"}}})
	assertCode(t, err, "CAPABILITY_NOT_SUPPORTED")
	if a.streams != 0 {
		t.Fatal("must not dispatch when capability missing")
	}
}

func TestRoute_StreamDispatches(t *testing.T) {
	cat := &fakeCatalog{byID: map[model.ModelID]model.ModelInfo{
		"m1": modelInfo("m1", []model.DeploymentID{"d1"}, model.CapStreaming),
	}}
	a := &recordingAdapter{tag: "d1"}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})
	if _, err := r.CompleteStream(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Model: "m1"}}}); err != nil {
		t.Fatal(err)
	}
	if a.streams != 1 {
		t.Fatalf("stream not dispatched: %d", a.streams)
	}
}

// --- Concurrent routing / race safety ---

func TestRoute_ConcurrentRouting(t *testing.T) {
	cat := &fakeCatalog{ordered: []model.ModelInfo{
		modelInfo("m_a", []model.DeploymentID{"da"}, model.CapToolCalling),
		modelInfo("m_b", []model.DeploymentID{"db"}, model.CapToolCalling),
	}}
	r, _ := buildRouter(t, cat,
		Registration{Provider: "pa", Adapter: &recordingAdapter{tag: "da"}, Deployments: []model.DeploymentID{"da"}},
		Registration{Provider: "pb", Adapter: &recordingAdapter{tag: "db"}, Deployments: []model.DeploymentID{"db"}})

	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				resp, err := r.Complete(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}}})
				if err != nil {
					t.Errorf("route: %v", err)
					return
				}
				// Deterministic: always the first model's deployment.
				if resp.Resolution.Deployment != "da" {
					t.Errorf("non-deterministic under concurrency: %q", resp.Resolution.Deployment)
					return
				}
			}
		}()
	}
	wg.Wait()
}
