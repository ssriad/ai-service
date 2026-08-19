package gateway

import (
	"context"
	"sync"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// vModel is a model with a configurable capability set and output limit, for
// validating capability + known-metadata checks.
func vModel(caps model.CapabilitySet, maxOutput, ctxWindow int) model.ModelInfo {
	return model.ModelInfo{ID: "m1", Capabilities: caps, MaxOutput: maxOutput, ContextWindow: ctxWindow, Availability: model.AvailabilityGA, Deployments: []model.DeploymentID{"d1"}}
}

func userMsg(text string) model.Message {
	return model.Message{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart(text)}}
}

func assertInvalid(t *testing.T, err error, code string) {
	t.Helper()
	e := perr.AsError(err)
	if e.Code() != code {
		t.Fatalf("code = %q, want %q (err=%v)", e.Code(), code, err)
	}
	if e.Class() != perr.Invalid && e.Class() != perr.FailedPrecondition {
		t.Fatalf("class = %q, want Invalid/FailedPrecondition", e.Class())
	}
}

// --- Messages ---

func TestValidate_NoMessages(t *testing.T) {
	err := validateComplete(model.CompleteRequest{}, vModel(model.NewCapabilitySet(), 0, 1000))
	assertInvalid(t, err, "REQUEST_NO_MESSAGES")
}

func TestValidate_InvalidRole(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.Role("wizard"), Parts: []model.ContentPart{model.TextPart("x")}}}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "MESSAGE_ROLE_INVALID")
}

func TestValidate_AllValidRolesAccepted(t *testing.T) {
	for _, role := range []model.Role{model.RoleSystem, model.RoleUser, model.RoleAssistant, model.RoleTool} {
		parts := []model.ContentPart{model.TextPart("x")}
		if role == model.RoleTool {
			parts = []model.ContentPart{{Kind: model.PartToolResult, ToolResult: &model.ToolResult{CallID: "c1"}}}
		}
		req := model.CompleteRequest{Messages: []model.Message{{Role: role, Parts: parts}}}
		if err := validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)); err != nil {
			t.Fatalf("role %q rejected: %v", role, err)
		}
	}
}

// --- Content parts ---

func TestValidate_PartInvalidKind(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{{Kind: model.PartKind("mystery")}}}}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "PART_KIND_INVALID")
}

func TestValidate_ToolCallPartRequiresName(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleAssistant, Parts: []model.ContentPart{{Kind: model.PartToolCall, ToolCall: &model.ToolCall{ID: "x"}}}}}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "PART_TOOL_CALL_INVALID")
}

func TestValidate_ToolResultRequiresCallID(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleTool, Parts: []model.ContentPart{{Kind: model.PartToolResult, ToolResult: &model.ToolResult{}}}}}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "PART_TOOL_RESULT_NO_CALL_ID")
}

func TestValidate_StructuredPartEmpty(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.RoleAssistant, Parts: []model.ContentPart{{Kind: model.PartStructured}}}}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "PART_STRUCTURED_EMPTY")
}

// --- Media ---

func visionModel() model.ModelInfo {
	return vModel(model.NewCapabilitySet(model.CapVision), 0, 1000)
}

func mediaReq(m *model.MediaContent) model.CompleteRequest {
	return model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{{Kind: model.PartMedia, Media: m}}}}}
}

func TestValidate_MediaMissing(t *testing.T) {
	assertInvalid(t, validateComplete(mediaReq(nil), visionModel()), "PART_MEDIA_MISSING")
}

func TestValidate_MediaKindInvalid(t *testing.T) {
	m := &model.MediaContent{Kind: model.MediaKind("hologram"), MIMEType: "x/y", Data: []byte("d")}
	assertInvalid(t, validateComplete(mediaReq(m), visionModel()), "MEDIA_KIND_INVALID")
}

func TestValidate_MediaSourceNeitherOrBoth(t *testing.T) {
	// Neither.
	m1 := &model.MediaContent{Kind: model.MediaImage, MIMEType: "image/png"}
	assertInvalid(t, validateComplete(mediaReq(m1), visionModel()), "MEDIA_SOURCE_INVALID")
	// Both.
	m2 := &model.MediaContent{Kind: model.MediaImage, MIMEType: "image/png", Data: []byte("d"), URI: "http://x"}
	assertInvalid(t, validateComplete(mediaReq(m2), visionModel()), "MEDIA_SOURCE_INVALID")
}

func TestValidate_MediaMIMERequired(t *testing.T) {
	m := &model.MediaContent{Kind: model.MediaImage, Data: []byte("d")}
	assertInvalid(t, validateComplete(mediaReq(m), visionModel()), "MEDIA_MIME_TYPE_REQUIRED")
}

func TestValidate_MediaValid(t *testing.T) {
	m := &model.MediaContent{Kind: model.MediaImage, MIMEType: "image/png", Data: []byte("d")}
	if err := validateComplete(mediaReq(m), visionModel()); err != nil {
		t.Fatalf("valid media rejected: %v", err)
	}
}

