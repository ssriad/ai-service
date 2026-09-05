package grpcapi

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	appeventconsumer "github.com/airuntime/platform/internal/app/eventconsumer"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

type fakeEventConsumer struct {
	deliveries []ports.Delivery
	lastSpec   ports.ConsumerSpec
}

func (f *fakeEventConsumer) Subscribe(ctx context.Context, ec *execctx.ExecutionContext, spec ports.ConsumerSpec, handler ports.Handler) error {
	f.lastSpec = spec
	for _, d := range f.deliveries {
		if err := handler(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeEventConsumer) Replay(ctx context.Context, ec *execctx.ExecutionContext, req ports.ReplayRequest) error {
	return nil
}

// fakeSubscribeStream is a minimal grpc.ServerStreamingServer[SubscribeResponse]
// fake — it only needs Context() and Send(), matching how the interceptor
// order tests fake a ServerStream.
type fakeSubscribeStream struct {
	ctx  context.Context
	sent []*airuntimev1.SubscribeResponse
}

func (f *fakeSubscribeStream) Send(r *airuntimev1.SubscribeResponse) error {
	f.sent = append(f.sent, r)
	return nil
}
func (f *fakeSubscribeStream) Context() context.Context       { return f.ctx }
func (f *fakeSubscribeStream) SendMsg(m any) error            { return nil }
func (f *fakeSubscribeStream) RecvMsg(m any) error            { return nil }
func (f *fakeSubscribeStream) SetHeader(_ metadata.MD) error  { return nil }
func (f *fakeSubscribeStream) SendHeader(_ metadata.MD) error { return nil }
func (f *fakeSubscribeStream) SetTrailer(_ metadata.MD)       {}

func TestEventServer_Subscribe_RequiresTenant(t *testing.T) {
	s := NewEventServer(nil, &fakePlatformAuditWriter{}, obs.NewNoop())
	stream := &fakeSubscribeStream{ctx: context.Background()}
	err := s.Subscribe(&airuntimev1.SubscribeRequest{}, stream)
	if err == nil {
		t.Fatal("expected an error when no tenant claim is present")
	}
	if code := errDetailCode(t, err); code != "TENANT_REQUIRED" {
		t.Fatalf("expected TENANT_REQUIRED, got %q", code)
	}
}

func TestEventServer_Subscribe_NotConfiguredIsUnimplemented(t *testing.T) {
	s := NewEventServer(nil, &fakePlatformAuditWriter{}, obs.NewNoop())
	stream := &fakeSubscribeStream{ctx: ctxWithScopedClaims("tnt", "p1", appeventconsumer.ScopeSubscribe)}
	err := s.Subscribe(&airuntimev1.SubscribeRequest{}, stream)
	if err == nil {
		t.Fatal("expected an error when the service is not configured")
	}
	if code := errDetailCode(t, err); code != "SUBSCRIBE_NOT_CONFIGURED" {
		t.Fatalf("expected SUBSCRIBE_NOT_CONFIGURED, got %q", code)
	}
}

func TestEventServer_Subscribe_MapsDeliveriesOntoTheWire(t *testing.T) {
	fc := &fakeEventConsumer{deliveries: []ports.Delivery{
		{Event: ports.Event{ID: "evt_1", Type: "conversation.started", Payload: []byte("conv_1")}, StreamSequence: 7},
	}}
	svc, err := appeventconsumer.New(fc, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	s := NewEventServer(svc, &fakePlatformAuditWriter{}, obs.NewNoop())

	stream := &fakeSubscribeStream{ctx: ctxWithScopedClaims("tnt", "p1", appeventconsumer.ScopeSubscribe)}
	if err := s.Subscribe(&airuntimev1.SubscribeRequest{}, stream); err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if len(stream.sent) != 1 {
		t.Fatalf("expected exactly 1 delivered event, got %d", len(stream.sent))
	}
	got := stream.sent[0].GetEvent()
	if got.GetEventId() != "evt_1" || got.GetEventType() != "conversation.started" {
		t.Fatalf("expected evt_1/conversation.started, got %+v", got)
	}
	if got.GetSequence() != 7 {
		t.Fatalf("expected sequence 7, got %d", got.GetSequence())
	}
	if string(got.GetPayload()) != "conv_1" {
		t.Fatalf("expected payload to round-trip, got %q", got.GetPayload())
	}
}
