package stream

import (
	"encoding/json"
	"testing"

	"github.com/airuntime/platform/internal/domain/execution"
)

func node(seq int64, typ execution.NodeType, payload []byte) execution.Node {
	return execution.Node{RunID: "run_1", GraphSeq: seq, Type: typ, Payload: payload}
}

func outcome(success bool) []byte {
	b, _ := json.Marshal(execution.OutcomePayload{Success: success})
	return b
}

func TestProject_MapsStreamedNodeTypes(t *testing.T) {
	table := []struct {
		typ  execution.NodeType
		want EventType
	}{
		{execution.NodeStageTransition, EventStageCompleted},
		{execution.NodeGeneration, EventContentComplete},
		{execution.NodeToolSelection, EventToolSelected},
		{execution.NodeInvocation, EventToolCompleted},
		{execution.NodeApproval, EventApprovalRequested},
	}
	for _, c := range table {
		ev, ok := Project(node(1, c.typ, nil))
		if !ok {
			t.Fatalf("%s should be streamed", c.typ)
		}
		if ev.Type != c.want {
			t.Fatalf("%s -> %s, want %s", c.typ, ev.Type, c.want)
		}
		if ev.Sequence != 1 || ev.RunID != "run_1" {
			t.Fatalf("identity not carried: %+v", ev)
		}
	}
}

func TestProject_OutcomeSuccessAndFailure(t *testing.T) {
	ev, _ := Project(node(2, execution.NodeOutcome, outcome(true)))
	if ev.Type != EventRunCompleted {
		t.Fatalf("success outcome -> %s, want run.completed", ev.Type)
	}
	ev, _ = Project(node(2, execution.NodeOutcome, outcome(false)))
	if ev.Type != EventRunFailed {
		t.Fatalf("failure outcome -> %s, want run.failed", ev.Type)
	}
}

// Internal and planner-internal decisions are recorded but NEVER streamed —
// both a projection rule ([16 §3.1.2]) and a security requirement (planner state
// must not leak, [18], freeze line).
func TestProject_InternalNodesNeverStreamed(t *testing.T) {
	for _, typ := range []execution.NodeType{
		execution.NodeCapabilityDecision,
		execution.NodePolicyDecision,
		execution.NodeBehaviorActivation,
		execution.NodeRetry,
		execution.NodeFallback,
		execution.NodeSubstitution,
	} {
		if _, ok := Project(node(1, typ, nil)); ok {
			t.Fatalf("%s must NOT be streamed", typ)
		}
	}
}

func TestProject_UnknownTypeFailsClosed(t *testing.T) {
	if _, ok := Project(node(1, execution.NodeType("NewlyAdded"), nil)); ok {
		t.Fatal("an unmapped node type must fail closed (not streamed)")
	}
}

// Per [16 §3.4.2], a subset projection legitimately has sequence GAPS — the
// emitted events keep their real graph_seq and are NOT renumbered. "Gap means
// corruption" holds only for an unfiltered subscription.
func TestProjectRun_KeepsGraphSeqAndGapsAreExpected(t *testing.T) {
	nodes := []execution.Node{
		node(1, execution.NodeStageTransition, nil),   // streamed
		node(2, execution.NodePolicyDecision, nil),    // NOT streamed
		node(3, execution.NodeToolSelection, nil),     // streamed
		node(4, execution.NodeOutcome, outcome(true)), // streamed
	}
	events := ProjectRun(nodes)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3 (policy decision excluded)", len(events))
	}
	// Sequences are the original graph_seq: 1, 3, 4 — a gap at 2 is correct.
	want := []int64{1, 3, 4}
	for i, ev := range events {
		if ev.Sequence != want[i] {
			t.Fatalf("event %d sequence = %d, want %d (no renumbering)", i, ev.Sequence, want[i])
		}
	}
	// Total order preserved.
	for i := 1; i < len(events); i++ {
		if events[i-1].Sequence >= events[i].Sequence {
			t.Fatalf("events not in total graph_seq order")
		}
	}
}
