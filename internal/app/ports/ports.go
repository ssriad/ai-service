// Package ports declares the application layer's outbound interfaces (L3,
// [03 §3.1]). The application depends on these; adapters (L4) implement them.
// The dependency rule points inward: nothing here imports an adapter.
//
// Tenant-scoped methods take (context.Context, *execctx.ExecutionContext, ...)
// — enforced by the execctxsig analyzer.
package ports

import (
	"context"
	"time"

	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// ConversationStore persists the Conversation aggregate ([02 §3.3]). Tenant
// isolation is the implementation's responsibility; callers pass the tenant via
// the ExecutionContext, never as a hand-assembled predicate.
type ConversationStore interface {
	Save(ctx context.Context, ec *execctx.ExecutionContext, c *conversation.Conversation) error
	Get(ctx context.Context, ec *execctx.ExecutionContext, id string) (*conversation.Conversation, error)
}

// Event is a fact the platform emits ([ADR-0032], [17 §3.4] the envelope).
// Every event, platform or plugin, carries this same envelope; Payload
// varies, the envelope never does ([17 I4]). Opaque payload — the bus
// distributes, it does not interpret.
type Event struct {
	// ID is globally unique — the idempotency key for every consumer
	// ([17 §3.4] event_id).
	ID string
	// Type is <entity>.<action> from the closed taxonomy ([17 §3.3]).
	Type string
	// SchemaVersion is per-type, starting at 1 ([17 §3.9], [ADR-0000 V9]).
	SchemaVersion int
	TenantID      string
	// RunID is set where applicable ([17 §3.4]); empty for events with no
	// associated run.
	RunID string
	// Correlation groups everything belonging to one logical operation.
	Correlation string
	// CausationID is the event_id of the event that caused this one, when
	// this event was itself caused by another event rather than a direct
	// state change ([17 §3.4]) — empty when there is no causing event.
	CausationID string
	// OccurredAt is when the fact happened, NOT when it is published —
	// outbox relay delay, redelivery, and replay all mean publish time is
	// not the event's time ([17 §3.4]). Callers supply it from
	// execctx.Clock(), never time.Now() directly ([ADR-0000 P9]).
	OccurredAt time.Time
	// Producer names the component and version that emitted this event
	// ([17 §3.4]).
	Producer string
	// TraceContext is the W3C traceparent string, so a consumer's work
	// joins the originating trace ([17 §3.4]).
	TraceContext string
	// GraphNodeID links back to the authoritative Execution Graph node this
	// event was derived from, when applicable ([17 §3.4]) — empty when the
	// event has no single originating node.
	GraphNodeID string
	Payload     []byte
}

// EventSink appends events to the transactional outbox ([ADR-0032]) within the
// caller's transaction, so a state change and its event commit atomically.
type EventSink interface {
	Enqueue(ctx context.Context, ec *execctx.ExecutionContext, ev Event) error
}

// ConsumerSpec declares a durable consumer ([17 §3.8]) — name, what it
// receives, and its replay-safety declaration ([17 §3.10.1] "Consumer
// declares... on replay").
type ConsumerSpec struct {
	// Name identifies this durable consumer; it survives restarts and keeps
	// its own position ([17 §3.8] "Durable consumer").
	Name string
	// EventTypes filters which <entity>.<action> types this consumer
	// receives; empty means every runtime event type.
	EventTypes []string
	// TenantID restricts delivery to one tenant when set — empty means
	// every tenant, which is platform-internal only, explicitly authorized,
	// and audited ([17 §3.5] "Cross-tenant consumers").
	TenantID string
	// ReplaySafe declares whether this consumer's handling is idempotent
	// and side-effect-free, or safely repeatable ([17 §3.10.1]). false
	// means this consumer can NEVER be a replay target — Replay MUST
	// refuse.
	ReplaySafe bool
	// FromSequence seeds this durable consumer's start position the FIRST
	// time it is created; 0 means the stream's retained beginning. On a
	// later Subscribe call for a consumer that already exists, this is
	// IGNORED — the server's own tracked (acked) position is authoritative
	// ([17 §3.8] "Durable consumer: named, with its own position; survives
	// restarts" — the server remembering position IS the resumability
	// guarantee). JetStream itself enforces this: DeliverPolicy/
	// OptStartSeq only take effect at consumer creation.
	FromSequence int64
}

// Delivery is one event handed to a consumer, plus the metadata a handler
// needs to satisfy its obligations ([17 §3.7.1]).
type Delivery struct {
	Event Event
	// DeliveryCount is how many times this event has been (re)delivered to
	// THIS consumer, starting at 1. Exceeding the adapter's configured max
	// moves the event to the DLQ ([17 §3.11]).
	DeliveryCount int
	// Replayed marks a delivery produced by Replay rather than live
	// distribution ([17 I15]) — a handler MAY treat replay differently.
	Replayed bool
	// StreamSequence is this event's position on the underlying stream —
	// opaque outside the adapter, but round-trippable back into
	// ConsumerSpec.FromSequence to seed a NEW consumer's start position
	// (e.g. EventService.Subscribe's resumable cursor, [20 §3.2]).
	StreamSequence int64
}

// Handler processes one delivery. Returning nil acks; returning an error
// nacks for redelivery with backoff ([17 §3.7]). A handler MUST NOT be
// called again for the same delivery until it returns — the adapter does
// not pipeline concurrent handler calls for one delivery.
type Handler func(ctx context.Context, d Delivery) error

// ReplayRequest targets replay at ONE named consumer, never broadcast
// ([17 §3.10.1] I12, [17 I12]).
type ReplayRequest struct {
	ConsumerName string
	// FromSequence is the position to replay from (adapter-defined
	// ordering within the targeted consumer's filtered view).
	FromSequence int64
}

// EventConsumer is the consumption-side port ([17 §3.8], [17 §3.10],
// [17 §3.11], [03 §3.5.1]) — the sibling of EventPublisher. No component
// above the adapter boundary sees a broker client, subject grammar, or
// consumer-group primitive ([17 §3.14] "the abstraction that keeps it
// replaceable").
type EventConsumer interface {
	// Subscribe registers (or resumes) a durable consumer and delivers
	// events to handler until ctx is cancelled. Blocks the caller's
	// goroutine — callers run it in their own goroutine, matching
	// RunNodeSource's own long-lived-call shape. ec is always
	// execctx.System(...) — registering a durable consumer is
	// platform-internal, not a single tenant's request, matching
	// PlatformAuditWriter's own reasoning; ConsumerSpec.TenantID (not ec)
	// is what optionally scopes the SUBSCRIPTION itself to one tenant.
	Subscribe(ctx context.Context, ec *execctx.ExecutionContext, spec ConsumerSpec, handler Handler) error
	// Replay re-delivers history to ONE already-registered consumer
	// ([17 §3.10.1]). Refuses if that consumer's spec declared
	// ReplaySafe: false ([17 I13]) or does not exist. Replay is
	// rate-limited by the adapter ([17 §3.10.1]) and never writes to the
	// Execution Graph ([17 I14]).
	Replay(ctx context.Context, ec *execctx.ExecutionContext, req ReplayRequest) error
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

// WorkflowTask is a request to enqueue one dispatch-ready workflow node
// ([07 §3.9.1] "node becomes Ready -> outbox relay publishes task",
// [07 I15] "Node result capture and next-task dispatch MUST commit
// atomically" — inserting this row in the SAME transaction as the
// AppendNode that recorded the node's Ready/ConditionMet history event is
// what makes that invariant hold, mirroring EventSink.Enqueue's own
// same-transaction-as-the-state-change shape exactly). VisibleAt is when
// the relay ([internal/runtime/relay], via WorkflowTaskReader) may first
// dispatch it — the zero value means "now" ([07 §3.4.1] "task enqueued");
// a `timer` node's resume sets it to the timer's fire instant instead
// ([07 §3.12]).
type WorkflowTask struct {
	InstanceID string
	NodeID     string
	Attempt    int
	VisibleAt  time.Time
}

// WorkflowTaskWriter enqueues a workflow task within the caller's
// transaction. A narrow, workflow-specific sibling of GraphAppender/
// EventSink — not folded into GraphAppender itself because a graph append
// and a task enqueue are two different tables with two different
// downstream consumers (replay/audit vs. the task-dispatch relay), the
// same separation EventSink already draws from GraphAppender for the
// identical reason ([ADR-0032]).
type WorkflowTaskWriter interface {
	EnqueueTask(ctx context.Context, ec *execctx.ExecutionContext, t WorkflowTask) error
}

// WorkflowWait is the durable detail of what a Waiting node is waiting
// for ([07 §3.12], migration 0012's own reasoning: history's
// WorkflowNodePayload only carries NodeID/ToState, not enough for a
// resumer to know WHICH correlation key or WHICH approval binding governs
// this node). Exactly one of CorrelationKey (wait_event), FireAt (timer),
// or Detail (wait_approval's encoded approval.Request) is meaningful,
// selected by Kind — mirroring Binding's own "exactly one source
// populated" discipline in internal/domain/workflow.
type WorkflowWait struct {
	InstanceID      string
	NodeID          string
	Kind            string // "timer" | "wait_event" | "wait_approval"
	CorrelationKey  string
	FireAt          time.Time
	Detail          []byte
}

// WorkflowWaitWriter registers a node's wait, and resolves it, within the
// caller's transaction — both committed atomically with the AppendNode
// that records the corresponding Ready->Waiting or Waiting->{Ready,Failed}
// transition, the same reasoning WorkflowTaskWriter documents for
// Ready->Scheduled dispatch ([07 I15]).
type WorkflowWaitWriter interface {
	Register(ctx context.Context, ec *execctx.ExecutionContext, w WorkflowWait) error
	// Resolve marks a still-pending wait resolved, storing the outcome
	// detail a resumed node's own Scheduled->Running->Completed pass reads
	// back (WaitReader.Wait) to know what to record. Refuses
	// (WORKFLOW_WAIT_ALREADY_RESOLVED-class error, adapter-defined code)
	// if the wait is already resolved — resume is claim-once, so a second
	// event matching the same correlation key, or a duplicate approval
	// decision, cannot double-process the same node.
	Resolve(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string, detail []byte) error
}

// AuditWriter appends tenant-bound audit records within the caller's
// transaction, so the audited state change and its audit record commit
// atomically ([18 §3.13.2], [23 §3.8]: "audit write fails -> fail the
// operation — an unauditable action must not proceed"). There is no update
// or delete method; audit_records grants INSERT and SELECT only ([A5 §4.8]
// I6).
type AuditWriter interface {
	Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.Record) error
}

// PlatformAuditWriter appends tenant-less audit records ([A5 §4.8b],
// [ADR-0043]) — plugin admission/quarantine/removal and any denial recorded
// before a tenant claim resolves. It is a standalone port, not a Tx method:
// neither call site has an open UnitOfWork transaction to share (admission
// commits through its own registry-publication path; pre-tenant-resolution
// denials have no tenant to bind a Tx to). ec is always execctx.System(...)
// here — genuinely tenant-less, never execctx.Root — but still carries
// correlation and principal, and its presence keeps this port to the same
// [25 §8] two-parameter convention as every other runtime operation.
// Implementations MUST still write atomically — the same "fail the
// operation" invariant applies.
type PlatformAuditWriter interface {
	Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.PlatformRecord) error
}

