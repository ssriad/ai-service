package httptransport_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
	"github.com/airuntime/platform/internal/adapter/llm/openai"
	"github.com/airuntime/platform/internal/adapter/llm/openai/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// TestAdapterOverHTTPTransport_PassesConformance wires the REAL openai adapter to
// the REAL HTTP/SSE transport (over httptest, no live network) and runs the
// reusable conformance suite end to end — proving the full stack (canonical →
// adapter → transport → HTTP → SSE → adapter → canonical) conforms.
func TestAdapterOverHTTPTransport_PassesConformance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat/completions":
			if streamRequested(r) {
				serveSSE(w)
				return
			}
			writeJSONResp(w, `{"model":"wire-x","choices":[{"message":{"content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
		case "/embeddings":
			writeJSONResp(w, `{"model":"wire-x","data":[{"index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	tx, err := httptransport.New(httptransport.Config{BaseURL: srv.URL, APIKey: "k", RequestTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	caps := shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput)
	n := 0
	adapter, err := openai.New(openai.Config{
		WireModel:       "wire-x",
		Deployment:      "dep_openai_1",
		Capabilities:    caps,
		SupportedParams: shared.SupportedParams{Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true},
	}, tx, func() string { n++; return "tc_" + strconv.Itoa(n) })
	if err != nil {
		t.Fatal(err)
	}

	conformance.Run(t, conformance.Harness{
		Port:                 adapter,
		Deployment:           "dep_openai_1",
		DeclaredCapabilities: caps,
		CompleteRequest: model.CompleteRequest{
			Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}},
		},
		EC: func() *execctx.ExecutionContext {
			e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c"})
			return e
		},
	})
}

func streamRequested(r *http.Request) bool {
	return r.Header.Get("Accept") == "text/event-stream"
}

func serveSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	f, _ := w.(http.Flusher)
	frames := []string{
		`data: {"choices":[{"delta":{"content":"hel"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"content":"lo"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"search"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		"data: [DONE]\n\n",
	}
	for _, fr := range frames {
		_, _ = w.Write([]byte(fr))
		if f != nil {
			f.Flush()
		}
	}
}

func writeJSONResp(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}
