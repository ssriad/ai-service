package httptransport

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// newServerTransport wires a Transport to a test HTTP server. No live network,
// no real credentials — httptest serves loopback.
func newServerTransport(t *testing.T, h http.HandlerFunc) (*Transport, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tx, err := New(Config{BaseURL: srv.URL, APIKey: "test-key", RequestTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return tx, srv
}

func chatReq() openai.Request {
	return openai.Request{
		Model:    "m",
		Messages: []openai.Message{{Role: "user", Content: "hi"}},
	}
}

func providerErr(t *testing.T, err error) *openai.ProviderError {
	t.Helper()
	pe, ok := err.(*openai.ProviderError)
	if !ok {
		t.Fatalf("error is not *openai.ProviderError: %T %v", err, err)
	}
	return pe
}

// --- Construction / config validation ---

func TestNew_ValidatesConfig(t *testing.T) {
	if _, err := New(Config{APIKey: "k"}); perr.AsError(err).Code() != "OPENAI_HTTP_BASE_URL_REQUIRED" {
		t.Fatalf("missing base url: %v", err)
	}
	if _, err := New(Config{BaseURL: "http://x"}); perr.AsError(err).Code() != "OPENAI_HTTP_API_KEY_REQUIRED" {
		t.Fatalf("missing api key: %v", err)
	}
}

func TestRetryDisabled(t *testing.T) {
	tx, _ := New(Config{BaseURL: "http://x", APIKey: "k"})
	if !tx.RetryDisabled() {
		t.Fatal("transport must report retry disabled ([15 I7])")
	}
}

// --- Authentication headers ---

func TestDo_SendsAuthHeaders(t *testing.T) {
	var gotAuth, gotCT, gotOrg string
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotOrg = r.Header.Get("OpenAI-Organization")
		writeJSON(w, okResponse())
	})
	tx.cfg.OrgHeader = "org-123"

	if _, err := tx.Do(context.Background(), "dep", chatReq()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer test-key" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if gotCT != "application/json" {
		t.Fatalf("content-type = %q", gotCT)
	}
	if gotOrg != "org-123" {
		t.Fatalf("org header = %q", gotOrg)
	}
}

// --- Request serialization ---

func TestDo_SerializesRequest(t *testing.T) {
	var body map[string]any
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		writeJSON(w, okResponse())
	})

	temp := 0.7
	req := openai.Request{
		Model:       "gpt-x",
		Messages:    []openai.Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		Temperature: &temp,
		Tools:       []openai.Tool{{Name: "search", Parameters: []byte(`{"type":"object"}`)}},
	}
	if _, err := tx.Do(context.Background(), "dep", req); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-x" {
		t.Fatalf("model = %v", body["model"])
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("messages = %v", msgs)
	}
	if body["temperature"] != 0.7 {
		t.Fatalf("temperature = %v", body["temperature"])
	}
	tools := body["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["type"] != "function" {
		t.Fatalf("tools = %v", tools)
	}
}

func TestDo_DeterministicSerialization(t *testing.T) {
	var bodies []string
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		writeJSON(w, okResponse())
	})
	temp := 0.5
	req := openai.Request{Model: "m", Messages: []openai.Message{{Role: "user", Content: "hi"}}, Temperature: &temp}
	for i := 0; i < 5; i++ {
		if _, err := tx.Do(context.Background(), "dep", req); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Fatalf("nondeterministic serialization:\n%s\n%s", bodies[0], bodies[i])
		}
	}
}

func TestDo_PassthroughMerged(t *testing.T) {
	var body map[string]any
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		writeJSON(w, okResponse())
	})
	req := chatReq()
	req.Passthrough = []byte(`{"logit_bias":{"50256":-100},"custom":"x"}`)
	if _, err := tx.Do(context.Background(), "dep", req); err != nil {
		t.Fatal(err)
	}
	if body["custom"] != "x" {
		t.Fatalf("passthrough not merged: %v", body)
	}
}

func TestDo_MalformedPassthroughIsInvalid(t *testing.T) {
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, okResponse()) })
	req := chatReq()
	req.Passthrough = []byte(`not-json`)
	_, err := tx.Do(context.Background(), "dep", req)
	if providerErr(t, err).Code != "invalid_request_error" {
		t.Fatalf("malformed passthrough code = %q", providerErr(t, err).Code)
	}
}

// --- Response parsing ---

