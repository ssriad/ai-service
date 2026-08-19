package openai

import (
	"context"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Complete runs a buffered chat completion ([14 §3.5]). It compiles the canonical
// request, executes it over the transport, and translates the provider response
// back to the canonical model — no provider type escapes ([15 I3]).
func (a *Adapter) Complete(ctx context.Context, _ *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error) {
	wireReq, _ := a.compileComplete(req, false)
	resp, err := a.tx.Do(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return model.CompleteResponse{}, a.toError(err)
	}
	if len(resp.Choices) == 0 {
		// A response with no choice is a malformed provider payload; map it to a
		// conservative provider error rather than returning empty content.
		return model.CompleteResponse{}, a.mapError(&ProviderError{Code: "malformed_no_choice", Raw: []byte("no choices")})
	}

	corr := shared.NewToolCallCorrelator(a.mint)
	choice := resp.Choices[0]
	return model.CompleteResponse{
		Content:    a.translateChoice(choice, corr),
		Finish:     mapFinish(choice.FinishReason),
		Usage:      mapUsage(resp.Usage),
		Resolution: a.resolution(resp.ModelUsed),
	}, nil
}

// CompleteStream runs a streaming completion, normalizing provider events into
// canonical chunks through the shared assembler and correlator ([14 §3.13], [15
// §3.6]). It returns a model.StreamReader; the adapter owns the normalization,
// the transport owns the wire.
func (a *Adapter) CompleteStream(ctx context.Context, _ *execctx.ExecutionContext, req model.CompleteRequest) (model.StreamReader, error) {
	wireReq, _ := a.compileComplete(req, true)
	recv, err := a.tx.Stream(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return nil, a.toError(err)
	}
	return newStreamReader(recv, shared.NewStreamAssembler(), shared.NewToolCallCorrelator(a.mint), a.cfg.Deployment), nil
}

// Embed produces embeddings over the dedicated embeddings wire ([14 §3.5]). Each
// canonical input (a typed part list) compiles to its text; the vectors are
// returned in input order, never normalized across providers ([ADR-0028]).
func (a *Adapter) Embed(ctx context.Context, _ *execctx.ExecutionContext, req model.EmbedRequest) (model.EmbedResponse, error) {
	wireReq := EmbedRequest{Model: a.cfg.WireModel, Dimensions: req.Dimensions}
	for _, in := range req.Inputs {
		wireReq.Inputs = append(wireReq.Inputs, partsToText(in))
	}
	resp, err := a.tx.Embed(ctx, a.cfg.Deployment.String(), wireReq)
	if err != nil {
		return model.EmbedResponse{}, a.toError(err)
	}
	return model.EmbedResponse{
		Vectors:    resp.Vectors,
		Usage:      mapUsage(resp.Usage),
		Resolution: a.resolution(resp.ModelUsed),
	}, nil
}

// GenerateStructured produces schema-constrained output and reports the mechanism
// used, so a downgrade to prompt-instructed is visible ([14 §3.12]).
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
	if len(resp.Choices) == 0 {
		return model.GenerateStructuredResponse{}, a.mapError(&ProviderError{Code: "malformed_no_choice", Raw: []byte("no choices")})
	}
	res := a.resolution(resp.ModelUsed)
	res.CapabilityEmulated = shared.MechanismIsDegraded(mech)
	return model.GenerateStructuredResponse{
		Structured: []byte(resp.Choices[0].Content),
		Mechanism:  mech,
		Finish:     mapFinish(resp.Choices[0].FinishReason),
		Usage:      mapUsage(resp.Usage),
		Resolution: res,
	}, nil
}

// The media operations are not part of the OpenAI-compatible chat surface this
// deployment declares. They return a typed Unimplemented rather than a stub, so
// the gateway never treats them as available ([15 §3.2]: implement each DECLARED
// operation; undeclared ones are honestly unsupported).

func (a *Adapter) GenerateImage(context.Context, *execctx.ExecutionContext, model.GenerateImageRequest) (model.GenerateImageResponse, error) {
	return model.GenerateImageResponse{}, perr.New(perr.Unimplemented, "OPENAI_GENERATE_IMAGE_UNSUPPORTED")
}
func (a *Adapter) Transcribe(context.Context, *execctx.ExecutionContext, model.TranscribeRequest) (model.TranscribeResponse, error) {
	return model.TranscribeResponse{}, perr.New(perr.Unimplemented, "OPENAI_TRANSCRIBE_UNSUPPORTED")
}
func (a *Adapter) Synthesize(context.Context, *execctx.ExecutionContext, model.SynthesizeRequest) (model.SynthesizeResponse, error) {
	return model.SynthesizeResponse{}, perr.New(perr.Unimplemented, "OPENAI_SYNTHESIZE_UNSUPPORTED")
}
func (a *Adapter) Analyze(context.Context, *execctx.ExecutionContext, model.AnalyzeRequest) (model.AnalyzeResponse, error) {
	return model.AnalyzeResponse{}, perr.New(perr.Unimplemented, "OPENAI_ANALYZE_UNSUPPORTED")
}

// Capabilities reports the deployment's advertised capability set ([15 §3.3]).
// This increment reports the declared set; startup verification and runtime
// demotion narrow it in a later increment.
func (a *Adapter) Capabilities(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID) (model.CapabilitySet, error) {
	return a.cfg.Capabilities, nil
}

// Health reports the deployment's health ([15 §3.2]). Without a live transport
// probe (deferred with the concrete transport), a constructed adapter is
// reported live and ready — it is wired and able to translate. The concrete
// transport's probe supplies real liveness later.
func (a *Adapter) Health(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID) (model.Health, error) {
	return model.Health{Live: true, Ready: true}, nil
}

// toError converts a transport error into a canonical error. A *ProviderError is
// mapped through the taxonomy ([15 I3]); any other error (a programming error,
// not a provider signal) is surfaced as a conservative provider error carrying
// its text as the original, so nothing untranslated escapes.
func (a *Adapter) toError(err error) error {
	if pe, ok := err.(*ProviderError); ok {
		return a.mapError(pe)
	}
	return a.mapError(&ProviderError{Code: "transport_error", Raw: []byte(err.Error())})
}
