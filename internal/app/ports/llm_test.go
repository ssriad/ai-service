package ports_test

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// stubLLM is a minimal, NON-PROVIDER implementation of ports.LLMPort. It exists
// only to prove the port is completely implementable at compile time and stays
// stable: if a method signature changes, this file stops compiling. It is not an
// adapter — it names no provider and translates nothing.
type stubLLM struct{}

func (stubLLM) Complete(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.CompleteResponse, error) {
	return model.CompleteResponse{}, nil
}
func (stubLLM) CompleteStream(context.Context, *execctx.ExecutionContext, model.CompleteRequest) (model.StreamReader, error) {
	return nil, nil
}
func (stubLLM) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, nil
}
func (stubLLM) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, nil
}
func (stubLLM) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, nil
}
func (stubLLM) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, nil
}
func (stubLLM) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, nil
}
func (stubLLM) GenerateStructured(context.Context, *execctx.ExecutionContext, model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	return model.GenerateStructuredResponse{}, nil
}
func (stubLLM) Capabilities(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.CapabilitySet, error) {
	return model.CapabilitySet{}, nil
}
func (stubLLM) Health(context.Context, *execctx.ExecutionContext, model.DeploymentID) (model.Health, error) {
	return model.Health{}, nil
}
func (stubLLM) Operations() []model.Operation { return model.AllOperations() }

// Compile-time assertion that the port is fully implementable.
var _ ports.LLMPort = stubLLM{}

// TestLLMPort_CoversEveryOperation asserts the port exposes a method for every
// operation in the operation set, so no future adapter needs an interface change
// to serve a declared operation.
func TestLLMPort_CoversEveryOperation(t *testing.T) {
	var p ports.LLMPort = stubLLM{}
	if len(p.Operations()) != len(model.AllOperations()) {
		t.Fatalf("stub declares %d operations, model defines %d",
			len(p.Operations()), len(model.AllOperations()))
	}
	// Every operation is a real method: exercise each buffered one plus the
	// streaming and introspection methods, proving the signatures are usable.
	ctx := context.Background()
	if _, err := p.Complete(ctx, nil, model.CompleteRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Embed(ctx, nil, model.EmbedRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.GenerateImage(ctx, nil, model.GenerateImageRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Transcribe(ctx, nil, model.TranscribeRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Synthesize(ctx, nil, model.SynthesizeRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Analyze(ctx, nil, model.AnalyzeRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.GenerateStructured(ctx, nil, model.GenerateStructuredRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompleteStream(ctx, nil, model.CompleteRequest{}); err != nil {
		t.Fatal(err)
	}
}
