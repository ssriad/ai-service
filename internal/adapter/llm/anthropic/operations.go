package anthropic

import (
	"context"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Complete runs a buffered messages completion ([14 §3.5]). It compiles the
// canonical request, executes it over the transport, and translates the provider
// response back — no provider type escapes ([15 I3]).
func (a *Adapter) Complete(ctx context.Context, _ *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error) {
	wireReq, _ := a.compileComplete(req, false)
	resp, err := a.tx.Do(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return model.CompleteResponse{}, a.toError(err)
	}
	if len(resp.Content) == 0 && resp.StopReason == "" {
		return model.CompleteResponse{}, a.mapError(&ProviderError{Code: "malformed_empty_response", Raw: []byte("empty content and stop reason")})
	}

	corr := shared.NewToolCallCorrelator(a.mint)
	return model.CompleteResponse{
		Content:    a.translateContent(resp.Content, corr),
		Finish:     mapFinish(resp.StopReason),
		Usage:      mapUsage(resp.Usage),
		Resolution: a.resolution(resp.ModelUsed),
	}, nil
}

// CompleteStream runs a streaming completion, normalizing provider events into
// canonical chunks through the shared assembler and correlator ([14 §3.13], [15
// §3.6]).
func (a *Adapter) CompleteStream(ctx context.Context, _ *execctx.ExecutionContext, req model.CompleteRequest) (model.StreamReader, error) {
	wireReq, _ := a.compileComplete(req, true)
	recv, err := a.tx.Stream(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return nil, a.toError(err)
	}
	return newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(a.mint), a.cfg.Deployment), nil
}

// GenerateStructured produces schema-constrained output and reports the mechanism
// used ([14 §3.12]). Anthropic's structured path is tool-call-shaped extraction
// ([15 §3.7]); a weaker deployment downgrades to prompt-instructed, flagged.
func (a *Adapter) GenerateStructured(ctx context.Context, _ *execctx.ExecutionContext, req model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error) {
	mech := shared.StructuredMechanismFor(a.cfg.Capabilities)
	cr := model.CompleteRequest{
		Common:   req.Common,
		Messages: req.Messages,
		System:   req.System,
		Output:   &req.Output,
	}
	wireReq, _ := a.compileComplete(cr, false)
	resp, err := a.tx.Do(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return model.GenerateStructuredResponse{}, a.toError(err)
	}
	if len(resp.Content) == 0 && resp.StopReason == "" {
		return model.GenerateStructuredResponse{}, a.mapError(&ProviderError{Code: "malformed_empty_response", Raw: []byte("empty")})
	}
	res := a.resolution(resp.ModelUsed)
	res.CapabilityEmulated = shared.MechanismIsDegraded(mech)
	return model.GenerateStructuredResponse{
		Structured: structuredBytes(resp.Content),
		Mechanism:  mech,
		Finish:     mapFinish(resp.StopReason),
		Usage:      mapUsage(resp.Usage),
		Resolution: res,
	}, nil
}

// structuredBytes extracts the structured output from response content: a
// tool_use block's input (the extraction mechanism) if present, else the
// concatenated text (prompt-instructed JSON).
func structuredBytes(blocks []ContentBlock) []byte {
	for _, b := range blocks {
		if b.Type == BlockToolUse && len(b.ToolUseInput) > 0 {
			return b.ToolUseInput
		}
	}
	return []byte(partsToTextBlocks(blocks))
}

func partsToTextBlocks(blocks []ContentBlock) string {
	var s string
	for _, b := range blocks {
		if b.Type == BlockText {
			s += b.Text
		}
	}
	return s
}

// Anthropic offers no embeddings endpoint ([15 §3.11]) and none of the media
// operations. Each returns a typed Unimplemented rather than a stub, so the
// gateway never treats them as available ([15 §3.2]).

func (a *Adapter) Embed(context.Context, *execctx.ExecutionContext, model.EmbedRequest) (model.EmbedResponse, error) {
	return model.EmbedResponse{}, perr.New(perr.Unimplemented, "ANTHROPIC_EMBED_UNSUPPORTED")
}
func (a *Adapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, perr.New(perr.Unimplemented, "ANTHROPIC_GENERATE_IMAGE_UNSUPPORTED")
}
func (a *Adapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, perr.New(perr.Unimplemented, "ANTHROPIC_TRANSCRIBE_UNSUPPORTED")
}
func (a *Adapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, perr.New(perr.Unimplemented, "ANTHROPIC_SYNTHESIZE_UNSUPPORTED")
}
func (a *Adapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, perr.New(perr.Unimplemented, "ANTHROPIC_ANALYZE_UNSUPPORTED")
}

// Capabilities reports the deployment's advertised capability set ([15 §3.3]).
func (a *Adapter) Capabilities(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID) (model.CapabilitySet, error) {
	return a.cfg.Capabilities, nil
}

// Health reports the deployment's health ([15 §3.2]). Without a live transport
// probe (a later increment), a constructed adapter is live and ready.
func (a *Adapter) Health(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}

// toError converts a transport error into a canonical error ([15 I3]).
func (a *Adapter) toError(err error) error {
	if pe, ok := err.(*ProviderError); ok {
		return a.mapError(pe)
	}
	return a.mapError(&ProviderError{Code: "transport_error", Raw: []byte(err.Error())})
}
