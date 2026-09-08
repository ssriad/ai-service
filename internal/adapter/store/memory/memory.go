// Package memory is an in-process implementation of the application ports
// ([03 §3.1] L4). It lets the vertical slice, recovery tests, and replay tests
// exercise the full application path — ExecutionContext, tenant scoping, atomic
// state+graph+event commit — without external infrastructure, and it enforces
// the same tenant-isolation contract as the Postgres RLS adapter.
//
// It additionally serves the relay's cross-tenant outbox read/mark contract, so
// at-least-once delivery and dedup can be tested against an embedded broker.
package memory

import (
	"context"
	"sort"
	"sync"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
)

type convKey struct{ tenant, id string }

// runKey scopes a run row by tenant, matching convKey's own pattern —
// mirrors RLS's tenant_id predicate structurally, so a cross-tenant
// RunPrincipal read misses exactly like it would against Postgres.
type runKey struct{ tenant, id string }

type outboxRow struct {
	rec       ports.Event
	published bool
	seq       int64 // global append order, for deterministic relay ordering
}

// waitKey scopes a workflow wait row, mirroring runKey/convKey's own
// tenant-partitioning pattern.
type waitKey struct{ instanceID, nodeID string }

// Store is a tenant-partitioned in-memory backing for the ports.
type Store struct {
	mu            sync.Mutex
	conversations map[convKey]conversation.Conversation
	nodes         []execution.Node
	runGraphSeq   map[string]int64 // run_id -> last graph_seq
	instHistSeq   map[string]int64 // instance_id -> last history_seq
	runPrincipals map[runKey]shared.Principal
	runInstances  map[runKey]string
	outbox        []*outboxRow
	outboxSeq     int64
	auditRecords  []audit.Record
	observers     []ports.GraphCommitObserver
	workflowTasks []ports.WorkflowTask
	workflowWaits map[waitKey]ports.WorkflowWait
	waitResolved  map[waitKey]bool
}

// New returns an empty Store. Optional GraphCommitObservers are notified, after
// each commit, of the graph nodes it appended — the post-commit emission point
// for live streaming ([16 §3.1.2]).
func New(observers ...ports.GraphCommitObserver) *Store {
	return &Store{
		conversations: make(map[convKey]conversation.Conversation),
		runGraphSeq:   make(map[string]int64),
		instHistSeq:   make(map[string]int64),
		runPrincipals: make(map[runKey]shared.Principal),
		runInstances:  make(map[runKey]string),
		observers:     observers,
		workflowWaits: make(map[waitKey]ports.WorkflowWait),
		waitResolved:  make(map[waitKey]bool),
	}
}

// Do runs fn against a transactional view. On error, staged writes are
// discarded so state, graph nodes, and events roll back together ([ADR-0032]).
// After a successful commit, appended nodes are handed to observers — strictly
// post-commit, so no uncommitted node can ever be streamed ([16 I1]).
func (s *Store) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	s.mu.Lock()
	tx := &txn{parent: s, tenant: ec.Tenant().String()}
	if err := fn(tx); err != nil {
		s.mu.Unlock()
		return err
	}
	tx.commit()
	committed := tx.stagedNodes
	s.mu.Unlock()

	// Notify outside the lock: observers must not re-enter the store, and the
	// committing goroutine must not be held by subscriber delivery.
	if len(committed) > 0 {
		for _, o := range s.observers {
			o.NodesCommitted(committed)
		}
	}
	return nil
}

// --- GraphReader (reads outside a write transaction) ---

func (s *Store) History(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) ([]execution.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tenant := ec.Tenant().String()
	var out []execution.Node
	for _, n := range s.nodes {
		if n.TenantID == tenant && n.WorkflowInstanceID == instanceID && n.ReplayRelevant {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HistorySeq < out[j].HistorySeq })
	return out, nil
}

func (s *Store) RunNodes(ctx context.Context, ec *execctx.ExecutionContext, runID string) ([]execution.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tenant := ec.Tenant().String()
	var out []execution.Node
	for _, n := range s.nodes {
		if n.TenantID == tenant && n.RunID == runID {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GraphSeq < out[j].GraphSeq })
	return out, nil
}

