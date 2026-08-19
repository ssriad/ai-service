package anthropic

import (
	"testing"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// TestAnthropic_PassesConformanceSuite runs the reusable conformance suite ([15
// §3.13]) against the Anthropic-compatible adapter over a fixture transport,
// WITHOUT modifying the suite ([15 §3.14 locked]) — the identical suite the
// OpenAI adapter passes.
func TestAnthropic_PassesConformanceSuite(t *testing.T) {
	tx := &fixtureTransport{
		response: Response{
			Content:    []ContentBlock{{Type: BlockText, Text: "hello"}},
			StopReason: "end_turn",
			Usage:      Usage{InputTokens: intPtr(10), OutputTokens: intPtr(5)},
			ModelUsed:  "wire-model-x",
		},
		// A well-formed stream: text, a correlated tool_use, usage+stop.
		streamEvents: []StreamEvent{
			{TextDelta: "hel"},
			{TextDelta: "lo"},
			{ToolUseStart: &ToolUseStart{ProviderID: "toolu_1", Name: "search", Index: 1}},
			{ToolInputDelta: &ToolInputDelta{Index: 1, PartialJSON: `{"q":`}},
			{ToolInputDelta: &ToolInputDelta{Index: 1, PartialJSON: `"x"}`}},
			{StopReason: "tool_use", Usage: &Usage{InputTokens: intPtr(10), OutputTokens: intPtr(5)}},
		},
	}
	adapter := newFixtureAdapter(tx)

	conformance.Run(t, conformance.Harness{
		Port:                 adapter,
		Deployment:           "dep_anthropic_1",
		DeclaredCapabilities: adapter.cfg.Capabilities,
		CompleteRequest: model.CompleteRequest{
			Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
		},
		EC: func() *execctx.ExecutionContext {
			e, _ := execctx.Root(execctx.Config{Tenant: "tnt_conf", Correlation: "c"})
			return e
		},
	})
}

func intPtr(n int) *int { return &n }
