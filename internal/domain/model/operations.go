package model

// This file defines the canonical request/response types for every operation in
// the operation set ([14 §3.5]). Each operation has a dedicated, typed pair —
// not a polymorphic union — because a single call would be a union of every
// modality's parameters, most inapplicable to any given request ([14 §3.5]). All
// share the Common envelope (routing/params/cache/passthrough) and the
// Resolution result block, so infrastructure is written once.

// Resolution is the block every response carries ([14 §3.4]): which model and
// deployment actually served the request, and the degradation flags. Recording
// all three of provider/model/deployment is mandatory ([14 I4]); the degradation
// flags make fallback, caching, and capability emulation visible ([14 I5]).
type Resolution struct {
	Provider   ProviderID
	Model      ModelID
	Deployment DeploymentID
	// FellBackToDifferentModel is set when the ladder fell back to a DIFFERENT
	// model — a quality change reported as degradation ([14 I5]). Failover between
	// deployments of the SAME model is transparent and does NOT set this ([14 I6]).
	FellBackToDifferentModel bool
	// CacheHit marks a response served from cache — still a recorded invocation
	// ([14 I10]).
	CacheHit bool
	// CapabilityEmulated marks a capability satisfied by emulation rather than
	// native support (e.g. structured output fell back to prompt-instructed JSON,
	// a reliability degradation, [14 §3.12]).
	CapabilityEmulated bool
}

// --- Complete: chat/text completion, streaming or buffered ([14 §3.5]) ---

// CompleteRequest is a chat/text completion. Tool calling is a CAPABILITY of
// Complete, not a separate operation ([14 §3.5]): tools are declared here and the
// model returns tool calls as content parts.
type CompleteRequest struct {
	Common
	// Messages is the structured conversation ([14 §3.6]).
	Messages []Message
	// System holds system instructions as structured parts; the adapter places
	// them where the deployment expects ([14 §3.6]).
	System []ContentPart
	// Tools the model may call ([09 §3.14]).
	Tools []ToolDefinition
	// Output optionally constrains the response to a schema (structured output).
	Output *OutputContract
}

// CompleteResponse is a completed (buffered) completion. For streaming, the port
// returns a StreamReader of StreamChunks instead; this is the terminal
// aggregate.
type CompleteResponse struct {
	Content    []ContentPart
	Finish     FinishReason
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// OutputContract constrains a response to structured output ([14 §3.4, §3.12]).
type OutputContract struct {
	// Schema is the JSON Schema the output must satisfy. Opaque bytes; the
	// gateway selects the strongest mechanism the deployment supports to enforce
	// it and reports which was used ([14 §3.12]).
	Schema []byte
	// Name optionally names the schema for providers that key on it.
	Name string
}

// --- Embed: text or multimodal embeddings ([14 §3.5]) ---

type EmbedRequest struct {
	Common
	// Inputs are the items to embed, each as typed parts (text or media).
	Inputs [][]ContentPart
	// Dimensions optionally requests a specific output dimensionality where the
	// model supports variable dimensions; 0 = model default.
	Dimensions int
}

type EmbedResponse struct {
	// Vectors is one embedding per input, in input order. Scores/vectors are
	// never normalized across providers ([ADR-0028] precedent); values are as the
	// model produced them.
	Vectors    [][]float32
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// --- GenerateImage: image generation ([14 §3.5]) ---

type GenerateImageRequest struct {
	Common
	// Prompt is the structured generation prompt.
	Prompt []ContentPart
	// Count is how many images to generate; 0 defaults to one.
	Count int
	// Size is a neutral size hint (e.g. "1024x1024"); empty = model default.
	Size string
}

type GenerateImageResponse struct {
	// Images are the generated media, inline or by reference.
	Images     []MediaContent
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// --- Transcribe: audio -> text ([14 §3.5]) ---

type TranscribeRequest struct {
	Common
	// Audio is the input audio.
	Audio MediaContent
	// Language optionally hints the source language (BCP-47); empty = auto.
	Language string
}

type TranscribeResponse struct {
	Text       string
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// --- Synthesize: text -> audio ([14 §3.5]) ---

type SynthesizeRequest struct {
	Common
	// Text is the content to synthesize.
	Text string
	// Voice is a neutral voice identifier; empty = model default.
	Voice string
	// Format is the desired audio MIME type; empty = model default.
	Format string
}

type SynthesizeResponse struct {
	Audio      MediaContent
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// --- Analyze: vision and document understanding ([14 §3.5]) ---

type AnalyzeRequest struct {
	Common
	// Media is the content to analyze (image or document).
	Media []MediaContent
	// Instructions is the structured analysis prompt.
	Instructions []ContentPart
}

type AnalyzeResponse struct {
	Content    []ContentPart
	Finish     FinishReason
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// --- GenerateStructured: constrained output against a schema ([14 §3.5]) ---

type GenerateStructuredRequest struct {
	Common
	// Messages is the structured conversation.
	Messages []Message
	// System holds system instructions.
	System []ContentPart
	// Output is the REQUIRED schema contract for this operation.
	Output OutputContract
}

type GenerateStructuredResponse struct {
	// Structured is the raw JSON output, to be validated by the caller's stage.
	Structured []byte
	// Mechanism reports how the constraint was enforced, so a downgrade to
	// prompt-instructed JSON (a reliability degradation) is visible ([14 §3.12]).
	Mechanism StructuredMechanism
	Finish     FinishReason
	Usage      Usage
	Cost       Cost
	Resolution Resolution
}

// StructuredMechanism is how structured output was enforced ([14 §3.12]).
// Ordered strongest-to-weakest; a fall from native to prompt-instructed is a
// reliability degradation the caller's validation must expect.
type StructuredMechanism string

const (
	StructuredNative           StructuredMechanism = "native_schema"
	StructuredGrammar          StructuredMechanism = "grammar_constraints"
	StructuredToolCall         StructuredMechanism = "tool_call"
	StructuredJSONMode         StructuredMechanism = "json_mode"
	StructuredPromptInstructed StructuredMechanism = "prompt_instructed"
)
