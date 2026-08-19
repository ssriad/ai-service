package execution

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

func outcomeReason(success bool, reason string) []byte {
	b, _ := json.Marshal(OutcomePayload{Success: success, Reason: reason})
	return b
}

// runNodes is a run-scoped graph (graph_seq order), deliberately mixing a
// non-replay-relevant internal node in — a run's nodes are NOT the contiguous
// per-instance history that Replay validates.
func runNodes() []Node {
	return []Node{
		{GraphSeq: 1, Type: NodeStageTransition, Stage: "s"},
		{GraphSeq: 2, Type: NodePolicyDecision}, // internal, not replay-relevant
		{GraphSeq: 3, Type: NodeOutcome, Payload: outcomeReason(true, "done")},
	}
}

func TestRunSnapshot_DeterministicRepeatedFolds(t *testing.T) {
	a := RunSnapshot(runNodes())
	b := RunSnapshot(runNodes())
	if a != b {
		t.Fatalf("snapshot not deterministic: %+v vs %+v", a, b)
	}
	if a.Phase != PhaseSucceeded || !a.Terminal {
		t.Fatalf("phase=%s terminal=%v, want succeeded/terminal", a.Phase, a.Terminal)
	}
	if a.LastGraphSeq != 3 || a.NodeCount != 3 || a.OutcomeReason != "done" {
		t.Fatalf("unexpected snapshot: %+v", a)
	}
}

// RunSnapshot must be insensitive to when nodes were inserted: a graph folded
// as one slice equals the same graph folded in two appends, because folding is
// pure over the node sequence, not over insertion timing.
func TestRunSnapshot_IndependentOfInsertionTiming(t *testing.T) {
	full := runNodes()
	whole := RunSnapshot(full)

	// Simulate an incremental build: fold the same nodes accumulated one by one.
	var acc []Node
	var incremental Snapshot
	for _, n := range full {
		acc = append(acc, n)
		incremental = RunSnapshot(acc)
	}
	if incremental != whole {
		t.Fatalf("timing-dependent: incremental %+v != whole %+v", incremental, whole)
	}
}

func TestRunSnapshot_NoSideEffectsOnInput(t *testing.T) {
	nodes := runNodes()
	before := make([]Node, len(nodes))
	copy(before, nodes)
	_ = RunSnapshot(nodes)
	for i := range nodes {
		// Node holds a []byte payload, so compare field-wise rather than with ==.
		if nodes[i].GraphSeq != before[i].GraphSeq || nodes[i].Type != before[i].Type ||
			nodes[i].Stage != before[i].Stage || !bytes.Equal(nodes[i].Payload, before[i].Payload) {
			t.Fatalf("input mutated at %d: %+v -> %+v", i, before[i], nodes[i])
		}
	}
}

func TestRunSnapshot_FailureOutcome(t *testing.T) {
	s := RunSnapshot([]Node{
		{GraphSeq: 1, Type: NodeStageTransition},
		{GraphSeq: 2, Type: NodeOutcome, Payload: outcomeReason(false, "boom")},
	})
	if s.Phase != PhaseFailed || s.OutcomeReason != "boom" {
		t.Fatalf("unexpected: %+v", s)
	}
}

func TestRunSnapshot_EmptyIsPending(t *testing.T) {
	s := RunSnapshot(nil)
	if s.Phase != PhasePending || s.NodeCount != 0 || s.Terminal {
		t.Fatalf("unexpected empty snapshot: %+v", s)
	}
}

// A partial graph (no terminal yet) reports Running, not a terminal phase.
func TestRunSnapshot_PartialGraphIsRunning(t *testing.T) {
	s := RunSnapshot([]Node{
		{GraphSeq: 1, Type: NodeStageTransition},
		{GraphSeq: 2, Type: NodeGeneration},
	})
	if s.Phase != PhaseRunning || s.Terminal {
		t.Fatalf("partial graph should be running, got %+v", s)
	}
	if s.LastGraphSeq != 2 {
		t.Fatalf("last graph seq = %d, want 2", s.LastGraphSeq)
	}
}

