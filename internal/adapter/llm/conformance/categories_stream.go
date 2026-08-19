package conformance

import (
	"bytes"
	"context"

	"github.com/airuntime/platform/internal/domain/model"
)

// drainStream reads a StreamReader fully, returning the chunks in order plus any
// terminal error. It bounds the read so a broken adapter that never terminates
// cannot hang the suite ([15 I15]: termination must be signalled — the suite
// treats exceeding the bound as a termination failure).
func drainStream(r model.StreamReader) (chunks []model.StreamChunk, readErr error, terminated bool) {
	const maxChunks = 10000
	for i := 0; i < maxChunks; i++ {
		chunk, ok, err := r.Recv()
		if err != nil {
			return chunks, err, terminated
		}
		if !ok {
			return chunks, nil, terminated
		}
		chunks = append(chunks, chunk)
		if chunk.Kind == model.ChunkFinish || chunk.Kind == model.ChunkError {
			terminated = true
		}
	}
	return chunks, nil, terminated
}

// runStreaming: CompleteStream yields a normalized chunk sequence that terminates
// exactly once, never emits a partial tool call, and correlates tool-call
// fragments ([15 §3.13 Streaming, I14, I15]).
func runStreaming(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	if !h.DeclaredCapabilities.Has(model.CapStreaming) {
		return // an adapter that does not declare streaming is not tested for it
	}
	reader, err := h.Port.CompleteStream(ctx, h.ec(), h.CompleteRequest)
	if err != nil {
		t.Errorf("conformance/streaming: CompleteStream returned error: %v", err)
		return
	}
	defer func() { _ = reader.Close() }()

	chunks, drainErr, terminated := drainStream(reader)
	if drainErr != nil {
		t.Errorf("conformance/streaming: stream read failed: %v", drainErr)
		return
	}
	if !terminated {
		t.Errorf("conformance/streaming: stream ended without a terminal Finish/Error chunk ([15 I15])")
	}

	// Exactly one terminal chunk, and it is last.
	terminalCount := 0
	for i, c := range chunks {
		if c.Kind == model.ChunkFinish || c.Kind == model.ChunkError {
			terminalCount++
			if i != len(chunks)-1 {
				t.Errorf("conformance/streaming: terminal chunk at position %d is not last", i)
			}
		}
		// A tool_call_complete must carry a platform ID and assembled args; a
		// start may carry an id but a completed call is the actionable one.
		if c.Kind == model.ChunkToolCallComplete {
			if c.ToolCall == nil || c.ToolCall.ID == "" {
				t.Errorf("conformance/streaming: completed tool call missing platform ID ([15 I13])")
			}
		}
		// A delta chunk carrying partial tool-call ARGUMENTS is a violation: a
		// partial tool call must not be emitted before completion ([15 I14]). The
		// canonical model has no "partial args" chunk kind, so a tool_call_delta
		// that surfaces arguments before complete is caught here.
		if c.Kind == model.ChunkToolCallDelta && c.ToolCall != nil && len(c.ToolCall.Arguments) > 0 {
			t.Errorf("conformance/streaming: partial tool-call arguments emitted before completion ([15 I14])")
		}
	}
	if terminalCount != 1 {
		t.Errorf("conformance/streaming: expected exactly one terminal chunk, got %d ([15 I15])", terminalCount)
	}
}

// runToolCalling: when tool calling is declared, a completed tool call carries a
// platform-generated ID (never a provider ID) and correlates start→complete ([15
// §3.13 Tool calling, I13]).
func runToolCalling(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	if !h.DeclaredCapabilities.Has(model.CapToolCalling) {
		return
	}
	reader, err := h.Port.CompleteStream(ctx, h.ec(), h.CompleteRequest)
	if err != nil {
		return // streaming category already reported it
	}
	defer func() { _ = reader.Close() }()

	chunks, _, _ := drainStream(reader)
	starts := map[string]bool{}
	for _, c := range chunks {
		switch c.Kind {
		case model.ChunkToolCallStart:
			if c.ToolCall != nil {
				starts[c.ToolCall.ID] = true
			}
		case model.ChunkToolCallComplete:
			if c.ToolCall == nil {
				t.Errorf("conformance/tool: completed tool call has no payload")
				continue
			}
			if !starts[c.ToolCall.ID] {
				t.Errorf("conformance/tool: completed call %q was never started — correlation broken ([15 §3.6])", c.ToolCall.ID)
			}
		}
	}
}

// runStructuredOutput: when structured output is declared, GenerateStructured
// returns bytes and reports the mechanism used, so a downgrade to prompt-
// instructed is visible ([15 §3.13 Structured output], [14 §3.12]).
func runStructuredOutput(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	if !h.DeclaredCapabilities.Has(model.CapStructuredOutput) &&
		!h.DeclaredCapabilities.Has(model.CapJSONMode) {
		return
	}
	req := model.GenerateStructuredRequest{
		Common:   h.CompleteRequest.Common,
		Messages: h.CompleteRequest.Messages,
		Output:   model.OutputContract{Schema: []byte(`{"type":"object"}`), Name: "s"},
	}
	resp, err := h.Port.GenerateStructured(ctx, h.ec(), req)
	if err != nil {
		t.Errorf("conformance/structured: GenerateStructured returned error: %v", err)
		return
	}
	if !validMechanism(resp.Mechanism) {
		t.Errorf("conformance/structured: reported mechanism %q is not a canonical mechanism", resp.Mechanism)
	}
}

// runPassthrough: a passthrough block is preserved unchanged and its presence is
// carried on the request ([14 §3.14, I12]). The suite verifies the adapter does
// not corrupt or drop the passthrough bytes it was given.
func runPassthrough(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	pt, ok := h.Port.(PassthroughEchoer)
	if !ok {
		return // an adapter may expose this hook so the suite can verify preservation
	}
	original := []byte(`{"provider_specific":"value","n":42}`)
	echoed := pt.EchoPassthrough(&model.Passthrough{Deployment: h.Deployment, Params: original})
	if !bytes.Equal(echoed, original) {
		t.Errorf("conformance/passthrough: passthrough bytes corrupted: got %q want %q ([14 §3.14])", echoed, original)
	}
}

// runDeterminism: identical canonical input produces identical request bytes ([15
// §3.13 Determinism, I12]). An adapter exposing CompileRequest lets the suite
// compile the same request twice and compare.
func runDeterminism(t TestingT, ctx context.Context, h Harness) {
	t.Helper()
	c, ok := h.Port.(RequestCompiler)
	if !ok {
		return
	}
	a := c.CompileRequest(h.CompleteRequest)
	b := c.CompileRequest(h.CompleteRequest)
	if !bytes.Equal(a, b) {
		t.Errorf("conformance/determinism: identical input produced different request bytes ([15 I12])")
	}
}

// PassthroughEchoer is an OPTIONAL adapter hook returning the passthrough bytes
// it would send, so the suite can verify preservation without networking.
type PassthroughEchoer interface {
	EchoPassthrough(p *model.Passthrough) []byte
}

// RequestCompiler is an OPTIONAL adapter hook returning the deterministic request
// bytes it would send for a canonical request, so the suite can verify
// determinism ([15 I12]) without networking.
type RequestCompiler interface {
	CompileRequest(req model.CompleteRequest) []byte
}

func validMechanism(m model.StructuredMechanism) bool {
	switch m {
	case model.StructuredNative, model.StructuredGrammar, model.StructuredToolCall,
		model.StructuredJSONMode, model.StructuredPromptInstructed:
		return true
	default:
		return false
	}
}
