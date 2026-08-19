package httptransport

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/airuntime/platform/internal/adapter/llm/openai"
)

// Stream executes a streaming chat completion and returns a receiver of decoded
// provider stream events ([15 §3.6]). It POSTs with stream=true and reads the
// SSE body incrementally, so backpressure propagates to the provider — the body
// is only read as fast as the consumer calls Recv. Establishing the stream is one
// attempt (no retry, [15 I7]); a non-2xx status becomes a *openai.ProviderError.
func (t *Transport) Stream(ctx context.Context, deployment string, req openai.Request) (openai.StreamReceiver, error) {
	req.Stream = true
	body, err := encodeRequest(req)
	if err != nil {
		return nil, t.encodeErr(err)
	}

	reqCtx, cancel := t.withDeadline(ctx)
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.cfg.BaseURL+"/chat/completions", strings.NewReader(string(body)))
	if err != nil {
		cancel()
		return nil, &openai.ProviderError{Code: "request_build_error", Raw: []byte(err.Error())}
	}
	t.setHeaders(httpReq, len(body))
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := t.client.Do(httpReq)
	if err != nil {
		cancel()
		return nil, t.transportError(reqCtx, err)
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		cancel()
		return nil, t.statusError(resp)
	}

	return &sseReceiver{
		body:    resp.Body,
		scanner: newSSEScanner(resp.Body),
		cancel:  cancel,
	}, nil
}

// sseReceiver decodes an OpenAI-compatible SSE stream into provider StreamEvents.
// It is single-consumer (one stream, one goroutine), matching the adapter's
// stream contract. Close cancels the request context (propagating cancellation to
// the provider, [15 I9]) and closes the body.
type sseReceiver struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	cancel  context.CancelFunc
	// toolIndexToProvID maps a streamed tool-call array index to the provider id
	// seen for it, since OpenAI sends the id only on the first fragment and later
	// fragments carry only the index.
	toolIndexToProvID map[int]string
	done              bool
}

// Recv returns the next decoded provider event. It reads SSE frames until it
// produces one event, the stream signals completion ([DONE]), or the underlying
// read fails/ends. A read error mid-stream is returned so the adapter can
// terminate with a normalized error ([15 I15]).
func (r *sseReceiver) Recv() (openai.StreamEvent, bool, error) {
	if r.done {
		return openai.StreamEvent{}, false, nil
	}
	for r.scanner.Scan() {
		line := r.scanner.Text()
		data, ok := sseData(line)
		if !ok {
			continue // comment, event:, blank, or non-data line
		}
		if data == "[DONE]" {
			r.done = true
			return openai.StreamEvent{}, false, nil
		}
		event, produced, err := r.decodeFrame([]byte(data))
		if err != nil {
			// A malformed data frame is skipped rather than fatal — a well-formed
			// stream may interleave keep-alives; a truly broken frame yields no
			// event and we continue, and a stream that never finishes is caught by
			// the adapter's silent-closure guard.
			continue
		}
		if produced {
			return event, true, nil
		}
	}
	// Scanner ended. A read error (including context cancellation/deadline)
	// surfaces so the adapter terminates with an error chunk; a clean EOF returns
	// ok=false and the adapter's guard synthesizes a terminal if no finish came.
	if err := r.scanner.Err(); err != nil {
		return openai.StreamEvent{}, false, r.mapReadError(err)
	}
	r.done = true
	return openai.StreamEvent{}, false, nil
}

// Close cancels the request and closes the body, releasing the connection and
// propagating cancellation to the provider ([15 I9]).
func (r *sseReceiver) Close() error {
	r.cancel()
	return r.body.Close()
}

func (r *sseReceiver) mapReadError(err error) error {
	switch {
	case strings.Contains(err.Error(), context.Canceled.Error()):
		return &openai.ProviderError{Code: "cancelled", Raw: []byte(err.Error())}
	case strings.Contains(err.Error(), context.DeadlineExceeded.Error()):
		return &openai.ProviderError{Code: "timeout", Raw: []byte(err.Error())}
	default:
		return &openai.ProviderError{Code: "stream_read_error", Raw: []byte(err.Error())}
	}
}

// --- SSE frame decoding ---

// chatChunk is one OpenAI streaming chunk (choices[].delta form).
type chatChunk struct {
	Choices []chunkChoice `json:"choices"`
	Usage   *jsonUsage    `json:"usage"`
}

type chunkChoice struct {
	Delta        chunkDelta `json:"delta"`
	FinishReason *string    `json:"finish_reason"`
}

type chunkDelta struct {
	Content   string            `json:"content"`
	ToolCalls []chunkToolCall   `json:"tool_calls"`
	Reasoning string            `json:"reasoning"`
}

type chunkToolCall struct {
	Index    int               `json:"index"`
	ID       string            `json:"id"`
	Function chunkToolFunction `json:"function"`
}

type chunkToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// decodeFrame converts one SSE data payload into a provider StreamEvent. produced
// is false when the frame carries nothing the adapter needs (e.g. an empty
// keep-alive delta). A frame may carry content, a tool-call fragment, usage, or a
// finish reason; the adapter's normalizer handles each.
func (r *sseReceiver) decodeFrame(data []byte) (openai.StreamEvent, bool, error) {
	var chunk chatChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return openai.StreamEvent{}, false, err
	}
	if r.toolIndexToProvID == nil {
		r.toolIndexToProvID = make(map[int]string)
	}

	// Usage-only frame (OpenAI sends a final chunk with usage and empty choices).
	if len(chunk.Choices) == 0 {
		if chunk.Usage != nil {
			u := decodeUsage(chunk.Usage)
			return openai.StreamEvent{Usage: &u}, true, nil
		}
		return openai.StreamEvent{}, false, nil
	}

	choice := chunk.Choices[0]
	ev := openai.StreamEvent{}
	produced := false

	if choice.Delta.Content != "" {
		ev.ContentDelta = choice.Delta.Content
		produced = true
	}

	if len(choice.Delta.ToolCalls) > 0 {
		tc := choice.Delta.ToolCalls[0]
		provID := tc.ID
		if provID == "" {
			// Later fragment: recover the provider id from the index.
			provID = r.toolIndexToProvID[tc.Index]
		} else {
			r.toolIndexToProvID[tc.Index] = provID
		}
		ev.ToolCallDelta = &openai.ToolCallDelta{
			ProviderID:   provID,
			Name:         tc.Function.Name,
			ArgsFragment: tc.Function.Arguments,
		}
		produced = true
	}

	if choice.FinishReason != nil && *choice.FinishReason != "" {
		ev.FinishReason = *choice.FinishReason
		produced = true
	}

	// A frame may also carry a trailing usage block alongside choices.
	if chunk.Usage != nil {
		u := decodeUsage(chunk.Usage)
		ev.Usage = &u
		produced = true
	}

	return ev, produced, nil
}

// --- SSE line scanner ---

// newSSEScanner returns a scanner that reads the SSE body line by line, with a
// generous buffer for large content frames.
func newSSEScanner(body io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024) // up to 4 MiB per line
	return sc
}

// sseData returns the payload of a "data:" SSE line and whether the line was a
// data line. Per the SSE spec, a single optional space after the colon is
// stripped.
func sseData(line string) (string, bool) {
	const prefix = "data:"
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimPrefix(line, prefix), " "), true
}
