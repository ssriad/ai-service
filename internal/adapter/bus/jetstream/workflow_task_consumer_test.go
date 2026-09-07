package jetstream

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/runtime/relay"
)

var errFakeHandlerFailure = perr.New(perr.Internal, "TEST_FAKE_HANDLER_FAILURE")

// startEmbeddedJetStream mirrors test/integration's own helper — an
// embedded NATS server with JetStream, no external dependency.
func startEmbeddedJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	dir := t.TempDir()
	srv, err := server.NewServer(&server.Options{Port: -1, JetStream: true, StoreDir: dir})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS not ready")
	}
	t.Cleanup(srv.Shutdown)

	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

func TestWorkflowTaskConsumer_DeliversPublishedTask(t *testing.T) {
	js := startEmbeddedJetStream(t)
	pub, err := NewWorkflowTaskPublisherWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}

	task := relay.TaskPayload{InstanceID: "wi1", NodeID: "n1", Attempt: 0}
	payload, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(context.Background(), relay.Message{
		ID: "wt1", TenantID: "tnt1", Correlation: "wi1", Payload: payload,
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	consumer := NewWorkflowTaskConsumer(js)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var got []relay.TaskPayload
	var gotDeliveryCount int
	done := make(chan struct{})
	go func() {
		_ = consumer.Consume(ctx, func(_ context.Context, p relay.TaskPayload, deliveryCount int) error {
			mu.Lock()
			got = append(got, p)
			gotDeliveryCount = deliveryCount
			mu.Unlock()
			close(done)
			return nil
		})
	}()

	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("handler was never called")
	}
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 delivery, got %d: %+v", len(got), got)
	}
	if got[0] != task {
		t.Fatalf("payload mismatch: got %+v, want %+v", got[0], task)
	}
	if gotDeliveryCount != 1 {
		t.Fatalf("expected delivery count 1 on first delivery, got %d", gotDeliveryCount)
	}
}

func TestWorkflowTaskConsumer_HandlerErrorRedeliversWithIncrementedCount(t *testing.T) {
	js := startEmbeddedJetStream(t)
	pub, err := NewWorkflowTaskPublisherWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}

	payload, err := json.Marshal(relay.TaskPayload{InstanceID: "wi2", NodeID: "n1", Attempt: 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Publish(context.Background(), relay.Message{
		ID: "wt2", TenantID: "tnt1", Correlation: "wi2", Payload: payload,
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	consumer := NewWorkflowTaskConsumer(js)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var mu sync.Mutex
	var deliveryCounts []int
	secondDelivery := make(chan struct{})
	go func() {
		_ = consumer.Consume(ctx, func(_ context.Context, p relay.TaskPayload, deliveryCount int) error {
			mu.Lock()
			deliveryCounts = append(deliveryCounts, deliveryCount)
			n := len(deliveryCounts)
			mu.Unlock()
			if n == 1 {
				return errFakeHandlerFailure
			}
			if n == 2 {
				close(secondDelivery)
			}
			return nil
		})
	}()

	select {
	case <-secondDelivery:
	case <-time.After(7 * time.Second):
		t.Fatal("handler was not redelivered after returning an error")
	}
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if len(deliveryCounts) < 2 {
		t.Fatalf("expected at least 2 deliveries, got %d", len(deliveryCounts))
	}
	if deliveryCounts[0] != 1 || deliveryCounts[1] != 2 {
		t.Fatalf("expected delivery counts [1, 2, ...], got %+v", deliveryCounts)
	}
}

func TestWorkflowTaskConsumer_RejectsNilHandler(t *testing.T) {
	js := startEmbeddedJetStream(t)
	consumer := NewWorkflowTaskConsumer(js)
	if err := consumer.Consume(context.Background(), nil); err == nil {
		t.Fatal("expected an error for a nil handler")
	}
}
