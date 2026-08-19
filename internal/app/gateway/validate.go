package gateway

import (
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// This file is the gateway's DETERMINISTIC pre-dispatch request validation and
// admission control ([14 §3.4, §3.12]). Every check is a pure function of the
// canonical request and the resolved model's catalog METADATA — no tokenizer, no
// token estimation, no context-usage approximation, no provider-specific rule.
// All validation runs BEFORE any adapter dispatch, so an invalid request never
// reaches a provider.
//
// SCHEMA-DIALECT validation is deliberately NOT done here: a tool or output
// schema unrepresentable in a deployment's dialect is rejected at TOOL
// REGISTRATION, not at call time ([14 §3.12], [09 §3.14]) — validating it here
// would make tool availability depend on routing, the exact "baffling
// intermittent failure" the spec forbids. This validator checks STRUCTURAL
// well-formedness and CAPABILITY compatibility only; it treats the JSON Schema
// bytes as opaque.

// validateComplete validates a buffered/streaming completion request against the
// resolved model. It returns the first violation as a typed canonical Invalid
// error ([A7]); nil means admissible. The order is fixed, so the same invalid
// request always yields the same error (reproducible).
func validateComplete(req model.CompleteRequest, mi model.ModelInfo) error {
	if err := validateMessages(req.Messages); err != nil {
		return err
	}
	if err := validateSystem(req.System); err != nil {
		return err
	}
	if err := validateMediaCapability(req.Messages, mi); err != nil {
		return err
	}
	if err := validateTools(req.Tools, mi); err != nil {
		return err
	}
	if err := validateOutputContract(req.Output, mi, false); err != nil {
		return err
	}
	if err := validateParams(req.Common.Params, mi); err != nil {
		return err
	}
	return nil
}

// validateMediaCapability rejects a request carrying media parts when the model
// does not declare vision ([14 §3.7.1] capability matching). Media well-formedness
// is checked per-part in validatePart; this is the capability gate.
func validateMediaCapability(msgs []model.Message, mi model.ModelInfo) error {
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Kind == model.PartMedia && !mi.Capabilities.Has(model.CapVision) {
				return capabilityUnsupported(mi, model.CapVision)
			}
		}
	}
	return nil
}

// validateStructured validates a GenerateStructured request. Its output contract
// is REQUIRED ([14 §3.5]), so it is validated with required=true.
func validateStructured(req model.GenerateStructuredRequest, mi model.ModelInfo) error {
	if err := validateMessages(req.Messages); err != nil {
		return err
	}
	if err := validateSystem(req.System); err != nil {
		return err
	}
	if err := validateOutputContract(&req.Output, mi, true); err != nil {
		return err
	}
	if err := validateParams(req.Common.Params, mi); err != nil {
		return err
	}
	return nil
}

// validateMessages checks each message is structurally well-formed: a valid role,
// and each content part internally consistent with its kind. A request must carry
// at least one message.
func validateMessages(msgs []model.Message) error {
	if len(msgs) == 0 {
		return invalid("REQUEST_NO_MESSAGES")
	}
	for i, m := range msgs {
		if !validRole(m.Role) {
			return invalid("MESSAGE_ROLE_INVALID", perr.I("index", itoa(i)), perr.I("role", string(m.Role)))
		}
		for _, p := range m.Parts {
			if err := validatePart(p); err != nil {
				return err // already a typed Invalid error with a stable code
			}
		}
	}
	return nil
}

// validateSystem checks system-instruction parts are well-formed (system parts
// are plain content parts, typically text).
func validateSystem(parts []model.ContentPart) error {
	for _, p := range parts {
		if err := validatePart(p); err != nil {
			return err
		}
	}
	return nil
}

// validatePart checks one content part is internally consistent: the payload for
// its kind is present, and a media part is well-formed. Schema bytes and tool
// arguments are opaque and not inspected.
func validatePart(p model.ContentPart) error {
	switch p.Kind {
	case model.PartText, model.PartReasoning:
		// Text/reasoning parts need no structural payload beyond their string.
		return nil
	case model.PartStructured:
		if len(p.Structured) == 0 {
			return invalid("PART_STRUCTURED_EMPTY")
		}
		return nil
	case model.PartMedia:
		return validateMedia(p.Media)
	case model.PartToolCall:
		if p.ToolCall == nil || p.ToolCall.Name == "" {
			return invalid("PART_TOOL_CALL_INVALID")
		}
		return nil
	case model.PartToolResult:
		if p.ToolResult == nil || p.ToolResult.CallID == "" {
			return invalid("PART_TOOL_RESULT_NO_CALL_ID")
		}
		return nil
	default:
		return invalid("PART_KIND_INVALID", perr.I("kind", string(p.Kind)))
	}
}

// validateMedia checks a media part carries a kind and exactly one source (inline
// Data OR a URI), never neither and never a malformed combination.
func validateMedia(m *model.MediaContent) error {
	if m == nil {
		return invalid("PART_MEDIA_MISSING")
	}
	if !validMediaKind(m.Kind) {
		return invalid("MEDIA_KIND_INVALID", perr.I("kind", string(m.Kind)))
	}
	hasData := len(m.Data) > 0
	hasURI := m.URI != ""
	if hasData == hasURI {
		// Neither, or both — a media part must have exactly one source.
		return invalid("MEDIA_SOURCE_INVALID")
	}
	if m.MIMEType == "" {
		return invalid("MEDIA_MIME_TYPE_REQUIRED")
	}
	return nil
}

