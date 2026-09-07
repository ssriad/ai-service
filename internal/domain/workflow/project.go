// This file projects real internal/domain/execution.Node rows (the
// Execution Graph's own persisted shape, [ADR-0021]) into the
// HistoryTransition shape Fold consumes — the bridge between "what
// Postgres actually stores" and "what this package's pure fold needs."
//
// Deliberately narrow: this package already imports internal/domain/execution
// (ProjectHistory needs execution.Node/NodeType/WorkflowNodePayload), which
// is fine — execution and workflow are sibling domain packages with an
// established, permitted relationship ([07 §3.8.3] "workflow history is
// not a separate table, it is execution_graph_nodes filtered"), unlike the
// [07 I16] ban on importing internal/domain/plan specifically.
package workflow

import (
	"encoding/json"

	"github.com/airuntime/platform/internal/domain/execution"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// workflowSubgraphTypes is every execution.NodeType this package's history
// actually cares about — the reused Approval plus every workflow-only
// addition, one per internal/domain/workflow.NodeState target ([07
// §3.4.1], [07 §3.8.3]). A node of any OTHER type present in the same rows
// GraphReader.History returns (there are none today, since History already
// filters to replay_relevant workflow_instance_id rows, but a future node
// type could appear here before this package is updated for it) is
// skipped, not rejected — matching [06 §3.9]'s "consumers tolerate unknown
// types" exactly.
func workflowSubgraphTypes() map[execution.NodeType]bool {
	return map[execution.NodeType]bool{
		execution.NodeApproval:           true,
		execution.NodeReady:              true,
		execution.NodeScheduled:          true,
		execution.NodeStarted:            true,
		execution.NodeCompleted:          true,
		execution.NodeFailed:             true,
		execution.NodeTimedOut:           true,
		execution.NodeSkipped:            true,
		execution.NodeCancelled:          true,
		execution.NodeWaiting:            true,
		execution.NodeTimerFired:         true,
		execution.NodeEventReceived:      true,
		execution.NodeCompensationBegan:  true,
		execution.NodeCompensated:        true,
		execution.NodeCompensationFailed: true,
	}
}

// ProjectHistory decodes real execution_graph_nodes rows (as returned by
// ports.GraphReader.History, already filtered to one workflow instance's
// replay-relevant nodes in history_seq order) into the HistoryTransition
// slice Fold consumes. Rows of a node type this package does not
// recognize are skipped ([06 §3.9] tolerance); a recognized type whose
// payload fails to decode is a real error — a workflow-subgraph node
// MUST carry a valid WorkflowNodePayload, so a decode failure means the
// authoritative record itself is malformed, not that this projection made
// a mistake.
func ProjectHistory(nodes []execution.Node) ([]HistoryTransition, error) {
	subgraph := workflowSubgraphTypes()
	out := make([]HistoryTransition, 0, len(nodes))
	for _, n := range nodes {
		if !subgraph[n.Type] {
			continue
		}
		var p execution.WorkflowNodePayload
		if err := json.Unmarshal(n.Payload, &p); err != nil {
			return nil, perr.New(perr.DataLoss, "WORKFLOW_PROJECT_PAYLOAD_INVALID",
				perr.I("node_id", n.ID), perr.I("history_seq", itoa64(n.HistorySeq)))
		}
		out = append(out, HistoryTransition{
			NodeID: NodeID(p.NodeID), ToState: NodeState(p.ToState), Sequence: n.HistorySeq,
		})
	}
	return out, nil
}