// --- Relay outbox contract (system-level, cross-tenant) ---

// Unpublished returns unpublished outbox rows across all tenants, in append
// order, up to limit. The relay is infrastructure and is not tenant-scoped.
func (s *Store) Unpublished(ctx context.Context, limit int) ([]ports.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ports.Event
	for _, r := range s.outbox {
		if !r.published {
			out = append(out, r.rec)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// MarkPublished stamps rows published. Idempotent: marking an already-published
// or unknown id is a no-op, which is what at-least-once redelivery needs.
func (s *Store) MarkPublished(ctx context.Context, eventIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]bool, len(eventIDs))
	for _, id := range eventIDs {
		want[id] = true
	}
	for _, r := range s.outbox {
		if want[r.rec.ID] {
			r.published = true
		}
	}
	return nil
}

// Events returns a copy of the committed outbox, for tests to assert on.
func (s *Store) Events() []ports.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ports.Event, 0, len(s.outbox))
	for _, r := range s.outbox {
		out = append(out, r.rec)
	}
	return out
}

// AuditRecords returns a copy of the committed tenant-bound audit records,
// for tests to assert completeness on.
func (s *Store) AuditRecords() []audit.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]audit.Record, len(s.auditRecords))
	copy(out, s.auditRecords)
	return out
}

// txn is the per-transaction scope. It stages writes and promotes them on
// commit, so an aborted fn leaves the store untouched.
type txn struct {
	parent *Store
	tenant string

	stagedConvs      map[convKey]conversation.Conversation
	stagedNodes      []execution.Node
	stagedEvents     []ports.Event
	stagedAudit      []audit.Record
	stagedPrincipals map[runKey]shared.Principal
	stagedInstances  map[runKey]string
	stagedTasks      []ports.WorkflowTask
	stagedWaits      map[waitKey]ports.WorkflowWait
	stagedResolved   map[waitKey]bool
	// local sequence allocation, seeded from committed state at first use.
	graphSeq map[string]int64
	histSeq  map[string]int64
}

func (t *txn) commit() {
	s := t.parent
	for k, v := range t.stagedConvs {
		s.conversations[k] = v
	}
	for id, v := range t.graphSeq {
		s.runGraphSeq[id] = v
	}
	for id, v := range t.histSeq {
		s.instHistSeq[id] = v
	}
	s.nodes = append(s.nodes, t.stagedNodes...)
	for _, ev := range t.stagedEvents {
		s.outboxSeq++
		s.outbox = append(s.outbox, &outboxRow{rec: ev, seq: s.outboxSeq})
	}
	s.auditRecords = append(s.auditRecords, t.stagedAudit...)
	for k, v := range t.stagedPrincipals {
		s.runPrincipals[k] = v
	}
	for k, v := range t.stagedInstances {
		s.runInstances[k] = v
	}
	s.workflowTasks = append(s.workflowTasks, t.stagedTasks...)
	for k, v := range t.stagedWaits {
		s.workflowWaits[k] = v
	}
	for k, v := range t.stagedResolved {
		s.waitResolved[k] = v
	}
}

// Tx accessors.
func (t *txn) Conversations() ports.ConversationStore  { return t }
func (t *txn) Runs() ports.RunStore                    { return t }
func (t *txn) Graph() ports.GraphAppender              { return t }
func (t *txn) Events() ports.EventSink                 { return t }
func (t *txn) Audit() ports.AuditWriter                { return t }
func (t *txn) WorkflowTasks() ports.WorkflowTaskWriter { return t }
func (t *txn) WorkflowWaits() ports.WorkflowWaitWriter { return t }

// WorkflowTaskWriter.
func (t *txn) EnqueueTask(ctx context.Context, ec *execctx.ExecutionContext, task ports.WorkflowTask) error {
	t.stagedTasks = append(t.stagedTasks, task)
	return nil
}

// WorkflowWaitWriter.
func (t *txn) Register(ctx context.Context, ec *execctx.ExecutionContext, w ports.WorkflowWait) error {
	if t.stagedWaits == nil {
		t.stagedWaits = make(map[waitKey]ports.WorkflowWait)
	}
	t.stagedWaits[waitKey{instanceID: w.InstanceID, nodeID: w.NodeID}] = w
	return nil
}

