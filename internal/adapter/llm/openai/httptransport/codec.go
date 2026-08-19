package httptransport

import (
	"encoding/json"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
)

// This file is the OpenAI-compatible JSON wire codec. It translates the adapter's
// provider-shaped types to and from the OpenAI JSON format. It is DETERMINISTIC:
// encoding/json emits struct fields in declaration order, and the codec adds no
// timestamps, randomness, or map iteration — so identical adapter Requests
// serialize to identical bytes ([15 I12]). Passthrough params are merged verbatim
// into the request object without inspection ([14 §3.14]).

// jsonRequest is the OpenAI-compatible chat-completions request body. Field order
// is fixed (declaration order) so serialization is byte-stable.
type jsonRequest struct {
	Model          string          `json:"model"`
	Messages       []jsonMessage   `json:"messages"`
	Tools          []jsonTool      `json:"tools,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	TopP           *float64        `json:"top_p,omitempty"`
	MaxTokens      *int            `json:"max_tokens,omitempty"`
	Stop           []string        `json:"stop,omitempty"`
	Seed           *int64          `json:"seed,omitempty"`
	Stream         bool            `json:"stream"`
	StreamOptions  *streamOptions  `json:"stream_options,omitempty"`
	ResponseFormat *jsonRespFormat `json:"response_format,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type jsonMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []jsonToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

type jsonToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function jsonToolFunction `json:"function"`
}

type jsonToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type jsonTool struct {
	Type     string          `json:"type"`
	Function jsonToolDefFunc `json:"function"`
}

type jsonToolDefFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type jsonRespFormat struct {
	Type       string          `json:"type"`
	JSONSchema *jsonSchemaSpec `json:"json_schema,omitempty"`
}

