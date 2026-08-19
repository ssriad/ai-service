// Package openai is the OpenAI-compatible provider adapter (L4, [15], [14
// §3.11]). It translates the canonical model contracts to and from the
// OpenAI-compatible wire shapes and back — it is the ONLY place the
// OpenAI-compatible request/response format appears ([15 §3.14, I1]). No
// provider format crosses its boundary: callers see only internal/domain/model.
//
// Transport is a narrow SEAM (Option A ruling): the adapter owns all
// OpenAI-specific TRANSLATION; the HTTP/SSE WIRE is isolated behind the
// Transport interface, which this increment does NOT implement (no HTTP, no SSE,
// no API keys, no networking, no vendor SDK). A fixture transport drives the
// adapter in tests. The concrete HTTP/SSE transport is a later, separately-
// approved increment.
//
// The adapter reuses internal/adapter/llm/shared for every cross-provider
// mechanic (error mapping, finish/usage normalization, param dropping, tool-call
// correlation, stream assembly) and never duplicates it ([15 §3.4–§3.6]).
package openai

import "context"

// The wire types below are the OpenAI-compatible request/response/stream shapes.
// They are PROVIDER-INTERNAL: unexported-in-spirit (they live only in this
// package and never appear in a canonical model type). They are plain data — the
// adapter builds a Request, the transport carries it, and the adapter reads the
// Response. No JSON tags or encoding live here; serialization is the concrete
// transport's concern, so this increment stays free of wire-format commitments
// beyond the shapes themselves.

// Request is the OpenAI-compatible chat-completion request the adapter compiles
// a canonical model.CompleteRequest into ([15 §3.4]).
type Request struct {
	Model       string
	Messages    []Message
	Tools       []Tool
	Temperature *float64
	TopP        *float64
	MaxTokens   *int
	Stop        []string
	Seed        *int64
	Stream      bool
	// ResponseFormat carries structured-output intent (json_schema / json_object).
	ResponseFormat *ResponseFormat
	// Passthrough holds verbatim provider-specific parameters ([14 §3.14]); the
	// adapter forwards these unchanged and never inspects them.
	Passthrough []byte
}

// Message is an OpenAI-compatible chat message. In the OpenAI shape, system
// instructions are a message with role "system" (contrast Anthropic, [15 §3.11])
// — the adapter compiles the canonical structured System into this.
type Message struct {
	Role       string
	Content    string
	ToolCalls  []ToolCall
	ToolCallID string // set on a tool-result message correlating to a call
	Name       string
}

// Tool is an OpenAI-compatible tool (function) definition.
type Tool struct {
	Name        string
	Description string
	Parameters  []byte // JSON Schema, opaque
}

// ToolCall is an OpenAI-compatible tool call in a response or stream. ID is the
// PROVIDER id; the adapter maps it to a platform id via the shared correlator
// before surfacing ([15 §3.8]).
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// ResponseFormat expresses structured-output mode on the wire.
type ResponseFormat struct {
	Type       string // "json_schema" | "json_object" | "text"
	SchemaName string
	Schema     []byte
}

// Response is the OpenAI-compatible non-streaming chat-completion response.
type Response struct {
	Choices []Choice
	Usage   Usage
	// ModelUsed is the concrete model the provider reports serving.
	ModelUsed string
}

// Choice is one completion choice.
type Choice struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string // OpenAI finish reason token; adapter maps to canonical
}

// Usage is the OpenAI-compatible usage block. Fields are pointers so "absent"
// (provider omitted usage) is distinguishable from a genuine zero — absence
// triggers estimated-usage synthesis ([15 §3.6]).
type Usage struct {
	PromptTokens     *int
	CompletionTokens *int
	CachedTokens     *int
	ReasoningTokens  *int
}

// StreamEvent is one OpenAI-compatible streaming event (an SSE "delta" frame,
// decoded). Exactly one shape is populated per event; the adapter feeds these to
// the shared assembler. The transport decodes the wire into these; this package
// never sees raw bytes on the stream path.
type StreamEvent struct {
	// ContentDelta is a text fragment.
	ContentDelta string
	// ToolCallDelta is a (partial) tool-call fragment: a provider id, and on the
	// first fragment a name, then argument fragments.
	ToolCallDelta *ToolCallDelta
	// Usage is a terminal usage frame (OpenAI reports usage at stream end).
	Usage *Usage
	// FinishReason, when non-empty, marks the terminal frame.
	FinishReason string
}

// ToolCallDelta is a streaming tool-call fragment.
type ToolCallDelta struct {
	ProviderID   string
	Name         string // present on the first fragment for a call
	ArgsFragment string // an arguments fragment, possibly empty
}

// ProviderError is the OpenAI-compatible error the transport surfaces. It is a
// PROVIDER type and never escapes the adapter — the adapter maps it to a
// canonical model.ProviderError ([15 I3]). Code is the provider's error code
// (e.g. an HTTP status or an error "type"); Raw is the original payload,
// preserved for the canonical error ([15 I5]).
type ProviderError struct {
	Code string
	Raw  []byte
}

func (e *ProviderError) Error() string {
	if e == nil {
		return "openai: <nil>"
	}
	// Content-free: only the provider code, never the raw payload (which may hold
	// prompt content, [ADR-0010]). The raw payload travels in the canonical error
	// under prompt-logging policy, not through Error().
	return "openai provider error: " + e.Code
}

// EmbedRequest is the OpenAI-compatible embeddings request. Embeddings are a
// distinct endpoint from chat, so they have their own wire shape rather than
// being smuggled through the chat Request — an honest mapping, not a muddy reuse.
type EmbedRequest struct {
	Model      string
	Inputs     []string
	Dimensions int // 0 = model default
}

// EmbedResponse is the OpenAI-compatible embeddings response: one vector per
// input, in order, plus usage.
type EmbedResponse struct {
	Vectors   [][]float32
	Usage     Usage
	ModelUsed string
}

// Transport is the NARROW wire seam ([Option A ruling]). It isolates HTTP/SSE
// from the adapter: the adapter hands it a compiled provider request and reads a
// provider response or a provider StreamReceiver. It deals ONLY in this package's
// provider-shaped types — no net/http, no canonical model type, no generic
// framework. This increment implements only fixture transports; the concrete
// HTTP/SSE transport is a later increment.
type Transport interface {
	// Do executes a non-streaming chat request against a deployment, returning the
	// provider response. A provider failure is returned as *ProviderError so the
	// adapter maps it; ctx carries the caller's deadline ([15 I8]) — the transport
	// must honor it and must NOT extend it.
	Do(ctx context.Context, deployment string, req Request) (Response, error)

	// Stream executes a streaming chat request, returning a receiver of decoded
	// provider stream events. A failure to establish the stream is a
	// *ProviderError; mid-stream provider errors arrive via the receiver.
	Stream(ctx context.Context, deployment string, req Request) (StreamReceiver, error)

	// Embed executes an embeddings request. Its own wire shape, since embeddings
	// are a distinct provider endpoint from chat.
	Embed(ctx context.Context, deployment string, req EmbedRequest) (EmbedResponse, error)
}

// StreamReceiver yields decoded provider stream events in order until the stream
// ends (ok=false) or a transport error occurs. It is the wire-level counterpart
// to model.StreamReader; the adapter normalizes it into canonical chunks via the
// shared assembler. Close propagates cancellation to the provider ([15 I9]).
type StreamReceiver interface {
	Recv() (event StreamEvent, ok bool, err error)
	Close() error
}
