package memory

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	domain "github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func tid(s string) shared.TenantID { return shared.TenantID(s) }

func mustEC(t *testing.T, tenant string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: tid(tenant)})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

func TestTenantIsolation_GetAcrossTenantsIsNotFound(t *testing.T) {
	s := New()
	ctx := context.Background()

	ecA := mustEC(t, "tnt_a")
	conv, _ := domain.New("conv_1", tid("tnt_a"), "secret")
	if err := s.Do(ctx, ecA, func(tx ports.Tx) error {
		return tx.Conversations().Save(ctx, ecA, conv)
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	ecB := mustEC(t, "tnt_b")
	err := s.Do(ctx, ecB, func(tx ports.Tx) error {
		_, gerr := tx.Conversations().Get(ctx, ecB, "conv_1")
		return gerr
	})
	if err == nil {
		t.Fatal("cross-tenant Get returned a row; isolation breached")
	}
	if perr.AsError(err).Class() != perr.NotFound {
		t.Fatalf("cross-tenant Get = %s, want NotFound", perr.AsError(err).Class())
	}

	if err := s.Do(ctx, ecA, func(tx ports.Tx) error {
		got, gerr := tx.Conversations().Get(ctx, ecA, "conv_1")
		if gerr != nil {
			return gerr
		}
		if got.Subject != "secret" {
			t.Fatalf("subject = %q", got.Subject)
		}
		return nil
	}); err != nil {
		t.Fatalf("owner Get: %v", err)
	}
}

func TestRollback_OnErrorNoStateGraphOrEvents(t *testing.T) {
	s := New()
	ctx := context.Background()
	ec := mustEC(t, "tnt_a")

	sentinel := perr.New(perr.Invalid, "FORCED")
	err := s.Do(ctx, ec, func(tx ports.Tx) error {
		conv, _ := domain.New("conv_x", tid("tnt_a"), "x")
		_ = tx.Conversations().Save(ctx, ec, conv)
		_, _ = tx.Graph().Append(ctx, ec, ports.AppendNode{RunID: "run_x", Type: "StageTransition"})
		_ = tx.Events().Enqueue(ctx, ec, ports.Event{ID: "e1", Type: "t"})
		return sentinel // abort
	})
	if err != sentinel {
		t.Fatalf("expected sentinel, got %v", err)
	}
	if len(s.Events()) != 0 {
		t.Fatalf("aborted tx leaked %d events", len(s.Events()))
	}
	nodes, _ := s.RunNodes(ctx, ec, "run_x")
	if len(nodes) != 0 {
		t.Fatalf("aborted tx leaked %d graph nodes", len(nodes))
	}
	_ = s.Do(ctx, ec, func(tx ports.Tx) error {
		if _, gerr := tx.Conversations().Get(ctx, ec, "conv_x"); gerr == nil {
			t.Fatal("aborted tx leaked state")
		}
		return nil
	})
}

func TestGraphSequences_AllocateGaplessAndContiguous(t *testing.T) {
	s := New()
	ctx := context.Background()
	ec := mustEC(t, "tnt_a")

	// Two runs against one durable instance: graph_seq restarts per run,
	// history_seq continues across the instance.
	appendTwo := func(runID, inst string) {
		if err := s.Do(ctx, ec, func(tx ports.Tx) error {
			for i := 0; i < 2; i++ {
				if _, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
					RunID: runID, WorkflowInstanceID: inst,
					Type: "StageTransition", ReplayRelevant: true,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendTwo("run_1", "inst_1")
	appendTwo("run_2", "inst_1")

	r1, _ := s.RunNodes(ctx, ec, "run_1")
	if len(r1) != 2 || r1[0].GraphSeq != 1 || r1[1].GraphSeq != 2 {
		t.Fatalf("run_1 graph_seq not gapless from 1: %+v", seqs(r1, true))
	}
	r2, _ := s.RunNodes(ctx, ec, "run_2")
	if len(r2) != 2 || r2[0].GraphSeq != 1 || r2[1].GraphSeq != 2 {
		t.Fatalf("run_2 graph_seq not gapless from 1: %+v", seqs(r2, true))
	}
	hist, _ := s.History(ctx, ec, "inst_1")
	got := seqs(hist, false)
	want := []int64{1, 2, 3, 4}
	if len(got) != len(want) {
		t.Fatalf("history_seq len = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("history_seq = %v, want contiguous %v", got, want)
		}
	}
}

func seqs(ns []execution.Node, graph bool) []int64 {
	out := make([]int64, len(ns))
	for i, n := range ns {
		if graph {
			out[i] = n.GraphSeq
		} else {
			out[i] = n.HistorySeq
		}
	}
	return out
}

// TestGraphSequences_UniquenessProperty is the unit-level form of the
// cross-partition uniqueness property test mandated by A5 I5 / [ADR-0041]: the
// transactional allocator — not a live unique index — is the authoritative
// guarantor of globally-unique (run, graph_seq) and (instance, history_seq).
// It appends many nodes across many runs sharing one instance and asserts no
// duplicate sequence key exists.
func TestGraphSequences_UniquenessProperty(t *testing.T) {
	s := New()
	ctx := context.Background()
	ec := mustEC(t, "tnt_a")

	const runs, perRun = 20, 15
	for r := 0; r < runs; r++ {
		runID := "run_" + itoa(int64(r))
		if err := s.Do(ctx, ec, func(tx ports.Tx) error {
			for i := 0; i < perRun; i++ {
				if _, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
					RunID: runID, WorkflowInstanceID: "inst_shared",
					Type: "StageTransition", ReplayRelevant: true,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// (run_id, graph_seq) globally unique.
	seenGraph := map[string]bool{}
	// (instance_id, history_seq) globally unique.
	seenHist := map[int64]bool{}
	for r := 0; r < runs; r++ {
		nodes, _ := s.RunNodes(ctx, ec, "run_"+itoa(int64(r)))
		if len(nodes) != perRun {
			t.Fatalf("run %d has %d nodes, want %d", r, len(nodes), perRun)
		}
		for _, n := range nodes {
			key := n.RunID + "#" + itoa(n.GraphSeq)
			if seenGraph[key] {
				t.Fatalf("duplicate (run,graph_seq): %s", key)
			}
			seenGraph[key] = true
		}
	}
	hist, _ := s.History(ctx, ec, "inst_shared")
	if len(hist) != runs*perRun {
		t.Fatalf("instance history has %d nodes, want %d", len(hist), runs*perRun)
	}
	for i, n := range hist {
		if seenHist[n.HistorySeq] {
			t.Fatalf("duplicate (instance,history_seq): %d", n.HistorySeq)
		}
		seenHist[n.HistorySeq] = true
		// Contiguity from 1.
		if n.HistorySeq != int64(i+1) {
			t.Fatalf("history_seq not contiguous at %d: got %d", i, n.HistorySeq)
		}
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
