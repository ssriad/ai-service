package model

// This file is the gateway's NORMALIZED generation-stream model ([14 §3.13], [15
// §3.6]). It is distinct from the client-facing stream taxonomy in
// internal/domain/stream ([16 §3.2]): these chunks are what a provider adapter
// emits from a streaming Complete/Analyze, normalized from wildly different
// provider protocols (SSE, chunked HTTP, WebSocket, gRPC) into one shape. The
// orchestrator consumes these, records graph nodes, and THOSE project to the
// client stream. Keeping the two seams separate keeps each one honest.

// ChunkKind discriminates a StreamChunk ([14 §3.13], [15 §3.6]).
type ChunkKind string

const (
	// ChunkContentDelta: a piece of generated content (text or media fragment).
	ChunkContentDelta ChunkKind = "content_delta"
	// ChunkToolCallStart / Delta / Complete: a tool call assembled from
	// fragmented provider function-call payloads, reassembled and correlated.
	ChunkToolCallStart    ChunkKind = "tool_call_start"
	ChunkToolCallDelta    ChunkKind = "tool_call_delta"
	ChunkToolCallComplete ChunkKind = "tool_call_complete"
	// ChunkReasoningDelta: model reasoning where a provider exposes it separately.
	ChunkReasoningDelta ChunkKind = "reasoning_delta"
	// ChunkUsage: usage, often only at stream end; synthesized and marked
	// estimated when a provider omits it ([15 §3.6]).
	ChunkUsage ChunkKind = "usage"
	// ChunkFinish: the terminal chunk carrying the normalized finish reason.
	ChunkFinish ChunkKind = "finish"
	// ChunkError: a mid-stream error mapped to the platform taxonomy ([16 §8]).
	ChunkError ChunkKind = "error"
)

// StreamChunk is one normalized event in a generation stream ([14 §3.13]).
// Exactly one payload field is populated, selected by Kind. Ordering across
// chunks is normalized by the adapter — some providers interleave tool-call
// fragments with content; the adapter emits a consistent order so downstream
// needs no provider-specific handling ([14 §3.13]).
type StreamChunk struct {
	Kind ChunkKind

	// ContentDelta is set when Kind == ChunkContentDelta.
	ContentDelta *ContentPart
	// ToolCall is set for the ChunkToolCall* kinds. On Start it carries id+name;
	// on Delta a fragment of Arguments; on Complete the fully-assembled call.
	ToolCall *ToolCall
	// ReasoningDelta is set when Kind == ChunkReasoningDelta.
	ReasoningDelta string
	// Usage is set when Kind == ChunkUsage.
	Usage *Usage
	// Finish is set when Kind == ChunkFinish.
	Finish FinishReason
	// Err is set when Kind == ChunkError — a normalized provider error ([15 §3.5]).
	Err *ProviderError
}

// StreamReader is the pull interface an adapter returns from a streaming
// operation. It yields normalized chunks in order until the stream ends (io.EOF-
// style: a false ok), an error occurs, or the context is cancelled. It is a
// port-level type — kept in the domain so the LLMPort signature carries no
// provider or transport type.
//
// Implementations MUST be safe for a single consumer goroutine; the gateway owns
// exactly one reader per stream. Close releases provider resources and, per
// cancellation semantics ([16 §3.7], [15 §3.6]), propagates cancellation to the
// provider so a closed stream stops the bill.
type StreamReader interface {
	// Recv returns the next chunk. ok is false when the stream is exhausted; err
	// is non-nil on a terminal transport/provider failure (mid-stream provider
	// errors normalized into a ChunkError arrive via a chunk, not err).
	Recv() (chunk StreamChunk, ok bool, err error)
	// Close releases the stream and propagates cancellation to the provider.
	Close() error
}
