package e2e

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	"github.com/airuntime/platform/internal/adapter/grpcapi"
	"github.com/airuntime/platform/internal/adapter/store/memory"
	adapterstream "github.com/airuntime/platform/internal/adapter/stream"
	"github.com/airuntime/platform/internal/app/ports"
	apprun "github.com/airuntime/platform/internal/app/run"
	appstream "github.com/airuntime/platform/internal/app/stream"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

type runHarness struct {
	client airuntimev1.RunServiceClient
	store  *memory.Store
	stop   func()
}

func newRunHarness(t *testing.T) *runHarness {
	t.Helper()
	hub := adapterstream.NewHub(0)
	store := memory.New(hub)
	svc := appstream.New(adapterstream.NewDegradingSource(store, hub, nil), obs.NewNoop())
	runSvc := apprun.New(store, obs.NewNoop())

	g := grpc.NewServer(testInterceptors().ServerOptions()...)
	grpcapi.NewRunServer(nil, svc, runSvc, nil, memory.NewPlatformAudit(), obs.NewNoop()).Register(g)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = g.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return &runHarness{
		client: airuntimev1.NewRunServiceClient(conn),
		store:  store,
		stop:   func() { _ = conn.Close(); g.Stop() },
	}
}

// serverEC builds an ExecutionContext to append nodes directly to the graph,
// simulating a run producing nodes (StartRun is a later increment).
func serverEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID("tnt_local"), Correlation: "corr"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func appendNode(t *testing.T, store *memory.Store, ec *execctx.ExecutionContext, runID string, typ execution.NodeType, payload []byte) {
	t.Helper()
	err := store.Do(context.Background(), ec, func(tx ports.Tx) error {
		_, e := tx.Graph().Append(context.Background(), ec, ports.AppendNode{RunID: runID, Type: typ, Stage: "s", Payload: payload})
		return e
	})
	if err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
}

func outcomeOK() []byte { return []byte(`{"Success":true}`) }

// TestStreamRun_CatchUpOfCompletedRun: a run whose graph is fully recorded is
// streamed as catch-up and closes at the terminal event. The internal
// PolicyDecision node is never streamed, leaving a legitimate sequence gap.
func TestStreamRun_CatchUpOfCompletedRun(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)

	appendNode(t, h.store, ec, "run_c", execution.NodeStageTransition, nil) // seq 1
	appendNode(t, h.store, ec, "run_c", execution.NodePolicyDecision, nil)  // seq 2 (never streamed)
	appendNode(t, h.store, ec, "run_c", execution.NodeOutcome, outcomeOK()) // seq 3 (terminal)

	ctx, cancel := context.WithTimeout(callCtx("tnt_local", "u"), 3*time.Second)
	defer cancel()
	stream, err := h.client.StreamRun(ctx, &airuntimev1.StreamRunRequest{RunId: "run_c"})
	if err != nil {
		t.Fatalf("StreamRun: %v", err)
	}
	events := recvAll(t, stream)

	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (policy decision excluded): %+v", len(events), events)
	}
	assertEvent(t, events[0], airuntimev1.RunEventType_RUN_EVENT_TYPE_STAGE_COMPLETED, 1)
	assertEvent(t, events[1], airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_COMPLETED, 3) // gap at 2 is correct
}

// TestStreamRun_LivePostCommitDelivery: a node appended AFTER the stream is
// actively receiving is delivered live — proving post-commit emission.
func TestStreamRun_LivePostCommitDelivery(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)

	appendNode(t, h.store, ec, "run_l", execution.NodeStageTransition, nil) // seq 1 (catch-up)

	ctx, cancel := context.WithTimeout(callCtx("tnt_local", "u"), 3*time.Second)
	defer cancel()
	stream, err := h.client.StreamRun(ctx, &airuntimev1.StreamRunRequest{RunId: "run_l"})
	if err != nil {
		t.Fatalf("StreamRun: %v", err)
	}

	// First event is the catch-up stage node.
	first, err := stream.Recv()
	if err != nil {
		t.Fatalf("recv 1: %v", err)
	}
	assertEvent(t, first.GetEvent(), airuntimev1.RunEventType_RUN_EVENT_TYPE_STAGE_COMPLETED, 1)

	// The stream is now past catch-up and draining live. Append a terminal node;
	// it must arrive live and close the stream.
	appendNode(t, h.store, ec, "run_l", execution.NodeOutcome, outcomeOK()) // seq 2 (LIVE)

	second, err := stream.Recv()
	if err != nil {
		t.Fatalf("recv 2 (live): %v", err)
	}
	assertEvent(t, second.GetEvent(), airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_COMPLETED, 2)

	if _, err := stream.Recv(); err != io.EOF {
		t.Fatalf("expected EOF after terminal, got %v", err)
	}
}

