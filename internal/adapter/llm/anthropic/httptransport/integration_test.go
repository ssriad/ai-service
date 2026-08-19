package httptransport_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
	"github.com/airuntime/platform/internal/adapter/llm/anthropic/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/conformance"
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// TestAdapterOverHTTPTransport_PassesConformance wires the REAL anthropic adapter
// to the REAL HTTP/SSE transport (over httptest, no live network) and runs the
// reusable conformance suite end to end.
func TestAdapterOverHTTPTransport_PassesConformance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == "text/event-stream" {
			serveSSE(w)
			return
		}
		writeJSONResp(w, `{"model":"wire-x","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	defer srv.Close()

	tx, err := httptransport.New(httptransport.Config{BaseURL: srv.URL, APIKey: "k", RequestTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	caps := shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling)
	n := 0
	adapter, err := anthropic.New(anthropic.Config{
		WireModel:        "wire-x",
		Deployment:       "dep_anthropic_1",
		Capabilities:     caps,
		SupportedParams:  shared.SupportedParams{Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true},
		DefaultMaxTokens: 1024,
	}, tx, func() string { n++; return "tc_" + strconv.Itoa(n) })
	if err != nil {
		t.Fatal(err)
	}

	conformance.Run(t, conformance.Harness{
		Port:                 adapter,
		Deployment:           "dep_anthropic_1",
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

func serveSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	f, _ := w.(http.Flusher)
	frames := []string{
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n",
		"event: content_block_start\ndata: {\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"search\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n",
		"event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {}\n\n",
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
