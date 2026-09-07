package workflow

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func TestFold_EmptyHistoryLeavesEveryNodePending(t *testing.T) {
	states, err := Fold([]NodeID{"n1", "n2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if states["n1"].State() != NodeStatePending || states["n2"].State() != NodeStatePending {
		t.Fatalf("expected every node to start Pending with no history, got %+v", states)
	}
}

func TestFold_SingleLegalTransitionApplies(t *testing.T) {
	states, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if states["n1"].State() != NodeStateReady {
		t.Fatalf("expected n1 to be Ready, got %q", states["n1"].State())
	}
}

// TestFold_FullHappyPathSequence replays the same edge sequence
// node_execution_test.go's TestNodeExecution_FullHappyPathSequence walks
// via mutator methods, but through Fold — proving the two paths (writing
// history via mutators, and replaying it via Fold) reach an IDENTICAL
// final state, which is the property that makes replay meaningful at all.
func TestFold_FullHappyPathSequence(t *testing.T) {
	events := []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 1},
		{NodeID: "n1", ToState: NodeStateScheduled, Sequence: 2},
		{NodeID: "n1", ToState: NodeStateRunning, Sequence: 3},
		{NodeID: "n1", ToState: NodeStateCompleted, Sequence: 4},
		{NodeID: "n1", ToState: NodeStateCompensating, Sequence: 5},
		{NodeID: "n1", ToState: NodeStateCompensated, Sequence: 6},
	}
	states, err := Fold([]NodeID{"n1"}, events)
	if err != nil {
		t.Fatal(err)
	}
	if states["n1"].State() != NodeStateCompensated {
		t.Fatalf("expected n1 to end Compensated, got %q", states["n1"].State())
	}
}

func TestFold_MultipleNodesFoldIndependently(t *testing.T) {
	events := []HistoryTransition{
		// n2 -> Skipped ("branch not taken") is legal only directly from
		// Pending — it is never scheduled first.
		{NodeID: "n2", ToState: NodeStateSkipped, Sequence: 1},
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 2},
		{NodeID: "n1", ToState: NodeStateScheduled, Sequence: 3},
	}
	states, err := Fold([]NodeID{"n1", "n2"}, events)
	if err != nil {
		t.Fatal(err)
	}
	if states["n1"].State() != NodeStateScheduled {
		t.Fatalf("expected n1 Scheduled, got %q", states["n1"].State())
	}
	if states["n2"].State() != NodeStateSkipped {
		t.Fatalf("expected n2 Skipped, got %q", states["n2"].State())
	}
}

func TestFold_RejectsEventForUnknownNode(t *testing.T) {
	_, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n2", ToState: NodeStateReady, Sequence: 1},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_FOLD_UNKNOWN_NODE" {
		t.Fatalf("expected WORKFLOW_FOLD_UNKNOWN_NODE, got %v", err)
	}
}

// TestFold_RejectsIllegalHistory proves [07 §5]'s "Replay divergence...
// Halt; treat as a correctness bug": a recorded transition that skips a
// required intermediate state (Pending straight to Running, bypassing
// Ready and Scheduled) is an impossible history, and Fold must fail
// closed rather than silently accept it.
func TestFold_RejectsIllegalHistory(t *testing.T) {
	_, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateRunning, Sequence: 1},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_FOLD_HISTORY_CORRUPT" {
		t.Fatalf("expected WORKFLOW_FOLD_HISTORY_CORRUPT for Pending->Running (skips Ready/Scheduled), got %v", err)
	}
}

func TestFold_RejectsTransitionPastATerminalState(t *testing.T) {
	_, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateSkipped, Sequence: 1},
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 2}, // Skipped is terminal
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_FOLD_HISTORY_CORRUPT" {
		t.Fatalf("expected WORKFLOW_FOLD_HISTORY_CORRUPT for a transition out of a terminal state, got %v", err)
	}
}

// TestFold_SchedulingByEitherEdgeReachesTheSameState proves Fold does not
// need to know WHICH diagram-labeled edge (Schedule vs RetryScheduled) a
// history event came from — only the resulting state matters when
// replaying, since both edges are legal into Scheduled from their
// respective sources.
func TestFold_SchedulingByEitherEdgeReachesTheSameState(t *testing.T) {
	// Ready -> Scheduled (fresh, "Schedule" in node_execution.go's naming).
	freshStates, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 1},
		{NodeID: "n1", ToState: NodeStateScheduled, Sequence: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Ready -> Scheduled -> Running -> Scheduled (retry, "RetryScheduled").
	retryStates, err := Fold([]NodeID{"n1"}, []HistoryTransition{
		{NodeID: "n1", ToState: NodeStateReady, Sequence: 1},
		{NodeID: "n1", ToState: NodeStateScheduled, Sequence: 2},
		{NodeID: "n1", ToState: NodeStateRunning, Sequence: 3},
		{NodeID: "n1", ToState: NodeStateScheduled, Sequence: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	if freshStates["n1"].State() != NodeStateScheduled || retryStates["n1"].State() != NodeStateScheduled {
		t.Fatal("expected both paths to reach Scheduled")
	}
}
