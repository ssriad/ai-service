package stream_test

import (
	"context"
	"testing"

	appstream "github.com/airuntime/platform/internal/app/stream"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	streamdom "github.com/airuntime/platform/internal/domain/stream"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

func ec(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID("tnt_local")})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// fakeSource is an in-test stub of ports.RunNodeSource. The app service depends
// on the port, never on the hub/store adapter ([03 §9.1]).
type fakeSource struct{ nodes []execution.Node }

func (f fakeSource) Nodes(_ context.Context, _ *execctx.ExecutionContext, _ string, from int64) (<-chan execution.Node, error) {
	ch := make(chan execution.Node)
	go func() {
		defer close(ch)
		for _, n := range f.nodes {
			if n.GraphSeq <= from {
				continue
			}
			ch <- n
		}
	}()
	return ch, nil
}

func TestStream_ProjectsNodesAndExcludesInternal(t *testing.T) {
	src := fakeSource{nodes: []execution.Node{
		{RunID: "run_1", GraphSeq: 1, Type: execution.NodeStageTransition, Stage: "s1"},
		{RunID: "run_1", GraphSeq: 2, Type: execution.NodePolicyDecision}, // recorded, not streamed
		{RunID: "run_1", GraphSeq: 3, Type: execution.NodeOutcome, Payload: []byte(`{"Success":true}`)},
	}}
	svc := appstream.New(src, obs.NewNoop())

	var got []streamdom.Event
	err := svc.Stream(context.Background(), ec(t), "run_1", 0, func(e streamdom.Event) error {
		got = append(got, e)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 (policy decision excluded)", len(got))
	}
	if got[0].Type != streamdom.EventStageCompleted || got[1].Type != streamdom.EventRunCompleted {
		t.Fatalf("types: %s, %s", got[0].Type, got[1].Type)
	}
	// Real graph_seq preserved; gap at 2 is correct ([16 §3.4.2]).
	if got[0].Sequence != 1 || got[1].Sequence != 3 {
		t.Fatalf("sequences = %d,%d, want 1,3", got[0].Sequence, got[1].Sequence)
	}
}

func TestStream_FromSequenceResumesAfterPoint(t *testing.T) {
	src := fakeSource{nodes: []execution.Node{
		{RunID: "run_1", GraphSeq: 1, Type: execution.NodeStageTransition},
		{RunID: "run_1", GraphSeq: 3, Type: execution.NodeOutcome, Payload: []byte(`{"Success":true}`)},
	}}
	svc := appstream.New(src, obs.NewNoop())

	var got []int64
	_ = svc.Stream(context.Background(), ec(t), "run_1", 1, func(e streamdom.Event) error {
		got = append(got, e.Sequence)
		return nil
	})
	if len(got) != 1 || got[0] != 3 {
		t.Fatalf("resume from 1 = %v, want [3]", got)
	}
}
