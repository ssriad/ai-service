package openai

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// mapFinish maps an OpenAI finish-reason token to the canonical taxonomy ([14
// §3.4], [15 §3.6]). The mapping is total: an unrecognized token is normalized
// to FinishError by the shared helper rather than leaking out of the taxonomy.
func mapFinish(token string) model.FinishReason {
	var canonical model.FinishReason
	switch token {
	case "stop":
		canonical = model.FinishStop
	case "length":
		canonical = model.FinishLength
	case "tool_calls", "function_call":
		canonical = model.FinishToolCalls
	case "content_filter":
		canonical = model.FinishContentFilter
	default:
		canonical = model.FinishError
	}
	norm, _ := shared.NormalizeFinish(canonical)
	return norm
}

// mapUsage maps an OpenAI usage block to canonical Usage ([15 §3.6]). Absent
// usage (all pointers nil) is synthesized-as-estimated; present usage is
// measured. OpenAI reports usage at stream end, so the streaming path calls this
// too.
func mapUsage(u Usage) model.Usage {
	measured := u.PromptTokens != nil || u.CompletionTokens != nil
	return shared.NormalizeUsage(
		deref(u.PromptTokens),
		deref(u.CompletionTokens),
		deref(u.CachedTokens),
		deref(u.ReasoningTokens),
		measured,
	)
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// mapError maps a provider error to the canonical taxonomy through the shared
// helper, preserving the original ([15 I3, I4, I5]). Classification is by the
// provider's error code; the shared helper guarantees totality (unknown code →
// conservative class with a reported gap).
func (a *Adapter) mapError(pe *ProviderError) model.ProviderError {
	class := classifyCode(pe.Code)
	return shared.MapProviderError(class, pe.Code, pe.Raw, a.cfg.Deployment)
}

// classifyCode maps an OpenAI-compatible error code/type to a canonical class
// ([15 §3.5]). This is the adapter's declared classification; the gateway decides
// what to do with the disposition. Codes cover HTTP-status-shaped and
// error-type-shaped signals the OpenAI-compatible API produces.
func classifyCode(code string) model.ProviderErrorClass {
	switch code {
	case "429", "rate_limit_exceeded":
		return model.ErrRateLimited
	case "500", "502", "503", "server_error":
		return model.ErrProviderError
	case "overloaded", "503_overloaded":
		return model.ErrOverloaded
	case "400", "invalid_request_error", "unsupported_parameter":
		return model.ErrInvalidRequest
	case "context_length_exceeded":
		return model.ErrContextLengthExceeded
	case "401", "invalid_api_key", "authentication_error":
		return model.ErrAuthenticationFailed
	case "403", "permission_error":
		return model.ErrAuthorizationFailed
	case "content_filter", "content_policy_violation":
		return model.ErrContentPolicy
	case "model_not_found", "model_unavailable":
		return model.ErrModelUnavailable
	case "cancelled", "request_cancelled":
		return model.ErrCancelled
	case "timeout", "connection_error":
		return model.ErrTransient
	default:
		// Unknown code: the shared helper coerces to the conservative class and
		// marks the gap. Passing it through (rather than guessing) keeps the
		// coercion — and its observability — in one place.
		return model.ProviderErrorClass("")
	}
}

// resolution builds the resolution block recorded on every response ([14 I4]).
// This adapter serves one deployment of one logical model; failover/cache are
// the gateway's, so their degradation flags are false here.
func (a *Adapter) resolution(modelUsed string) model.Resolution {
	return model.Resolution{
		Provider:   "openai_compatible",
		Model:      model.ModelID(modelUsed),
		Deployment: a.cfg.Deployment,
	}
}

// translateChoice maps a non-streaming choice to canonical content parts, using
// the tool-call correlator so provider tool-call IDs never surface ([15 §3.8,
// I13]). corr is per-request.
func (a *Adapter) translateChoice(c Choice, corr *shared.ToolCallCorrelator) []model.ContentPart {
	var parts []model.ContentPart
	if c.Content != "" {
		parts = append(parts, model.TextPart(c.Content))
	}
	for _, tc := range c.ToolCalls {
		relabeled := corr.Relabel(tc.ID, model.ToolCall{
			ID:        tc.ID, // replaced by Relabel with the platform id
			Name:      tc.Name,
			Arguments: []byte(tc.Arguments),
		})
		parts = append(parts, model.ContentPart{Kind: model.PartToolCall, ToolCall: &relabeled})
	}
	return parts
}
