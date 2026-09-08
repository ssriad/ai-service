// This file is the per-instance, per-node RUNTIME lifecycle state machine
// ([07 §3.4.1]'s diagram) — deliberately separate from Node (definition.go),
// which is the STATIC declaration a NodeExecution's behavior is bound by.
// "Every transition is a history event. The node's state is never stored;
// it is derived from history" ([07 §3.4.1], [07 §3.8] I3) — this package
// holds the state machine and its legality table; deriving a NodeExecution
// by folding recorded transitions, and persisting those transitions as
// history events, are EXECUTION-layer concerns for a later increment
// (matching how definition.go's own validation is split from execution).
//
// Mirrors capreg.PluginVersion's own established shape exactly: a closed
// State enum, a data-driven (not switch-driven) legalTransitions table so
// an illegal transition is a structural impossibility rather than a
// convention ([ADR-0000 P9] — an ordered slice, never a map, for
// deterministic iteration), and value-receiver mutator methods that each
// return a NEW value rather than mutating the caller's.
package workflow

import perr "github.com/airuntime/platform/internal/platform/errors"

// NodeState is the closed set of 13 runtime states a node instance passes
// through ([07 §3.4.1]'s diagram).
type NodeState string

const (
	NodeStatePending            NodeState = "pending"
	NodeStateReady              NodeState = "ready"
	NodeStateScheduled          NodeState = "scheduled"
	NodeStateRunning            NodeState = "running"
	NodeStateWaiting            NodeState = "waiting"
	NodeStateCompleted          NodeState = "completed"
	NodeStateFailed             NodeState = "failed"
	NodeStateTimedOut           NodeState = "timed_out"
	NodeStateSkipped            NodeState = "skipped"
	NodeStateCancelled          NodeState = "cancelled"
	NodeStateCompensating       NodeState = "compensating"
	NodeStateCompensated        NodeState = "compensated"
	NodeStateCompensationFailed NodeState = "compensation_failed"
)

// nodeTransitionRow mirrors capreg's transitionRow exactly: keyed by
// (from), an ORDERED slice of legal (to) states — deterministic iteration,
// linear-scan membership check, fine at this table's size (13 states).
type nodeTransitionRow struct {
	from NodeState
	to   []NodeState
}

// legalNodeTransitions is [07 §3.4.1]'s diagram encoded as data. The
// Running->Running self-loop (heartbeat) is deliberately NOT here: a
// heartbeat extends a lease without changing state, which is a lease
// concept for the execution increment, not a state-machine transition
// this package needs to validate.
func legalNodeTransitions() []nodeTransitionRow {
	return []nodeTransitionRow{
		{NodeStatePending, []NodeState{NodeStateReady, NodeStateSkipped}},
		{NodeStateReady, []NodeState{NodeStateScheduled, NodeStateWaiting}},
		{NodeStateScheduled, []NodeState{NodeStateRunning}},
		{NodeStateRunning, []NodeState{
			NodeStateCompleted, NodeStateFailed, NodeStateScheduled,
			NodeStateTimedOut, NodeStateCancelled,
		}},
		{NodeStateTimedOut, []NodeState{NodeStateScheduled, NodeStateFailed}},
		{NodeStateWaiting, []NodeState{NodeStateReady, NodeStateFailed, NodeStateCancelled}},
		{NodeStateCompleted, []NodeState{NodeStateCompensating}},
		{NodeStateCompensating, []NodeState{NodeStateCompensated, NodeStateCompensationFailed}},
		{NodeStateFailed, nil},
		{NodeStateSkipped, nil},
		{NodeStateCancelled, nil},
		{NodeStateCompensated, nil},
		{NodeStateCompensationFailed, nil},
	}
}

// CanTransitionNode reports whether the state machine permits from → to,
// consulting the SAME table the mutator methods below use.
func CanTransitionNode(from, to NodeState) bool {
	for _, row := range legalNodeTransitions() {
		if row.from == from {
			for _, allowed := range row.to {
				if allowed == to {
					return true
				}
			}
			return false
		}
	}
	return false
}

func transitionNode(current, to NodeState) error {
	if !CanTransitionNode(current, to) {
		return perr.New(perr.FailedPrecondition, "WORKFLOW_NODE_ILLEGAL_TRANSITION",
			perr.P("from", string(current)), perr.P("to", string(to)))
	}
	return nil
}

// Terminal reports whether a state has no legal outgoing transition —
// [*] in the diagram. Matches capreg.State's own accessor-method
// convention (Routable/Withdrawn).
func (s NodeState) Terminal() bool {
	for _, row := range legalNodeTransitions() {
		if row.from == s {
			return len(row.to) == 0
		}
	}
	return false
}

// NodeExecution is one node's runtime lifecycle record within one workflow
// instance ([07 §3.4.1]). Immutable once constructed: every mutator method
// returns a NEW value, mirroring capreg.PluginVersion exactly.
type NodeExecution struct {
	nodeID NodeID
	state  NodeState
}

