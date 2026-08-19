package httptransport

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func newServerTransport(t *testing.T, h http.HandlerFunc) *Transport {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tx, err := New(Config{BaseURL: srv.URL, APIKey: "test-key", RequestTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func chatReq() anthropic.Request {
	return anthropic.Request{
		Model:     "m",
		System:    "be terse",
		Messages:  []anthropic.Message{{Role: "user", Blocks: []anthropic.ContentBlock{{Type: anthropic.BlockText, Text: "hi"}}}},
		MaxTokens: 100,
	}
}

func providerErr(t *testing.T, err error) *anthropic.ProviderError {
	t.Helper()
	pe, ok := err.(*anthropic.ProviderError)
	if !ok {
		t.Fatalf("error is not *anthropic.ProviderError: %T %v", err, err)
	}
	return pe
}

// --- Config validation ---

func TestNew_ValidatesConfig(t *testing.T) {
	if _, err := New(Config{APIKey: "k"}); perr.AsError(err).Code() != "ANTHROPIC_HTTP_BASE_URL_REQUIRED" {
		t.Fatalf("missing base url: %v", err)
	}
	if _, err := New(Config{BaseURL: "http://x"}); perr.AsError(err).Code() != "ANTHROPIC_HTTP_API_KEY_REQUIRED" {
		t.Fatalf("missing api key: %v", err)
	}
}

func TestNew_DefaultsVersion(t *testing.T) {
	tx, _ := New(Config{BaseURL: "http://x", APIKey: "k"})
	if tx.cfg.Version != defaultAnthropicVersion {
		t.Fatalf("version = %q, want default", tx.cfg.Version)
	}
}

func TestRetryDisabled(t *testing.T) {
	tx, _ := New(Config{BaseURL: "http://x", APIKey: "k"})
	if !tx.RetryDisabled() {
		t.Fatal("transport must report retry disabled ([15 I7])")
	}
}

// --- Authentication headers (Anthropic uses x-api-key + anthropic-version) ---

func TestDo_SendsAnthropicHeaders(t *testing.T) {
	var gotKey, gotVersion, gotAuth string
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		gotAuth = r.Header.Get("Authorization")
		writeJSON(w, okResponse())
	})
	if _, err := tx.Do(context.Background(), "dep", chatReq()); err != nil {
		t.Fatal(err)
	}
	if gotKey != "test-key" {
		t.Fatalf("x-api-key = %q", gotKey)
	}
	if gotVersion != defaultAnthropicVersion {
		t.Fatalf("anthropic-version = %q", gotVersion)
	}
	if gotAuth != "" {
		t.Fatalf("Anthropic must not send a Bearer Authorization header; got %q", gotAuth)
	}
}

// --- Request serialization (system top-level, content blocks) ---

func TestDo_SerializesRequest(t *testing.T) {
	var body map[string]any
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		writeJSON(w, okResponse())
	})
	if _, err := tx.Do(context.Background(), "dep", chatReq()); err != nil {
		t.Fatal(err)
	}
	if body["system"] != "be terse" {
		t.Fatalf("system not top-level: %v", body["system"])
	}
	if body["max_tokens"].(float64) != 100 {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
	msgs := body["messages"].([]any)
	blocks := msgs[0].(map[string]any)["content"].([]any)
	if blocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("content block = %v", blocks[0])
	}
}

func TestDo_DeterministicSerialization(t *testing.T) {
	var bodies []string
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		writeJSON(w, okResponse())
	})
	for i := 0; i < 5; i++ {
		if _, err := tx.Do(context.Background(), "dep", chatReq()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Fatalf("nondeterministic:\n%s\n%s", bodies[0], bodies[i])
		}
	}
}

func TestDo_PassthroughMerged(t *testing.T) {
	var body map[string]any
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		writeJSON(w, okResponse())
	})
	req := chatReq()
	req.Passthrough = []byte(`{"metadata":{"user":"x"},"custom":"y"}`)
	if _, err := tx.Do(context.Background(), "dep", req); err != nil {
		t.Fatal(err)
	}
	if body["custom"] != "y" {
		t.Fatalf("passthrough not merged: %v", body)
	}
}

