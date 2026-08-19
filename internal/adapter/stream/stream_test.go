package stream

import (
	"context"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func ec(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID("tnt_a")})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func node(run string, seq int64, typ execution.NodeType) execution.Node {
	return execution.Node{TenantID: "tnt_a", RunID: run, GraphSeq: seq, Type: typ}
}

func TestHub_DeliversCommittedNodesToRunSubscribers(t *testing.T) {
	h := NewHub(8)
	sub := h.Subscribe("tnt_a", "run_1")
	other := h.Subscribe("tnt_a", "run_2")

	h.NodesCommitted([]execution.Node{node("run_1", 1, execution.NodeStageTransition)})

	select {
	case n := <-sub.C():
		if n.GraphSeq != 1 {
			t.Fatalf("got seq %d", n.GraphSeq)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive its run's node")
	}
	// A subscriber for a different run receives nothing.
	select {
	case n := <-other.C():
		t.Fatalf("run_2 subscriber received run_1 node: %+v", n)
	default:
	}
}

func TestHub_LaggedSubscriberIsClosedNotBlocking(t *testing.T) {
	h := NewHub(1) // tiny buffer
	sub := h.Subscribe("tnt_a", "run_1")

	// Publish more than the buffer without draining. Must not block the caller.
	done := make(chan struct{})
	go func() {
		for i := int64(1); i <= 5; i++ {
			h.NodesCommitted([]execution.Node{node("run_1", i, execution.NodeStageTransition)})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("NodesCommitted blocked on a slow subscriber")
	}
	if !sub.Lagged() {
		t.Fatal("expected the overwhelmed subscriber to be marked lagged")
	}
}

// fakeReader stubs the catch-up side.
type fakeReader struct{ nodes []execution.Node }

func (f fakeReader) RunNodes(_ context.Context, _ *execctx.ExecutionContext, _ string) ([]execution.Node, error) {
	return f.nodes, nil
}
func (f fakeReader) History(_ context.Context, _ *execctx.ExecutionContext, _ string) ([]execution.Node, error) {
	return nil, nil
}

var _ ports.GraphReader = fakeReader{}

func TestDegradingSource_CatchUpThenLiveNoDuplicateAtSeam(t *testing.T) {
	h := NewHub(16)
	// Catch-up snapshot already has seq 1..2.
	reader := fakeReader{nodes: []execution.Node{
		node("run_1", 1, execution.NodeStageTransition),
		node("run_1", 2, execution.NodeStageTransition),
	}}
	src := NewDegradingSource(reader, h, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := src.Nodes(ctx, ec(t), "run_1", 0)
	if err != nil {
		t.Fatalf("nodes: %v", err)
	}

	// Read the two catch-up nodes.
	got := []int64{(<-ch).GraphSeq, (<-ch).GraphSeq}
	if got[0] != 1 || got[1] != 2 {
		t.Fatalf("catch-up = %v, want [1 2]", got)
	}

	// Live: publish seq 2 (duplicate of catch-up — must be skipped) then seq 3
	// (terminal). Only seq 3 should arrive, and the channel then closes.
	h.NodesCommitted([]execution.Node{node("run_1", 2, execution.NodeStageTransition)}) // dup
	h.NodesCommitted([]execution.Node{node("run_1", 3, execution.NodeOutcome)})         // terminal

	n, ok := <-ch
	if !ok {
		t.Fatal("channel closed before terminal")
	}
	if n.GraphSeq != 3 {
		t.Fatalf("live seq = %d, want 3 (dup at seam must be skipped)", n.GraphSeq)
	}
	if _, ok := <-ch; ok {
		t.Fatal("channel must close after the terminal node")
	}
}