// Monotonic progression: as the graph grows, the phase advances
// pending -> running -> terminal and never moves backward.
func TestRunSnapshot_MonotonicProgression(t *testing.T) {
	full := []Node{
		{GraphSeq: 1, Type: NodeStageTransition},
		{GraphSeq: 2, Type: NodeGeneration},
		{GraphSeq: 3, Type: NodeOutcome, Payload: outcomeReason(true, "ok")},
	}
	rank := map[Phase]int{PhasePending: 0, PhaseRunning: 1, PhaseSucceeded: 2, PhaseFailed: 2}
	prev := -1
	for i := 0; i <= len(full); i++ {
		s := RunSnapshot(full[:i])
		if rank[s.Phase] < prev {
			t.Fatalf("phase regressed at prefix %d: %s", i, s.Phase)
		}
		prev = rank[s.Phase]
	}
}

// A completed run never regresses: once a terminal Outcome is folded, a further
// node (e.g. arriving via a concurrent append) is IGNORED, not folded — so the
// snapshot stays terminal and cannot reach an impossible intermediate state.
func TestRunSnapshot_CompletedRunDoesNotRegress(t *testing.T) {
	withTrailing := []Node{
		{GraphSeq: 1, Type: NodeStageTransition},
		{GraphSeq: 2, Type: NodeOutcome, Payload: outcomeReason(true, "done")},
		{GraphSeq: 3, Type: NodeStageTransition}, // trailing node after terminal
	}
	s := RunSnapshot(withTrailing)
	if s.Phase != PhaseSucceeded || !s.Terminal {
		t.Fatalf("completed run regressed: %+v", s)
	}
	if s.LastGraphSeq != 2 || s.NodeCount != 2 {
		t.Fatalf("folded past terminal: %+v", s)
	}
}

// An unknown/future node type is treated as generic activity and never
// interpreted or errored — the snapshot algorithm is independent of future
// planner node types unless they are explicitly mapped in Reduce.
func TestRunSnapshot_UnknownFutureNodeIsGenericActivity(t *testing.T) {
	s := RunSnapshot([]Node{
		{GraphSeq: 1, Type: NodeType("SomeFuturePlannerNode")},
	})
	if s.Phase != PhaseRunning || s.Terminal {
		t.Fatalf("unknown node mishandled: %+v", s)
	}
}

// Replay equivalence: for a graph that is ALSO a valid contiguous instance
// history (replay-relevant, history_seq contiguous from 1), the run snapshot's
// terminal phase matches what Replay derives. The two functions solve different
// problems but must agree on the outcome where both are defined.
func TestRunSnapshot_ReplayEquivalenceOnValidHistory(t *testing.T) {
	nodes := []Node{
		{GraphSeq: 1, HistorySeq: 1, ReplayRelevant: true, Type: NodeStageTransition},
		{GraphSeq: 2, HistorySeq: 2, ReplayRelevant: true, Type: NodeOutcome, Payload: outcomeReason(true, "done")},
	}
	snap := RunSnapshot(nodes)
	rs, err := Replay(nodes)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if snap.Phase != rs.Phase || snap.Terminal != rs.Terminal {
		t.Fatalf("snapshot %+v disagrees with replay %+v", snap, rs)
	}
}

func TestRunSnapshot_TracksLatestOccurredAt(t *testing.T) {
	t0 := time.Unix(100, 0)
	t1 := time.Unix(200, 0)
	s := RunSnapshot([]Node{
		{GraphSeq: 1, Type: NodeStageTransition, OccurredAt: t0},
		{GraphSeq: 2, Type: NodeGeneration, OccurredAt: t1},
	})
	if !s.OccurredAt.Equal(t1) {
		t.Fatalf("occurred_at = %v, want %v", s.OccurredAt, t1)
	}
}
