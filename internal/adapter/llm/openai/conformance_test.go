package openai

import (
	"testing"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// TestOpenAI_PassesConformanceSuite runs the reusable provider conformance suite
// ([15 §3.13]) against the OpenAI-compatible adapter over a fixture transport —
// WITHOUT modifying the suite ([15 §3.14 locked]). A new adapter becomes
// production-eligible by passing the existing suite; this proves the OpenAI
// adapter does.
func TestOpenAI_PassesConformanceSuite(t *testing.T) {
	tx := &fixtureTransport{
		// A well-formed non-streaming response.
		response: Response{
			Choices:   []Choice{{Content: "hello", FinishReason: "stop"}},
			Usage:     Usage{PromptTokens: intPtr(10), CompletionTokens: intPtr(5)},
			ModelUsed: "wire-model-x",
		},
		// A well-formed stream: content, a correlated tool call, usage, finish.
		streamEvents: []StreamEvent{
			{ContentDelta: "hel"},
			{ContentDelta: "lo"},
			{ToolCallDelta: &ToolCallDelta{ProviderID: "prov_1", Name: "search"}},
			{ToolCallDelta: &ToolCallDelta{ProviderID: "prov_1", ArgsFragment: `{"q":`}},
			{ToolCallDelta: &ToolCallDelta{ProviderID: "prov_1", ArgsFragment: `"x"}`}},
			{Usage: &Usage{PromptTokens: intPtr(10), CompletionTokens: intPtr(5)}},
			{FinishReason: "stop"},
		},
		embed: EmbedResponse{Vectors: [][]float32{{0.1, 0.2}}, Usage: Usage{PromptTokens: intPtr(3)}, ModelUsed: "wire-model-x"},
	}
	adapter := newFixtureAdapter(tx)

	h := conformance.Harness{
		Port:                 adapter,
		Deployment:           "dep_openai_1",
		DeclaredCapabilities: adapter.cfg.Capabilities,
		CompleteRequest: model.CompleteRequest{
			Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
		},
		EC: func() *execctx.ExecutionContext {
			e, _ := execctx.Root(execctx.Config{Tenant: "tnt_conf", Correlation: "c"})
			return e
		},
	}
	conformance.Run(t, h)
}

func intPtr(n int) *int { return &n }
