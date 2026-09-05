package recovery

import (
	"context"
	"testing"
	"time"

	busjs "github.com/airuntime/platform/internal/adapter/bus/jetstream"
	"github.com/airuntime/platform/internal/adapter/store/memory"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
	"github.com/airuntime/platform/internal/runtime/relay"
	"github.com/nats-io/nats.go/jetstream"
)

// seed produces n conversations (each enqueues one outbox event) via the real
// application service, so the outbox rows are exactly what production writes.
func seed(t *testing.T, store *memory.Store, n int) {
	t.Helper()
	svc := appconv.New(store, obs.NewNoop())
	for i := 0; i < n; i++ {
		e, err := execctx.Root(execctx.Config{
			Tenant:      tenant("tnt_local"),
			Correlation: "corr",
			Principal:   principalWith(appconv.ScopeStartConversation),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Start(context.Background(), e, "s"); err != nil {
			t.Fatalf("seed start: %v", err)
		}
	}
}

// faultyMarker wraps the store's MarkPublished and fails the first k calls,
// simulating a relay that publishes but crashes before recording success.
type faultyMarker struct {
	*memory.Store
	failFirst int
	calls     int
}

func (f *faultyMarker) MarkPublished(ctx context.Context, ids []string) error {
	f.calls++
	if f.calls <= f.failFirst {
		return errBoom
	}
	return f.Store.MarkPublished(ctx, ids)
}

func TestRelay_RestartAfterPublishDoesNotDuplicate(t *testing.T) {
	js, _ := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	store := memory.New()
	seed(t, store, 1)

	// First run: publishes to JetStream, then the mark FAILS — the crash window.
	crashy := &faultyMarker{Store: store, failFirst: 1}
	r1 := relay.New(relay.FromOutbox(crashy), pub, nil, 10)
	if _, err := r1.RunOnce(context.Background()); err == nil {
		t.Fatal("expected the injected mark failure")
	}
	// The event is on the stream but still unpublished in the outbox.
	if got := streamMsgCount(t, js, busjs.StreamName); got != 1 {
		t.Fatalf("stream has %d msgs after first publish, want 1", got)
	}
	if un, _ := store.Unpublished(context.Background(), 10); len(un) != 1 {
		t.Fatalf("outbox row was marked despite crash; unpublished=%d", len(un))
	}

	// Restart: a fresh relay re-reads the still-unpublished row and re-publishes.
	// JetStream dedups by msg-id, so the stream count stays at 1 (effective-once).
	r2 := relay.New(relay.FromOutbox(store), pub, nil, 10)
	n, err := r2.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("restart run: %v", err)
	}
	if n != 1 {
		t.Fatalf("restart published %d, want 1", n)
	}
	if got := streamMsgCount(t, js, busjs.StreamName); got != 1 {
		t.Fatalf("stream has %d msgs after restart; dedup failed", got)
	}
	// Now the outbox is drained.
	if un, _ := store.Unpublished(context.Background(), 10); len(un) != 0 {
		t.Fatalf("outbox not drained after restart; unpublished=%d", len(un))
	}
}

func TestRelay_AtLeastOnceDeliversEveryEventInOrder(t *testing.T) {
	js, nc := startJetStream(t)
	pub, err := busjs.NewWithJetStream(context.Background(), js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	store := memory.New()
	const total = 25
	seed(t, store, total)

	// A durable consumer to observe delivery order.
	ctx := context.Background()
	cons, err := js.CreateOrUpdateConsumer(ctx, busjs.StreamName, jetstream.ConsumerConfig{
		Durable:       "recovery_test",
		AckPolicy:     jetstream.AckExplicitPolicy,
		FilterSubject: busjs.SubjectStreamPattern,
	})
	if err != nil {
		t.Fatalf("consumer: %v", err)
	}
	_ = nc

	r := relay.New(relay.FromOutbox(store), pub, nil, 7) // small batch: multiple cycles
	drained := 0
	for {
		n, err := r.RunOnce(ctx)
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		drained += n
		if n == 0 {
			break
		}
	}
	if drained != total {
		t.Fatalf("relay drained %d, want %d", drained, total)
	}
	if got := streamMsgCount(t, js, busjs.StreamName); got != total {
		t.Fatalf("stream has %d msgs, want %d", got, total)
	}

	// Consume all and assert ordering matches production order (payloads are the
	// conversation ids, which sort by creation via the ULID-like id).
	var received []string
	msgs, err := cons.Fetch(total, jetstream.FetchMaxWait(3*time.Second))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	for m := range msgs.Messages() {
		env, err := busjs.DecodeEnvelope(m.Data())
		if err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		received = append(received, string(env.Payload))
		_ = m.Ack()
	}
	if len(received) != total {
		t.Fatalf("received %d, want %d", len(received), total)
	}
	for i := 1; i < len(received); i++ {
		if received[i-1] > received[i] {
			t.Fatalf("delivery out of order at %d: %q then %q", i, received[i-1], received[i])
		}
	}
}
