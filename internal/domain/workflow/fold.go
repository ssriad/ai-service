// This file is the fold half of [07 §3.8.1]: "Instance state is never
// stored imperatively. Current state is a fold over history" ([07 I3]).
// Given a definition's node set and its recorded history IN SEQUENCE
// ORDER, Fold replays every transition through the SAME legality machinery
// node_execution.go's mutator methods use, producing the current
// NodeExecution for every node.
//
// This is deliberately the ENFORCEMENT point for [07 §5]'s "History
// sequence gap... Halt the instance; mark for inspection. Never guess" and
// "Replay divergence... Halt; treat as a correctness bug": an illegal
// transition found during a fold is not a fold implementation detail to
// paper over, it IS the corruption/divergence detector doc 07 requires —
// Fold fails closed rather than silently accepting an impossible history.
//
// No I/O: the caller (an app-layer executor with real Postgres access)
// reads execution_graph_nodes filtered by workflow_instance_id and
// replay_relevant=true, in history_seq order, and projects each row into a
// HistoryTransition — matching internal/domain/execution's own "the
// reducer... MUST be deterministic" / "persistence... live in the
// adapters; replay touches none of them" discipline, applied here to the
// workflow subgraph specifically.
package workflow

import perr "github.com/airuntime/platform/internal/platform/errors"

// HistoryTransition is one recorded state change for one node, projected
// from an execution_graph_nodes row ([07 §3.8.3]'s workflow subgraph:
// NodeScheduled / NodeStarted / NodeCompleted / TimerFired / EventReceived
// / ApprovalDecided all resolve to a ToState here — Fold only needs the
// resulting state, not which diagram-labeled edge produced it, since
// several edges share a destination (node_execution.go's own Schedule vs
// RetryScheduled distinction is a HISTORY-WRITING concern, not a
// history-READING one).
type HistoryTransition struct {
	NodeID   NodeID
	ToState  NodeState
	Sequence int64 // history_seq — carried through for error attribution, not consulted for ordering (see Fold's own doc comment)
}

// Fold replays transitions, in the order given, into the current
// NodeExecution for every node named in nodeIDs. Every node starts
// Pending — matching NewNodeExecution's own "[*] --> Pending: instance
// created" — and each transition must be legal per the SAME table
// node_execution.go's mutators use ([ADR-0000 P9]: the same rules govern
// writing history and replaying it, so replay can never diverge from what
// was actually legal to record in the first place).
//
// events MUST already be in history_seq order — Fold does not sort them.
// [07 I2] ("History MUST be append-only with contiguous history_seq")
// makes this the caller's guarantee (a real Postgres ORDER BY history_seq
// read), not something this pure function re-derives.
func Fold(nodeIDs []NodeID, events []HistoryTransition) (map[NodeID]NodeExecution, error) {
	states := make(map[NodeID]NodeExecution, len(nodeIDs))
	for _, id := range nodeIDs {
		e, err := NewNodeExecution(id)
		if err != nil {
			return nil, err
		}
		states[id] = e
	}

	for _, ev := range events {
		e, ok := states[ev.NodeID]
		if !ok {
			return nil, perr.New(perr.Invalid, "WORKFLOW_FOLD_UNKNOWN_NODE",
				perr.P("node_id", string(ev.NodeID)), perr.I("history_seq", itoa64(ev.Sequence)))
		}
		if err := transitionNode(e.state, ev.ToState); err != nil {
			// [07 §5] "Replay divergence... Halt; treat as a correctness
			// bug" — an illegal transition found during a fold means the
			// recorded history itself is impossible, not that Fold made a
			// mistake replaying it.
			return nil, perr.New(perr.FailedPrecondition, "WORKFLOW_FOLD_HISTORY_CORRUPT",
				perr.P("node_id", string(ev.NodeID)), perr.I("history_seq", itoa64(ev.Sequence)),
				perr.P("from", string(e.state)), perr.P("to", string(ev.ToState)))
		}
		e.state = ev.ToState
		states[ev.NodeID] = e
	}
	return states, nil
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