func TestDo_ParsesResponse(t *testing.T) {
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"model": "gpt-x",
			"choices": []any{map[string]any{
				"message":       map[string]any{"content": "answer"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
		})
	})
	resp, err := tx.Do(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	if resp.ModelUsed != "gpt-x" || len(resp.Choices) != 1 || resp.Choices[0].Content != "answer" {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Fatalf("finish = %q", resp.Choices[0].FinishReason)
	}
	if resp.Usage.PromptTokens == nil || *resp.Usage.PromptTokens != 10 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestDo_ParsesToolCalls(t *testing.T) {
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"choices": []any{map[string]any{
				"message": map[string]any{
					"tool_calls": []any{map[string]any{
						"id":       "call_abc",
						"type":     "function",
						"function": map[string]any{"name": "search", "arguments": `{"q":"x"}`},
					}},
				},
				"finish_reason": "tool_calls",
			}},
		})
	})
	resp, err := tx.Do(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	tc := resp.Choices[0].ToolCalls
	if len(tc) != 1 || tc[0].ID != "call_abc" || tc[0].Name != "search" {
		t.Fatalf("tool calls = %+v", tc)
	}
}

func TestDo_MalformedResponseBody(t *testing.T) {
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{not valid json`))
	})
	_, err := tx.Do(context.Background(), "dep", chatReq())
	if providerErr(t, err).Code != "malformed_response" {
		t.Fatalf("code = %q", providerErr(t, err).Code)
	}
}

// --- Error classification (status + provider error type) ---

func TestDo_ClassifiesErrors(t *testing.T) {
	cases := []struct {
		status   int
		body     map[string]any
		wantCode string
	}{
		{429, map[string]any{"error": map[string]any{"code": "rate_limit_exceeded"}}, "rate_limit_exceeded"},
		{401, map[string]any{"error": map[string]any{"code": "invalid_api_key"}}, "invalid_api_key"},
		{400, map[string]any{"error": map[string]any{"type": "invalid_request_error"}}, "invalid_request_error"},
		{500, map[string]any{}, "500"}, // no error body → status code
		{503, nil, "503"},
	}
	for _, c := range cases {
		tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			if c.body != nil {
				_ = json.NewEncoder(w).Encode(c.body)
			}
		})
		_, err := tx.Do(context.Background(), "dep", chatReq())
		pe := providerErr(t, err)
		if pe.Code != c.wantCode {
			t.Fatalf("status %d: code = %q, want %q", c.status, pe.Code, c.wantCode)
		}
		if pe.Raw == nil && c.body != nil {
			t.Fatalf("status %d: original not preserved", c.status)
		}
	}
}

// --- Timeout / deadline / cancellation ---

// blockUntilDone blocks until the SERVER-side request context ends (the client
// disconnecting on its own deadline/cancel cancels it), with a safety timer so a
// leaked handler cannot outlive the test.
func blockUntilDone(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(2 * time.Second):
	}
}

func TestDo_DeadlineExceeded(t *testing.T) {
	tx, _ := newServerTransport(t, blockUntilDone)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := tx.Do(ctx, "dep", chatReq())
	if providerErr(t, err).Code != "timeout" {
		t.Fatalf("code = %q, want timeout", providerErr(t, err).Code)
	}
}

func TestDo_Cancellation(t *testing.T) {
	tx, _ := newServerTransport(t, blockUntilDone)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	_, err := tx.Do(ctx, "dep", chatReq())
	if providerErr(t, err).Code != "cancelled" {
		t.Fatalf("code = %q, want cancelled", providerErr(t, err).Code)
	}
}

func TestDo_HardTimeoutCapNeverExtendsDeadline(t *testing.T) {
	// Caller deadline (40ms) is sooner than the hard cap (5s): the sooner wins.
	tx, _ := newServerTransport(t, blockUntilDone)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, _ = tx.Do(ctx, "dep", chatReq())
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("caller deadline not honored; took %v", elapsed)
	}
}

// --- Embeddings ---

func TestEmbed_ParsesVectorsInIndexOrder(t *testing.T) {
	tx, _ := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"model": "emb",
			"data": []any{
				map[string]any{"index": 1, "embedding": []float32{0.3, 0.4}},
				map[string]any{"index": 0, "embedding": []float32{0.1, 0.2}},
			},
			"usage": map[string]any{"prompt_tokens": 4},
		})
	})
	resp, err := tx.Embed(context.Background(), "dep", openai.EmbedRequest{Model: "emb", Inputs: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	// Reordered by index: input 0 first.
	if len(resp.Vectors) != 2 || resp.Vectors[0][0] != 0.1 || resp.Vectors[1][0] != 0.3 {
		t.Fatalf("vectors not index-ordered: %+v", resp.Vectors)
	}
}

// --- helpers ---

func okResponse() map[string]any {
	return map[string]any{
		"model":   "m",
		"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
