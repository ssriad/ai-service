package model

// This file is the canonical content model ([14 §3.4], [15 §3.4]). Content is a
// TYPED LIST of parts, never a rendered string — the platform receives
// structured components and adapters compile them to whatever a deployment
// expects ([14 §3.6]), so meaning survives provider differences. A single-string
// provider response is wrapped into a one-element typed list on the way back.

// Role is a message author role in a conversation ([14 §3.6], [15 §3.4]). A
// closed, provider-neutral set; adapters map these to each provider's role
// vocabulary, merging or splitting consecutive same-role messages as required.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// PartKind is the discriminator of a ContentPart. A closed set; a new modality
// is an additive part kind, never a reinterpretation of an existing one.
type PartKind string

const (
	PartText       PartKind = "text"
	PartMedia      PartKind = "media"       // image/audio/document, inline or by reference
	PartToolCall   PartKind = "tool_call"   // a model-emitted call to a tool
	PartToolResult PartKind = "tool_result" // the result of a tool execution, fed back
	PartReasoning  PartKind = "reasoning"   // model-exposed reasoning, where separated
	PartStructured PartKind = "structured"  // schema-constrained structured output
)

// ContentPart is one typed element of a message or response ([14 §3.4]). Exactly
// one of the payload fields is populated, selected by Kind. It is a value type;
// the []byte payloads (Media.Data, Structured, tool args/results) are treated as
// immutable by convention — the domain never mutates them in place.
type ContentPart struct {
	Kind PartKind

	// Text is set when Kind == PartText.
	Text string
	// Media is set when Kind == PartMedia.
	Media *MediaContent
	// ToolCall is set when Kind == PartToolCall.
	ToolCall *ToolCall
	// ToolResult is set when Kind == PartToolResult.
	ToolResult *ToolResult
	// Reasoning is set when Kind == PartReasoning.
	Reasoning string
	// Structured is set when Kind == PartStructured — the raw JSON of a
	// schema-constrained result, validated by the caller's stage ([06] stage 12).
	Structured []byte
}

// TextPart is a convenience constructor for a text part.
func TextPart(text string) ContentPart { return ContentPart{Kind: PartText, Text: text} }

// MediaKind classifies media content for capability-appropriate encoding.
type MediaKind string

const (
	MediaImage    MediaKind = "image"
	MediaAudio    MediaKind = "audio"
	MediaDocument MediaKind = "document"
	MediaVideo    MediaKind = "video"
)

// MediaContent is image/audio/document/video content, carried inline as bytes OR
// by reference as a URI ([14 §3.6], [15 §3.4]). The adapter chooses the wire
// encoding (inline base64, URL, or provider upload) per the deployment's
// capability; the domain records only what the content IS, not how it is sent.
type MediaContent struct {
	Kind MediaKind
	// MIMEType is the concrete media type (e.g. "image/png").
	MIMEType string
	// Data holds inline bytes when the content is embedded; nil when URI is used.
	Data []byte
	// URI references externally-hosted content when Data is nil.
	URI string
}

// Message is one turn in a conversation ([14 §3.6]). Its content is a typed part
// list so a message may mix text, media, and tool interactions in one place.
type Message struct {
	Role  Role
	Parts []ContentPart
	// Name optionally attributes a message to a named participant (e.g. a tool's
	// name on a tool-result message), where a provider supports it.
	Name string
}

// ToolDefinition is the platform-schema declaration of a tool the model may call
// ([09 §3.14], [14 §3.4]). The adapter translates Parameters to the provider's
// schema dialect; a schema unrepresentable in a deployment's dialect is rejected
// at tool registration, not at call time ([14 §3.12]).
type ToolDefinition struct {
	Name        string
	Description string
	// Parameters is a JSON Schema object describing the tool's arguments. Opaque
	// bytes here — the domain does not interpret the schema, only carries it.
	Parameters []byte
}

// ToolCall is a model-emitted request to invoke a tool ([14 §3.13]). The ID
// correlates the call with its ToolResult across the tool-calling loop ([06
// §3.4.1]); adapters map provider-specific call IDs to and from it.
type ToolCall struct {
	ID   string
	Name string
	// Arguments is the JSON arguments object the model produced. Opaque bytes;
	// the caller's stage validates it against the tool's schema.
	Arguments []byte
}

// ToolResult is the outcome of executing a ToolCall, fed back to the model
// ([14 §3.6]). CallID matches the originating ToolCall.ID.
type ToolResult struct {
	CallID string
	// Content is the result payload as typed parts (text, media, structured).
	Content []ContentPart
	// IsError marks a failed tool execution so the model can react, distinct from
	// a successful result that happens to describe an error.
	IsError bool
}
