package eventconsumer

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

type fakeConsumer struct {
	lastSpec    ports.ConsumerSpec
	deliveries  []ports.Delivery
	subscribeFn func(ctx context.Context, spec ports.ConsumerSpec, handler ports.Handler) error
}

func (f *fakeConsumer) Subscribe(ctx context.Context, ec *execctx.ExecutionContext, spec ports.ConsumerSpec, handler ports.Handler) error {
	f.lastSpec = spec
	if f.subscribeFn != nil {
		return f.subscribeFn(ctx, spec, handler)
	}
	for _, d := range f.deliveries {
		if err := handler(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeConsumer) Replay(ctx context.Context, ec *execctx.ExecutionContext, req ports.ReplayRequest) error {
	return nil
}

func ecWithScope(t *testing.T, scopes ...string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: "p1", Scopes: scopes}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

func TestNew_RequiresConsumer(t *testing.T) {
	if _, err := New(nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "EVENTCONSUMER_PORT_REQUIRED" {
		t.Fatalf("expected EVENTCONSUMER_PORT_REQUIRED, got %v", err)
	}
}

func TestSubscribe_RequiresScope(t *testing.T) {
	svc, err := New(&fakeConsumer{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	err = svc.Subscribe(context.Background(), ecWithScope(t), SubscribeRequest{}, func(ports.Delivery) error { return nil })
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}
}

func TestSubscribe_DerivesConsumerNameFromTenantAndPrincipal(t *testing.T) {
	fc := &fakeConsumer{}
	svc, err := New(fc, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Subscribe(context.Background(), ecWithScope(t, ScopeSubscribe), SubscribeRequest{}, func(ports.Delivery) error { return nil }); err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	want := "sub_tnt_p1"
	if fc.lastSpec.Name != want {
		t.Fatalf("consumer name = %q, want %q", fc.lastSpec.Name, want)
	}
	if fc.lastSpec.TenantID != "tnt" {
		t.Fatalf("expected the spec scoped to the caller's tenant, got %q", fc.lastSpec.TenantID)
	}
	if !fc.lastSpec.ReplaySafe {
		t.Fatal("expected a gRPC-subscribed consumer to be replay-safe (redelivery over the wire is safely repeatable)")
	}
}

func TestSubscribe_PassesThroughEventTypesAndFromSequence(t *testing.T) {
	fc := &fakeConsumer{}
	svc, err := New(fc, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	req := SubscribeRequest{EventTypes: []string{"conversation.started"}, FromSequence: 42}
	if err := svc.Subscribe(context.Background(), ecWithScope(t, ScopeSubscribe), req, func(ports.Delivery) error { return nil }); err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if len(fc.lastSpec.EventTypes) != 1 || fc.lastSpec.EventTypes[0] != "conversation.started" {
		t.Fatalf("expected event types to pass through, got %+v", fc.lastSpec.EventTypes)
	}
	if fc.lastSpec.FromSequence != 42 {
		t.Fatalf("expected from_sequence to pass through, got %d", fc.lastSpec.FromSequence)
	}
}

func TestSubscribe_DeliversToSendSequentially(t *testing.T) {
	fc := &fakeConsumer{deliveries: []ports.Delivery{
		{Event: ports.Event{ID: "evt_1"}},
		{Event: ports.Event{ID: "evt_2"}},
	}}
	svc, err := New(fc, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = svc.Subscribe(context.Background(), ecWithScope(t, ScopeSubscribe), SubscribeRequest{}, func(d ports.Delivery) error {
		got = append(got, d.Event.ID)
		return nil
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if len(got) != 2 || got[0] != "evt_1" || got[1] != "evt_2" {
		t.Fatalf("expected [evt_1, evt_2] in order, got %+v", got)
	}
}

// TestSubscribe_SendFailurePropagatesAsError proves a transport failure
// (send returning an error, e.g. a broken gRPC stream) surfaces as the
// Subscribe call's own error rather than being silently swallowed.
func TestSubscribe_SendFailurePropagatesAsError(t *testing.T) {
	fc := &fakeConsumer{deliveries: []ports.Delivery{{Event: ports.Event{ID: "evt_1"}}}}
	svc, err := New(fc, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	sendErr := perr.New(perr.Unavailable, "STREAM_BROKEN")
	err = svc.Subscribe(context.Background(), ecWithScope(t, ScopeSubscribe), SubscribeRequest{}, func(ports.Delivery) error {
		return sendErr
	})
	if err == nil || perr.AsError(err).Code() != "STREAM_BROKEN" {
		t.Fatalf("expected the send failure to propagate, got %v", err)
	}
}
