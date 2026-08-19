package httptransport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
)

// Stream executes a streaming messages request and returns a receiver of decoded
// provider events ([15 §3.6]). It reads the SSE body incrementally (backpressure
// propagates to the provider). One attempt to establish (no retry, [15 I7]); a
// non-2xx status becomes a *anthropic.ProviderError.
func (t *Transport) Stream(ctx context.Context, deployment string, req anthropic.Request) (anthropic.StreamReceiver, error) {
	req.Stream = true
	body, err := encodeRequest(req)
	if err != nil {
		return nil, t.encodeErr(err)
	}

	reqCtx, cancel := t.withDeadline(ctx)
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, t.cfg.BaseURL+"/messages", strings.NewReader(string(body)))
	if err != nil {
		cancel()
		return nil, &anthropic.ProviderError{Code: "request_build_error", Raw: []byte(err.Error())}
	}
	t.setHeaders(httpReq, len(body))
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := t.client.Do(httpReq)
	if err != nil {
		cancel()
		return nil, t.transportError(err)
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		cancel()
		return nil, t.statusError(resp)
	}

	return &sseReceiver{body: resp.Body, scanner: newSSEScanner(resp.Body), cancel: cancel}, nil
}

// sseReceiver decodes an Anthropic SSE stream into provider StreamEvents. Anthropic
// frames are "event: <type>" + "data: <json>" pairs. It is single-consumer. Close
// cancels the request context (propagating cancellation, [15 I9]) and closes the
// body.
type sseReceiver struct {
	body    io.ReadCloser
	scanner *bufio.Scanner
	cancel  context.CancelFunc
	// curEvent is the "event:" type of the frame currently being read.
	curEvent string
	// blockIndexType maps a content-block index to its type ("text"|"tool_use"),
	// so a content_block_delta routes to the right normalization.
	blockIndexType map[int]string
	done           bool
}

// Recv returns the next decoded provider event, reading SSE lines until one frame
// produces an event, the stream stops (message_stop), or the read ends/fails.
func (r *sseReceiver) Recv() (anthropic.StreamEvent, bool, error) {
	if r.done {
		return anthropic.StreamEvent{}, false, nil
	}
	if r.blockIndexType == nil {
		r.blockIndexType = make(map[int]string)
	}
	for r.scanner.Scan() {
		line := r.scanner.Text()
		if ev, ok := sseField(line, "event:"); ok {
			r.curEvent = ev
			continue
		}
		data, ok := sseField(line, "data:")
		if !ok {
			continue // blank line, ping comment, or unrelated field
		}
		event, produced, stop, err := r.decodeFrame(r.curEvent, []byte(data))
		if err != nil {
			// A provider error FRAME (event: error) is a real mid-stream failure to
			// propagate; a JSON-parse error on a data frame is a malformed frame we
			// skip ([15 §3.6]: tolerate noise, surface genuine errors).
			var pe *anthropic.ProviderError
			if errors.As(err, &pe) {
				r.done = true
				return anthropic.StreamEvent{}, false, pe
			}
			continue
		}
		if stop {
			r.done = true
			return anthropic.StreamEvent{}, false, nil
		}
		if produced {
			return event, true, nil
		}
	}
	if err := r.scanner.Err(); err != nil {
		return anthropic.StreamEvent{}, false, r.mapReadError(err)
	}
	r.done = true
	return anthropic.StreamEvent{}, false, nil
}

// Close cancels the request and closes the body ([15 I9]).
func (r *sseReceiver) Close() error {
	r.cancel()
	return r.body.Close()
}

func (r *sseReceiver) mapReadError(err error) error {
	switch {
	case strings.Contains(err.Error(), context.Canceled.Error()):
		return &anthropic.ProviderError{Code: "cancelled", Raw: []byte(err.Error())}
	case strings.Contains(err.Error(), context.DeadlineExceeded.Error()):
		return &anthropic.ProviderError{Code: "timeout", Raw: []byte(err.Error())}
	default:
		return &anthropic.ProviderError{Code: "stream_read_error", Raw: []byte(err.Error())}
	}
}

// --- Anthropic SSE frame decoding ---

type frameContentBlockStart struct {
	Index int `json:"index"`
	Block struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
}

type frameContentBlockDelta struct {
	Index int `json:"index"`
	Delta struct {
		Type        string `json:"type"` // "text_delta" | "input_json_delta"
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
	} `json:"delta"`
}

type frameMessageDelta struct {
	Delta struct {
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage *jsonUsage `json:"usage"`
}

type frameError struct {
	Error jsonError `json:"error"`
}

// decodeFrame converts one SSE (event,data) pair into a provider StreamEvent.
// produced is false for frames the adapter ignores (message_start, ping,
// content_block_stop); stop is true on message_stop.
func (r *sseReceiver) decodeFrame(eventType string, data []byte) (ev anthropic.StreamEvent, produced bool, stop bool, err error) {
	switch eventType {
	case "content_block_start":
		var f frameContentBlockStart
		if err := json.Unmarshal(data, &f); err != nil {
			return ev, false, false, err
		}
		r.blockIndexType[f.Index] = f.Block.Type
		if f.Block.Type == "tool_use" {
			ev.ToolUseStart = &anthropic.ToolUseStart{ProviderID: f.Block.ID, Name: f.Block.Name, Index: f.Index}
			return ev, true, false, nil
		}
		return ev, false, false, nil

	case "content_block_delta":
		var f frameContentBlockDelta
		if err := json.Unmarshal(data, &f); err != nil {
			return ev, false, false, err
		}
		switch f.Delta.Type {
		case "text_delta":
			ev.TextDelta = f.Delta.Text
			return ev, ev.TextDelta != "", false, nil
		case "input_json_delta":
			ev.ToolInputDelta = &anthropic.ToolInputDelta{Index: f.Index, PartialJSON: f.Delta.PartialJSON}
			return ev, true, false, nil
		}
		return ev, false, false, nil

	case "message_delta":
		var f frameMessageDelta
		if err := json.Unmarshal(data, &f); err != nil {
			return ev, false, false, err
		}
		ev.StopReason = f.Delta.StopReason
		if f.Usage != nil {
			u := decodeUsage(f.Usage)
			ev.Usage = &u
		}
		return ev, ev.StopReason != "" || ev.Usage != nil, false, nil

	case "message_stop":
		return ev, false, true, nil

	case "error":
		var f frameError
		if err := json.Unmarshal(data, &f); err != nil {
			return ev, false, false, err
		}
		// A mid-stream error frame surfaces as a read error so the adapter
		// terminates with a normalized error chunk.
		return ev, false, false, &anthropic.ProviderError{Code: nonEmpty(f.Error.Type, "stream_error"), Raw: data}

	default:
		// message_start, ping, content_block_stop, unknown: nothing to emit.
		return ev, false, false, nil
	}
}

// --- SSE line scanner ---

func newSSEScanner(body io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return sc
}

// sseField returns the value of a named SSE field line (e.g. "data:") with a
// single optional leading space stripped, and whether the line matched.
func sseField(line, field string) (string, bool) {
	if !strings.HasPrefix(line, field) {
		return "", false
	}
	return strings.TrimPrefix(strings.TrimPrefix(line, field), " "), true
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