func TestValidate_MediaRequiresVisionCapability(t *testing.T) {
	m := &model.MediaContent{Kind: model.MediaImage, MIMEType: "image/png", Data: []byte("d")}
	// Model without vision.
	err := validateComplete(mediaReq(m), vModel(model.NewCapabilitySet(), 0, 1000))
	assertInvalid(t, err, "CAPABILITY_NOT_SUPPORTED")
}

// --- Tools ---

func toolReq(tools ...model.ToolDefinition) model.CompleteRequest {
	return model.CompleteRequest{Messages: []model.Message{userMsg("x")}, Tools: tools}
}

func TestValidate_ToolsRequireCapability(t *testing.T) {
	err := validateComplete(toolReq(model.ToolDefinition{Name: "search"}), vModel(model.NewCapabilitySet(), 0, 1000))
	assertInvalid(t, err, "CAPABILITY_NOT_SUPPORTED")
}

func TestValidate_ToolNameRequired(t *testing.T) {
	err := validateComplete(toolReq(model.ToolDefinition{Name: ""}), vModel(model.NewCapabilitySet(model.CapToolCalling), 0, 1000))
	assertInvalid(t, err, "TOOL_NAME_REQUIRED")
}

func TestValidate_ToolNameDuplicate(t *testing.T) {
	err := validateComplete(toolReq(model.ToolDefinition{Name: "f"}, model.ToolDefinition{Name: "f"}), vModel(model.NewCapabilitySet(model.CapToolCalling), 0, 1000))
	assertInvalid(t, err, "TOOL_NAME_DUPLICATE")
}

func TestValidate_ToolsValid(t *testing.T) {
	req := toolReq(model.ToolDefinition{Name: "a", Parameters: []byte(`{"type":"object"}`)}, model.ToolDefinition{Name: "b"})
	if err := validateComplete(req, vModel(model.NewCapabilitySet(model.CapToolCalling), 0, 1000)); err != nil {
		t.Fatalf("valid tools rejected: %v", err)
	}
}

// --- Output contract (Complete: optional; GenerateStructured: required) ---

func TestValidate_OutputContractOptionalWhenAbsent(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{userMsg("x")}}
	if err := validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)); err != nil {
		t.Fatalf("absent optional output rejected: %v", err)
	}
}

func TestValidate_OutputSchemaEmpty(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{userMsg("x")}, Output: &model.OutputContract{}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(model.CapStructuredOutput), 0, 1000)), "OUTPUT_SCHEMA_EMPTY")
}

func TestValidate_OutputRequiresCapability(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{userMsg("x")}, Output: &model.OutputContract{Schema: []byte(`{}`)}}
	assertInvalid(t, validateComplete(req, vModel(model.NewCapabilitySet(), 0, 1000)), "STRUCTURED_OUTPUT_NOT_SUPPORTED")
}

func TestValidate_StructuredRequiresOutputContract(t *testing.T) {
	// GenerateStructured with an EMPTY schema is a missing/invalid contract.
	req := model.GenerateStructuredRequest{Messages: []model.Message{userMsg("x")}, Output: model.OutputContract{}}
	assertInvalid(t, validateStructured(req, vModel(model.NewCapabilitySet(model.CapStructuredOutput), 0, 1000)), "OUTPUT_SCHEMA_EMPTY")
}

func TestValidate_StructuredValid(t *testing.T) {
	req := model.GenerateStructuredRequest{Messages: []model.Message{userMsg("x")}, Output: model.OutputContract{Schema: []byte(`{"type":"object"}`)}}
	if err := validateStructured(req, vModel(model.NewCapabilitySet(model.CapStructuredOutput), 0, 1000)); err != nil {
		t.Fatalf("valid structured rejected: %v", err)
	}
}

// --- Parameters ---

func paramReq(p model.GenerationParams) model.CompleteRequest {
	return model.CompleteRequest{Messages: []model.Message{userMsg("x")}, Common: model.Common{Params: p}}
}

func f64(v float64) *float64 { return &v }
func iptr(v int) *int        { return &v }

