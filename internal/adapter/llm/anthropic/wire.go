// Package anthropic is the Anthropic-compatible provider adapter (L4, [15], [14
// §3.11]). It translates the canonical model contracts to and from the Anthropic
// wire shapes — it is the ONLY place the Anthropic format appears ([15 §3.14,
// I1]). No provider format crosses its boundary: callers see only
// internal/domain/model.
//
// Anthropic's shape differs from OpenAI's in ways [14 §3.6] exists to absorb:
// SYSTEM INSTRUCTIONS ARE A SEPARATE TOP-LEVEL PARAMETER, not a message role
// ([15 §3.11]) — the clearest justification for compiling from structured
// components rather than a rendered string. Content is TYPED BLOCKS (text,
// tool_use, tool_result), and tool results are user-role messages carrying a
// tool_result block.
//
// Transport is a narrow SEAM (mirroring the OpenAI adapter): the adapter owns all
// Anthropic-specific TRANSLATION; the HTTP/SSE WIRE is isolated behind the
// Transport interface, implemented only in the httptransport sub-package. This
// package imports NO net/http and NO vendor SDK. It reuses
// internal/adapter/llm/shared for every cross-provider mechanic.
package anthropic

import "context"

// The wire types below are the Anthropic request/response/stream shapes. They are
// PROVIDER-INTERNAL: they live only in this package and never appear in a
// canonical model type. They are plain data; JSON serialization is the concrete
// transport's concern.

// Request is the Anthropic-compatible messages request the adapter compiles a
// canonical model.CompleteRequest into ([15 §3.4]).
type Request struct {
	Model string
	// System is a SEPARATE top-level parameter ([15 §3.11]) — never a message.
	System string
	// Messages are user/assistant turns; each carries typed content blocks.
	Messages    []Message
	Tools       []Tool
	MaxTokens   int // Anthropic REQUIRES max_tokens; the adapter supplies a default when unset
	Temperature *float64
	TopP        *float64
	StopSequences []string
	Stream      bool
	// ToolChoice expresses forced/auto tool use where supported.
	ToolChoice string
	// Passthrough holds verbatim provider-specific parameters ([14 §3.14]).
	Passthrough []byte
}

// Message is an Anthropic message: a role and typed content blocks.
type Message struct {
	Role   string // "user" | "assistant"
	Blocks []ContentBlock
}

// BlockType discriminates a ContentBlock.
type BlockType string

const (
	BlockText       BlockType = "text"
	BlockToolUse    BlockType = "tool_use"    // assistant emits a tool call
	BlockToolResult BlockType = "tool_result" // user feeds a tool result back
)

// ContentBlock is one typed Anthropic content block. Exactly one shape is
// populated per Type.
type ContentBlock struct {
	Type BlockType
	// Text for BlockText.
	Text string
	// ToolUse fields for BlockToolUse: a provider id, a name, and JSON input.
	ToolUseID    string
	ToolUseName  string
	ToolUseInput []byte
	// ToolResult fields for BlockToolResult: the id it responds to and content.
	ToolResultID      string
	ToolResultContent string
	ToolResultIsError bool
}

// Tool is an Anthropic tool definition: name, description, and an input_schema.
type Tool struct {
	Name        string
	Description string
	InputSchema []byte // JSON Schema, opaque
}

// Response is the Anthropic-compatible non-streaming messages response.
type Response struct {
	Content    []ContentBlock
	StopReason string // Anthropic stop reason; adapter maps to canonical finish
	Usage      Usage
	ModelUsed  string
}

// Usage is the Anthropic usage block. Pointers distinguish "absent" from zero so
// absence triggers estimated-usage synthesis ([15 §3.6]).
type Usage struct {
	InputTokens         *int
	OutputTokens        *int
	CacheReadTokens     *int // cache_read_input_tokens
	CacheCreationTokens *int // cache_creation_input_tokens (counted as input)
}

// StreamEvent is one decoded Anthropic SSE event. Anthropic's stream is a typed
// event sequence (message_start, content_block_start/delta/stop, message_delta,
// message_stop); the transport decodes each into this shape and the adapter
// normalizes via the shared assembler. Exactly one field group is populated.
type StreamEvent struct {
	// TextDelta is a text fragment (content_block_delta of type text_delta).
	TextDelta string
	// ToolUseStart begins a tool_use block (content_block_start): id + name.
	ToolUseStart *ToolUseStart
	// ToolInputDelta is a partial tool input fragment (input_json_delta).
	ToolInputDelta *ToolInputDelta
	// StopReason, when non-empty (from message_delta), marks the terminal signal.
	StopReason string
	// Usage is a usage update (message_delta carries output tokens at end).
	Usage *Usage
}

// ToolUseStart carries the id and name of a starting tool_use block.
type ToolUseStart struct {
	ProviderID string
	Name       string
	// Index is the content-block index, used to correlate later input deltas.
	Index int
}

// ToolInputDelta is a partial tool-input fragment, correlated by block index.
type ToolInputDelta struct {
	Index        int
	PartialJSON  string
}

// ProviderError is the Anthropic error the transport surfaces. It is a PROVIDER
// type and never escapes the adapter ([15 I3]). Code is the Anthropic error type
// (e.g. "rate_limit_error", "overloaded_error") or an HTTP status; Raw preserves
// the original ([15 I5]).
type ProviderError struct {
	Code string
	Raw  []byte
}

func (e *ProviderError) Error() string {
	if e == nil {
		return "anthropic: <nil>"
	}
	// Content-free: only the code, never the raw payload ([15 §3.5], [ADR-0010]).
	return "anthropic provider error: " + e.Code
}

// Transport is the narrow wire seam (mirroring the OpenAI adapter). It isolates
// HTTP/SSE from the adapter, dealing ONLY in this package's provider-shaped types
// — no net/http, no canonical model type, no generic framework. This package's
// httptransport sub-package implements it; fixtures implement it in tests.
type Transport interface {
	// Do executes a non-streaming messages request. A provider failure is a
	// *ProviderError; ctx carries the caller's deadline ([15 I8]).
	Do(ctx context.Context, deployment string, req Request) (Response, error)

	// Stream executes a streaming messages request, returning a receiver of
	// decoded provider stream events. Establishment failure is a *ProviderError.
	Stream(ctx context.Context, deployment string, req Request) (StreamReceiver, error)
}

// StreamReceiver yields decoded Anthropic stream events in order until the stream
// ends (ok=false) or a transport error occurs. Close propagates cancellation to
// the provider ([15 I9]).
type StreamReceiver interface {
	Recv() (event StreamEvent, ok bool, err error)
	Close() error
}
