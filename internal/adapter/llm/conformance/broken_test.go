package conformance

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Each broken adapter embeds a conformant ports.LLMPort and overrides exactly one
// behavior to violate a specific invariant, proving the suite catches it. They
// name no provider — they are canonical-type test doubles.

// brokenResolution omits the deployment in the Complete resolution ([14 I4]).
type brokenResolution struct{ ports.LLMPort }

func (b *brokenResolution) Complete(ctx context.Context, ec *execctx.ExecutionContext, r model.CompleteRequest) (model.CompleteResponse, error) {
	resp, err := b.LLMPort.Complete(ctx, ec, r)
	resp.Resolution.Deployment = "" // violation
	return resp, err
}

// brokenFinish returns a finish reason outside the canonical taxonomy.
type brokenFinish struct{ ports.LLMPort }

func (b *brokenFinish) Complete(ctx context.Context, ec *execctx.ExecutionContext, r model.CompleteRequest) (model.CompleteResponse, error) {
	resp, err := b.LLMPort.Complete(ctx, ec, r)
	resp.Finish = model.FinishReason("totally_made_up") // violation
	return resp, err
}

// brokenTermination returns a stream that never emits a terminal chunk ([15 I15]).
type brokenTermination struct{ ports.LLMPort }

func (b *brokenTermination) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	return &scriptedStream{chunks: []model.StreamChunk{
		{Kind: model.ChunkContentDelta, ContentDelta: partPtr(model.TextPart("hi"))},
		// no Finish/Error — silent closure
	}}, nil
}

// brokenPartialToolCall emits tool-call arguments in a delta before completion
// ([15 I14]).
type brokenPartialToolCall struct{ ports.LLMPort }

func (b *brokenPartialToolCall) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	return &scriptedStream{chunks: []model.StreamChunk{
		{Kind: model.ChunkToolCallStart, ToolCall: &model.ToolCall{ID: "tc_1", Name: "f"}},
		{Kind: model.ChunkToolCallDelta, ToolCall: &model.ToolCall{ID: "tc_1", Arguments: []byte(`{"partial":`)}}, // violation
		{Kind: model.ChunkFinish, Finish: model.FinishStop},
	}}, nil
}

// brokenToolCorrelation completes a tool call that was never started ([15 §3.6]).
type brokenToolCorrelation struct{ ports.LLMPort }

func (b *brokenToolCorrelation) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	return &scriptedStream{chunks: []model.StreamChunk{
		{Kind: model.ChunkToolCallComplete, ToolCall: &model.ToolCall{ID: "never_started", Name: "f", Arguments: []byte(`{}`)}}, // violation
		{Kind: model.ChunkFinish, Finish: model.FinishStop},
	}}, nil
}

// brokenErrorMapping maps a signal to a class outside the taxonomy ([15 I4]).
type brokenErrorMapping struct{ ports.LLMPort }

func (b *brokenErrorMapping) ProviderErrorSignals() []string { return []string{"weird"} }
func (b *brokenErrorMapping) ClassifyError(string) model.ProviderError {
	return model.ProviderError{Class: model.ProviderErrorClass("not_a_real_class"), Original: []byte("x")} // violation
}

// brokenErrorOriginal produces an error with no preserved original ([15 I5]).
type brokenErrorOriginal struct{ ports.LLMPort }

func (b *brokenErrorOriginal) ProviderErrorSignals() []string { return []string{"429"} }
func (b *brokenErrorOriginal) ClassifyError(string) model.ProviderError {
	return model.ProviderError{Class: model.ErrRateLimited, Original: nil} // violation
}

// brokenPassthrough corrupts the passthrough bytes ([14 §3.14]).
type brokenPassthrough struct{ ports.LLMPort }

func (b *brokenPassthrough) EchoPassthrough(p *model.Passthrough) []byte {
	return append([]byte("corrupted:"), p.Params...) // violation
}

// brokenDeterminism returns different request bytes for identical input ([15 I12]).
type brokenDeterminism struct {
	base ports.LLMPort
	n    int
}

func (b *brokenDeterminism) Complete(ctx context.Context, ec *execctx.ExecutionContext, r model.CompleteRequest) (model.CompleteResponse, error) {
	return b.base.Complete(ctx, ec, r)
}
func (b *brokenDeterminism) CompleteStream(ctx context.Context, ec *execctx.ExecutionContext, r model.CompleteRequest) (model.StreamReader, error) {
	return b.base.CompleteStream(ctx, ec, r)
}
func (b *brokenDeterminism) Embed(ctx context.Context, ec *execctx.ExecutionContext, r model.EmbedRequest) (model.EmbedResponse, error) {
	return b.base.Embed(ctx, ec, r)
}
func (b *brokenDeterminism) GenerateImage(ctx context.Context, ec *execctx.ExecutionContext, r model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return b.base.GenerateImage(ctx, ec, r)
}
func (b *brokenDeterminism) Transcribe(ctx context.Context, ec *execctx.ExecutionContext, r model.TranscribeRequest) (model.TranscribeResponse, error) {
	return b.base.Transcribe(ctx, ec, r)
}
func (b *brokenDeterminism) Synthesize(ctx context.Context, ec *execctx.ExecutionContext, r model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return b.base.Synthesize(ctx, ec, r)
}
func (b *brokenDeterminism) Analyze(ctx context.Context, ec *execctx.ExecutionContext, r model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return b.base.Analyze(ctx, ec, r)
}
func (b *brokenDeterminism) GenerateStructured(ctx context.Context, ec *execctx.ExecutionContext, r model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return b.base.GenerateStructured(ctx, ec, r)
}
func (b *brokenDeterminism) Capabilities(ctx context.Context, ec *execctx.ExecutionContext, d model.DeploymentID) (model.CapabilitySet, error) {
	return b.base.Capabilities(ctx, ec, d)
}
func (b *brokenDeterminism) Health(ctx context.Context, ec *execctx.ExecutionContext, d model.DeploymentID) (model.Health, error) {
	return b.base.Health(ctx, ec, d)
}
func (b *brokenDeterminism) Operations() []model.Operation { return b.base.Operations() }

// CompileRequest returns different bytes each call — the violation.
func (b *brokenDeterminism) CompileRequest(model.CompleteRequest) []byte {
	b.n++
	return []byte{byte(b.n)} // violation: nondeterministic
}

func partPtr(p model.ContentPart) *model.ContentPart { return &p }