func TestValidate_TemperatureRange(t *testing.T) {
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{Temperature: f64(-0.1)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_TEMPERATURE_OUT_OF_RANGE")
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{Temperature: f64(2.1)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_TEMPERATURE_OUT_OF_RANGE")
	// Boundaries 0 and 2 are valid.
	for _, v := range []float64{0, 1, 2} {
		if err := validateComplete(paramReq(model.GenerationParams{Temperature: f64(v)}), vModel(model.NewCapabilitySet(), 0, 1000)); err != nil {
			t.Fatalf("temperature %v rejected: %v", v, err)
		}
	}
}

func TestValidate_TopPRange(t *testing.T) {
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{TopP: f64(-0.01)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_TOP_P_OUT_OF_RANGE")
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{TopP: f64(1.01)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_TOP_P_OUT_OF_RANGE")
	for _, v := range []float64{0, 0.5, 1} {
		if err := validateComplete(paramReq(model.GenerationParams{TopP: f64(v)}), vModel(model.NewCapabilitySet(), 0, 1000)); err != nil {
			t.Fatalf("top_p %v rejected: %v", v, err)
		}
	}
}

func TestValidate_MaxOutputTokensNegative(t *testing.T) {
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{MaxOutputTokens: iptr(-1)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_MAX_OUTPUT_TOKENS_NEGATIVE")
}

func TestValidate_MaxOutputTokensExceedsModelLimit(t *testing.T) {
	// Model MaxOutput 100; request 101 -> exceeds. This is KNOWN metadata, not a
	// token estimate.
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{MaxOutputTokens: iptr(101)}), vModel(model.NewCapabilitySet(), 100, 1000)), "PARAM_MAX_OUTPUT_TOKENS_EXCEEDS_MODEL")
	// Exactly at the limit is fine.
	if err := validateComplete(paramReq(model.GenerationParams{MaxOutputTokens: iptr(100)}), vModel(model.NewCapabilitySet(), 100, 1000)); err != nil {
		t.Fatalf("max-output at limit rejected: %v", err)
	}
}

func TestValidate_MaxOutputFallsBackToContextWindow(t *testing.T) {
	// No separate MaxOutput (0) -> the context window is the limit.
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{MaxOutputTokens: iptr(2000)}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_MAX_OUTPUT_TOKENS_EXCEEDS_MODEL")
}

func TestValidate_ReasoningEffortInvalid(t *testing.T) {
	assertInvalid(t, validateComplete(paramReq(model.GenerationParams{ReasoningEffort: model.ReasoningEffort("ultra")}), vModel(model.NewCapabilitySet(), 0, 1000)), "PARAM_REASONING_EFFORT_INVALID")
}

// --- Determinism ---

func TestValidate_Deterministic(t *testing.T) {
	req := model.CompleteRequest{Messages: []model.Message{{Role: model.Role("bad")}}}
	mi := vModel(model.NewCapabilitySet(), 0, 1000)
	first := perr.AsError(validateComplete(req, mi)).Code()
	for i := 0; i < 100; i++ {
		if got := perr.AsError(validateComplete(req, mi)).Code(); got != first {
			t.Fatalf("nondeterministic validation: %q vs %q", got, first)
		}
	}
}

// --- Integration: invalid request never reaches the adapter ---

func TestValidate_InvalidRequestNeverReachesAdapter(t *testing.T) {
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)}}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})

	// Invalid: an out-of-range temperature.
	req := model.CompleteRequest{
		Messages: []model.Message{userMsg("x")},
		Common:   model.Common{Target: model.Target{Requirement: &model.Requirement{}}, Params: model.GenerationParams{Temperature: f64(5)}},
	}
	_, err := r.Complete(context.Background(), ec(), req)
	assertInvalid(t, err, "PARAM_TEMPERATURE_OUT_OF_RANGE")
	if a.completes != 0 {
		t.Fatalf("invalid request reached the adapter: %d dispatches", a.completes)
	}
}

func TestValidate_InvalidStreamNeverReachesAdapter(t *testing.T) {
	a := &recordingAdapter{tag: "d1"}
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapStreaming)}}
	r, _ := buildRouter(t, cat, Registration{Provider: "p1", Adapter: a, Deployments: []model.DeploymentID{"d1"}})

	req := model.CompleteRequest{
		Messages: []model.Message{{Role: model.Role("bad"), Parts: []model.ContentPart{model.TextPart("x")}}},
		Common:   model.Common{Target: model.Target{Requirement: &model.Requirement{}}},
	}
	_, err := r.CompleteStream(context.Background(), ec(), req)
	assertInvalid(t, err, "MESSAGE_ROLE_INVALID")
	if a.streams != 0 {
		t.Fatalf("invalid stream request reached the adapter: %d", a.streams)
	}
}

// --- Observability ---

func TestValidate_EmitsObservability(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)}}
	adr, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{}, Deployments: []model.DeploymentID{"d1"}})
	r, _ := NewRouter(cat, adr, facilities)

	req := model.CompleteRequest{Messages: []model.Message{userMsg("x")}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}, Params: model.GenerationParams{TopP: f64(9)}}}
	_, err := r.Complete(context.Background(), ec(), req)
	assertInvalid(t, err, "PARAM_TOP_P_OUT_OF_RANGE")
	if !rec.has(rec.logs, "gateway.validation_failed") {
		t.Fatalf("no validation log: %v", rec.logs)
	}
	if !rec.has(rec.metrics, "gateway_validation_failed_total") {
		t.Fatalf("no validation metric: %v", rec.metrics)
	}
}

// --- Concurrency ---

func TestValidate_Concurrent(t *testing.T) {
	mi := vModel(model.NewCapabilitySet(model.CapToolCalling), 0, 1000)
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				valid := model.CompleteRequest{Messages: []model.Message{userMsg("x")}}
				if err := validateComplete(valid, mi); err != nil {
					t.Errorf("valid rejected: %v", err)
					return
				}
				invalid := model.CompleteRequest{Messages: []model.Message{{Role: model.Role("x")}}}
				if err := validateComplete(invalid, mi); perr.AsError(err).Code() != "MESSAGE_ROLE_INVALID" {
					t.Errorf("invalid not caught: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
