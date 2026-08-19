package openai

import (
	"context"
	"strconv"

	"github.com/airuntime/platform/internal/adapter/llm/shared"
	"github.com/airuntime/platform/internal/domain/model"
)

// fixtureTransport is a non-networked Transport driving the adapter from scripted
// provider responses ([15 §3.13 fixtures]). It performs NO HTTP, NO SSE, NO
// networking — it returns canned wire values, so the adapter's translation logic
// is exercised in isolation. This is exactly the fixture-based conformance [15]
// separates from the live run (deferred to the transport increment).
type fixtureTransport struct {
	response    Response
	doErr       error
	streamEvents []StreamEvent
	streamErr   error
	embed       EmbedResponse
	embedErr    error
	// lastReq captures the compiled request for assertion.
	lastReq   Request
	lastEmbed EmbedRequest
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

func (f *fixtureTransport) Embed(_ context.Context, _ string, req EmbedRequest) (EmbedResponse, error) {
	f.lastEmbed = req
	if f.embedErr != nil {
		return EmbedResponse{}, f.embedErr
	}
	return f.embed, nil
}

// fixtureReceiver replays scripted stream events. midErr, if set, is returned
// after the events are exhausted, simulating a mid-stream transport failure.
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

// deterministicMint returns a minter producing tc_1, tc_2, ... for reproducible
// tool-call IDs in tests ([15 I13] property, deterministically checkable).
func deterministicMint() func() string {
	n := 0
	return func() string { n++; return "tc_" + strconv.Itoa(n) }
}

// newFixtureAdapter builds an adapter over a fixture transport with a standard
// capability set and a deterministic minter.
func newFixtureAdapter(tx Transport) *Adapter {
	a, err := New(Config{
		WireModel:  "wire-model-x",
		Deployment: "dep_openai_1",
		Capabilities: shared.DeclareCapabilities(
			model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput,
		),
		SupportedParams: shared.SupportedParams{
			Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true,
		},
	}, tx, deterministicMint())
	if err != nil {
		panic(err)
	}
	return a
}
