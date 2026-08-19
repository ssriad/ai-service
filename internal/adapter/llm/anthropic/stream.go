package anthropic

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// streamReader normalizes an Anthropic StreamReceiver into canonical StreamChunks
// through the shared assembler and correlator ([14 §3.13], [15 §3.6]). It buffers
// partial tool-use input until complete ([15 I14]), correlates provider tool ids
// to platform ids ([15 I13]), and guarantees exactly-once termination ([15 I15])
// — all via the shared SDK, so no normalization logic is duplicated here.
//
// Single-consumer (one stream, one goroutine), matching the shared assembler/
// correlator contract. It pulls lazily so backpressure propagates to the provider.
//
// Anthropic's stream is a typed event sequence: a tool_use content block starts
// (ToolUseStart), its input arrives as input_json fragments (ToolInputDelta), and
// message_delta carries the terminal stop_reason. The adapter completes any open
// tool block at the stop signal.
type streamReader struct {
	recv StreamReceiver
	asm  *shared.StreamAssembler
	corr *shared.ToolCallCorrelator
	deployment model.DeploymentID

	queue []model.StreamChunk
	// blockIndexToProvID maps a content-block index to the tool-use provider id,
	// so input fragments (which carry only the index) correlate to the right call.
	blockIndexToProvID map[int]string
	// activeToolProvID is the provider id of the tool block currently open.
	activeToolProvID string
	done             bool
}

func newStreamReader(recv StreamReceiver, asm *shared.StreamAssembler, corr *shared.ToolCallCorrelator, deployment model.DeploymentID) *streamReader {
	return &streamReader{
		recv:               recv,
		asm:                asm,
		corr:               corr,
		deployment:         deployment,
		blockIndexToProvID: make(map[int]string),
	}
}

// Recv returns the next normalized chunk, draining the queue first, then pulling
// provider events until one produces a chunk or the stream ends.
func (s *streamReader) Recv() (model.StreamChunk, bool, error) {
	for {
		if len(s.queue) > 0 {
			chunk := s.queue[0]
			s.queue = s.queue[1:]
			return chunk, true, nil
		}
		if s.done {
			return model.StreamChunk{}, false, nil
		}

		event, ok, err := s.recv.Recv()
		if err != nil {
			return s.terminateWithError(err)
		}
		if !ok {
			return s.terminateOnEOF()
		}
		s.ingest(event)
	}
}

// ingest converts one Anthropic event into zero or more queued canonical chunks.
func (s *streamReader) ingest(e StreamEvent) {
	if e.TextDelta != "" {
		s.queue = append(s.queue, s.asm.ContentDelta(model.TextPart(e.TextDelta)))
	}

	if e.ToolUseStart != nil {
		platformID := s.corr.Platform(e.ToolUseStart.ProviderID)
		s.blockIndexToProvID[e.ToolUseStart.Index] = e.ToolUseStart.ProviderID
		s.activeToolProvID = e.ToolUseStart.ProviderID
		s.queue = append(s.queue, s.asm.BeginToolCall(platformID, e.ToolUseStart.Name))
	}

	if e.ToolInputDelta != nil {
		provID := s.blockIndexToProvID[e.ToolInputDelta.Index]
		if provID == "" {
			provID = s.activeToolProvID
		}
		if provID != "" && e.ToolInputDelta.PartialJSON != "" {
			platformID := s.corr.Platform(provID)
			// Buffer the input fragment; NOTHING is emitted (no partial tool call,
			// [15 I14]).
			s.asm.AppendToolArgs(platformID, []byte(e.ToolInputDelta.PartialJSON))
		}
	}

	if e.Usage != nil {
		s.queue = append(s.queue, s.asm.Usage(mapUsage(*e.Usage)))
	}

	if e.StopReason != "" {
		// Terminal: complete any open tool call first, then finish.
		if s.activeToolProvID != "" {
			platformID := s.corr.Platform(s.activeToolProvID)
			if complete, ok := s.asm.CompleteToolCall(platformID); ok {
				s.queue = append(s.queue, complete)
			}
			s.activeToolProvID = ""
		}
		if fin, ok := s.asm.Finish(mapFinish(e.StopReason)); ok {
			s.queue = append(s.queue, fin)
			s.done = true
		}
	}
}

// terminateWithError queues a normalized error chunk (once) and returns it.
func (s *streamReader) terminateWithError(err error) (model.StreamChunk, bool, error) {
	pe, ok := err.(*ProviderError)
	if !ok {
		pe = &ProviderError{Code: "stream_transport_error", Raw: []byte(err.Error())}
	}
	chunk, emitted := s.asm.Error(shared.MapProviderError(classifyCode(pe.Code), pe.Code, pe.Raw, s.deployment))
	s.done = true
	if !emitted {
		return model.StreamChunk{}, false, nil
	}
	return chunk, true, nil
}

// terminateOnEOF ensures termination was signalled; a provider close without a
// stop reason synthesizes an error terminal so closure is never silent ([15 I15]).
func (s *streamReader) terminateOnEOF() (model.StreamChunk, bool, error) {
	if s.asm.Done() {
		s.done = true
		return model.StreamChunk{}, false, nil
	}
	chunk, emitted := s.asm.Error(shared.MapProviderError(
		model.ProviderErrorClass(""), "stream_ended_without_stop",
		[]byte("provider stream closed before a stop reason"), s.deployment))
	s.done = true
	if !emitted {
		return model.StreamChunk{}, false, nil
	}
	return chunk, true, nil
}

// Close propagates cancellation to the provider ([15 I9]).
func (s *streamReader) Close() error { return s.recv.Close() }
