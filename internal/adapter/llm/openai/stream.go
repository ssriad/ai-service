package openai

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// streamReader normalizes a provider StreamReceiver into canonical StreamChunks
// through the shared assembler and correlator ([14 §3.13], [15 §3.6]). It buffers
// partial tool-call fragments until complete ([15 I14]), correlates provider
// tool-call IDs to platform IDs ([15 I13]), and guarantees exactly-once
// termination ([15 I15]) — all via the shared SDK, so no normalization logic is
// duplicated here.
//
// It is single-consumer (one stream, one goroutine): the gateway owns exactly
// one reader per stream, matching the shared assembler/correlator contract. It
// pulls lazily — each Recv advances the provider stream only as far as needed to
// produce the next canonical chunk — so backpressure propagates to the provider
// ([15 §3.6]).
type streamReader struct {
	recv       StreamReceiver
	asm        *shared.StreamAssembler
	corr       *shared.ToolCallCorrelator
	deployment model.DeploymentID

	// queue holds normalized chunks ready to emit (a single provider event can
	// yield several, e.g. a completed tool call plus a finish).
	queue []model.StreamChunk
	// activeToolProvID tracks the provider id of the tool call currently being
	// streamed, so argument fragments correlate to the right buffered call.
	activeToolProvID string
	// done is set once a terminal chunk has been queued.
	done bool
}

func newStreamReader(recv StreamReceiver, asm *shared.StreamAssembler, corr *shared.ToolCallCorrelator, deployment model.DeploymentID) *streamReader {
	return &streamReader{recv: recv, asm: asm, corr: corr, deployment: deployment}
}

// Recv returns the next normalized chunk. It drains the queue first, then pulls
// provider events until it has produced at least one chunk or the stream ends.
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
			// A transport error mid-stream terminates with a normalized error
			// chunk (termination is always signalled, [15 I15]).
			return s.terminateWithError(err)
		}
		if !ok {
			// The provider stream ended. If we have not yet signalled termination,
			// a well-formed OpenAI stream always sends a finish; its absence is a
			// malformed stream, so we synthesize a terminal so the consumer never
			// sees silent closure ([15 I15]).
			return s.terminateOnEOF()
		}
		s.ingest(event)
	}
}

// ingest converts one provider event into zero or more queued canonical chunks.
func (s *streamReader) ingest(e StreamEvent) {
	if e.ContentDelta != "" {
		s.queue = append(s.queue, s.asm.ContentDelta(model.TextPart(e.ContentDelta)))
	}

	if e.ToolCallDelta != nil {
		d := e.ToolCallDelta
		if d.Name != "" {
			// First fragment for a call: begin buffering under a platform id.
			platformID := s.corr.Platform(d.ProviderID)
			s.activeToolProvID = d.ProviderID
			s.queue = append(s.queue, s.asm.BeginToolCall(platformID, d.Name))
		}
		if d.ArgsFragment != "" {
			// An argument fragment: buffer it; NOTHING is emitted (a partial tool
			// call must not surface, [15 I14]).
			platformID := s.corr.Platform(nonEmpty(d.ProviderID, s.activeToolProvID))
			s.asm.AppendToolArgs(platformID, []byte(d.ArgsFragment))
		}
	}

	if e.Usage != nil {
		s.queue = append(s.queue, s.asm.Usage(mapUsage(*e.Usage)))
	}

	if e.FinishReason != "" {
		// Terminal frame: complete any in-flight tool call first, then finish.
		if s.activeToolProvID != "" {
			platformID := s.corr.Platform(s.activeToolProvID)
			if complete, ok := s.asm.CompleteToolCall(platformID); ok {
				s.queue = append(s.queue, complete)
			}
			s.activeToolProvID = ""
		}
		if fin, ok := s.asm.Finish(mapFinish(e.FinishReason)); ok {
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
	chunk, emitted := s.asm.Error(s.mapProviderError(pe))
	s.done = true
	if !emitted {
		// Already terminated: report EOF rather than a second terminal.
		return model.StreamChunk{}, false, nil
	}
	return chunk, true, nil
}

// terminateOnEOF ensures termination was signalled; if the provider closed
// without a finish, synthesize an error terminal so closure is never silent.
func (s *streamReader) terminateOnEOF() (model.StreamChunk, bool, error) {
	if s.asm.Done() {
		s.done = true
		return model.StreamChunk{}, false, nil
	}
	chunk, emitted := s.asm.Error(s.mapProviderError(&ProviderError{
		Code: "stream_ended_without_finish", Raw: []byte("provider stream closed before a finish frame"),
	}))
	s.done = true
	if !emitted {
		return model.StreamChunk{}, false, nil
	}
	return chunk, true, nil
}

// mapProviderError maps a provider error to canonical inside the stream path,
// reusing the adapter's classification and the shared helper. Kept as a method so
// the deployment id is attached ([14 I4]).
func (s *streamReader) mapProviderError(pe *ProviderError) model.ProviderError {
	return shared.MapProviderError(classifyCode(pe.Code), pe.Code, pe.Raw, s.deployment)
}

// Close propagates cancellation to the provider ([15 I9]) by closing the
// underlying receiver.
func (s *streamReader) Close() error { return s.recv.Close() }

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
