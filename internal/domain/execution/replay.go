package execution

import (
	"encoding/json"
	"time"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Reduce folds one node into the run state. It is a PURE function: no clock, no
// randomness, no map iteration — the determinism analyzer permits it, and two
// identical fold sequences always produce identical state. This is what makes
// replay reproduce runtime state exactly ([ADR-0000 P9], [ADR-0021]).
func Reduce(state RunState, n Node) RunState {
	state.NodeCount++
	if n.HistorySeq > state.LastHistorySeq {
		state.LastHistorySeq = n.HistorySeq
	}
	switch n.Type {
	case NodeStageTransition:
		if state.Phase == PhasePending {
			state.Phase = PhaseRunning
		}
	case NodeOutcome:
		state.Terminal = true
		if op, ok := decodeOutcome(n.Payload); ok && !op.Success {
			state.Phase = PhaseFailed
		} else {
			state.Phase = PhaseSucceeded
		}
	default:
		if state.Phase == PhasePending {
			state.Phase = PhaseRunning
		}
	}
	return state
}

// Replay reconstructs run state from a workflow instance's replay-relevant
// history. It enforces the replay invariants that the durable record must
// satisfy ([ADR-0021], [07 §3.8.3]):
//
//   - history_seq is contiguous from 1 (no gaps, no duplicates) — the
//     "contiguous per instance" guarantee, checked not assumed;
//   - no node follows a terminal Outcome.
//
// A violation is DataLoss, not a soft error: the authoritative record is
// corrupt, and silently reducing anyway would fabricate state.
func Replay(nodes []Node) (RunState, error) {
	state := RunState{Phase: PhasePending}
	var expect int64 = 1
	for _, n := range nodes {
		if state.Terminal {
			return RunState{}, perr.New(perr.DataLoss, "REPLAY_NODE_AFTER_TERMINAL",
				perr.I("history_seq", itoa(n.HistorySeq)))
		}
		if n.HistorySeq != expect {
			return RunState{}, perr.New(perr.DataLoss, "REPLAY_HISTORY_GAP",
				perr.I("expected", itoa(expect)), perr.I("got", itoa(n.HistorySeq)))
		}
		expect++
		state = Reduce(state, n)
	}
	return state, nil
}

// Snapshot is a run-scoped, point-in-time view of a run's state, DERIVED by
// folding that run's Execution Graph nodes ([ADR-0021], [06 §3.7]). It is what
// GetRun returns ([16 §3.11], [20 §3]). It is distinct from RunState (which
// Replay produces from a workflow INSTANCE's contiguous history): a run's nodes
// are ordered by graph_seq, include non-replay-relevant nodes, and carry no
// per-instance history contiguity guarantee — so the instance invariants Replay
// enforces do not apply here and must not be borrowed.
type Snapshot struct {
	Phase       Phase
	Terminal    bool
	LastGraphSeq int64
	NodeCount   int
	// OutcomeReason is the terminal Outcome's reason, when present.
	OutcomeReason string
	// OccurredAt is the timestamp of the most recent folded node (zero if none).
	OccurredAt time.Time
}

// RunSnapshot derives a run's current state by folding its nodes in graph_seq
// order. It is PURE: no I/O, no clock, no randomness, no map iteration — the
// determinism analyzer permits it, and folding the same nodes in the same order
// always yields an identical Snapshot ([ADR-0000 P9], [ADR-0021]). It has no
// side effects and never mutates its input.
//
// Guarantees the caller can rely on:
//
//   - Deterministic: identical input → identical output, independent of when
//     the nodes were inserted.
//   - Monotonic / no regression: once a terminal Outcome has been folded, any
//     further node is IGNORED rather than folded, so a completed run can never
//     regress to an earlier state, and a concurrent append arriving after the
//     terminal cannot produce an impossible intermediate state. (Appends after a
//     terminal are themselves a graph-integrity concern Replay detects on the
//     instance history; the run snapshot stays defined and stable regardless.)
//   - Future-node independence: an unknown node type is treated as generic run
//     activity (Pending→Running) via Reduce's default arm — it is never
//     interpreted and never fails. A future planner node type therefore changes
//     the snapshot only when it is explicitly mapped in Reduce, never before.
//
// The input SHOULD be ordered by graph_seq (as GraphReader.RunNodes returns it);
// LastGraphSeq tracks the maximum seen so ordering perturbations cannot lower it.
func RunSnapshot(nodes []Node) Snapshot {
	base := RunState{Phase: PhasePending}
	snap := Snapshot{Phase: PhasePending}
	for _, n := range nodes {
		if snap.Terminal {
			// No node folds after a terminal outcome: a completed run does not
			// regress, and a late/concurrent append cannot corrupt the snapshot.
			break
		}
		base = Reduce(base, n)
		snap.Phase = base.Phase
		snap.Terminal = base.Terminal
		snap.NodeCount = base.NodeCount
		if n.GraphSeq > snap.LastGraphSeq {
			snap.LastGraphSeq = n.GraphSeq
		}
		if n.OccurredAt.After(snap.OccurredAt) {
			snap.OccurredAt = n.OccurredAt
		}
		if n.Type == NodeOutcome {
			if op, ok := decodeOutcome(n.Payload); ok {
				snap.OutcomeReason = op.Reason
			}
		}
	}
	return snap
}

func decodeOutcome(b []byte) (OutcomePayload, bool) {
	var op OutcomePayload
	if err := json.Unmarshal(b, &op); err != nil {
		return OutcomePayload{}, false
	}
	return op, true
}

// itoa is a tiny, allocation-light integer formatter kept local so the domain
// package imports only stdlib + permitted-shared.
func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