func TestDo_MalformedPassthroughIsInvalid(t *testing.T) {
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, okResponse()) })
	req := chatReq()
	req.Passthrough = []byte(`not-json`)
	_, err := tx.Do(context.Background(), "dep", req)
	if providerErr(t, err).Code != "invalid_request_error" {
		t.Fatalf("code = %q", providerErr(t, err).Code)
	}
}

// --- Response parsing (content blocks) ---

func TestDo_ParsesResponse(t *testing.T) {
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"model":       "claude-x",
			"content":     []any{map[string]any{"type": "text", "text": "answer"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 10, "output_tokens": 5, "cache_read_input_tokens": 3},
		})
	})
	resp, err := tx.Do(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	if resp.ModelUsed != "claude-x" || resp.StopReason != "end_turn" {
		t.Fatalf("resp = %+v", resp)
	}
	if len(resp.Content) != 1 || resp.Content[0].Text != "answer" {
		t.Fatalf("content = %+v", resp.Content)
	}
	if resp.Usage.InputTokens == nil || *resp.Usage.InputTokens != 10 || *resp.Usage.CacheReadTokens != 3 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestDo_ParsesToolUse(t *testing.T) {
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"content": []any{map[string]any{
				"type": "tool_use", "id": "toolu_1", "name": "search", "input": map[string]any{"q": "x"},
			}},
			"stop_reason": "tool_use",
		})
	})
	resp, err := tx.Do(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	b := resp.Content[0]
	if b.Type != anthropic.BlockToolUse || b.ToolUseID != "toolu_1" || b.ToolUseName != "search" {
		t.Fatalf("tool_use block = %+v", b)
	}
}

func TestDo_MalformedResponseBody(t *testing.T) {
	tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{not valid`))
	})
	_, err := tx.Do(context.Background(), "dep", chatReq())
	if providerErr(t, err).Code != "malformed_response" {
		t.Fatalf("code = %q", providerErr(t, err).Code)
	}
}

// --- Error classification ---

func TestDo_ClassifiesErrors(t *testing.T) {
	cases := []struct {
		status   int
		body     map[string]any
		wantCode string
	}{
		{429, map[string]any{"error": map[string]any{"type": "rate_limit_error"}}, "rate_limit_error"},
		{529, map[string]any{"error": map[string]any{"type": "overloaded_error"}}, "overloaded_error"},
		{401, map[string]any{"error": map[string]any{"type": "authentication_error"}}, "authentication_error"},
		{400, map[string]any{"error": map[string]any{"type": "invalid_request_error"}}, "invalid_request_error"},
		{500, map[string]any{}, "500"},
	}
	for _, c := range cases {
		tx := newServerTransport(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_ = json.NewEncoder(w).Encode(c.body)
		})
		_, err := tx.Do(context.Background(), "dep", chatReq())
		if providerErr(t, err).Code != c.wantCode {
			t.Fatalf("status %d: code = %q, want %q", c.status, providerErr(t, err).Code, c.wantCode)
		}
	}
}

// --- Timeout / cancellation ---

func blockUntilDone(w http.ResponseWriter, r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-time.After(2 * time.Second):
	}
}

func TestDo_DeadlineExceeded(t *testing.T) {
	tx := newServerTransport(t, blockUntilDone)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := tx.Do(ctx, "dep", chatReq())
	if providerErr(t, err).Code != "timeout" {
		t.Fatalf("code = %q, want timeout", providerErr(t, err).Code)
	}
}

func TestDo_Cancellation(t *testing.T) {
	tx := newServerTransport(t, blockUntilDone)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	_, err := tx.Do(ctx, "dep", chatReq())
	if providerErr(t, err).Code != "cancelled" {
		t.Fatalf("code = %q, want cancelled", providerErr(t, err).Code)
	}
}

// --- helpers ---

func okResponse() map[string]any {
	return map[string]any{
		"model":       "m",
		"content":     []any{map[string]any{"type": "text", "text": "ok"}},
		"stop_reason": "end_turn",
		"usage":       map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
