package recovery

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	busjs "github.com/airuntime/platform/internal/adapter/bus/jetstream"
	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// publishOne publishes one relay.Message directly through Publisher,
// bypassing the outbox/relay — these tests exercise the consumer side only.
func publishOne(t *testing.T, pub *busjs.Publisher, id, eventType, tenantID string) {
	t.Helper()
	err := pub.Publish(context.Background(), relay.Message{
		ID: id, Type: eventType, TenantID: tenantID, Correlation: "corr",
		SchemaVersion: 1, Producer: "test", OccurredAt: time.Now(), Payload: []byte(id),
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
}

// recordingHandler collects deliveries and can be scripted to fail a fixed
// number of times before succeeding.
type recordingHandler struct {
	mu         sync.Mutex
	deliveries []ports.Delivery
	failTimes  int
}

func (h *recordingHandler) handle(ctx context.Context, d ports.Delivery) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deliveries = append(h.deliveries, d)
	if h.failTimes > 0 {
		h.failTimes--
		return errBoom
	}
	return nil
}

func (h *recordingHandler) snapshot() []ports.Delivery {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ports.Delivery, len(h.deliveries))
	copy(out, h.deliveries)
	return out
}

func systemEC() *execctx.ExecutionContext {
	return execctx.System(execctx.Config{})
}

func TestConsumer_SubscribeDeliversAndAcks(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_1", "conversation.started", "tnt_a")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "test_consumer"}, h.handle)
	}()

	waitFor(t, func() bool { return len(h.snapshot()) == 1 })
	got := h.snapshot()[0]
	if got.Event.ID != "evt_1" || got.Event.Type != "conversation.started" {
		t.Fatalf("expected evt_1/conversation.started, got %+v", got.Event)
	}
	if got.DeliveryCount != 1 || got.Replayed {
		t.Fatalf("expected DeliveryCount=1, Replayed=false on first delivery, got %+v", got)
	}
}

func TestConsumer_TenantFilterExcludesOtherTenants(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_a", "conversation.started", "tnt_a")
	publishOne(t, pub, "evt_b", "conversation.started", "tnt_b")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "tenant_scoped", TenantID: "tnt_a"}, h.handle)
	}()

	waitFor(t, func() bool { return len(h.snapshot()) >= 1 })
	time.Sleep(300 * time.Millisecond) // give a stray tnt_b delivery a chance to arrive if the filter is broken
	got := h.snapshot()
	if len(got) != 1 || got[0].Event.ID != "evt_a" {
		t.Fatalf("expected exactly evt_a (tnt_a only), got %+v", got)
	}
}

func TestConsumer_NackRedeliversThenSucceeds(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_1", "conversation.started", "tnt_a")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{failTimes: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "flaky"}, h.handle)
	}()

	waitFor(t, func() bool { return len(h.snapshot()) >= 3 })
	got := h.snapshot()
	if len(got) < 3 {
		t.Fatalf("expected at least 3 delivery attempts (2 failures + 1 success), got %d", len(got))
	}
	// Delivery counts strictly increase across redeliveries.
	for i := 1; i < len(got); i++ {
		if got[i].DeliveryCount <= got[i-1].DeliveryCount {
			t.Fatalf("expected increasing delivery counts, got %+v", got)
		}
	}
}

func TestConsumer_MaxDeliveriesExceededMovesToDLQ(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_1", "conversation.started", "tnt_a")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{failTimes: 100} // always fails
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "always_fails"}, h.handle)
	}()

	// Wait for the DLQ subject to receive the dead-lettered event.
	dlqSub, err := js.Conn().SubscribeSync("ai.v1.dlq.always_fails")
	if err != nil {
		t.Fatalf("dlq subscribe: %v", err)
	}
	msg, err := dlqSub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("expected a DLQ entry after max deliveries exceeded, got: %v", err)
	}
	var entry struct {
		DeliveryCount int    `json:"delivery_count"`
		Reason        string `json:"reason"`
		EventID       string `json:"event_id"`
	}
	if err := json.Unmarshal(msg.Data, &entry); err != nil {
		t.Fatalf("decode dlq entry: %v", err)
	}
	if entry.EventID != "evt_1" {
		t.Fatalf("expected the DLQ entry to carry the original event, got %+v", entry)
	}
	if entry.Reason != "INJECTED" {
		t.Fatalf("expected the DLQ entry to carry the failure reason, got %+v", entry)
	}
}

func TestConsumer_ReplayRedeliversHistoryToTheSameHandler(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_1", "conversation.started", "tnt_a")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "replay_target", ReplaySafe: true}, h.handle)
	}()
	waitFor(t, func() bool { return len(h.snapshot()) == 1 })

	if err := cons.Replay(context.Background(), systemEC(), ports.ReplayRequest{ConsumerName: "replay_target", FromSequence: 1}); err != nil {
		t.Fatalf("replay: %v", err)
	}
	waitFor(t, func() bool { return len(h.snapshot()) == 2 })

	got := h.snapshot()
	if got[0].Replayed || !got[1].Replayed {
		t.Fatalf("expected [live, replayed] in order, got %+v", got)
	}
}

func TestConsumer_ReplayRefusedForNonReplaySafeConsumer(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	publishOne(t, pub, "evt_1", "conversation.started", "tnt_a")

	cons := busjs.NewConsumer(js)
	h := &recordingHandler{}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		_ = cons.Subscribe(ctx, systemEC(), ports.ConsumerSpec{Name: "not_replay_safe", ReplaySafe: false}, h.handle)
	}()
	waitFor(t, func() bool { return len(h.snapshot()) == 1 })

	err = cons.Replay(context.Background(), systemEC(), ports.ReplayRequest{ConsumerName: "not_replay_safe", FromSequence: 1})
	if err == nil || perr.AsError(err).Code() != "CONSUMER_NOT_REPLAY_SAFE" {
		t.Fatalf("expected CONSUMER_NOT_REPLAY_SAFE, got %v", err)
	}
}

func TestConsumer_ReplayRefusedForUnregisteredConsumer(t *testing.T) {
	js, _ := startJetStream(t)
	cons := busjs.NewConsumer(js)
	err := cons.Replay(context.Background(), systemEC(), ports.ReplayRequest{ConsumerName: "never_subscribed", FromSequence: 1})
	if err == nil || perr.AsError(err).Code() != "CONSUMER_NOT_REGISTERED" {
		t.Fatalf("expected CONSUMER_NOT_REGISTERED, got %v", err)
	}
}

// waitFor polls cond until it is true or a bounded timeout elapses. Used
// only for asynchronous JetStream delivery, which has no synchronous
// completion signal to await instead.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
