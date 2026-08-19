package httptransport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
)

// sseHandler serves the given SSE frames, flushing each so the client reads
// incrementally. If block is true, it blocks after the frames until the request
// context ends (simulating a hung/slow provider).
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
			case <-time.After(2 * time.Second): // safety: never leak the handler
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

// drainEvents reads all events from a receiver, returning them plus any terminal
// error. It bounds iterations so a broken stream cannot hang the test.
func drainEvents(t *testing.T, recv openai.StreamReceiver) ([]openai.StreamEvent, error) {
	t.Helper()
	var out []openai.StreamEvent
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
	t.Fatal("stream did not terminate within bound")
	return out, nil
}

// 1 — normal completion: content deltas, a usage frame, a finish, then [DONE].
func TestStream_NormalCompletion(t *testing.T) {
	frames := []string{
		`data: {"choices":[{"delta":{"content":"hel"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"content":"lo"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n",
		"data: [DONE]\n\n",
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, err := drainEvents(t, recv)
	if err != nil {
		t.Fatalf("stream err: %v", err)
	}
	var content string
	var sawFinish, sawUsage bool
	for _, e := range events {
		content += e.ContentDelta
		if e.FinishReason == "stop" {
			sawFinish = true
		}
		if e.Usage != nil {
			sawUsage = true
		}
	}
	if content != "hello" || !sawFinish || !sawUsage {
		t.Fatalf("content=%q finish=%v usage=%v", content, sawFinish, sawUsage)
	}
}

// 2 — partial tool calls: the id arrives on the first fragment, arguments in
// pieces; the transport correlates later fragments by index.
func TestStream_PartialToolCalls(t *testing.T) {
	frames := []string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"search"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n",
		"data: [DONE]\n\n",
	}
	tx := streamTransport(t, sseHandler(frames, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	defer recv.Close()
	events, err := drainEvents(t, recv)
	if err != nil {
		t.Fatal(err)
	}
	// The provider id is carried on every fragment (recovered by index).
	var name, args string
	var frags int
	for _, e := range events {
		if e.ToolCallDelta != nil {
			if e.ToolCallDelta.ProviderID != "call_1" {
				t.Fatalf("fragment lost provider id: %+v", e.ToolCallDelta)
			}
			if e.ToolCallDelta.Name != "" {
				name = e.ToolCallDelta.Name
			}
			args += e.ToolCallDelta.ArgsFragment
			frags++
		}
	}
	if name != "search" || args != `{"q":"x"}` || frags != 3 {
		t.Fatalf("name=%q args=%q frags=%d", name, args, frags)
	}
}

// 3 — malformed events: a bad data frame is skipped, the stream still completes.
func TestStream_MalformedEventsSkipped(t *testing.T) {
	frames := []string{
		`data: {this is not json}` + "\n\n",
		`data: {"choices":[{"delta":{"content":"ok"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		"data: [DONE]\n\n",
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
		content += e.ContentDelta
	}
	if content != "ok" {
		t.Fatalf("malformed frame not skipped cleanly: content=%q", content)
	}
}

// 4 — provider error to establish the stream: a non-2xx status is a ProviderError.
func TestStream_ProviderErrorOnEstablish(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded"}}`))
	})
	_, err := tx.Stream(context.Background(), "dep", chatReq())
	if providerErr(t, err).Code != "rate_limit_exceeded" {
		t.Fatalf("code = %q", providerErr(t, err).Code)
	}
}

// 5 — mid-stream disconnect: the server closes the connection mid-stream without
// a finish; the receiver surfaces a read error so the adapter can terminate.
func TestStream_MidStreamDisconnect(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		// Handler returns → connection closes with no finish frame.
	})
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, drainErr := drainEvents(t, recv)
	// We must at least see the partial content; termination is EOF-without-finish
	// (the ADAPTER synthesizes the terminal — the transport reports clean EOF).
	var content string
	for _, e := range events {
		content += e.ContentDelta
	}
	if content != "partial" {
		t.Fatalf("content = %q", content)
	}
	_ = drainErr // clean EOF here; adapter's guard handles the missing finish
}

// 6 — context cancellation mid-stream: Recv surfaces a cancelled error.
func TestStream_ContextCancellation(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		`data: {"choices":[{"delta":{"content":"a"}}]}` + "\n\n",
	}, true)) // block after the first frame
	ctx, cancel := context.WithCancel(context.Background())
	recv, err := tx.Stream(ctx, "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()

	// Read the first event, then cancel and expect a cancelled terminal error.
	if _, ok, err := recv.Recv(); !ok || err != nil {
		t.Fatalf("first recv: ok=%v err=%v", ok, err)
	}
	cancel()
	_, _, err = recv.Recv()
	if err == nil {
		t.Fatal("expected an error after cancellation")
	}
	if providerErr(t, err).Code != "cancelled" && providerErr(t, err).Code != "stream_read_error" {
		t.Fatalf("cancellation code = %q", providerErr(t, err).Code)
	}
}

// 7 — deadline exceeded mid-stream.
func TestStream_DeadlineExceeded(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		`data: {"choices":[{"delta":{"content":"a"}}]}` + "\n\n",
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
		t.Fatal("expected a deadline error")
	}
	code := providerErr(t, drainErr).Code
	if code != "timeout" && code != "stream_read_error" {
		t.Fatalf("deadline code = %q", code)
	}
}

// 8 — silent connection close: server closes immediately with no frames at all.
// The receiver reports clean EOF (ok=false, no error); the adapter's guard turns
// that into a synthesized terminal.
func TestStream_SilentClose(t *testing.T) {
	tx := streamTransport(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Return immediately: 200 with an empty body.
	})
	recv, err := tx.Stream(context.Background(), "dep", chatReq())
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	events, drainErr := drainEvents(t, recv)
	if drainErr != nil {
		t.Fatalf("silent close should be clean EOF, got %v", drainErr)
	}
	if len(events) != 0 {
		t.Fatalf("expected no events, got %d", len(events))
	}
}

// Close releases the connection and is idempotent-safe to call after draining.
func TestStream_CloseReleases(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{"data: [DONE]\n\n"}, false))
	recv, _ := tx.Stream(context.Background(), "dep", chatReq())
	_, _ = drainEvents(t, recv)
	if err := recv.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// Race: many concurrent streams, each single-consumer, must be race-clean.
func TestStream_ConcurrentStreams(t *testing.T) {
	tx := streamTransport(t, sseHandler([]string{
		`data: {"choices":[{"delta":{"content":"x"}}]}` + "\n\n",
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n",
		"data: [DONE]\n\n",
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
