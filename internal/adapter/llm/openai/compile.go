package openai

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// compileComplete translates a canonical CompleteRequest into the OpenAI-
// compatible wire Request ([15 §3.4]). It is DETERMINISTIC ([15 I12]): no
// timestamps, no randomness, no map iteration — the same canonical input always
// produces the same wire Request. It DROPS unsupported generation parameters via
// the shared helper (never approximating, [15 I16]) and returns the dropped list
// so the caller can log it through obs (this package introduces no warning API).
//
// System instructions compile to a leading role="system" message — the OpenAI
// shape — which is exactly why [14 §3.6] compiles from structured components
// rather than a rendered string ([15 §3.11] contrasts Anthropic).
func (a *Adapter) compileComplete(req model.CompleteRequest, stream bool) (Request, []shared.DroppedParam) {
	params, dropped := shared.DropUnsupportedParams(req.Common.Params, a.cfg.SupportedParams)

	out := Request{
		Model:       a.cfg.WireModel,
		Stream:      stream,
		Temperature: params.Temperature,
		TopP:        params.TopP,
		MaxTokens:   params.MaxOutputTokens,
		Stop:        params.StopSequences,
		Seed:        params.Seed,
	}

	// System instructions first, as a system message.
	if sys := partsToText(req.System); sys != "" {
		out.Messages = append(out.Messages, Message{Role: "system", Content: sys})
	}
	// Conversation messages in order.
	for _, m := range req.Messages {
		out.Messages = append(out.Messages, compileMessage(m))
	}
	// Tools in order.
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, Tool{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Parameters,
		})
	}
	// Structured output contract, if any.
	if req.Output != nil {
		out.ResponseFormat = compileOutput(*req.Output, a.cfg.Capabilities)
	}
	// Passthrough forwarded verbatim ([14 §3.14]).
	if req.Common.Passthrough.Present() {
		out.Passthrough = req.Common.Passthrough.Params
	}
	return out, dropped
}

// compileMessage maps a canonical Message to the OpenAI shape. A message's typed
// parts are compiled: text concatenated, tool calls and results mapped. Media
// parts are dropped here (this deployment shape declares no vision capability);
// a media part on a non-vision deployment is a caller error the gateway prevents
// by capability filtering, not the adapter's to smuggle.
func compileMessage(m model.Message) Message {
	out := Message{Role: string(m.Role), Name: m.Name}
	for _, p := range m.Parts {
		switch p.Kind {
		case model.PartText:
			out.Content += p.Text
		case model.PartToolCall:
			if p.ToolCall != nil {
				out.ToolCalls = append(out.ToolCalls, ToolCall{
					ID:        p.ToolCall.ID,
					Name:      p.ToolCall.Name,
					Arguments: string(p.ToolCall.Arguments),
				})
			}
		case model.PartToolResult:
			if p.ToolResult != nil {
				out.ToolCallID = p.ToolResult.CallID
				out.Content += partsToText(p.ToolResult.Content)
			}
		}
	}
	return out
}

// compileOutput maps a canonical OutputContract to the strongest response-format
// the deployment supports, reported via the mechanism the adapter also returns
// on the response ([14 §3.12]).
func compileOutput(oc model.OutputContract, caps model.CapabilitySet) *ResponseFormat {
	switch shared.StructuredMechanismFor(caps) {
	case model.StructuredNative:
		return &ResponseFormat{Type: "json_schema", SchemaName: oc.Name, Schema: oc.Schema}
	case model.StructuredJSONMode:
		return &ResponseFormat{Type: "json_object"}
	default:
		// Weaker mechanisms are prompt-instructed: no wire response-format; the
		// instruction is carried in the prompt by the caller's stage. The
		// mechanism is still reported so the caller's validation expects it.
		return nil
	}
}

// partsToText concatenates the text of the text parts in a slice, in order.
// Non-text parts are ignored here (they are handled at the message level).
func partsToText(parts []model.ContentPart) string {
	var s string
	for _, p := range parts {
		if p.Kind == model.PartText {
			s += p.Text
		}
	}
	return s
}