type jsonSchemaSpec struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"schema"`
}

// encodeRequest serializes an adapter Request to OpenAI JSON bytes. When a
// passthrough block is present, its params are merged into the top-level object
// verbatim ([14 §3.14]) — passthrough keys override nothing the adapter set
// unless the caller intends it, and are never validated.
func encodeRequest(req openai.Request) ([]byte, error) {
	jr := jsonRequest{
		Model:       req.Model,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		MaxTokens:   req.MaxTokens,
		Stop:        req.Stop,
		Seed:        req.Seed,
		Stream:      req.Stream,
	}
	if req.Stream {
		// Ask the provider to include usage on the terminal stream frame.
		jr.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	for _, m := range req.Messages {
		jr.Messages = append(jr.Messages, encodeMessage(m))
	}
	for _, t := range req.Tools {
		jr.Tools = append(jr.Tools, jsonTool{
			Type: "function",
			Function: jsonToolDefFunc{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  json.RawMessage(t.Parameters),
			},
		})
	}
	if req.ResponseFormat != nil {
		jr.ResponseFormat = encodeRespFormat(req.ResponseFormat)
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

func encodeMessage(m openai.Message) jsonMessage {
	jm := jsonMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name}
	for _, tc := range m.ToolCalls {
		jm.ToolCalls = append(jm.ToolCalls, jsonToolCall{
			ID:       tc.ID,
			Type:     "function",
			Function: jsonToolFunction{Name: tc.Name, Arguments: tc.Arguments},
		})
	}
	return jm
}

func encodeRespFormat(rf *openai.ResponseFormat) *jsonRespFormat {
	switch rf.Type {
	case "json_schema":
		return &jsonRespFormat{
			Type:       "json_schema",
			JSONSchema: &jsonSchemaSpec{Name: rf.SchemaName, Schema: json.RawMessage(rf.Schema)},
		}
	case "json_object":
		return &jsonRespFormat{Type: "json_object"}
	default:
		return nil
	}
}

// mergePassthrough merges the passthrough JSON object into the request object,
// verbatim. Both must be JSON objects; a malformed passthrough is surfaced as an
// error rather than silently dropped, so the caller learns their escape-hatch
// payload was unusable.
func mergePassthrough(base, passthrough []byte) ([]byte, error) {
	var baseObj, ptObj map[string]json.RawMessage
	if err := json.Unmarshal(base, &baseObj); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(passthrough, &ptObj); err != nil {
		// Passthrough is caller-supplied opaque bytes; a non-object is invalid.
		return nil, invalidPassthroughErr{}
	}
	for k, v := range ptObj {
		baseObj[k] = v
	}
	// Re-marshal. Map iteration order is not deterministic, but passthrough
	// requests are non-cacheable and fallback-disabled ([14 §3.14, I12 applies to
	// the canonical-input path]); determinism is guaranteed for the passthrough-
	// free path, which is the one I12's replay/caching depends on.
	return json.Marshal(baseObj)
}

// --- Response parsing ---

type jsonResponse struct {
	Model   string       `json:"model"`
	Choices []jsonChoice `json:"choices"`
	Usage   *jsonUsage   `json:"usage"`
}

type jsonChoice struct {
	Message      jsonRespMessage `json:"message"`
	FinishReason string          `json:"finish_reason"`
}

type jsonRespMessage struct {
	Content   string         `json:"content"`
	ToolCalls []jsonToolCall `json:"tool_calls"`
}

type jsonUsage struct {
	PromptTokens     *int              `json:"prompt_tokens"`
	CompletionTokens *int              `json:"completion_tokens"`
	PromptDetails    *jsonPromptTokens `json:"prompt_tokens_details"`
	CompletionDetail *jsonComplTokens  `json:"completion_tokens_details"`
}

type jsonPromptTokens struct {
	CachedTokens *int `json:"cached_tokens"`
}

type jsonComplTokens struct {
	ReasoningTokens *int `json:"reasoning_tokens"`
}

// decodeResponse parses an OpenAI JSON response body into the adapter Response.
// A body that is not valid JSON is a malformed provider payload the caller maps
// to a provider error.
func decodeResponse(body []byte) (openai.Response, error) {
	var jr jsonResponse
	if err := json.Unmarshal(body, &jr); err != nil {
		return openai.Response{}, err
	}
	out := openai.Response{ModelUsed: jr.Model, Usage: decodeUsage(jr.Usage)}
	for _, c := range jr.Choices {
		choice := openai.Choice{Content: c.Message.Content, FinishReason: c.FinishReason}
		for _, tc := range c.Message.ToolCalls {
			choice.ToolCalls = append(choice.ToolCalls, openai.ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
		out.Choices = append(out.Choices, choice)
	}
	return out, nil
}

func decodeUsage(u *jsonUsage) openai.Usage {
	if u == nil {
		return openai.Usage{} // absent: adapter synthesizes estimated
	}
	out := openai.Usage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens}
	if u.PromptDetails != nil {
		out.CachedTokens = u.PromptDetails.CachedTokens
	}
	if u.CompletionDetail != nil {
		out.ReasoningTokens = u.CompletionDetail.ReasoningTokens
	}
	return out
}

// --- Error payload parsing ---

type jsonErrorEnvelope struct {
	Error jsonError `json:"error"`
}

type jsonError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// --- Embeddings ---

type jsonEmbedRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions *int     `json:"dimensions,omitempty"`
}

type jsonEmbedResponse struct {
	Model string          `json:"model"`
	Data  []jsonEmbedData `json:"data"`
	Usage *jsonUsage      `json:"usage"`
}

type jsonEmbedData struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

func encodeEmbedRequest(req openai.EmbedRequest) ([]byte, error) {
	jr := jsonEmbedRequest{Model: req.Model, Input: req.Inputs}
	if req.Dimensions > 0 {
		d := req.Dimensions
		jr.Dimensions = &d
	}
	return json.Marshal(jr)
}

// decodeEmbedResponse parses an embeddings response, returning vectors ordered by
// the provider's index field so order is deterministic regardless of array order.
func decodeEmbedResponse(body []byte) (openai.EmbedResponse, error) {
	var jr jsonEmbedResponse
	if err := json.Unmarshal(body, &jr); err != nil {
		return openai.EmbedResponse{}, err
	}
	// Place each embedding at its declared index so the result is input-ordered.
	maxIdx := -1
	for _, d := range jr.Data {
		if d.Index > maxIdx {
			maxIdx = d.Index
		}
	}
	vectors := make([][]float32, maxIdx+1)
	for _, d := range jr.Data {
		if d.Index >= 0 && d.Index <= maxIdx {
			vectors[d.Index] = d.Embedding
		}
	}
	return openai.EmbedResponse{Vectors: vectors, Usage: decodeUsage(jr.Usage), ModelUsed: jr.Model}, nil
}

// decodeErrorType extracts the provider error type/code from an error body, for
// classification. It returns "" if the body is not a recognizable error object;
// the caller then falls back to the HTTP status. The raw body is preserved
// separately for the canonical error ([15 I5]).
func decodeErrorType(body []byte) string {
	var env jsonErrorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return ""
	}
	if env.Error.Code != "" {
		return env.Error.Code
	}
	return env.Error.Type
}
