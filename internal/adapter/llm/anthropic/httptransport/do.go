package httptransport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
)

// invalidPassthroughErr is a package-internal sentinel type (not a free-text
// errors.New, [A7 §3.1]) signalling a passthrough block that is not a JSON
// object. It never surfaces to a caller directly; encodeErr maps it.
type invalidPassthroughErr struct{}

func (invalidPassthroughErr) Error() string { return "invalid passthrough" }

const maxErrorBody = 1 << 20 // 1 MiB

// Do executes a non-streaming messages request ([15 §3.6]). It serializes the
// request, POSTs it with auth, honors the caller's deadline (never extending it,
// [15 I8]), and parses the response — mapping any non-2xx status to a
// *anthropic.ProviderError. One attempt: no retry ([15 I7]).
func (t *Transport) Do(ctx context.Context, deployment string, req anthropic.Request) (anthropic.Response, error) {
	body, err := encodeRequest(req)
	if err != nil {
		return anthropic.Response{}, t.encodeErr(err)
	}

	httpResp, cancel, err := t.post(ctx, "/messages", body)
	if err != nil {
		return anthropic.Response{}, err
	}
	defer cancel()
	defer func() { _ = httpResp.Body.Close() }()

	if httpResp.StatusCode >= 300 {
		return anthropic.Response{}, t.statusError(httpResp)
	}

	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return anthropic.Response{}, &anthropic.ProviderError{Code: "response_read_error", Raw: []byte(err.Error())}
	}
	out, err := decodeResponse(respBody)
	if err != nil {
		return anthropic.Response{}, &anthropic.ProviderError{Code: "malformed_response", Raw: truncate(respBody)}
	}
	return out, nil
}

// post builds and executes a POST, returning the response, a cancel func the
// caller must invoke, and any transport-level error mapped to
// *anthropic.ProviderError. It applies the sooner of the caller's deadline and
// the hard cap, never extending the caller's deadline ([15 I8]).
func (t *Transport) post(ctx context.Context, path string, body []byte) (*http.Response, context.CancelFunc, error) {
	reqCtx, cancel := t.withDeadline(ctx)

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, noopCancel, &anthropic.ProviderError{Code: "request_build_error", Raw: []byte(err.Error())}
	}
	t.setHeaders(httpReq, len(body))

	resp, err := t.client.Do(httpReq)
	if err != nil {
		cancel()
		return nil, noopCancel, t.transportError(err)
	}
	return resp, cancel, nil
}

// withDeadline derives a request context bounded by the sooner of the caller's
// deadline and the configured hard cap. It never lengthens the caller's deadline.
func (t *Transport) withDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if t.cfg.RequestTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, t.cfg.RequestTimeout)
}

// setHeaders applies Anthropic auth and content headers ([15 §3.3]). Anthropic
// authenticates with x-api-key (NOT a Bearer token) and requires anthropic-version.
func (t *Transport) setHeaders(req *http.Request, contentLen int) {
	req.Header.Set("x-api-key", t.cfg.APIKey)
	req.Header.Set("anthropic-version", t.cfg.Version)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.ContentLength = int64(contentLen)
}

// statusError reads a bounded error body and builds a *anthropic.ProviderError
// classified by the provider error type (if present) or HTTP status, preserving
// the original ([15 I5]).
func (t *Transport) statusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	code := decodeErrorType(body)
	if code == "" {
		code = strconv.Itoa(resp.StatusCode)
	}
	return &anthropic.ProviderError{Code: code, Raw: body}
}

// transportError maps a client.Do error, distinguishing cancellation and deadline
// from a generic connection failure ([15 §3.5]).
func (t *Transport) transportError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return &anthropic.ProviderError{Code: "cancelled", Raw: []byte(err.Error())}
	case errors.Is(err, context.DeadlineExceeded):
		return &anthropic.ProviderError{Code: "timeout", Raw: []byte(err.Error())}
	default:
		return &anthropic.ProviderError{Code: "connection_error", Raw: []byte(err.Error())}
	}
}

func (t *Transport) encodeErr(err error) error {
	var pt invalidPassthroughErr
	if errors.As(err, &pt) {
		return &anthropic.ProviderError{Code: "invalid_request_error", Raw: []byte("passthrough is not a JSON object")}
	}
	return &anthropic.ProviderError{Code: "request_encode_error", Raw: []byte(err.Error())}
}

func truncate(b []byte) []byte {
	if len(b) > maxErrorBody {
		return b[:maxErrorBody]
	}
	return b
}

func noopCancel() {}