// TestStreamRun_ResumeFromSequence: from_sequence resumes strictly after the
// last processed sequence, never renumbering.
func TestStreamRun_ResumeFromSequence(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)

	appendNode(t, h.store, ec, "run_r", execution.NodeStageTransition, nil) // seq 1
	appendNode(t, h.store, ec, "run_r", execution.NodePolicyDecision, nil)  // seq 2 (never streamed)
	appendNode(t, h.store, ec, "run_r", execution.NodeOutcome, outcomeOK()) // seq 3

	ctx, cancel := context.WithTimeout(callCtx("tnt_local", "u"), 3*time.Second)
	defer cancel()
	stream, err := h.client.StreamRun(ctx, &airuntimev1.StreamRunRequest{RunId: "run_r", FromSequence: 1})
	if err != nil {
		t.Fatalf("StreamRun: %v", err)
	}
	events := recvAll(t, stream)
	if len(events) != 1 {
		t.Fatalf("resume from 1 got %d events, want 1", len(events))
	}
	assertEvent(t, events[0], airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_COMPLETED, 3)
}

func recvAll(t *testing.T, stream grpc.ServerStreamingClient[airuntimev1.StreamRunResponse]) []*airuntimev1.RunEvent {
	t.Helper()
	var out []*airuntimev1.RunEvent
	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("recv: %v", err)
		}
		out = append(out, resp.GetEvent())
	}
}

func assertEvent(t *testing.T, ev *airuntimev1.RunEvent, typ airuntimev1.RunEventType, seq int64) {
	t.Helper()
	if ev.GetType() != typ {
		t.Fatalf("event type = %v, want %v", ev.GetType(), typ)
	}
	if ev.GetSequence() != seq {
		t.Fatalf("event sequence = %d, want %d", ev.GetSequence(), seq)
	}
}

// TestStreamRun_IntegratesWithGraphAndRelay: a single committed transaction
// records graph nodes AND an outbox event. StreamRun projects the graph nodes;
// the relay drains the same commit's event to JetStream. Two independent read
// paths over one atomic write ([ADR-0021], [ADR-0032]).
func TestStreamRun_IntegratesWithGraphAndRelay(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)
	ctx := context.Background()

	// One transaction: stage + terminal outcome graph nodes, plus an event.
	if err := h.store.Do(ctx, ec, func(tx ports.Tx) error {
		if _, e := tx.Graph().Append(ctx, ec, ports.AppendNode{RunID: "run_i", Type: execution.NodeStageTransition, Stage: "s"}); e != nil {
			return e
		}
		if _, e := tx.Graph().Append(ctx, ec, ports.AppendNode{RunID: "run_i", Type: execution.NodeOutcome, Payload: outcomeOK()}); e != nil {
			return e
		}
		return tx.Events().Enqueue(ctx, ec, ports.Event{ID: "evt_i", Type: "run.finished", Correlation: "corr"})
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Stream sees the graph projection.
	sctx, cancel := context.WithTimeout(callCtx("tnt_local", "u"), 3*time.Second)
	defer cancel()
	stream, err := h.client.StreamRun(sctx, &airuntimev1.StreamRunRequest{RunId: "run_i"})
	if err != nil {
		t.Fatalf("StreamRun: %v", err)
	}
	events := recvAll(t, stream)
	if len(events) != 2 {
		t.Fatalf("stream got %d events, want 2", len(events))
	}
	assertEvent(t, events[1], airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_COMPLETED, 2)

	// The relay drains the same commit's outbox event.
	if un, _ := h.store.Unpublished(ctx, 10); len(un) != 1 || un[0].ID != "evt_i" {
		t.Fatalf("outbox not as expected: %+v", un)
	}
}
