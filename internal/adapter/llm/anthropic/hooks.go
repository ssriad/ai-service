package anthropic

import (
	"strconv"

	"github.com/airuntime/platform/internal/domain/model"
)

// The OPTIONAL conformance hooks ([15 §3.13]) the reusable suite type-asserts, so
// it can verify determinism, passthrough preservation, and error-mapping totality
// WITHOUT networking. They expose the adapter's translation for inspection; they
// perform no wire I/O.

// CompileRequest returns deterministic bytes for a canonical request ([15 I12]):
// a stable, order-preserving serialization of the compiled wire Request — no
// timestamps, randomness, or map iteration.
func (a *Adapter) CompileRequest(req model.CompleteRequest) []byte {
	wire, _ := a.compileComplete(req, false)
	return encodeRequest(wire)
}

func encodeRequest(r Request) []byte {
	var b []byte
	b = append(b, "model="...)
	b = append(b, r.Model...)
	b = append(b, ";system="...)
	b = append(b, r.System...)
	b = append(b, ";max="...)
	b = append(b, strconv.Itoa(r.MaxTokens)...)
	b = append(b, ";stream="...)
	if r.Stream {
		b = append(b, '1')
	} else {
		b = append(b, '0')
	}
	for _, m := range r.Messages {
		b = append(b, ";msg:"...)
		b = append(b, m.Role...)
		for _, bl := range m.Blocks {
			b = append(b, '|')
			b = append(b, bl.Type...)
			b = append(b, '=')
			b = append(b, bl.Text...)
			b = append(b, bl.ToolUseID...)
			b = append(b, bl.ToolUseName...)
			b = append(b, bl.ToolUseInput...)
			b = append(b, bl.ToolResultID...)
			b = append(b, bl.ToolResultContent...)
		}
	}
	for _, t := range r.Tools {
		b = append(b, ";tool:"...)
		b = append(b, t.Name...)
		b = append(b, t.InputSchema...)
	}
	b = appendPtrFloat(b, ";temp=", r.Temperature)
	b = appendPtrFloat(b, ";top_p=", r.TopP)
	for _, s := range r.StopSequences {
		b = append(b, ";stop="...)
		b = append(b, s...)
	}
	if r.ToolChoice != "" {
		b = append(b, ";tool_choice="...)
		b = append(b, r.ToolChoice...)
	}
	if len(r.Passthrough) > 0 {
		b = append(b, ";pass="...)
		b = append(b, r.Passthrough...)
	}
	return b
}

func appendPtrFloat(b []byte, key string, p *float64) []byte {
	if p == nil {
		return b
	}
	b = append(b, key...)
	return append(b, strconv.FormatFloat(*p, 'f', -1, 64)...)
}

// EchoPassthrough returns the passthrough bytes the adapter would forward,
// unchanged ([14 §3.14]).
func (a *Adapter) EchoPassthrough(p *model.Passthrough) []byte {
	if p == nil {
		return nil
	}
	return p.Params
}

// ProviderErrorSignals returns the Anthropic error types/statuses this adapter
// classifies, so the suite can verify every one maps to a known class ([15 I4]).
func (a *Adapter) ProviderErrorSignals() []string {
	return []string{
		"429", "rate_limit_error", "overloaded_error", "529",
		"500", "api_error", "400", "invalid_request_error",
		"context_length_exceeded", "401", "authentication_error",
		"403", "permission_error", "refusal", "404", "not_found_error",
		"cancelled", "timeout",
	}
}

// ClassifyError maps an Anthropic error type to a canonical error, preserving the
// original ([15 I3, I5]). A vendor type never crosses this boundary.
func (a *Adapter) ClassifyError(signal string) model.ProviderError {
	return a.mapError(&ProviderError{Code: signal, Raw: []byte("anthropic_raw:" + signal)})
}