// Tx is the transactional scope handed to a unit of work. Every store obtained
// from it shares one transaction, so aggregate state, graph nodes, and outbound
// events commit or roll back together ([ADR-0032], [ADR-0021]).
type Tx interface {
	Conversations() ConversationStore
	Runs() RunStore
	Graph() GraphAppender
	Events() EventSink
	Audit() AuditWriter
	WorkflowTasks() WorkflowTaskWriter
	WorkflowWaits() WorkflowWaitWriter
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

// RunReader reads a run's own durable metadata outside a write
// transaction — today, just the principal snapshot a workflow instance's
// resume path rehydrates ExecutionContext from ([07 §3.9.4], I12; [A5
// §4.2] "principal — verified claims snapshot [ADR-0013]"). ec scopes the
// read to its own tenant via RLS exactly like GraphReader — the caller
// must already know (from workflow_instances.tenant_id) which tenant's
// run this is, matching how History/RunNodes are looked up by ID within
// an already-tenant-bound ec, never across tenants.
type RunReader interface {
	RunPrincipal(ctx context.Context, ec *execctx.ExecutionContext, runID string) (shared.Principal, error)
	// RunWorkflowInstance reads the workflow instance a run acquired, when
	// it did ([07 §3.13] "A Run acquires a workflow instance when it
	// needs durability" — runs.workflow_instance_id, [A5 §4.2]). Returns
	// ("", nil) for a run that never acquired one (workflow_instance_id
	// IS NULL) — a non-durable run, e.g. a Direct-dispatch StartRun — so
	// a caller (RunService.ResolveApproval/CancelRun) can distinguish
	// "no durable instance to resume/cancel" from a real error.
	RunWorkflowInstance(ctx context.Context, ec *execctx.ExecutionContext, runID string) (string, error)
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

// AuditQuery narrows a tenant's audit-record listing ([23 §3.8]). PageToken
// is opaque and server-generated ([20 §5] "Never offset-based — offsets are
// wrong under concurrent writes"); empty selects the first page. PageSize is
// clamped by the implementation, never trusted as an exact count.
type AuditQuery struct {
	EventType audit.EventType // "" matches every event type
	PageSize  int
	PageToken string
}

// AuditPage is one page of a tenant's audit records, oldest-to-newest within
// the page, plus the opaque token for the next page (empty when exhausted).
type AuditPage struct {
	Records       []audit.Record
	NextPageToken string
}

// AuditReader serves READS of the tenant-scoped audit trail ([23 §3.8]) —
// separate from AuditWriter because reading and writing audit have different
// authorization shapes (I10 "Zone 3 access MUST be audited": every read
// through this port MUST itself produce an EventAuditAccess write via
// AuditWriter, "auditing the auditors").
type AuditReader interface {
	List(ctx context.Context, ec *execctx.ExecutionContext, q AuditQuery) (AuditPage, error)
}
