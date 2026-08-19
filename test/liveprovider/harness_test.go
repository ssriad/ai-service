package liveprovider_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
)

// The live runner is skipped without credentials, which means the code that
// actually performs a live run would otherwise never execute in CI — and an
// untested runner is exactly the thing that breaks the first time someone
// depends on it, during a release.
//
// These tests point the REAL runner at a local server that speaks each
// provider's wire protocol. That exercises the whole live path — settings,
// adapter construction, transport, HTTP, SSE, conformance — with only the
// remote endpoint substituted. It does NOT replace a live run against the
// provider ([15 §3.13] is explicit that only a live run verifies the
// declarations match reality); it proves the mechanism works before it is
// pointed at production.

// TestLiveRunner_WorksAgainstOpenAIProtocol drives the live path end to end.
func TestLiveRunner_WorksAgainstOpenAIProtocol(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "test-key")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	settings := SettingsFor(TargetOpenAI)
	if !settings.Configured() {
		t.Fatal("settings should be configured from the environment")
	}

	n := 0
	adapter, err := BuildAdapter(settings, func() string {
		n++
		return "call_" + strconv.Itoa(n)
	})
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}

	conformance.Run(t, conformance.Harness{
		Port:                 adapter,
		Deployment:           settings.Deployment,
		DeclaredCapabilities: settings.Capabilities(),
		CompleteRequest:      liveRequest(),
		EC:                   liveEC,
	})
}

// TestLiveRunner_WorksAgainstAnthropicProtocol drives the same path for the
// second adapter — the same suite, no exemption ([14 I15]).
func TestLiveRunner_WorksAgainstAnthropicProtocol(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(anthropicHandler))
	defer srv.Close()

	t.Setenv("LIVE_ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("LIVE_ANTHROPIC_API_KEY", "test-key")
	t.Setenv("LIVE_ANTHROPIC_WIRE_MODEL", "test-model")

	settings := SettingsFor(TargetAnthropic)
	n := 0
	adapter, err := BuildAdapter(settings, func() string {
		n++
		return "call_" + strconv.Itoa(n)
	})
	if err != nil {
		t.Fatalf("BuildAdapter: %v", err)
	}

	conformance.Run(t, conformance.Harness{
		Port:                 adapter,
		Deployment:           settings.Deployment,
		DeclaredCapabilities: settings.Capabilities(),
		CompleteRequest:      liveRequest(),
		EC:                   liveEC,
	})
}

// The live runner must send the credential it was configured with — a run that
// silently authenticated as something else would verify the wrong thing.
func TestLiveRunner_SendsConfiguredCredential(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotAuth == "" {
			gotAuth = r.Header.Get("Authorization")
		}
		openAIHandler(w, r)
	}))
	defer srv.Close()

	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "sk-configured")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	adapter, err := BuildAdapter(SettingsFor(TargetOpenAI),
		func() string { return "id" })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Complete(t.Context(), liveEC(), liveRequest()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer sk-configured" {
		t.Fatalf("Authorization = %q, want the configured credential", gotAuth)
	}
}

// --- Minimal provider-protocol servers ---

func openAIHandler(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		if streamRequested(r) {
			writeOpenAISSE(w)
			return
		}
		writeJSON(w, `{"model":"test-model","choices":[{"message":{"content":"ok"},`+
			`"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":2}}`)
	case strings.HasSuffix(r.URL.Path, "/embeddings"):
		writeJSON(w, `{"model":"test-model","data":[{"index":0,"embedding":[0.1,0.2]}],`+
			`"usage":{"prompt_tokens":3}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func anthropicHandler(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/messages") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if streamRequested(r) {
		writeAnthropicSSE(w)
		return
	}
	writeJSON(w, `{"model":"test-model","content":[{"type":"text","text":"ok"}],`+
		`"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":2}}`)
}

// streamRequested reports whether the request body asked for streaming.
func streamRequested(r *http.Request) bool {
	var body struct {
		Stream bool `json:"stream"`
	}
	if r.Body == nil {
		return false
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	return body.Stream
}

func writeJSON(w http.ResponseWriter, payload string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(payload))
}

func writeOpenAISSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	frames := []string{
		`data: {"choices":[{"delta":{"content":"ok"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":2}}`,
		`data: [DONE]`,
	}
	for _, f := range frames {
		_, _ = w.Write([]byte(f + "\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func writeAnthropicSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	frames := []string{
		"event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":8}}}",
		"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\"}}",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}",
		"event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}",
		"event: message_stop\ndata: {}",
	}
	for _, f := range frames {
		_, _ = w.Write([]byte(f + "\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
}
