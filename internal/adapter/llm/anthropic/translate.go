package anthropic

import (
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// mapFinish maps an Anthropic stop_reason to the canonical taxonomy ([14 §3.4],
// [15 §3.6]). Total: an unrecognized reason normalizes to FinishError via the
// shared helper rather than leaking out of the taxonomy.
func mapFinish(stopReason string) model.FinishReason {
	var canonical model.FinishReason
	switch stopReason {
	case "end_turn", "stop_sequence":
		canonical = model.FinishStop
	case "max_tokens":
		canonical = model.FinishLength
	case "tool_use":
		canonical = model.FinishToolCalls
	case "refusal":
		canonical = model.FinishContentFilter
	default:
		canonical = model.FinishError
	}
	norm, _ := shared.NormalizeFinish(canonical)
	return norm
}

// mapUsage maps an Anthropic usage block to canonical Usage ([15 §3.6]). Absent
// usage (all pointers nil) is synthesized-as-estimated; present usage is
// measured. Anthropic's cache_read + cache_creation tokens are input subsets:
// input = input_tokens + cache_creation; cached = cache_read.
func mapUsage(u Usage) model.Usage {
	measured := u.InputTokens != nil || u.OutputTokens != nil
	// cache_creation tokens are billed as input; cache_read tokens are the cached
	// subset ([15 §3.6], Anthropic usage semantics).
	input := deref(u.InputTokens) + deref(u.CacheCreationTokens)
	return shared.NormalizeUsage(input, deref(u.OutputTokens), deref(u.CacheReadTokens), 0, measured)
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// mapError maps a provider error to canonical through the shared helper,
// preserving the original ([15 I3, I4, I5]). Classification is by the Anthropic
// error type; the shared helper guarantees totality.
func (a *Adapter) mapError(pe *ProviderError) model.ProviderError {
	return shared.MapProviderError(classifyCode(pe.Code), pe.Code, pe.Raw, a.cfg.Deployment)
}

// classifyCode maps an Anthropic error type / HTTP status to a canonical class
// ([15 §3.5]). Anthropic uses named error types (invalid_request_error,
// rate_limit_error, overloaded_error, authentication_error, permission_error,
// not_found_error, api_error) plus HTTP statuses.
func classifyCode(code string) model.ProviderErrorClass {
	switch code {
	case "429", "rate_limit_error":
		return model.ErrRateLimited
	case "overloaded_error", "529":
		return model.ErrOverloaded
	case "500", "502", "503", "api_error":
		return model.ErrProviderError
	case "400", "invalid_request_error":
		return model.ErrInvalidRequest
	case "context_length_exceeded":
		return model.ErrContextLengthExceeded
	case "401", "authentication_error":
		return model.ErrAuthenticationFailed
	case "403", "permission_error":
		return model.ErrAuthorizationFailed
	case "content_filter", "refusal":
		return model.ErrContentPolicy
	case "404", "not_found_error", "model_unavailable":
		return model.ErrModelUnavailable
	case "cancelled", "request_cancelled":
		return model.ErrCancelled
	case "timeout", "connection_error":
		return model.ErrTransient
	default:
		// Unknown: the shared helper coerces to the conservative class + gap.
		return model.ProviderErrorClass("")
	}
}

// resolution builds the resolution block recorded on every response ([14 I4]).
func (a *Adapter) resolution(modelUsed string) model.Resolution {
	return model.Resolution{
		Provider:   "anthropic_compatible",
		Model:      model.ModelID(modelUsed),
		Deployment: a.cfg.Deployment,
	}
}

// translateContent maps Anthropic content blocks to canonical content parts,
// relabeling tool_use ids through the correlator so provider ids never surface
// ([15 §3.8, I13]). corr is per-request.
func (a *Adapter) translateContent(blocks []ContentBlock, corr *shared.ToolCallCorrelator) []model.ContentPart {
	var parts []model.ContentPart
	for _, b := range blocks {
		switch b.Type {
		case BlockText:
			if b.Text != "" {
				parts = append(parts, model.TextPart(b.Text))
			}
		case BlockToolUse:
			relabeled := corr.Relabel(b.ToolUseID, model.ToolCall{
				ID:        b.ToolUseID, // replaced by Relabel with the platform id
				Name:      b.ToolUseName,
				Arguments: b.ToolUseInput,
			})
			parts = append(parts, model.ContentPart{Kind: model.PartToolCall, ToolCall: &relabeled})
		}
	}
	return parts
}
