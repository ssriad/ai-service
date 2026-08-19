package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	busjs "github.com/airuntime/platform/internal/adapter/bus/jetstream"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/runtime/relay"
)

func startJS(t *testing.T) natsjs.JetStream {
	t.Helper()
	srv, err := server.NewServer(&server.Options{Port: -1, JetStream: true, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatalf("nats server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats not ready")
	}
	t.Cleanup(srv.Shutdown)
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := natsjs.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

// TestVerticalSlice_ProducesGraphAndPublishesEvent extends the end-to-end slice:
// a successful gRPC request must (1) leave a persisted, replay-relevant
// Execution Graph entry and (2) have its event delivered to JetStream when the
// relay runs — the full path from public API through persistence to the bus.
func TestVerticalSlice_ProducesGraphAndPublishesEvent(t *testing.T) {
	h := newHarness(t)
	defer h.stop()
	ctx := context.Background()

	resp, err := h.client.CreateConversation(
		deadlined(t, callCtx("tnt_local", "user-1", appconv.ScopeStartConversation)),
		&airuntimev1.CreateConversationRequest{Subject: "hello", IdempotencyKey: "idem-graph"})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	convID := resp.GetConversationId()

	// (1) Persisted Execution Graph: the conversation's durable timeline has its
	// replay-relevant history — a StageTransition then a terminal Outcome.
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID("tnt_local")})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := h.store.History(ctx, ec, convID)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("graph history has %d nodes, want 2", len(nodes))
	}
	if nodes[0].HistorySeq != 1 || nodes[1].HistorySeq != 2 {
		t.Fatalf("history_seq not contiguous: %d,%d", nodes[0].HistorySeq, nodes[1].HistorySeq)
	}
	if nodes[1].Type != "Outcome" {
		t.Fatalf("terminal node type = %q, want Outcome", nodes[1].Type)
	}

	// (2) Published through the relay to JetStream.
	js := startJS(t)
	pub, err := busjs.NewWithJetStream(ctx, js)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	r := relay.New(relay.FromOutbox(h.store), pub, nil, 10)
	n, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if n != 1 {
		t.Fatalf("relay published %d, want 1", n)
	}

	stream, err := js.Stream(ctx, busjs.StreamName)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("stream has %d msgs, want 1", info.State.Msgs)
	}
	if un, _ := h.store.Unpublished(ctx, 10); len(un) != 0 {
		t.Fatalf("outbox not drained: %d unpublished", len(un))
	}
}
