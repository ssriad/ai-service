// Package stream is the internal streaming event model ([16 §3.1]).
//
// Foundational rule ([16 §3.1.2]): the stream is a PROJECTION of the Execution
// Graph, never a second record. An event exists because a graph node was
// recorded; the graph is the truth, the stream is what a client is shown of it.
// Not every node becomes an event — internal and planner-internal decisions are
// recorded and never streamed (also a security requirement: planner state must
// not leak, [18], [IMPLEMENTATION-PLAN freeze line]).
//
// Pure domain (L1): no I/O, no context, no clock. Identity is (run_id,
// graph_seq); ordering is total per run by graph_seq ([16 §3.3]). Streaming
// never reads history_seq.
package stream

import (
	"encoding/json"
	"time"

	"github.com/airuntime/platform/internal/domain/execution"
)

// EventType is the closed streaming taxonomy ([16 §3.2]). Stability tiers per
// [ADR-0000 §6]: T1 is the stable public contract (additive-only); T2 may evolve
// between minor versions. Clients MUST tolerate unknown types — that obligation
// is what lets T2 evolve without breaking anyone.
type EventType string

const (
	// Lifecycle — T1.
	EventRunStarted   EventType = "run.started"
	EventRunCompleted EventType = "run.completed"
	EventRunFailed    EventType = "run.failed"
	// Stage — T2.
	EventStageCompleted EventType = "stage.completed"
	// Content — T1.
	EventContentComplete EventType = "content.complete"
	// Tool — T1.
	EventToolSelected  EventType = "tool.selected"
	EventToolCompleted EventType = "tool.completed"
	// Approval — T1.
	EventApprovalRequested EventType = "approval.requested"
	// Error — T1.
	EventError EventType = "error"
)

// Event is one internal stream event ([16 §3.2]). Every event is independently
// interpretable ([16 §3.2.1]) — a client joining at sequence n parses event n
// without the events it missed. Payload is bounded and opaque; it never carries
// a secret (structural: secrets never enter the graph either).
type Event struct {
	RunID      string
	Sequence   int64 // graph_seq — monotonic, gapless per run
	Type       EventType
	Stage      string
	OccurredAt time.Time
	Payload    []byte
}

// Project maps a graph node to a stream event, implementing the explicit
// per-node-type mapping of [16 §3.1.2] ("never emit everything"). The bool is
// false when the node is recorded but not streamed — internal decisions
// (policy, budget arithmetic) and planner-internal nodes (capability decisions,
// behavior activations) are deliberately invisible to the client.
//
// The mapping is total over the node taxonomy so a newly recorded node type has
// a defined stream disposition rather than accidentally leaking.
func Project(n execution.Node) (Event, bool) {
	ev := Event{
		RunID:      n.RunID,
		Sequence:   n.GraphSeq,
		Stage:      n.Stage,
		OccurredAt: n.OccurredAt,
	}
	switch n.Type {
	case execution.NodeStageTransition:
		ev.Type = EventStageCompleted
	case execution.NodeOutcome:
		if op, ok := decodeOutcome(n.Payload); ok && !op.Success {
			ev.Type = EventRunFailed
		} else {
			ev.Type = EventRunCompleted
		}
	case execution.NodeGeneration:
		ev.Type = EventContentComplete
	case execution.NodeToolSelection:
		ev.Type = EventToolSelected
	case execution.NodeInvocation:
		ev.Type = EventToolCompleted
	case execution.NodeApproval:
		ev.Type = EventApprovalRequested

	// Recorded but NOT streamed: internal/planner-internal decisions. Emitting
	// these would leak planner state ([18], freeze line) or internal arithmetic
	// with no client value ([16 §3.1.2]).
	case execution.NodeCapabilityDecision,
		execution.NodePolicyDecision,
		execution.NodeBehaviorActivation,
		execution.NodeRetry,
		execution.NodeFallback,
		execution.NodeSubstitution:
		return Event{}, false

	default:
		// An unmapped node type is not streamed until its disposition is
		// declared — fail closed, never leak by default.
		return Event{}, false
	}
	return ev, true
}

func decodeOutcome(b []byte) (execution.OutcomePayload, bool) {
	var op execution.OutcomePayload
	if err := json.Unmarshal(b, &op); err != nil {
		return execution.OutcomePayload{}, false
	}
	return op, true
}

// ProjectRun projects a run's graph nodes (given in graph_seq order) into the
// ordered stream events a client sees. The result is intentionally NOT
// contiguous in Sequence: non-streamed nodes are skipped, and per [16 §3.4.2] a
// subset view legitimately has sequence gaps — "gap means corruption" holds
// only for an unfiltered subscription, never for this projection. Gaplessness
// of graph_seq itself is a property of the record, guaranteed by the allocator
// ([ADR-0041]), not re-checked here.
func ProjectRun(nodes []execution.Node) []Event {
	out := make([]Event, 0, len(nodes))
	for _, n := range nodes {
		if ev, ok := Project(n); ok {
			out = append(out, ev)
		}
	}
	return out
}