// Resolve claims a still-pending wait — checking staged-over-committed
// resolution state, mirroring Append's own graphSeq/histSeq lookup
// pattern, so a wait registered AND resolved within the same transaction
// (unusual, but not structurally prevented) and a wait resolved against
// an already-committed registration both behave correctly.
func (t *txn) Resolve(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string, detail []byte) error {
	key := waitKey{instanceID: instanceID, nodeID: nodeID}
	alreadyResolved := t.stagedResolved[key]
	if !alreadyResolved {
		alreadyResolved = t.parent.waitResolved[key]
	}
	if alreadyResolved {
		return perr.New(perr.FailedPrecondition, "WORKFLOW_WAIT_ALREADY_RESOLVED_OR_NOT_FOUND",
			perr.I("instance_id", instanceID), perr.I("node_id", nodeID))
	}
	if t.stagedResolved == nil {
		t.stagedResolved = make(map[waitKey]bool)
	}
	t.stagedResolved[key] = true
	if w, ok := t.stagedWaits[key]; ok {
		w.Detail = detail
		t.stagedWaits[key] = w
	} else if w, ok := t.parent.workflowWaits[key]; ok {
		w.Detail = detail
		if t.stagedWaits == nil {
			t.stagedWaits = make(map[waitKey]ports.WorkflowWait)
		}
		t.stagedWaits[key] = w
	} else {
		return perr.New(perr.FailedPrecondition, "WORKFLOW_WAIT_ALREADY_RESOLVED_OR_NOT_FOUND",
			perr.I("instance_id", instanceID), perr.I("node_id", nodeID))
	}
	return nil
}

// ConversationStore.
func (t *txn) Save(ctx context.Context, ec *execctx.ExecutionContext, c *conversation.Conversation) error {
	if ec.Tenant().String() != t.tenant {
		return perr.New(perr.Internal, "TENANT_MISMATCH")
	}
	if t.stagedConvs == nil {
		t.stagedConvs = make(map[convKey]conversation.Conversation)
	}
	t.stagedConvs[convKey{t.tenant, c.ID}] = *c
	return nil
}

func (t *txn) Get(ctx context.Context, ec *execctx.ExecutionContext, id string) (*conversation.Conversation, error) {
	k := convKey{ec.Tenant().String(), id}
	if v, ok := t.stagedConvs[k]; ok {
		cp := v
		return &cp, nil
	}
	if v, ok := t.parent.conversations[k]; ok {
		cp := v
		return &cp, nil
	}
	return nil, perr.New(perr.NotFound, "CONVERSATION_NOT_FOUND", perr.T("id", id))
}

// RunStore. Sequence allocation is lazy in the memory adapter (keyed by run and
// instance id on first append), so opening a run or instance needs no row —
// these are no-ops. The Postgres adapter, which allocates via UPDATE ...
// RETURNING, does the real inserts.
func (t *txn) OpenInstance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) error {
	return nil
}

func (t *txn) OpenRun(ctx context.Context, ec *execctx.ExecutionContext, run ports.RunRecord) error {
	if t.stagedPrincipals == nil {
		t.stagedPrincipals = make(map[runKey]shared.Principal)
	}
	t.stagedPrincipals[runKey{tenant: t.tenant, id: run.ID}] = ec.Principal()
	if run.WorkflowInstanceID != "" {
		if t.stagedInstances == nil {
			t.stagedInstances = make(map[runKey]string)
		}
		t.stagedInstances[runKey{tenant: t.tenant, id: run.ID}] = run.WorkflowInstanceID
	}
	return nil
}

// RunPrincipal reads back the principal OpenRun staged — mirrors the
// Postgres adapter's RUN_NOT_FOUND / RUN_PRINCIPAL_NOT_RECORDED
// distinction is unnecessary here (this store never has a run row with no
// principal at all, unlike a pre-migration-0010 Postgres row), so a
// missing entry is simply RUN_NOT_FOUND.
func (s *Store) RunPrincipal(ctx context.Context, ec *execctx.ExecutionContext, runID string) (shared.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.runPrincipals[runKey{tenant: ec.Tenant().String(), id: runID}]
	if !ok {
		return shared.Principal{}, perr.New(perr.NotFound, "RUN_NOT_FOUND")
	}
	return p, nil
}

