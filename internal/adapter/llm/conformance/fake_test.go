package conformance

import (
	"context"
	"strconv"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// fakeAdapter is a fully-CONFORMANT, provider-NEUTRAL LLMPort built entirely on
// the shared SDK helpers. It names no provider — it is a reference double that
// demonstrates the correct use of the SDK and proves the suite PASSES a correct
// adapter. Negative fakes below mutate one behavior each to prove the suite
// REJECTS violations.
//
// It performs no networking: streams are produced from an in-memory script, and
// the deterministic minter makes tool-call IDs reproducible.
type fakeAdapter struct {
	caps model.CapabilitySet
	// seq drives the deterministic ID minter so identical runs mint identical IDs.
	nextID int
}

func newFakeAdapter() *fakeAdapter {
	return &fakeAdapter{
		caps: shared.DeclareCapabilities(
			model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput,
		),
	}
}

func (f *fakeAdapter) mint() string {
	f.nextID++
	return "tc_" + strconv.Itoa(f.nextID)
}

func (f *fakeAdapter) Complete(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.CompleteResponse, error) {
	finish, _ := shared.NormalizeFinish(model.FinishStop)
	return model.CompleteResponse{
		Content: []model.ContentPart{model.TextPart("hello")},
		Finish:  finish,
		Usage:   shared.NormalizeUsage(10, 5, 2, 0, true),
		Resolution: model.Resolution{
			Provider: "prov", Model: "logical.m", Deployment: "dep_1",
		},
	}, nil
}

// scriptedStream is an in-memory StreamReader producing a fixed chunk sequence.
type scriptedStream struct {
	chunks []model.StreamChunk
	pos    int
	closed bool
}

func (s *scriptedStream) Recv() (model.StreamChunk, bool, error) {
	if s.pos >= len(s.chunks) {
		return model.StreamChunk{}, false, nil
	}
	c := s.chunks[s.pos]
	s.pos++
	return c, true, nil
}

func (s *scriptedStream) Close() error { s.closed = true; return nil }

// buildStream assembles a correct, terminated stream via the SDK assembler and a
// correlator, mirroring how a real adapter would normalize provider fragments.
func (f *fakeAdapter) buildStream() []model.StreamChunk {
	asm := shared.NewStreamAssembler()
	corr := shared.NewToolCallCorrelator(f.mint)

	var out []model.StreamChunk
	out = append(out, asm.ContentDelta(model.TextPart("hel")))
	out = append(out, asm.ContentDelta(model.TextPart("lo")))

	// A tool call assembled from provider fragments under a platform ID.
	pid := corr.Platform("provider_call_abc")
	out = append(out, asm.BeginToolCall(pid, "search"))
	asm.AppendToolArgs(pid, []byte(`{"q":`))
	asm.AppendToolArgs(pid, []byte(`"x"}`))
	if complete, ok := asm.CompleteToolCall(pid); ok {
		out = append(out, complete)
	}

	out = append(out, asm.Usage(shared.NormalizeUsage(10, 5, 0, 0, true)))
	if fin, ok := asm.Finish(model.FinishStop); ok {
		out = append(out, fin)
	}
	return out
}

func (f *fakeAdapter) CompleteStream(_ context.Context, _ *execctx.ExecutionContext, _ model.CompleteRequest) (model.StreamReader, error) {
	return &scriptedStream{chunks: f.buildStream()}, nil
}

func (f *fakeAdapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{Vectors: [][]float32{{0.1, 0.2}}, Usage: shared.NormalizeUsage(3, 0, 0, 0, true), Resolution: model.Resolution{Deployment: "dep_1"}}, nil
}
func (f *fakeAdapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{Resolution: model.Resolution{Deployment: "dep_1"}}, nil
}
func (f *fakeAdapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{Text: "t", Resolution: model.Resolution{Deployment: "dep_1"}}, nil
}
func (f *fakeAdapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{Resolution: model.Resolution{Deployment: "dep_1"}}, nil
}
func (f *fakeAdapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	fin, _ := shared.NormalizeFinish(model.FinishStop)
	return model.AnalyzeResponse{Finish: fin, Resolution: model.Resolution{Deployment: "dep_1"}}, nil
}
func (f *fakeAdapter) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	mech := shared.StructuredMechanismFor(f.caps)
	fin, _ := shared.NormalizeFinish(model.FinishStop)
	return model.GenerateStructuredResponse{
		Structured: []byte(`{}`),
		Mechanism:  mech,
		Finish:     fin,
		Resolution: model.Resolution{Deployment: "dep_1", CapabilityEmulated: shared.MechanismIsDegraded(mech)},
	}, nil
}

func (f *fakeAdapter) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return f.caps, nil
}
func (f *fakeAdapter) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}
func (f *fakeAdapter) Operations() []model.Operation { return model.AllOperations() }

// --- Optional hooks the suite exercises ---

func (f *fakeAdapter) ProviderErrorSignals() []string {
	return []string{"429", "500", "401", "content_filter", "bad_request"}
}

func (f *fakeAdapter) ClassifyError(signal string) model.ProviderError {
	class := map[string]model.ProviderErrorClass{
		"429":            model.ErrRateLimited,
		"500":            model.ErrProviderError,
		"401":            model.ErrAuthenticationFailed,
		"content_filter": model.ErrContentPolicy,
		"bad_request":    model.ErrInvalidRequest,
	}[signal]
	return shared.MapProviderError(class, signal, []byte("original:"+signal), "dep_1")
}

func (f *fakeAdapter) EchoPassthrough(p *model.Passthrough) []byte {
	// A correct adapter forwards passthrough bytes unchanged.
	return p.Params
}

func (f *fakeAdapter) CompileRequest(req model.CompleteRequest) []byte {
	// Deterministic: no timestamp, no randomness, no map iteration. A fixed
	// encoding of a stable subset of the request.
	buf := []byte("model=")
	buf = append(buf, req.Target.Model.String()...)
	for _, m := range req.Messages {
		buf = append(buf, '|')
		buf = append(buf, byte(len(m.Role)))
		buf = append(buf, m.Role...)
	}
	return buf
}

// conformantHarness builds a Harness around the conformant fake.
func conformantHarness() Harness {
	f := newFakeAdapter()
	return Harness{
		Port:                 f,
		Deployment:           "dep_1",
		DeclaredCapabilities: f.caps,
		CompleteRequest: model.CompleteRequest{
			Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
		},
		EC: func() *execctx.ExecutionContext {
			e, _ := execctx.Root(execctx.Config{Tenant: "tnt_conf", Correlation: "c"})
			return e
		},
	}
}
