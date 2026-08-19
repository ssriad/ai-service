package shared

import "github.com/airuntime/platform/internal/domain/model"

// StreamAssembler normalizes a provider's raw generation stream into the
// canonical StreamChunk sequence ([14 §3.13], [15 §3.6]). It enforces the
// documented streaming requirements that are pure, provider-independent logic:
//
//   - Partial tool calls are buffered until complete and only then emitted, so a
//     half-parsed call never reaches downstream ([15 I14, §3.6]).
//   - Stream termination is always signalled ([15 I15, §3.6]): the assembler's
//     Finish (or an Error) must be produced exactly once, and Done() reports
//     whether it was — the conformance suite asserts no silent closure.
//   - Ordering is normalized: content and completed tool calls are emitted in a
//     consistent order regardless of how a provider interleaved fragments ([14
//     §3.13]).
//
// It performs NO transport and NO I/O — an adapter feeds it decoded provider
// fragments and drains normalized chunks. It is single-consumer (one stream, one
// goroutine); see ToolCallCorrelator for the same rationale.
type StreamAssembler struct {
	// pending buffers in-progress tool calls by platform ID until completed.
	pending map[string]*pendingCall
	// terminated records that a terminal chunk (Finish or Error) was emitted, so
	// the assembler can enforce exactly-once termination.
	terminated bool
}

type pendingCall struct {
	id   string
	name string
	args []byte
}

// NewStreamAssembler constructs an empty assembler.
func NewStreamAssembler() *StreamAssembler {
	return &StreamAssembler{pending: make(map[string]*pendingCall)}
}

// ContentDelta produces a content-delta chunk. Content is emitted immediately in
// arrival order — only tool calls are buffered ([15 §3.6]).
func (a *StreamAssembler) ContentDelta(part model.ContentPart) model.StreamChunk {
	return model.StreamChunk{Kind: model.ChunkContentDelta, ContentDelta: &part}
}

// ReasoningDelta produces a reasoning-delta chunk.
func (a *StreamAssembler) ReasoningDelta(text string) model.StreamChunk {
	return model.StreamChunk{Kind: model.ChunkReasoningDelta, ReasoningDelta: text}
}

// BeginToolCall starts buffering a tool call under its platform ID. It returns a
// tool_call_start chunk carrying id and name — the START is emitted (so a
// consumer sees a call is forming), but no ARGUMENTS are surfaced until Complete
// ([15 §3.6]: fragments buffered and correlated).
func (a *StreamAssembler) BeginToolCall(id, name string) model.StreamChunk {
	a.pending[id] = &pendingCall{id: id, name: name}
	return model.StreamChunk{
		Kind:     model.ChunkToolCallStart,
		ToolCall: &model.ToolCall{ID: id, Name: name},
	}
}

// AppendToolArgs buffers an arguments fragment for a started tool call. It
// returns no chunk: a partial tool call is NEVER emitted before completion ([15
// I14]). Appending to an unknown id is ignored (a provider fragment for a call
// we did not see started is not actionable).
func (a *StreamAssembler) AppendToolArgs(id string, fragment []byte) {
	if p, ok := a.pending[id]; ok {
		p.args = append(p.args, fragment...)
	}
}

// CompleteToolCall finalizes a buffered tool call and returns the completed
// chunk with the fully-assembled arguments. It reports ok=false if the id was
// never started (nothing to complete). After completion the call is removed from
// the buffer.
func (a *StreamAssembler) CompleteToolCall(id string) (model.StreamChunk, bool) {
	p, ok := a.pending[id]
	if !ok {
		return model.StreamChunk{}, false
	}
	delete(a.pending, id)
	return model.StreamChunk{
		Kind: model.ChunkToolCallComplete,
		ToolCall: &model.ToolCall{
			ID:        p.id,
			Name:      p.name,
			Arguments: p.args,
		},
	}, true
}

// Usage produces a usage chunk.
func (a *StreamAssembler) Usage(u model.Usage) model.StreamChunk {
	return model.StreamChunk{Kind: model.ChunkUsage, Usage: &u}
}

// Finish produces the terminal finish chunk exactly once. A second terminal call
// reports ok=false so an adapter cannot signal termination twice, and Pending()
// lets the suite assert no tool call was left unassembled at termination.
func (a *StreamAssembler) Finish(reason model.FinishReason) (model.StreamChunk, bool) {
	if a.terminated {
		return model.StreamChunk{}, false
	}
	a.terminated = true
	norm, _ := NormalizeFinish(reason)
	return model.StreamChunk{Kind: model.ChunkFinish, Finish: norm}, true
}

// Error produces the terminal error chunk exactly once — the error path's
// termination signal ([15 §3.6]: termination is always signalled, success OR
// error).
func (a *StreamAssembler) Error(perr model.ProviderError) (model.StreamChunk, bool) {
	if a.terminated {
		return model.StreamChunk{}, false
	}
	a.terminated = true
	return model.StreamChunk{Kind: model.ChunkError, Err: &perr}, true
}

// Done reports whether the stream was terminated (Finish or Error emitted). The
// conformance suite asserts this is true at stream end — never a silent closure
// ([15 I15]).
func (a *StreamAssembler) Done() bool { return a.terminated }

// Pending reports how many tool calls were started but not completed. A non-zero
// count at termination is a malformed-assembly defect the suite detects.
func (a *StreamAssembler) Pending() int { return len(a.pending) }