// RunWorkflowInstance reads back the workflow instance id OpenRun staged,
// when the run acquired one. A run that exists (has a principal) but
// never acquired a durable instance returns ("", nil), mirroring the
// Postgres adapter's NULL-column case.
func (s *Store) RunWorkflowInstance(ctx context.Context, ec *execctx.ExecutionContext, runID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := runKey{tenant: ec.Tenant().String(), id: runID}
	if _, ok := s.runPrincipals[key]; !ok {
		return "", perr.New(perr.NotFound, "RUN_NOT_FOUND")
	}
	return s.runInstances[key], nil
}

// Wait implements workflowexec.WaitReader — a real, non-test adapter
// method (like postgres.WorkflowReader.Wait), letting the memory store
// serve as a full workflowexec.Service backend for tests/tools that want
// one without real Postgres. Deliberately NOT tenant-scoped by key
// (workflowWaits is keyed by instance+node only, matching Increment 9's
// own txn.Resolve reasoning) — a caller already knows which instance it
// is operating on.
func (s *Store) Wait(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string) (workflowexec.WaitInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := waitKey{instanceID: instanceID, nodeID: nodeID}
	w, ok := s.workflowWaits[key]
	if !ok {
		return workflowexec.WaitInfo{}, perr.New(perr.NotFound, "WORKFLOW_WAIT_NOT_FOUND")
	}
	return workflowexec.WaitInfo{
		Kind: w.Kind, CorrelationKey: w.CorrelationKey, FireAt: w.FireAt,
		Detail: w.Detail, Resolved: s.waitResolved[key],
	}, nil
}

// GraphAppender: allocate sequences from the (staged-over-committed) counters.
func (t *txn) Append(ctx context.Context, ec *execctx.ExecutionContext, n ports.AppendNode) (execution.Node, error) {
	if t.graphSeq == nil {
		t.graphSeq = make(map[string]int64)
		t.histSeq = make(map[string]int64)
	}
	gs := t.nextGraph(n.RunID)
	var hs int64
	if n.ReplayRelevant && n.WorkflowInstanceID != "" {
		hs = t.nextHist(n.WorkflowInstanceID)
	}
	node := execution.Node{
		ID:                 ids.New("egn"),
		TenantID:           t.tenant,
		RunID:              n.RunID,
		GraphSeq:           gs,
		WorkflowInstanceID: n.WorkflowInstanceID,
		HistorySeq:         hs,
		ReplayRelevant:     n.ReplayRelevant,
		ParentNodeID:       n.ParentNodeID,
		Type:               n.Type,
		Stage:              n.Stage,
		Payload:            n.Payload,
		OccurredAt:         ec.Clock().Now(),
	}
	t.stagedNodes = append(t.stagedNodes, node)
	return node, nil
}

func (t *txn) nextGraph(runID string) int64 {
	cur, ok := t.graphSeq[runID]
	if !ok {
		cur = t.parent.runGraphSeq[runID]
	}
	cur++
	t.graphSeq[runID] = cur
	return cur
}

func (t *txn) nextHist(instID string) int64 {
	cur, ok := t.histSeq[instID]
	if !ok {
		cur = t.parent.instHistSeq[instID]
	}
	cur++
	t.histSeq[instID] = cur
	return cur
}

// EventSink.
func (t *txn) Enqueue(ctx context.Context, ec *execctx.ExecutionContext, ev ports.Event) error {
	ev.TenantID = ec.Tenant().String()
	t.stagedEvents = append(t.stagedEvents, ev)
	return nil
}

// AuditWriter.
func (t *txn) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.Record) error {
	if ec.Tenant().String() != t.tenant {
		return perr.New(perr.Internal, "TENANT_MISMATCH")
	}
	r.TenantID = t.tenant
	t.stagedAudit = append(t.stagedAudit, r)
	return nil
}
