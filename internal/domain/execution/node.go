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
)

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