// NewNodeExecution starts a node at Pending ([07 §3.4.1] "[*] --> Pending:
// instance created").
func NewNodeExecution(id NodeID) (NodeExecution, error) {
	if id == "" {
		return NodeExecution{}, perr.New(perr.Invalid, "WORKFLOW_NODE_EXECUTION_ID_REQUIRED")
	}
	return NodeExecution{nodeID: id, state: NodeStatePending}, nil
}

func (e NodeExecution) NodeID() NodeID   { return e.nodeID }
func (e NodeExecution) State() NodeState { return e.state }

// MarkReady: Pending -> Ready ("dependencies satisfied").
func (e NodeExecution) MarkReady() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateReady); err != nil {
		return e, err
	}
	e.state = NodeStateReady
	return e, nil
}

// Skip: Pending -> Skipped ("branch not taken").
func (e NodeExecution) Skip() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateSkipped); err != nil {
		return e, err
	}
	e.state = NodeStateSkipped
	return e, nil
}

// Schedule: Ready -> Scheduled ("task enqueued") — fresh scheduling, as
// distinct from RetryScheduled's retry-after-failure edge, even though
// both land on NodeStateScheduled: the diagram gives them different
// labels, and a history event recording WHICH kind of scheduling happened
// is more useful than one that only says "now scheduled."
func (e NodeExecution) Schedule() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateScheduled); err != nil {
		return e, err
	}
	e.state = NodeStateScheduled
	return e, nil
}

// Wait: Ready -> Waiting ("timer / event / approval").
func (e NodeExecution) Wait() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateWaiting); err != nil {
		return e, err
	}
	e.state = NodeStateWaiting
	return e, nil
}

// ConditionMet: Waiting -> Ready ("condition met").
func (e NodeExecution) ConditionMet() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateReady); err != nil {
		return e, err
	}
	e.state = NodeStateReady
	return e, nil
}

// StartRunning: Scheduled -> Running ("lease acquired").
func (e NodeExecution) StartRunning() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateRunning); err != nil {
		return e, err
	}
	e.state = NodeStateRunning
	return e, nil
}

// Complete: Running -> Completed ("result captured").
func (e NodeExecution) Complete() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateCompleted); err != nil {
		return e, err
	}
	e.state = NodeStateCompleted
	return e, nil
}

// Fail: Running -> Failed ("attempts exhausted"), TimedOut -> Failed
// ("exhausted"), or Waiting -> Failed ("wait timeout, deny policy") — one
// method for the shared destination; transitionNode's table-driven check
// validates legality from whichever state e is actually in.
func (e NodeExecution) Fail() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateFailed); err != nil {
		return e, err
	}
	e.state = NodeStateFailed
	return e, nil
}

// RetryScheduled: Running -> Scheduled ("retryable failure, attempts
// remain") or TimedOut -> Scheduled ("retryable") — the retry-after-failure
// edge, distinct from Schedule's fresh-enqueue edge (see Schedule's doc
// comment).
func (e NodeExecution) RetryScheduled() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateScheduled); err != nil {
		return e, err
	}
	e.state = NodeStateScheduled
	return e, nil
}

// TimeOut: Running -> TimedOut ("timeout").
func (e NodeExecution) TimeOut() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateTimedOut); err != nil {
		return e, err
	}
	e.state = NodeStateTimedOut
	return e, nil
}

// Cancel: Running -> Cancelled ("instance cancelled"), or Waiting ->
// Cancelled ([07 §3.14] "Waiting nodes resolve immediately" — a
// suspended node has no in-flight work to signal or grace-period, so
// cancelling it is immediate, unlike a Running node's own cooperative
// cancellation).
func (e NodeExecution) Cancel() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateCancelled); err != nil {
		return e, err
	}
	e.state = NodeStateCancelled
	return e, nil
}

// BeginCompensating: Completed -> Compensating ("saga rollback").
func (e NodeExecution) BeginCompensating() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateCompensating); err != nil {
		return e, err
	}
	e.state = NodeStateCompensating
	return e, nil
}

// Compensate: Compensating -> Compensated.
func (e NodeExecution) Compensate() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateCompensated); err != nil {
		return e, err
	}
	e.state = NodeStateCompensated
	return e, nil
}

// FailCompensation: Compensating -> CompensationFailed ([07 I10] "A failed
// compensation MUST be terminal and alert" — CompensationFailed has no
// legal outgoing transition, enforced by legalNodeTransitions' nil entry).
func (e NodeExecution) FailCompensation() (NodeExecution, error) {
	if err := transitionNode(e.state, NodeStateCompensationFailed); err != nil {
		return e, err
	}
	e.state = NodeStateCompensationFailed
	return e, nil
}
