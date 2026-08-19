// Package ports declares the application layer's outbound interfaces (L3,
// [03 §3.1]). The application depends on these; adapters (L4) implement them.
// The dependency rule points inward: nothing here imports an adapter.
//
// Tenant-scoped methods take (context.Context, *execctx.ExecutionContext, ...)
// — enforced by the execctxsig analyzer.
package ports

import (
	"context"

	"github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// ConversationStore persists the Conversation aggregate ([02 §3.3]). Tenant
// isolation is the implementation's responsibility; callers pass the tenant via
// the ExecutionContext, never as a hand-assembled predicate.
type ConversationStore interface {
	Save(ctx context.Context, ec *execctx.ExecutionContext, c *conversation.Conversation) error
	Get(ctx context.Context, ec *execctx.ExecutionContext, id string) (*conversation.Conversation, error)
}

// Event is a fact the platform emits ([ADR-0032]). Opaque payload; the bus
// distributes, it does not interpret.
type Event struct {
	ID          string
	Type        string
	TenantID    string
	Correlation string
	Payload     []byte
}

// EventSink appends events to the transactional outbox ([ADR-0032]) within the
// caller's transaction, so a state change and its event commit atomically.
type EventSink interface {
	Enqueue(ctx context.Context, ec *execctx.ExecutionContext, ev Event) error
}

// RunRecord opens a run — the graph_seq allocation scope ([A5 §4.3.1]).
type RunRecord struct {
	ID                 string
	WorkflowInstanceID string // "" for a non-durable run
	CorrelationID      string
	Mode               string
}

// RunStore creates the allocation rows the Execution Graph appends against.
// OpenInstance is idempotent: a durable timeline (e.g. a conversation) is
// created once and reused across runs ([A5 §4.3.1]).
type RunStore interface {
	OpenInstance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) error
	OpenRun(ctx context.Context, ec *execctx.ExecutionContext, run RunRecord) error
}

// AppendNode is a request to append one node to the Execution Graph. Sequence
// numbers are NOT supplied by the caller — the appender allocates graph_seq
// from the run row and history_seq from the instance row, transactionally
// ([A5 §4.3.1]).
type AppendNode struct {
	RunID              string
	WorkflowInstanceID string
	Type               execution.NodeType
	Stage              string
	ParentNodeID       string
	ReplayRelevant     bool
	Payload            []byte
}

// GraphAppender appends to the authoritative, append-only Execution Graph
// ([ADR-0021]). It returns the persisted node with its allocated sequences.
type GraphAppender interface {
	Append(ctx context.Context, ec *execctx.ExecutionContext, n AppendNode) (execution.Node, error)
}

// Tx is the transactional scope handed to a unit of work. Every store obtained
// from it shares one transaction, so aggregate state, graph nodes, and outbound
// events commit or roll back together ([ADR-0032], [ADR-0021]).
type Tx interface {
	Conversations() ConversationStore
	Runs() RunStore
	Graph() GraphAppender
	Events() EventSink
}

// UnitOfWork runs fn inside a single transaction, binding the RLS tenant for
// its duration ([A5]).
type UnitOfWork interface {
	Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(Tx) error) error
}

// GraphReader reads the Execution Graph outside a write transaction — for
// replay and for streaming/audit. History returns a workflow instance's
// replay-relevant nodes ordered by history_seq; RunNodes returns a run's nodes
// ordered by graph_seq ([A5 §4.3]).
type GraphReader interface {
	History(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) ([]execution.Node, error)
	RunNodes(ctx context.Context, ec *execctx.ExecutionContext, runID string) ([]execution.Node, error)
}

// GraphCommitObserver is notified, AFTER a unit of work commits, of the graph
// nodes it appended. This is the sole post-commit emission point for streaming
// ([16 §3.1.2], [06 §3.9] StreamMiddleware): live events originate here and
// nowhere else, so no in-flight or uncommitted state can ever be streamed
// ([16 I1]). Observers must not block the caller (the committing goroutine);
// delivery to subscribers is their concern.
type GraphCommitObserver interface {
	NodesCommitted(nodes []execution.Node)
}

// RunNodeSource yields committed Execution Graph nodes for a run, unifying
// catch-up (already committed) and live (post-commit) delivery behind one
// stream, in graph_seq order, with no duplication and no gap at the seam
// ([16 §3.6 I9]). It surfaces ONLY committed nodes ([16 §3.1.2, I1]). The
// returned channel is closed when the run reaches a terminal node or the
// context is cancelled. This is the single node feed that replay, catch-up, and
// live streaming all pass through before the one projection ([16 §3.1.2]).
type RunNodeSource interface {
	Nodes(ctx context.Context, ec *execctx.ExecutionContext, runID string, fromSequence int64) (<-chan execution.Node, error)
}