// validateTools checks each tool definition is structurally well-formed and,
// when tools are present, that the model DECLARES tool calling. Duplicate tool
// names are rejected (a call could not be correlated). Parameters (JSON Schema)
// are opaque — dialect validation is registration-time ([09 §3.14]).
func validateTools(tools []model.ToolDefinition, mi model.ModelInfo) error {
	if len(tools) == 0 {
		return nil
	}
	if !mi.Capabilities.Has(model.CapToolCalling) {
		return capabilityUnsupported(mi, model.CapToolCalling)
	}
	seen := make(map[string]bool, len(tools))
	for i, t := range tools {
		if t.Name == "" {
			return invalid("TOOL_NAME_REQUIRED", perr.I("index", itoa(i)))
		}
		if seen[t.Name] {
			return invalid("TOOL_NAME_DUPLICATE", perr.I("name", t.Name))
		}
		seen[t.Name] = true
	}
	return nil
}

// validateOutputContract checks a structured-output contract. When required (the
// GenerateStructured operation) it must be present with a non-empty schema; when
// optional (Complete) it is validated only if set. Its presence requires a
// structured-output capability (native or json-mode). The schema bytes are opaque.
func validateOutputContract(oc *model.OutputContract, mi model.ModelInfo, required bool) error {
	if oc == nil {
		if required {
			return invalid("OUTPUT_CONTRACT_REQUIRED")
		}
		return nil
	}
	if len(oc.Schema) == 0 {
		return invalid("OUTPUT_SCHEMA_EMPTY")
	}
	if !mi.Capabilities.Has(model.CapStructuredOutput) && !mi.Capabilities.Has(model.CapJSONMode) {
		return invalid("STRUCTURED_OUTPUT_NOT_SUPPORTED", perr.I("model_id", mi.ID.String()))
	}
	return nil
}

// validateParams checks generation-parameter BOUNDS deterministically ([14 §3.4]
// normalized parameters). Temperature and TopP have canonical ranges; token and
// count fields must be non-negative; MaxOutputTokens is validated against the
// model's KNOWN output/context metadata only — NEVER against a token estimate of
// the prompt (which needs a tokenizer, deferred).
func validateParams(p model.GenerationParams, mi model.ModelInfo) error {
	if p.Temperature != nil && (*p.Temperature < 0 || *p.Temperature > 2) {
		return invalid("PARAM_TEMPERATURE_OUT_OF_RANGE")
	}
	if p.TopP != nil && (*p.TopP < 0 || *p.TopP > 1) {
		return invalid("PARAM_TOP_P_OUT_OF_RANGE")
	}
	if p.MaxOutputTokens != nil {
		if *p.MaxOutputTokens < 0 {
			return invalid("PARAM_MAX_OUTPUT_TOKENS_NEGATIVE")
		}
		if limit := effectiveOutputLimit(mi); limit > 0 && *p.MaxOutputTokens > limit {
			return invalid("PARAM_MAX_OUTPUT_TOKENS_EXCEEDS_MODEL",
				perr.I("model_id", mi.ID.String()), perr.I("limit", itoa(limit)))
		}
	}
	if !validReasoningEffort(p.ReasoningEffort) {
		return invalid("PARAM_REASONING_EFFORT_INVALID", perr.I("value", string(p.ReasoningEffort)))
	}
	return nil
}

// effectiveOutputLimit is the model's separate output-token limit when set, else
// its context window. This is KNOWN catalog metadata — no estimation.
func effectiveOutputLimit(mi model.ModelInfo) int {
	if mi.MaxOutput > 0 {
		return mi.MaxOutput
	}
	return mi.ContextWindow
}

func validRole(r model.Role) bool {
	switch r {
	case model.RoleSystem, model.RoleUser, model.RoleAssistant, model.RoleTool:
		return true
	default:
		return false
	}
}

func validMediaKind(k model.MediaKind) bool {
	switch k {
	case model.MediaImage, model.MediaAudio, model.MediaDocument, model.MediaVideo:
		return true
	default:
		return false
	}
}

func validReasoningEffort(e model.ReasoningEffort) bool {
	switch e {
	case model.ReasoningDefault, model.ReasoningLow, model.ReasoningMedium, model.ReasoningHigh:
		return true
	default:
		return false
	}
}

// capabilityUnsupported is the typed error for a request needing a capability the
// resolved model does not declare ([14 §3.7.1] capability matching).
func capabilityUnsupported(mi model.ModelInfo, cap model.Capability) error {
	return perr.New(perr.FailedPrecondition, "CAPABILITY_NOT_SUPPORTED",
		perr.I("model_id", mi.ID.String()), perr.I("capability", string(cap)))
}

// invalid builds a typed canonical Invalid error ([A7]) with a stable code.
func invalid(code string, attrs ...perr.Attr) error {
	return perr.New(perr.Invalid, code, attrs...)
}
