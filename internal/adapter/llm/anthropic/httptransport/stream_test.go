package httptransport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
)

// sseHandler serves Anthropic SSE frames (event:/data: pairs), flushing each. If
// block is true it blocks after the frames until the request context ends (with a
// safety timer so the handler never leaks).
func sseHandler(frames []string, block bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, f := range frames {
			_, _ = w.Write([]byte(f))
			if flusher != nil {
				flusher.Flush()
			}
		}
		if block {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func streamTransport(t *testing.T, h http.HandlerFunc) *Transport {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tx, err := New(Config{BaseURL: srv.URL, APIKey: "k", RequestTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func drainEvents(t *testing.T, recv anthropic.StreamReceiver) ([]anthropic.StreamEvent, error) {
	t.Helper()
	var out []anthropic.StreamEvent
	for i := 0; i < 1000; i++ {
		ev, ok, err := recv.Recv()
		if err != nil {
			return out, err
		}
		if !ok {
			return out, nil
		}
		out = append(out, ev)
	}
	t.Fatal("stream did not terminate")
	return out, nil
}

// frame builds an Anthropic SSE frame (event + data).
func frame(event, data string) string {
	return "event: " + event + "\ndata: " + data + "\n\n"
}

// 1 — normal completion.
func TestStream_NormalCompletion(t *testing.T) {
	frames := []string{
		frame("message_start", `{"type":"message_start"}`),
		frame("content_block_start", `{"index":0,"content_block":{"type":"text"}}`),
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"hel"}}`),
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"lo"}}`),
		frame("content_block_stop", `{"index":0}`),
		frame("message_delta", `{"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`),
		frame("message_stop", `{"type":"message_stop"}`),
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, err := drainEvents(t, recv)
	if err != nil {
		t.Fatal(err)
	}
	var content, stop string
	var usage bool
	for _, e := range events {
		content += e.TextDelta
		if e.StopReason != "" {
			stop = e.StopReason
		}
		if e.Usage != nil {
			usage = true
		}
	}
	if content != "hello" || stop != "end_turn" || !usage {
		t.Fatalf("content=%q stop=%q usage=%v", content, stop, usage)
	}
}

// 2 — partial tool calls (tool_use start + input_json_delta fragments).
func TestStream_PartialToolCalls(t *testing.T) {
	frames := []string{
		frame("content_block_start", `{"index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"search"}}`),
		frame("content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}}`),
		frame("content_block_delta", `{"index":1,"delta":{"type":"input_json_delta","partial_json":"\"x\"}"}}`),
		frame("content_block_stop", `{"index":1}`),
		frame("message_delta", `{"delta":{"stop_reason":"tool_use"}}`),
		frame("message_stop", `{}`),
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	defer recv.Close()
	events, err := drainEvents(t, recv)
	if err != nil {
		t.Fatal(err)
	}
	var name, args string
	var frags int
	for _, e := range events {
		if e.ToolUseStart != nil {
			name = e.ToolUseStart.Name
			if e.ToolUseStart.ProviderID != "toolu_1" {
				t.Fatalf("tool id lost: %+v", e.ToolUseStart)
			}
		}
		if e.ToolInputDelta != nil {
			args += e.ToolInputDelta.PartialJSON
			frags++
		}
	}
	if name != "search" || args != `{"q":"x"}` || frags != 2 {
		t.Fatalf("name=%q args=%q frags=%d", name, args, frags)
	}
}

// 3 — malformed events are skipped.
func TestStream_MalformedEventsSkipped(t *testing.T) {
	frames := []string{
		frame("content_block_delta", `{not json`),
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"ok"}}`),
		frame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
		frame("message_stop", `{}`),
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	defer recv.Close()
	events, err := drainEvents(t, recv)
	if err != nil {
		t.Fatal(err)
	}
	var content string
	for _, e := range events {
		content += e.TextDelta
	}
	if content != "ok" {
		t.Fatalf("content = %q", content)
	}
}

// 4 — provider error to establish.
func TestStream_ProviderErrorOnEstablish(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error"}}`))
	})
	_, err := tx.Stream(context.Background(), "dep", chatReq())
	if providerErr(t, err).Code != "rate_limit_error" {
		t.Fatalf("code = %q", providerErr(t, err).Code)
	}
}

// 5 — mid-stream error FRAME (Anthropic event: error) propagates as an error.
func TestStream_MidStreamErrorFrame(t *testing.T) {
	frames := []string{
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"partial"}}`),
		frame("error", `{"error":{"type":"overloaded_error","message":"overloaded"}}`),
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	defer recv.Close()
	_, err := drainEvents(t, recv)
	if err == nil {
		t.Fatal("expected a mid-stream error")
	}
	if providerErr(t, err).Code != "overloaded_error" {
		t.Fatalf("mid-stream error code = %q", providerErr(t, err).Code)
	}
}

// 6 — context cancellation mid-stream.
func TestStream_ContextCancellation(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"a"}}`),
	}, true))
	ctx, cancel := context.WithCancel(context.Background())
	recv, err := tx.Stream(ctx, "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	if _, ok, err := recv.Recv(); !ok || err != nil {
		t.Fatalf("first recv: ok=%v err=%v", ok, err)
	}
	cancel()
	_, _, err = recv.Recv()
	if err == nil {
		t.Fatal("expected error after cancellation")
	}
	code := providerErr(t, err).Code
	if code != "cancelled" && code != "stream_read_error" {
		t.Fatalf("cancel code = %q", code)
	}
}

// 7 — deadline exceeded mid-stream.
func TestStream_DeadlineExceeded(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"a"}}`),
	}, true))
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	recv, err := tx.Stream(ctx, "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	_, drainErr := drainEvents(t, recv)
	if drainErr == nil {
		t.Fatal("expected deadline error")
	}
	code := providerErr(t, drainErr).Code
	if code != "timeout" && code != "stream_read_error" {
		t.Fatalf("deadline code = %q", code)
	}
}

// 8 — silent close: empty body, clean EOF.
func TestStream_SilentClose(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	})
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, drainErr := drainEvents(t, recv)
	if drainErr != nil {
		t.Fatalf("silent close should be clean EOF: %v", drainErr)
	}
	if len(events) != 0 {
		t.Fatalf("expected no events, got %d", len(events))
	}
}

// mid-stream disconnect: connection closes without message_stop.
func TestStream_MidStreamDisconnect(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"partial"}}`)))
		if flusher != nil {
			flusher.Flush()
		}
		// return → close without message_stop
	})
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, _ := drainEvents(t, recv)
	var content string
	for _, e := range events {
		content += e.TextDelta
	}
	if content != "partial" {
		t.Fatalf("content = %q", content)
	}
}

func TestStream_CloseReleases(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{frame("message_stop", `{}`)}, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	_, _ = drainEvents(t, recv)
	if err := recv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// Race: many concurrent streams.
func TestStream_ConcurrentStreams(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		frame("content_block_delta", `{"index":0,"delta":{"type":"text_delta","text":"x"}}`),
		frame("message_delta", `{"delta":{"stop_reason":"end_turn"}}`),
		frame("message_stop", `{}`),
	}, false))
	done := make(chan struct{})
	for g := 0; g < 16; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 20; i++ {
				recv, err := tx.Stream(context.Background(), "dep", chatReq())
				if err != nil {
					t.Errorf("stream: %v", err)
					return
				}
				_, _ = drainEvents(t, recv)
				_ = recv.Close()
			}
		}()
	}
	for g := 0; g < 16; g++ {
		<-done
	}
}
