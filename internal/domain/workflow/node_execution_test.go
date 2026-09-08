package workflow

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func forceNodeState(s NodeState) NodeExecution {
	return NodeExecution{nodeID: "n1", state: s}
}

func allNodeStates() []NodeState {
	return []NodeState{
		NodeStatePending, NodeStateReady, NodeStateScheduled, NodeStateRunning,
		NodeStateWaiting, NodeStateCompleted, NodeStateFailed, NodeStateTimedOut,
		NodeStateSkipped, NodeStateCancelled, NodeStateCompensating,
		NodeStateCompensated, NodeStateCompensationFailed,
	}
}

func TestNewNodeExecution_StartsPending(t *testing.T) {
	e, err := NewNodeExecution("n1")
	if err != nil {
		t.Fatal(err)
	}
	if e.State() != NodeStatePending {
		t.Fatalf("expected a new NodeExecution to start Pending, got %q", e.State())
	}
	if e.NodeID() != "n1" {
		t.Fatalf("expected NodeID to round-trip, got %q", e.NodeID())
	}
}

func TestNewNodeExecution_RequiresID(t *testing.T) {
	_, err := NewNodeExecution("")
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_EXECUTION_ID_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_EXECUTION_ID_REQUIRED, got %v", err)
	}
}

// TestNodeExecution_FullHappyPathSequence walks the diagram's main
// success line end to end: Pending -> Ready -> Scheduled -> Running ->
// Completed -> Compensating -> Compensated.
func TestNodeExecution_FullHappyPathSequence(t *testing.T) {
	e, err := NewNodeExecution("n1")
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name string
		fn   func(NodeExecution) (NodeExecution, error)
		want NodeState
	}{
		{"MarkReady", NodeExecution.MarkReady, NodeStateReady},
		{"Schedule", NodeExecution.Schedule, NodeStateScheduled},
		{"StartRunning", NodeExecution.StartRunning, NodeStateRunning},
		{"Complete", NodeExecution.Complete, NodeStateCompleted},
		{"BeginCompensating", NodeExecution.BeginCompensating, NodeStateCompensating},
		{"Compensate", NodeExecution.Compensate, NodeStateCompensated},
	}
	for _, s := range steps {
		e, err = s.fn(e)
		if err != nil {
			t.Fatalf("%s failed: %v", s.name, err)
		}
		if e.State() != s.want {
			t.Fatalf("after %s, state = %q, want %q", s.name, e.State(), s.want)
		}
	}
}

func TestNodeExecution_LegalTransitionsSucceed(t *testing.T) {
	scenarios := []struct {
		name string
		from NodeState
		fn   func(NodeExecution) (NodeExecution, error)
		want NodeState
	}{
		{"Pending_MarkReady", NodeStatePending, NodeExecution.MarkReady, NodeStateReady},
		{"Pending_Skip", NodeStatePending, NodeExecution.Skip, NodeStateSkipped},
		{"Ready_Schedule", NodeStateReady, NodeExecution.Schedule, NodeStateScheduled},
		{"Ready_Wait", NodeStateReady, NodeExecution.Wait, NodeStateWaiting},
		{"Waiting_ConditionMet", NodeStateWaiting, NodeExecution.ConditionMet, NodeStateReady},
		{"Waiting_Fail", NodeStateWaiting, NodeExecution.Fail, NodeStateFailed},
		{"Waiting_Cancel", NodeStateWaiting, NodeExecution.Cancel, NodeStateCancelled},
		{"Scheduled_StartRunning", NodeStateScheduled, NodeExecution.StartRunning, NodeStateRunning},
		{"Running_Complete", NodeStateRunning, NodeExecution.Complete, NodeStateCompleted},
		{"Running_Fail", NodeStateRunning, NodeExecution.Fail, NodeStateFailed},
		{"Running_RetryScheduled", NodeStateRunning, NodeExecution.RetryScheduled, NodeStateScheduled},
		{"Running_TimeOut", NodeStateRunning, NodeExecution.TimeOut, NodeStateTimedOut},
		{"Running_Cancel", NodeStateRunning, NodeExecution.Cancel, NodeStateCancelled},
		{"TimedOut_RetryScheduled", NodeStateTimedOut, NodeExecution.RetryScheduled, NodeStateScheduled},
		{"TimedOut_Fail", NodeStateTimedOut, NodeExecution.Fail, NodeStateFailed},
		{"Completed_BeginCompensating", NodeStateCompleted, NodeExecution.BeginCompensating, NodeStateCompensating},
		{"Compensating_Compensate", NodeStateCompensating, NodeExecution.Compensate, NodeStateCompensated},
		{"Compensating_FailCompensation", NodeStateCompensating, NodeExecution.FailCompensation, NodeStateCompensationFailed},
	}
	for _, c := range scenarios {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.fn(forceNodeState(c.from))
			if err != nil {
				t.Fatalf("%s -> %s should be legal, got error: %v", c.from, c.want, err)
			}
			if got.State() != c.want {
				t.Fatalf("state = %q, want %q", got.State(), c.want)
			}
		})
	}
}

