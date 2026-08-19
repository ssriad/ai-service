package ports

import (
	"context"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// LLMPort is the AI Gateway's outbound provider port ([14 §3.5], [15 §3.2]): the
// single boundary between the platform and every AI provider. Every provider
// adapter implements it; nothing above it names a provider ([14 I1, I2]). It is
// intentionally complete — one typed method per operation in the operation set
// ([14 §3.5]) — so a future adapter implements it without the interface changing.
//
// The port carries NO routing, caching, budgeting, or fallback: those are the
// gateway's, above this boundary ([15 §3.1]). An adapter is "a translator with a
// connection pool" — it translates a canonical request to a provider call and
// the result back, and maps errors into the model taxonomy ([15 §3.5]).
//
// Every method takes (context.Context, *execctx.ExecutionContext, request): the
// deadline and budget slice travel in the ExecutionContext ([14 §3.4], [ADR-0000
// P18]); timeouts derive from the caller's deadline and never exceed it ([14
// I17]). Buffered operations return a typed response; streaming Complete returns
// a model.StreamReader of normalized chunks.
type LLMPort interface {
	// Complete runs a buffered chat/text completion. Tool calling is a capability
	// of Complete, surfaced as tool-call content parts in the response ([14 §3.5]).
	Complete(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error)

	// CompleteStream runs a streaming completion, returning a reader of normalized
	// generation chunks ([14 §3.13], [15 §3.6]). The reader propagates cancellation
	// to the provider on Close ([16 §3.7]). Streaming is the default path ([ADR-0000
	// P5]); Complete is the buffered special case.
	CompleteStream(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.StreamReader, error)

	// Embed produces embeddings for text or multimodal inputs ([14 §3.5]).
	Embed(ctx context.Context, ec *execctx.ExecutionContext, req model.EmbedRequest) (model.EmbedResponse, error)

	// GenerateImage generates images ([14 §3.5]).
	GenerateImage(ctx context.Context, ec *execctx.ExecutionContext, req model.GenerateImageRequest) (model.GenerateImageResponse, error)

	// Transcribe converts audio to text ([14 §3.5]).
	Transcribe(ctx context.Context, ec *execctx.ExecutionContext, req model.TranscribeRequest) (model.TranscribeResponse, error)

	// Synthesize converts text to audio ([14 §3.5]).
	Synthesize(ctx context.Context, ec *execctx.ExecutionContext, req model.SynthesizeRequest) (model.SynthesizeResponse, error)

	// Analyze performs vision / document understanding ([14 §3.5]).
	Analyze(ctx context.Context, ec *execctx.ExecutionContext, req model.AnalyzeRequest) (model.AnalyzeResponse, error)

	// GenerateStructured produces schema-constrained output, reporting the
	// mechanism used so a reliability downgrade is visible ([14 §3.5, §3.12]).
	GenerateStructured(ctx context.Context, ec *execctx.ExecutionContext, req model.GenerateStructuredRequest) (model.GenerateStructuredResponse, error)

	// Capabilities returns the adapter's currently-advertised capabilities for a
	// deployment — the VERIFIED/OBSERVED set, narrowed from the static declaration
	// by startup verification and runtime demotion ([15 §3.3], [ADR-0030]). The
	// gateway routes on this, so a partly-broken deployment shows as narrower
	// routing, not a stream of errors.
	Capabilities(ctx context.Context, ec *execctx.ExecutionContext, deployment model.DeploymentID) (model.CapabilitySet, error)

	// Health reports the adapter's liveness, readiness, and degradation state for
	// a deployment, aggregated into gateway routing ([15 §3.2]).
	Health(ctx context.Context, ec *execctx.ExecutionContext, deployment model.DeploymentID) (model.Health, error)

	// Operations returns the operations this adapter implements ([15 §3.2]); the
	// gateway never dispatches an unsupported operation to it.
	Operations() []model.Operation
}
