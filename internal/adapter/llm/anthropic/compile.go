package anthropic

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// compileComplete translates a canonical CompleteRequest into the Anthropic wire
// Request ([15 §3.4]). It is DETERMINISTIC ([15 I12]): no timestamps, randomness,
// or map iteration. It drops unsupported generation parameters via the shared
// helper (never approximating, [15 I16]) and returns the dropped list so the
// caller can log it (this package introduces no warning API).
//
// The defining Anthropic difference: SYSTEM INSTRUCTIONS become a TOP-LEVEL
// System parameter, NOT a message ([15 §3.11]). Tool RESULTS become user-role
// messages carrying a tool_result block, and tool CALLS are assistant tool_use
// blocks — the typed-content-block shape.
func (a *Adapter) compileComplete(req model.CompleteRequest, stream bool) (Request, []shared.DroppedParam) {
	params, dropped := shared.DropUnsupportedParams(req.Common.Params, a.cfg.SupportedParams)

	out := Request{
		Model:         a.cfg.WireModel,
		System:        partsToText(req.System), // separate top-level param
		Stream:        stream,
		Temperature:   params.Temperature,
		TopP:          params.TopP,
		StopSequences: params.StopSequences,
		MaxTokens:     a.maxTokens(params.MaxOutputTokens),
	}

	for _, m := range req.Messages {
		out.Messages = append(out.Messages, compileMessage(m))
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.Parameters,
		})
	}
	if req.Output != nil && shared.StructuredMechanismFor(a.cfg.Capabilities) == model.StructuredToolCall {
		// Anthropic's structured-output path is tool-call-shaped extraction ([15
		// §3.7]): the schema is offered as a tool and the model is directed to use
		// it. Weaker deployments fall to prompt-instructed (no wire change), still
		// reported via the mechanism on the response.
		out.Tools = append(out.Tools, Tool{Name: structuredToolName(req.Output.Name), InputSchema: req.Output.Schema})
		out.ToolChoice = "any"
	}
	if req.Common.Passthrough.Present() {
		out.Passthrough = req.Common.Passthrough.Params
	}
	return out, dropped
}

// maxTokens returns the caller's max output tokens, or the deployment default
// when unset — Anthropic requires max_tokens ([15 §3.11]).
func (a *Adapter) maxTokens(requested *int) int {
	if requested != nil && *requested > 0 {
		return *requested
	}
	return a.cfg.DefaultMaxTokens
}

// compileMessage maps a canonical Message to an Anthropic message with typed
// content blocks. Text parts become text blocks; tool calls become tool_use
// blocks; tool results become tool_result blocks (Anthropic carries tool results
// on a USER-role message, which the orchestrator constructs as a tool-role
// canonical message — the adapter maps role appropriately).
func compileMessage(m model.Message) Message {
	role := string(m.Role)
	if m.Role == model.RoleTool {
		// Anthropic has no "tool" role; a tool result is delivered as a user
		// message carrying a tool_result block.
		role = "user"
	}
	out := Message{Role: role}
	for _, p := range m.Parts {
		switch p.Kind {
		case model.PartText:
			out.Blocks = append(out.Blocks, ContentBlock{Type: BlockText, Text: p.Text})
		case model.PartToolCall:
			if p.ToolCall != nil {
				out.Blocks = append(out.Blocks, ContentBlock{
					Type:         BlockToolUse,
					ToolUseID:    p.ToolCall.ID,
					ToolUseName:  p.ToolCall.Name,
					ToolUseInput: p.ToolCall.Arguments,
				})
			}
		case model.PartToolResult:
			if p.ToolResult != nil {
				out.Blocks = append(out.Blocks, ContentBlock{
					Type:              BlockToolResult,
					ToolResultID:      p.ToolResult.CallID,
					ToolResultContent: partsToText(p.ToolResult.Content),
					ToolResultIsError: p.ToolResult.IsError,
				})
			}
		}
	}
	return out
}

// structuredToolName returns the tool name used for structured extraction,
// defaulting when the contract names none.
func structuredToolName(name string) string {
	if name != "" {
		return name
	}
	return "structured_output"
}

// partsToText concatenates the text of text parts in order.
func partsToText(parts []model.ContentPart) string {
	var s string
	for _, p := range parts {
		if p.Kind == model.PartText {
			s += p.Text
		}
	}
	return s
}
