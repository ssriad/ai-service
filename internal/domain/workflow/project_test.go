package workflow

import (
	"encoding/json"
	"testing"

	"github.com/airuntime/platform/internal/domain/execution"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func workflowNode(t *testing.T, typ execution.NodeType, nodeID string, toState NodeState, historySeq int64) execution.Node {
	t.Helper()
	payload, err := json.Marshal(execution.WorkflowNodePayload{NodeID: nodeID, ToState: string(toState)})
	if err != nil {
		t.Fatal(err)
	}
	return execution.Node{
		ID: "egn_" + nodeID, Type: typ, HistorySeq: historySeq,
		ReplayRelevant: true, Payload: payload,
	}
}

func TestProjectHistory_DecodesRecognizedTypes(t *testing.T) {
	nodes := []execution.Node{
		workflowNode(t, execution.NodeScheduled, "n1", NodeStateScheduled, 1),
		workflowNode(t, execution.NodeStarted, "n1", NodeStateRunning, 2),
		workflowNode(t, execution.NodeCompleted, "n1", NodeStateCompleted, 3),
	}
	transitions, err := ProjectHistory(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(transitions) != 3 {
		t.Fatalf("expected 3 transitions, got %d: %+v", len(transitions), transitions)
	}
	if transitions[0].NodeID != "n1" || transitions[0].ToState != NodeStateScheduled || transitions[0].Sequence != 1 {
		t.Fatalf("unexpected first transition: %+v", transitions[0])
	}
	if transitions[2].ToState != NodeStateCompleted {
		t.Fatalf("expected the third transition to be Completed, got %+v", transitions[2])
	}
}

func TestProjectHistory_TimerFiredAndEventReceivedBothProjectToState(t *testing.T) {
	nodes := []execution.Node{
		workflowNode(t, execution.NodeTimerFired, "n1", NodeStateReady, 1),
		workflowNode(t, execution.NodeEventReceived, "n2", NodeStateReady, 2),
	}
	transitions, err := ProjectHistory(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(transitions) != 2 || transitions[0].ToState != NodeStateReady || transitions[1].ToState != NodeStateReady {
		t.Fatalf("expected both to project to Ready, got %+v", transitions)
	}
}

// TestProjectHistory_ApprovalCanResolveToEitherState proves the reused
// NodeApproval type carries its OUTCOME explicitly in the payload — an
// approved decision projects to Ready, a rejected one to Failed — rather
// than the node type alone determining a single fixed target state.
func TestProjectHistory_ApprovalCanResolveToEitherState(t *testing.T) {
	approved := []execution.Node{workflowNode(t, execution.NodeApproval, "n1", NodeStateReady, 1)}
	rejected := []execution.Node{workflowNode(t, execution.NodeApproval, "n1", NodeStateFailed, 1)}

	got, err := ProjectHistory(approved)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ToState != NodeStateReady {
		t.Fatalf("expected an approved decision to project to Ready, got %+v", got[0])
	}

	got, err = ProjectHistory(rejected)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].ToState != NodeStateFailed {
		t.Fatalf("expected a rejected decision to project to Failed, got %+v", got[0])
	}
}

func TestProjectHistory_SkipsUnrecognizedNodeTypes(t *testing.T) {
	nodes := []execution.Node{
		{ID: "egn_1", Type: execution.NodeStageTransition, HistorySeq: 1, Payload: []byte(`{}`)},
		workflowNode(t, execution.NodeScheduled, "n1", NodeStateScheduled, 2),
	}
	transitions, err := ProjectHistory(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(transitions) != 1 {
		t.Fatalf("expected only the recognized workflow-subgraph node to project, got %+v", transitions)
	}
}

func TestProjectHistory_RejectsMalformedPayloadOnARecognizedType(t *testing.T) {
	nodes := []execution.Node{
		{ID: "egn_1", Type: execution.NodeScheduled, HistorySeq: 1, Payload: []byte(`not valid json`)},
	}
	_, err := ProjectHistory(nodes)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_PROJECT_PAYLOAD_INVALID" {
		t.Fatalf("expected WORKFLOW_PROJECT_PAYLOAD_INVALID, got %v", err)
	}
}

// TestProjectHistory_ThenFold proves the full pipeline: real
// execution.Node rows -> ProjectHistory -> Fold produces the expected
// current NodeExecution state, exactly like the real executor will do.
func TestProjectHistory_ThenFold(t *testing.T) {
	nodes := []execution.Node{
		workflowNode(t, execution.NodeReady, "n1", NodeStateReady, 1),
		workflowNode(t, execution.NodeScheduled, "n1", NodeStateScheduled, 2),
		workflowNode(t, execution.NodeStarted, "n1", NodeStateRunning, 3),
		workflowNode(t, execution.NodeCompleted, "n1", NodeStateCompleted, 4),
	}
	transitions, err := ProjectHistory(nodes)
	if err != nil {
		t.Fatal(err)
	}
	states, err := Fold([]NodeID{"n1"}, transitions)
	if err != nil {
		t.Fatal(err)
	}
	if states["n1"].State() != NodeStateCompleted {
		t.Fatalf("expected n1 to fold to Completed, got %q", states["n1"].State())
	}
}

// TestWorkflowSubgraphTypes_CoversEveryReachableNodeState is a regression
// guard for the exact gap this increment's own first draft had: every
// NodeState that can be a transition TARGET in legalNodeTransitions()
// must have at least one execution.NodeType able to record reaching it,
// or Fold would have no way to be driven to that state by a real,
// projected history. Pending is excluded — it is the ONLY state that is
// never a transition target (NewNodeExecution's own initial value).
func TestWorkflowSubgraphTypes_CoversEveryReachableNodeState(t *testing.T) {
	reachable := map[NodeState]bool{}
	for _, row := range legalNodeTransitions() {
		for _, to := range row.to {
			reachable[to] = true
		}
	}
	// Every recognized node type, mapped to the state(s) it can record —
	// mirrors project.go's own comments listing each type's target(s).
	covered := map[NodeState]bool{
		NodeStateReady:              true, // NodeReady, NodeTimerFired, NodeEventReceived, NodeApproval(approved)
		NodeStateScheduled:          true, // NodeScheduled
		NodeStateRunning:            true, // NodeStarted
		NodeStateCompleted:          true, // NodeCompleted
		NodeStateFailed:             true, // NodeFailed, NodeApproval(rejected)
		NodeStateTimedOut:           true, // NodeTimedOut
		NodeStateSkipped:            true, // NodeSkipped
		NodeStateCancelled:          true, // NodeCancelled
		NodeStateWaiting:            true, // NodeWaiting
		NodeStateCompensating:       true, // NodeCompensationBegan
		NodeStateCompensated:        true, // NodeCompensated
		NodeStateCompensationFailed: true, // NodeCompensationFailed
	}
	for state := range reachable {
		if !covered[state] {
			t.Errorf("NodeState %q is a legal transition target but no execution.NodeType records reaching it", state)
		}
	}
}
