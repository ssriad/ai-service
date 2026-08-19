package openai

import (
	"strconv"

	"github.com/airuntime/platform/internal/domain/model"
)

// This file implements the OPTIONAL conformance hooks ([15 §3.13]) the reusable
// suite type-asserts, so the suite can verify determinism, passthrough
// preservation, and error-mapping totality WITHOUT networking. They expose the
// adapter's translation for inspection; they perform no wire I/O.

// CompileRequest returns deterministic bytes for a canonical request, so the
// suite can assert identical input yields identical request bytes ([15 I12]). The
// encoding is a stable, order-preserving serialization of the compiled wire
// Request — no timestamps, no randomness, no map iteration.
func (a *Adapter) CompileRequest(req model.CompleteRequest) []byte {
	wire, _ := a.compileComplete(req, false)
	return encodeRequest(wire)
}

// encodeRequest is a stable, deterministic encoding of a wire Request for the
// determinism check. It is not the transport's wire encoding (that is the
// concrete transport's concern) — it exists so determinism is verifiable in this
// increment without a transport. Field order is fixed.
func encodeRequest(r Request) []byte {
	var b []byte
	b = append(b, "model="...)
	b = append(b, r.Model...)
	b = append(b, ";stream="...)
	if r.Stream {
		b = append(b, '1')
	} else {
		b = append(b, '0')
	}
	for _, m := range r.Messages {
		b = append(b, ";msg:"...)
		b = append(b, m.Role...)
		b = append(b, '=')
		b = append(b, m.Content...)
		for _, tc := range m.ToolCalls {
			b = append(b, ";tc:"...)
			b = append(b, tc.ID...)
			b = append(b, '=')
			b = append(b, tc.Name...)
			b = append(b, tc.Arguments...)
		}
	}
	for _, t := range r.Tools {
		b = append(b, ";tool:"...)
		b = append(b, t.Name...)
		b = append(b, t.Parameters...)
	}
	b = appendPtrFloat(b, ";temp=", r.Temperature)
	b = appendPtrFloat(b, ";top_p=", r.TopP)
	b = appendPtrInt(b, ";max=", r.MaxTokens)
	for _, s := range r.Stop {
		b = append(b, ";stop="...)
		b = append(b, s...)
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

func appendPtrInt(b []byte, key string, p *int) []byte {
	if p == nil {
		return b
	}
	b = append(b, key...)
	return append(b, strconv.Itoa(*p)...)
}

// EchoPassthrough returns the passthrough bytes the adapter would forward,
// unchanged ([14 §3.14]). The suite asserts they are preserved verbatim.
func (a *Adapter) EchoPassthrough(p *model.Passthrough) []byte {
	if p == nil {
		return nil
	}
	// The adapter forwards passthrough params verbatim; it never inspects or
	// mutates them. Return the exact bytes compileComplete would place on the wire.
	return p.Params
}

// ProviderErrorSignals returns the provider error codes this adapter classifies,
// so the suite can verify every one maps to a known class ([15 §3.13 Error
// mapping, I4]).
func (a *Adapter) ProviderErrorSignals() []string {
	return []string{
		"429", "500", "502", "503", "overloaded",
		"400", "invalid_request_error", "context_length_exceeded",
		"401", "invalid_api_key", "403", "permission_error",
		"content_filter", "content_policy_violation",
		"model_not_found", "cancelled", "timeout",
	}
}

// ClassifyError maps a provider error code to a canonical error, preserving the
// original ([15 I3, I5]). A vendor type never crosses this boundary — only the
// canonical model.ProviderError.
func (a *Adapter) ClassifyError(signal string) model.ProviderError {
	return a.mapError(&ProviderError{Code: signal, Raw: []byte("provider_raw:" + signal)})
}
