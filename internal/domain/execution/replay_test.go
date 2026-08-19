package execution

import (
	"encoding/json"
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func outcome(success bool) []byte {
	b, _ := json.Marshal(OutcomePayload{Success: success, Reason: "done"})
	return b
}

func history() []Node {
	return []Node{
		{HistorySeq: 1, Type: NodeStageTransition, ReplayRelevant: true},
		{HistorySeq: 2, Type: NodeOutcome, ReplayRelevant: true, Payload: outcome(true)},
	}
}

func TestReplay_Deterministic(t *testing.T) {
	a, err := Replay(history())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	b, _ := Replay(history())
	if a != b {
		t.Fatalf("replay not deterministic: %+v vs %+v", a, b)
	}
	if a.Phase != PhaseSucceeded {
		t.Fatalf("phase = %s, want succeeded", a.Phase)
	}
	if a.NodeCount != 2 || a.LastHistorySeq != 2 || !a.Terminal {
		t.Fatalf("unexpected state: %+v", a)
	}
}

func TestReplay_FailureOutcome(t *testing.T) {
	st, err := Replay([]Node{
		{HistorySeq: 1, Type: NodeStageTransition, ReplayRelevant: true},
		{HistorySeq: 2, Type: NodeOutcome, ReplayRelevant: true, Payload: outcome(false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.Phase != PhaseFailed {
		t.Fatalf("phase = %s, want failed", st.Phase)
	}
}

func TestReplay_RejectsHistoryGap(t *testing.T) {
	_, err := Replay([]Node{
		{HistorySeq: 1, Type: NodeStageTransition, ReplayRelevant: true},
		{HistorySeq: 3, Type: NodeOutcome, ReplayRelevant: true, Payload: outcome(true)}, // gap
	})
	if err == nil {
		t.Fatal("expected a gap error")
	}
	if perr.AsError(err).Class() != perr.DataLoss {
		t.Fatalf("class = %s, want DataLoss", perr.AsError(err).Class())
	}
}

func TestReplay_RejectsNodeAfterTerminal(t *testing.T) {
	_, err := Replay([]Node{
		{HistorySeq: 1, Type: NodeOutcome, ReplayRelevant: true, Payload: outcome(true)},
		{HistorySeq: 2, Type: NodeStageTransition, ReplayRelevant: true}, // after terminal
	})
	if err == nil {
		t.Fatal("expected node-after-terminal error")
	}
	if perr.AsError(err).Code() != "REPLAY_NODE_AFTER_TERMINAL" {
		t.Fatalf("code = %s", perr.AsError(err).Code())
	}
}

func TestReplay_EmptyIsPending(t *testing.T) {
	st, err := Replay(nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Phase != PhasePending || st.NodeCount != 0 {
		t.Fatalf("unexpected empty state: %+v", st)
	}
}
