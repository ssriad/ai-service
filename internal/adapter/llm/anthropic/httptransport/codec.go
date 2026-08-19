package httptransport

import (
	"encoding/json"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
)

// This file is the Anthropic-compatible JSON wire codec. It translates the
// adapter's provider-shaped types to and from Anthropic JSON. It is
// DETERMINISTIC: encoding/json emits struct fields in declaration order, no
// timestamps/randomness/map-iteration ([15 I12]). Passthrough params merge
// verbatim ([14 §3.14]).

type jsonRequest struct {
	Model         string          `json:"model"`
	System        string          `json:"system,omitempty"`
	Messages      []jsonMessage   `json:"messages"`
	Tools         []jsonTool      `json:"tools,omitempty"`
	ToolChoice    *jsonToolChoice `json:"tool_choice,omitempty"`
	MaxTokens     int             `json:"max_tokens"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Stream        bool            `json:"stream"`
}

type jsonMessage struct {
	Role    string      `json:"role"`
	Content []jsonBlock `json:"content"`
}

// jsonBlock is a content block. Fields are populated per Type; omitempty keeps
// each block minimal and shape-correct for Anthropic.
type jsonBlock struct {
	Type string `json:"type"`
	// text block
	Text string `json:"text,omitempty"`
	// tool_use block
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result block
	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   string `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
}

type jsonTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

type jsonToolChoice struct {
	Type string `json:"type"` // "auto" | "any" | "tool"
}

// encodeRequest serializes an adapter Request to Anthropic JSON. Passthrough is
// merged verbatim into the top-level object when present.
func encodeRequest(req anthropic.Request) ([]byte, error) {
	jr := jsonRequest{
		Model:         req.Model,
		System:        req.System,
		MaxTokens:     req.MaxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: req.StopSequences,
		Stream:        req.Stream,
	}
	for _, m := range req.Messages {
		jr.Messages = append(jr.Messages, encodeMessage(m))
	}
	for _, t := range req.Tools {
		jr.Tools = append(jr.Tools, jsonTool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: json.RawMessage(t.InputSchema),
		})
	}
	if req.ToolChoice != "" {
		jr.ToolChoice = &jsonToolChoice{Type: req.ToolChoice}
	}

	body, err := json.Marshal(jr)
	if err != nil {
		return nil, err
	}
	if len(req.Passthrough) > 0 {
		return mergePassthrough(body, req.Passthrough)
	}
	return body, nil
}

func encodeMessage(m anthropic.Message) jsonMessage {
	jm := jsonMessage{Role: m.Role}
	for _, b := range m.Blocks {
		switch b.Type {
		case anthropic.BlockText:
			jm.Content = append(jm.Content, jsonBlock{Type: "text", Text: b.Text})
		case anthropic.BlockToolUse:
			jm.Content = append(jm.Content, jsonBlock{
				Type: "tool_use", ID: b.ToolUseID, Name: b.ToolUseName,
				Input: json.RawMessage(nonEmptyJSON(b.ToolUseInput)),
			})
		case anthropic.BlockToolResult:
			jm.Content = append(jm.Content, jsonBlock{
				Type: "tool_result", ToolUseID: b.ToolResultID,
				Content: b.ToolResultContent, IsError: b.ToolResultIsError,
			})
		}
	}
	return jm
}

// nonEmptyJSON returns valid JSON for a tool_use input, defaulting to "{}" when
// the adapter provided no bytes (an empty input must still be a JSON object).
func nonEmptyJSON(b []byte) []byte {
	if len(b) == 0 {
		return []byte("{}")
	}
	return b
}

func mergePassthrough(base, passthrough []byte) ([]byte, error) {
	var baseObj, ptObj map[string]json.RawMessage
	if err := json.Unmarshal(base, &baseObj); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(passthrough, &ptObj); err != nil {
		return nil, invalidPassthroughErr{}
	}
	for k, v := range ptObj {
		baseObj[k] = v
	}
	return json.Marshal(baseObj)
}

// --- Response parsing ---

type jsonResponse struct {
	Model      string          `json:"model"`
	Content    []jsonRespBlock `json:"content"`
	StopReason string          `json:"stop_reason"`
	Usage      *jsonUsage      `json:"usage"`
}

type jsonRespBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type jsonUsage struct {
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
}

func decodeResponse(body []byte) (anthropic.Response, error) {
	var jr jsonResponse
	if err := json.Unmarshal(body, &jr); err != nil {
		return anthropic.Response{}, err
	}
	out := anthropic.Response{ModelUsed: jr.Model, StopReason: jr.StopReason, Usage: decodeUsage(jr.Usage)}
	for _, b := range jr.Content {
		switch b.Type {
		case "text":
			out.Content = append(out.Content, anthropic.ContentBlock{Type: anthropic.BlockText, Text: b.Text})
		case "tool_use":
			out.Content = append(out.Content, anthropic.ContentBlock{
				Type: anthropic.BlockToolUse, ToolUseID: b.ID, ToolUseName: b.Name, ToolUseInput: b.Input,
			})
		}
	}
	return out, nil
}

func decodeUsage(u *jsonUsage) anthropic.Usage {
	if u == nil {
		return anthropic.Usage{}
	}
	return anthropic.Usage{
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		CacheReadTokens:     u.CacheReadInputTokens,
		CacheCreationTokens: u.CacheCreationInputTokens,
	}
}

// --- Error payload parsing ---

type jsonErrorEnvelope struct {
	Error jsonError `json:"error"`
}

type jsonError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// decodeErrorType extracts the Anthropic error type for classification; "" when
// unrecognized (the caller falls back to HTTP status). The raw body is preserved
// separately ([15 I5]).
func decodeErrorType(body []byte) string {
	var env jsonErrorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return ""
	}
	return env.Error.Type
}
