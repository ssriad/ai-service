package workflow

import (
	"reflect"
	"testing"
)

func statesFromPending(t *testing.T, def Definition, overrides map[NodeID]NodeState) map[NodeID]NodeExecution {
	t.Helper()
	states := make(map[NodeID]NodeExecution, len(def.Nodes()))
	for _, n := range def.Nodes() {
		e, err := NewNodeExecution(n.ID())
		if err != nil {
			t.Fatal(err)
		}
		if to, ok := overrides[n.ID()]; ok {
			switch to {
			case NodeStateReady:
				e, err = e.MarkReady()
			case NodeStateCompleted:
				e, err = e.MarkReady()
				if err == nil {
					e, err = e.Schedule()
				}
				if err == nil {
					e, err = e.StartRunning()
				}
				if err == nil {
					e, err = e.Complete()
				}
			case NodeStateSkipped:
				e, err = e.Skip()
			default:
				t.Fatalf("unsupported override state in test helper: %v", to)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		states[n.ID()] = e
	}
	return states
}

func twoNodeSequenceDef(t *testing.T) Definition {
	t.Helper()
	n1 := validNode(t, "n1", NodeNoop)
	n2 := validNode(t, "n2", NodeNoop)
	def, err := NewDefinition(DefinitionConfig{
		ID: "wfd_advance@1", Source: SourceStatic,
		Nodes: []Node{n1, n2}, Edges: []Edge{{From: "n1", To: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func TestReadyNodes_EntryPointWithNoIncomingEdgesIsImmediatelyReady(t *testing.T) {
	def := twoNodeSequenceDef(t)
	states := statesFromPending(t, def, nil)

	got := ReadyNodes(def, states)
	if !reflect.DeepEqual(got, []NodeID{"n1"}) {
		t.Fatalf("got %v, want [n1]", got)
	}
}

func TestReadyNodes_DownstreamNodeNotReadyUntilDependencyCompletes(t *testing.T) {
	def := twoNodeSequenceDef(t)
	states := statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateReady})

	got := ReadyNodes(def, states)
	if len(got) != 0 {
		t.Fatalf("expected no ready nodes while n1 is still Ready (not Completed), got %v", got)
	}
}

func TestReadyNodes_DownstreamNodeReadyOnceDependencyCompletes(t *testing.T) {
	def := twoNodeSequenceDef(t)
	states := statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateCompleted})

	got := ReadyNodes(def, states)
	if !reflect.DeepEqual(got, []NodeID{"n2"}) {
		t.Fatalf("got %v, want [n2]", got)
	}
}

func TestReadyNodes_SkippedDependencySatisfiesDownstream(t *testing.T) {
	def := twoNodeSequenceDef(t)
	states := statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateSkipped})

	got := ReadyNodes(def, states)
	if !reflect.DeepEqual(got, []NodeID{"n2"}) {
		t.Fatalf("skipped dependency should satisfy downstream: got %v, want [n2]", got)
	}
}

func TestReadyNodes_MultipleDependenciesAllMustBeSatisfied(t *testing.T) {
	n1 := validNode(t, "n1", NodeNoop)
	n2 := validNode(t, "n2", NodeNoop)
	n3 := validNode(t, "n3", NodeNoop)
	def, err := NewDefinition(DefinitionConfig{
		ID: "wfd_advance_fanin@1", Source: SourceStatic,
		Nodes: []Node{n1, n2, n3},
		Edges: []Edge{{From: "n1", To: "n3"}, {From: "n2", To: "n3"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Only n1 completed: n3 still not ready.
	states := statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateCompleted})
	got := ReadyNodes(def, states)
	want := []NodeID{"n2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (n3 needs BOTH n1 and n2)", got, want)
	}

	// Both completed: n3 becomes ready.
	states = statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateCompleted, "n2": NodeStateCompleted})
	got = ReadyNodes(def, states)
	want = []NodeID{"n3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestReadyNodes_AlreadyPastPendingIsNotReturnedAgain(t *testing.T) {
	def := twoNodeSequenceDef(t)
	// n1 is already Ready (not Pending) — must not be re-returned.
	states := statesFromPending(t, def, map[NodeID]NodeState{"n1": NodeStateReady})
	got := ReadyNodes(def, states)
	for _, id := range got {
		if id == "n1" {
			t.Fatalf("n1 is no longer Pending and must not appear in ReadyNodes: %v", got)
		}
	}
}

func TestReadyNodes_ResultsFollowDefinitionSequence(t *testing.T) {
	n1 := validNode(t, "z_first", NodeNoop)
	n2 := validNode(t, "a_second", NodeNoop)
	def, err := NewDefinition(DefinitionConfig{
		ID: "wfd_advance_order@1", Source: SourceStatic,
		Nodes: []Node{n1, n2}, // deliberately not alphabetical
	})
	if err != nil {
		t.Fatal(err)
	}
	states := statesFromPending(t, def, nil)
	got := ReadyNodes(def, states)
	want := []NodeID{"z_first", "a_second"} // definition order, not alphabetical
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (definition order)", got, want)
	}
}
