// Package execution is the Execution Graph domain ([ADR-0021], [06 §3.7], [A5
// §4.3]). The graph is the run's AUTHORITATIVE, append-only record: current
// runtime state is derived from it by folding nodes, never stored as truth.
//
// Pure domain (L1): no I/O, no context, no clock. The reducer here is the
// replay engine's core and MUST be deterministic — folding the same nodes in
// the same order always yields the same state ([ADR-0000 P9]). Persistence,
// sequence allocation, and side effects live in the adapters; replay touches
// none of them.
package execution

import "time"

// NodeType is the closed node taxonomy ([06 §3.7.1]). Adding a type is additive
// ([06 §3.9]); consumers tolerate unknown types.
type NodeType string

const (
	NodeStageTransition    NodeType = "StageTransition"
	NodeBehaviorActivation NodeType = "BehaviorActivation"
	NodeCapabilityDecision NodeType = "CapabilityDecision"
	NodeToolSelection      NodeType = "ToolSelection"
	NodeInvocation         NodeType = "Invocation"
	NodeRetry              NodeType = "Retry"
	NodeFallback           NodeType = "Fallback"
	NodeSubstitution       NodeType = "Substitution"
	NodeApproval           NodeType = "Approval"
	NodeGeneration         NodeType = "Generation"
	NodePolicyDecision     NodeType = "PolicyDecision"
	NodeOutcome            NodeType = "Outcome"

	// The types below are the Workflow Engine's subgraph node types
	// ([07 §3.8.3] names six as an ILLUSTRATIVE example — "NodeScheduled ·
	// NodeStarted · NodeCompleted · TimerFired · EventReceived ·
	// ApprovalDecided" — not an exhaustive list; ApprovalDecided reuses
	// NodeApproval above rather than duplicating it, since both record the
	// identical argument-digest-bound HITL decision [09 §3.9] describes).
	// The full set here is derived from [07 §3.4.1]'s own node lifecycle
	// diagram: every one of internal/domain/workflow.NodeState's 13
	// values that can be a transition TARGET has exactly one recording
	// type (Pending is never a target, so needs none; several diagram
	// edges into the SAME target — e.g. Ready->Scheduled "task enqueued"
	// and Running/TimedOut->Scheduled "retryable" — deliberately share one
	// type, since internal/domain/workflow.Fold only needs the resulting
	// state, never which labeled edge produced it, [07 fold.go]'s own
	// reasoning). Each carries a WorkflowNodePayload.
	NodeReady              NodeType = "Ready"              // Pending -> Ready ("dependencies satisfied")
	NodeScheduled          NodeType = "Scheduled"          // -> Scheduled ("task enqueued" / "retryable")
	NodeStarted            NodeType = "Started"            // Scheduled -> Running ("lease acquired")
	NodeCompleted          NodeType = "Completed"          // Running -> Completed ("result captured")
	NodeFailed             NodeType = "Failed"             // -> Failed (attempts exhausted / wait timeout+deny)
	NodeTimedOut           NodeType = "TimedOut"           // Running -> TimedOut ("timeout")
	NodeSkipped            NodeType = "Skipped"            // Pending -> Skipped ("branch not taken")
	NodeCancelled          NodeType = "Cancelled"          // Running -> Cancelled ("instance cancelled")
	NodeWaiting            NodeType = "Waiting"            // Ready -> Waiting ("timer / event / approval")
	NodeTimerFired         NodeType = "TimerFired"         // Waiting -> Ready ("condition met", timer)
	NodeEventReceived      NodeType = "EventReceived"      // Waiting -> Ready ("condition met", event)
	NodeCompensationBegan  NodeType = "CompensationBegan"  // Completed -> Compensating ("saga rollback")
	NodeCompensated        NodeType = "Compensated"        // Compensating -> Compensated
	NodeCompensationFailed NodeType = "CompensationFailed" // Compensating -> CompensationFailed
)

// WorkflowNodePayload is the payload every workflow-subgraph node type
// above carries: which node (within the pinned Definition) this event
// concerns, and the resulting lifecycle state. ToState is carried
// EXPLICITLY rather than derived from NodeType alone, because one node
// type — the reused NodeApproval — can resolve to more than one state
// depending on the outcome (approved continues to Ready; rejected or
// timed out goes to Failed, [07 §3.4.1]'s Waiting -> {Ready, Failed}
// edges). ToState is a plain string, not
// internal/domain/workflow.NodeState: this package does not import
// workflow (doc 07's own domain) for one field's type, matching
// capreg/toolreg's discipline of staying free of a sibling package it
// does not otherwise need — the projection into a typed NodeState happens
// in internal/domain/workflow itself, which already imports this package.
type WorkflowNodePayload struct {
	NodeID  string `json:"node_id"`
	ToState string `json:"to_state"`
}

// Node is one typed vertex of the graph ([A5 §4.3]). graph_seq is gapless per
// run (streaming/audit); history_seq is contiguous per workflow instance
// (replay). A node bearing a history_seq is always replay-relevant ([07 I2a]).
type Node struct {
	ID                 string
	TenantID           string
	RunID              string
	GraphSeq           int64
	WorkflowInstanceID string
	HistorySeq         int64
	ReplayRelevant     bool
	ParentNodeID       string
	Type               NodeType
	Stage              string
	Payload            []byte
	OccurredAt         time.Time
}

// Phase is the derived lifecycle of a run, reconstructed by replay.
type Phase string

const (
	PhasePending   Phase = "pending"
	PhaseRunning   Phase = "running"
	PhaseSucceeded Phase = "succeeded"
	PhaseFailed    Phase = "failed"
)

// RunState is the runtime state DERIVED from the graph, never stored as the
// source of truth. Two replays of the same history produce identical RunState.
type RunState struct {
	Phase          Phase
	NodeCount      int
	LastHistorySeq int64
	// Terminal is set once an Outcome node is folded; further nodes after a
	// terminal outcome are a replay invariant violation the caller can detect.
	Terminal bool
}

// OutcomePayload is the small, typed shape an Outcome node carries so the
// reducer can derive terminal phase without interpreting opaque bytes here.
// The adapter marshals/unmarshals it; the reducer receives it already decoded.
type OutcomePayload struct {
	Success bool
	Reason  string
}