// TestNodeExecution_IllegalTransitionsRejected exhaustively checks every
// (from, to) pair NOT covered by the legal-transition table above, using
// CanTransitionNode directly as the source of truth for which pairs are
// illegal (mirrors capreg's own exhaustive test, adapted since this state
// machine has several many-to-one edges — RetryScheduled/Schedule both
// reach Scheduled, Fail reachable from three states — so dispatching a
// SINGLE named mutator per target state, as capreg's test does, would not
// generalize cleanly here).
func TestNodeExecution_IllegalTransitionsRejected(t *testing.T) {
	for _, from := range allNodeStates() {
		for _, to := range allNodeStates() {
			if CanTransitionNode(from, to) {
				continue // legal; covered by TestNodeExecution_LegalTransitionsSucceed
			}
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				err := transitionNode(from, to)
				if err == nil {
					t.Fatalf("transition %s -> %s should have been rejected", from, to)
				}
				if code := perr.AsError(err).Code(); code != "WORKFLOW_NODE_ILLEGAL_TRANSITION" {
					t.Fatalf("code = %q, want WORKFLOW_NODE_ILLEGAL_TRANSITION", code)
				}
			})
		}
	}
}

func TestNodeExecution_EveryMutatorRejectsFromAnIllegalState(t *testing.T) {
	// Cancelled is terminal and reachable only from Running — every mutator
	// called against it must fail.
	e := forceNodeState(NodeStateCancelled)
	mutators := map[string]func(NodeExecution) (NodeExecution, error){
		"MarkReady": NodeExecution.MarkReady, "Skip": NodeExecution.Skip,
		"Schedule": NodeExecution.Schedule, "Wait": NodeExecution.Wait,
		"ConditionMet": NodeExecution.ConditionMet, "StartRunning": NodeExecution.StartRunning,
		"Complete": NodeExecution.Complete, "Fail": NodeExecution.Fail,
		"RetryScheduled": NodeExecution.RetryScheduled, "TimeOut": NodeExecution.TimeOut,
		"Cancel": NodeExecution.Cancel, "BeginCompensating": NodeExecution.BeginCompensating,
		"Compensate": NodeExecution.Compensate, "FailCompensation": NodeExecution.FailCompensation,
	}
	for name, fn := range mutators {
		t.Run(name, func(t *testing.T) {
			_, err := fn(e)
			if err == nil {
				t.Fatalf("%s from a terminal Cancelled state should be rejected", name)
			}
			if code := perr.AsError(err).Code(); code != "WORKFLOW_NODE_ILLEGAL_TRANSITION" {
				t.Fatalf("code = %q, want WORKFLOW_NODE_ILLEGAL_TRANSITION", code)
			}
		})
	}
}

func TestNodeState_TerminalStatesHaveNoLegalOutgoingTransition(t *testing.T) {
	terminals := []NodeState{
		NodeStateFailed, NodeStateSkipped, NodeStateCancelled,
		NodeStateCompensated, NodeStateCompensationFailed,
	}
	for _, term := range terminals {
		t.Run(string(term), func(t *testing.T) {
			if !term.Terminal() {
				t.Fatalf("expected %q to report Terminal() == true", term)
			}
			for _, to := range allNodeStates() {
				if CanTransitionNode(term, to) {
					t.Fatalf("terminal state %q must accept no transitions, but allows -> %q", term, to)
				}
			}
		})
	}
}

func TestNodeState_NonTerminalStatesReportFalse(t *testing.T) {
	nonTerminals := []NodeState{
		NodeStatePending, NodeStateReady, NodeStateScheduled, NodeStateRunning,
		NodeStateWaiting, NodeStateCompleted, NodeStateTimedOut, NodeStateCompensating,
	}
	for _, s := range nonTerminals {
		if s.Terminal() {
			t.Fatalf("expected %q to report Terminal() == false", s)
		}
	}
}

// [07 I10]: a failed compensation MUST be terminal — this is the specific
// invariant CompensationFailed's nil transition-table entry enforces.
func TestNodeState_CompensationFailedIsTerminal(t *testing.T) {
	if !NodeStateCompensationFailed.Terminal() {
		t.Fatal("[07 I10] requires CompensationFailed to be terminal")
	}
}

func TestNodeExecution_TransitionsReturnNewValueNotMutateReceiver(t *testing.T) {
	e, err := NewNodeExecution("n1")
	if err != nil {
		t.Fatal(err)
	}
	updated, err := e.MarkReady()
	if err != nil {
		t.Fatal(err)
	}
	if e.State() != NodeStatePending {
		t.Fatalf("original value was mutated: state = %q, want Pending", e.State())
	}
	if updated.State() != NodeStateReady {
		t.Fatalf("returned value state = %q, want Ready", updated.State())
	}
}
