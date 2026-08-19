package gateway

import "github.com/airuntime/platform/internal/domain/model"

// requiredCapabilities derives the capabilities a request IMPLIES beyond any the
// caller stated, so capability matching filters on what the request actually
// needs ([14 §3.7.1]). A request carrying tool definitions needs tool_calling; a
// request carrying an output contract needs structured output. These are
// structural facts about the request, not policy — deriving them keeps the
// capability filter honest without the caller having to restate them.
func requiredCapabilities(req model.CompleteRequest) []model.Capability {
	var caps []model.Capability
	if len(req.Tools) > 0 {
		caps = append(caps, model.CapToolCalling)
	}
	if req.Output != nil {
		caps = append(caps, model.CapStructuredOutput)
	}
	return caps
}

// effectiveRequirement merges the target's requirement (if any) with additional
// capabilities the operation implies, producing the requirement capability
// matching filters on. It never mutates the caller's Requirement — it copies the
// capability slice — so the result is a pure function of its inputs (deterministic).
func effectiveRequirement(base *model.Requirement, extra []model.Capability) model.Requirement {
	var req model.Requirement
	if base != nil {
		req = *base
	}
	if len(extra) == 0 {
		return req
	}
	merged := make([]model.Capability, 0, len(req.Capabilities)+len(extra))
	merged = append(merged, req.Capabilities...)
	for _, c := range extra {
		if !containsCap(merged, c) {
			merged = append(merged, c)
		}
	}
	req.Capabilities = merged
	return req
}

func containsCap(caps []model.Capability, c model.Capability) bool {
	for _, x := range caps {
		if x == c {
			return true
		}
	}
	return false
}

// itoa is a tiny allocation-light integer formatter kept local so the package
// imports only what it needs (mirrors the domain's local itoa).
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
