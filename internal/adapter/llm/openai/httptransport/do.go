package httptransport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
)

// invalidPassthroughErr is a package-internal sentinel error type signalling a
// passthrough block that is not a JSON object. It is a distinct type (not a
// free-text errors.New, [A7 §3.1]) so encodeErr can recognize it via errors.As
// and map it to a typed ProviderError; it never surfaces to a caller directly.
type invalidPassthroughErr struct{}

func (invalidPassthroughErr) Error() string { return "invalid passthrough" }

// maxErrorBody bounds how much of an error response body is read, so a
// misbehaving provider cannot make error handling unbounded.
const maxErrorBody = 1 << 20 // 1 MiB

// Do executes a non-streaming chat completion ([15 §3.6]). It serializes the
// request, POSTs it with auth, honors the caller's deadline (never extending it,
// [15 I8]), and parses the response — mapping any non-2xx status to a
// *openai.ProviderError the adapter normalizes. It makes exactly one attempt: no
// retry ([15 I7]).
func (t *Transport) Do(ctx context.Context, deployment string, req openai.Request) (openai.Response, error) {
	body, err := encodeRequest(req)
	if err != nil {
		return openai.Response{}, t.encodeErr(err)
	}

	httpResp, cancel, err := t.post(ctx, "/chat/completions", body)
	if err != nil {
		return openai.Response{}, err
	}
	defer cancel()
	defer func() { _ = httpResp.Body.Close() }()

	if httpResp.StatusCode >= 300 {
		return openai.Response{}, t.statusError(httpResp)
	}

	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return openai.Response{}, &openai.ProviderError{Code: "response_read_error", Raw: []byte(err.Error())}
	}
	out, err := decodeResponse(respBody)
	if err != nil {
		// A 2xx body that will not parse is a malformed provider payload.
		return openai.Response{}, &openai.ProviderError{Code: "malformed_response", Raw: truncate(respBody)}
	}
	return out, nil
}

// Embed executes an embeddings request against the embeddings endpoint.
func (t *Transport) Embed(ctx context.Context, deployment string, req openai.EmbedRequest) (openai.EmbedResponse, error) {
	body, err := encodeEmbedRequest(req)
	if err != nil {
		return openai.EmbedResponse{}, t.encodeErr(err)
	}
	httpResp, cancel, err := t.post(ctx, "/embeddings", body)
	if err != nil {
		return openai.EmbedResponse{}, err
	}
	defer cancel()
	defer func() { _ = httpResp.Body.Close() }()

	if httpResp.StatusCode >= 300 {
		return openai.EmbedResponse{}, t.statusError(httpResp)
	}
	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return openai.EmbedResponse{}, &openai.ProviderError{Code: "response_read_error", Raw: []byte(err.Error())}
	}
	out, err := decodeEmbedResponse(respBody)
	if err != nil {
		return openai.EmbedResponse{}, &openai.ProviderError{Code: "malformed_response", Raw: truncate(respBody)}
	}
	return out, nil
}

// post builds and executes a POST, returning the response, a cancel func the
// caller must invoke to release the per-request deadline context, and any
// transport-level error mapped to *openai.ProviderError. It applies the caller's
// deadline plus the optional hard cap — the sooner of the two — and NEVER extends
// the caller's deadline ([15 I8]).
func (t *Transport) post(ctx context.Context, path string, body []byte) (*http.Response, context.CancelFunc, error) {
	reqCtx, cancel := t.withDeadline(ctx)

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, noopCancel, &openai.ProviderError{Code: "request_build_error", Raw: []byte(err.Error())}
	}
	t.setHeaders(httpReq, len(body))

	resp, err := t.client.Do(httpReq)
	if err != nil {
		cancel()
		return nil, noopCancel, t.transportError(reqCtx, err)
	}
	return resp, cancel, nil
}

// withDeadline derives a request context bounded by the sooner of the caller's
// deadline and the configured hard cap. It never lengthens the caller's deadline.
func (t *Transport) withDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if t.cfg.RequestTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	// WithTimeout caps at now+RequestTimeout; if the caller's deadline is sooner,
	// the context still fires at the caller's deadline — so this only ever
	// shortens, never extends.
	return context.WithTimeout(ctx, t.cfg.RequestTimeout)
}

// setHeaders applies auth and content headers ([15 §3.3]). The API key is sent as
// a Bearer token; it is never logged.
func (t *Transport) setHeaders(req *http.Request, contentLen int) {
	req.Header.Set("Authorization", "Bearer "+t.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.ContentLength = int64(contentLen)
	if t.cfg.OrgHeader != "" {
		req.Header.Set("OpenAI-Organization", t.cfg.OrgHeader)
	}
}

// statusError reads a bounded error body and builds a *openai.ProviderError whose
// code classifies the failure (provider error type/code if present, else the HTTP
// status) and whose Raw preserves the original ([15 I5]).
func (t *Transport) statusError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	code := decodeErrorType(body)
	if code == "" {
		code = strconv.Itoa(resp.StatusCode)
	}
	return &openai.ProviderError{Code: code, Raw: body}
}

// transportError maps a client.Do error to a *openai.ProviderError, distinguishing
// cancellation and deadline from a generic transient failure so the adapter's
// classification is correct ([15 §3.5]).
func (t *Transport) transportError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return &openai.ProviderError{Code: "cancelled", Raw: []byte(err.Error())}
	case errors.Is(err, context.DeadlineExceeded):
		return &openai.ProviderError{Code: "timeout", Raw: []byte(err.Error())}
	default:
		// A connection-level failure is transient/retryable at the gateway's
		// discretion ([15 §3.5]).
		return &openai.ProviderError{Code: "connection_error", Raw: []byte(err.Error())}
	}
}

func (t *Transport) encodeErr(err error) error {
	var pt invalidPassthroughErr
	if errors.As(err, &pt) {
		return &openai.ProviderError{Code: "invalid_request_error", Raw: []byte("passthrough is not a JSON object")}
	}
	return &openai.ProviderError{Code: "request_encode_error", Raw: []byte(err.Error())}
}

func truncate(b []byte) []byte {
	if len(b) > maxErrorBody {
		return b[:maxErrorBody]
	}
	return b
}

func noopCancel() {}
