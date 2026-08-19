package anthropic

import (
	"context"
	"strconv"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// fixtureTransport is a non-networked Transport driving the adapter from scripted
// provider responses ([15 §3.13 fixtures]). No HTTP, no SSE, no networking.
type fixtureTransport struct {
	response     Response
	doErr        error
	streamEvents []StreamEvent
	streamErr    error
	lastReq      Request
}

func (f *fixtureTransport) Do(_ context.Context, _ string, req Request) (Response, error) {
	f.lastReq = req
	if f.doErr != nil {
		return Response{}, f.doErr
	}
	return f.response, nil
}

func (f *fixtureTransport) Stream(_ context.Context, _ string, req Request) (StreamReceiver, error) {
	f.lastReq = req
	if f.streamErr != nil {
		return nil, f.streamErr
	}
	return &fixtureReceiver{events: f.streamEvents}, nil
}

type fixtureReceiver struct {
	events []StreamEvent
	pos    int
	midErr error
	closed bool
}

func (r *fixtureReceiver) Recv() (StreamEvent, bool, error) {
	if r.pos >= len(r.events) {
		if r.midErr != nil {
			err := r.midErr
			r.midErr = nil
			return StreamEvent{}, false, err
		}
		return StreamEvent{}, false, nil
	}
	e := r.events[r.pos]
	r.pos++
	return e, true, nil
}

func (r *fixtureReceiver) Close() error { r.closed = true; return nil }

func deterministicMint() func() string {
	n := 0
	return func() string { n++; return "tc_" + strconv.Itoa(n) }
}

func newFixtureAdapter(tx Transport) *Adapter {
	a, err := New(Config{
		WireModel:        "wire-model-x",
		Deployment:       "dep_anthropic_1",
		Capabilities:     shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling),
		SupportedParams:  shared.SupportedParams{Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true},
		DefaultMaxTokens: 1024,
	}, tx, deterministicMint())
	if err != nil {
		panic(err)
	}
	return a
}
