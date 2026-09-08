// Package postgres is the RLS-backed implementation of the application ports
// (L4, [03 §3.1], [A5]). It is the production store; the memory adapter mirrors
// its contract for tests and the vertical slice.
//
// Tenant isolation is enforced by the database, not by hand-written predicates.
// Every unit of work opens a transaction and binds app.tenant_id before any
// statement, so RLS scopes every read and write. The app connects as
// airuntime_app (no BYPASSRLS): a forgotten bind sees zero rows — fail closed.
//
// Execution-graph sequences are allocated by UPDATE ... RETURNING against the
// run row (graph_seq) and the instance row (history_seq), in the same
// transaction as the node insert ([A5 §4.3.1]). That serializes appends per run
// and per instance without a global sequence.
package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	convdom "github.com/airuntime/platform/internal/domain/conversation"
	execdom "github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
)

// Store is a connection-pool-backed UnitOfWork and GraphReader.
type Store struct {
	pool      *pgxpool.Pool
	observers []ports.GraphCommitObserver
}

// New wraps a pool. The pool must authenticate as airuntime_app. Optional
// GraphCommitObservers are notified, after each commit, of the graph nodes it
// appended — the post-commit emission point for live streaming ([16 §3.1.2]).
func New(pool *pgxpool.Pool, observers ...ports.GraphCommitObserver) *Store {
	return &Store{pool: pool, observers: observers}
}

// Do opens a transaction, binds the RLS tenant, and runs fn with a Tx whose
// stores share that transaction. State, graph, and events commit atomically.
// After a successful commit, appended nodes are handed to observers — strictly
// post-commit, so no uncommitted node can ever be streamed ([16 I1]).
func (s *Store) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := bindTenant(ctx, tx, ec); err != nil {
		return err
	}
	scope := &txScope{tx: tx, ec: ec}
	if err := fn(scope); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return perr.New(perr.Unavailable, "TX_COMMIT_FAILED")
	}
	for _, o := range s.observers {
		o.NodesCommitted(scope.appended)
	}
	return nil
}

// bindTenant sets app.tenant_id for the transaction via set_config, which is
// parameterizable (SET LOCAL is not) and therefore injection-safe.
func bindTenant(ctx context.Context, q pgx.Tx, ec *execctx.ExecutionContext) error {
	if _, err := q.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, ec.Tenant().String()); err != nil {
		return perr.New(perr.Internal, "TENANT_BIND_FAILED")
	}
	return nil
}

// --- GraphReader ---

func (s *Store) History(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) ([]execdom.Node, error) {
	return s.readNodes(ctx, ec, `
		SELECT id, run_id, graph_seq, workflow_instance_id, history_seq, replay_relevant,
		       parent_node_id, node_type, stage, payload, occurred_at
		FROM execution_graph_nodes
		WHERE workflow_instance_id = $1 AND history_seq IS NOT NULL AND replay_relevant
		ORDER BY history_seq ASC`, instanceID)
}

func (s *Store) RunNodes(ctx context.Context, ec *execctx.ExecutionContext, runID string) ([]execdom.Node, error) {
	return s.readNodes(ctx, ec, `
		SELECT id, run_id, graph_seq, workflow_instance_id, history_seq, replay_relevant,
		       parent_node_id, node_type, stage, payload, occurred_at
		FROM execution_graph_nodes
		WHERE run_id = $1 AND graph_seq IS NOT NULL
		ORDER BY graph_seq ASC`, runID)
}

// RunPrincipal reads back the principal snapshot OpenRun persisted at open
// ([07 §3.9.4] ExecutionContext rehydration, I12). A NULL column (a run
// opened before migration 0010, or whose caller has not been updated to
// populate it) is NOT-FOUND, not a zero-value principal silently accepted
// — rehydrating an empty principal would grant an instance no scopes at
// all rather than honestly failing, and [ADR-0000 P8] fail-closed means
// the caller must see that distinction.
func (s *Store) RunPrincipal(ctx context.Context, ec *execctx.ExecutionContext, runID string) (shared.Principal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return shared.Principal{}, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return shared.Principal{}, err
	}

	var raw []byte
	err = tx.QueryRow(ctx, `SELECT principal FROM runs WHERE id = $1`, runID).Scan(&raw)
	if err != nil {
		if err == pgx.ErrNoRows {
			return shared.Principal{}, perr.New(perr.NotFound, "RUN_NOT_FOUND")
		}
		return shared.Principal{}, perr.New(perr.Unavailable, "RUN_PRINCIPAL_READ_FAILED")
	}
	if raw == nil {
		return shared.Principal{}, perr.New(perr.NotFound, "RUN_PRINCIPAL_NOT_RECORDED")
	}
	var p shared.Principal
	if err := json.Unmarshal(raw, &p); err != nil {
		return shared.Principal{}, perr.New(perr.DataLoss, "RUN_PRINCIPAL_CORRUPT")
	}
	return p, nil
}

// RunWorkflowInstance reads runs.workflow_instance_id — NULL (returned as
// "") for a run that never acquired a durable instance, a real NotFound
// for a run id that does not exist at all.
func (s *Store) RunWorkflowInstance(ctx context.Context, ec *execctx.ExecutionContext, runID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return "", err
	}

	var instanceID *string
	err = tx.QueryRow(ctx, `SELECT workflow_instance_id FROM runs WHERE id = $1`, runID).Scan(&instanceID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return "", perr.New(perr.NotFound, "RUN_NOT_FOUND")
		}
		return "", perr.New(perr.Unavailable, "RUN_WORKFLOW_INSTANCE_READ_FAILED")
	}
	if instanceID == nil {
		return "", nil
	}
	return *instanceID, nil
}

func (s *Store) readNodes(ctx context.Context, ec *execctx.ExecutionContext, sql string, key string) ([]execdom.Node, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, key)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "GRAPH_READ_FAILED")
	}
	defer rows.Close()

	var out []execdom.Node
	for rows.Next() {
		var (
			n              execdom.Node
			runID, wfID    *string
			graphSeq, hist *int64
			parent, stage  *string
		)
		if err := rows.Scan(&n.ID, &runID, &graphSeq, &wfID, &hist, &n.ReplayRelevant,
			&parent, &n.Type, &stage, &n.Payload, &n.OccurredAt); err != nil {
			return nil, perr.New(perr.Unavailable, "GRAPH_SCAN_FAILED")
		}
		n.TenantID = ec.Tenant().String()
		n.RunID = deref(runID)
		n.WorkflowInstanceID = deref(wfID)
		n.ParentNodeID = deref(parent)
		n.Stage = deref(stage)
		n.GraphSeq = derefInt(graphSeq)
		n.HistorySeq = derefInt(hist)
		out = append(out, n)
	}
	return out, nil
}

// txScope implements Tx over one transaction.
type txScope struct {
	tx       pgx.Tx
	ec       *execctx.ExecutionContext
	appended []execdom.Node // nodes appended in this tx, for post-commit emission
}

func (t *txScope) Conversations() ports.ConversationStore { return t }
func (t *txScope) Runs() ports.RunStore                   { return t }
func (t *txScope) Graph() ports.GraphAppender             { return t }
func (t *txScope) Events() ports.EventSink                { return t }
func (t *txScope) Audit() ports.AuditWriter               { return t }

// ConversationStore.
func (t *txScope) Save(ctx context.Context, ec *execctx.ExecutionContext, c *convdom.Conversation) error {
	_, err := t.tx.Exec(ctx, `
		INSERT INTO conversations (id, tenant_id, subject, state, turn_count)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET
			subject = EXCLUDED.subject, state = EXCLUDED.state,
			turn_count = EXCLUDED.turn_count, updated_at = now()`,
		c.ID, c.TenantID.String(), c.Subject, string(c.State), c.TurnCount)
	if err != nil {
		return perr.New(perr.Unavailable, "CONVERSATION_WRITE_FAILED")
	}
	return nil
}

func (t *txScope) Get(ctx context.Context, ec *execctx.ExecutionContext, id string) (*convdom.Conversation, error) {
	var (
		tenant, subject, state string
		turns                  int
	)
	err := t.tx.QueryRow(ctx,
		`SELECT tenant_id, subject, state, turn_count FROM conversations WHERE id = $1`, id).
		Scan(&tenant, &subject, &state, &turns)
	if err == pgx.ErrNoRows {
		return nil, perr.New(perr.NotFound, "CONVERSATION_NOT_FOUND", perr.T("id", id))
	}
	if err != nil {
		return nil, perr.New(perr.Unavailable, "CONVERSATION_READ_FAILED")
	}
	return &convdom.Conversation{
		ID: id, TenantID: shared.TenantID(tenant),
		Subject: subject, State: convdom.State(state), TurnCount: turns,
	}, nil
}

// RunStore.
func (t *txScope) OpenInstance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) error {
	_, err := t.tx.Exec(ctx, `
		INSERT INTO workflow_instances (id, tenant_id, state, last_history_seq)
		VALUES ($1, $2, 'running', 0)
		ON CONFLICT (id) DO NOTHING`, instanceID, ec.Tenant().String())
	if err != nil {
		return perr.New(perr.Unavailable, "INSTANCE_OPEN_FAILED")
	}
	return nil
}

func (t *txScope) OpenRun(ctx context.Context, ec *execctx.ExecutionContext, run ports.RunRecord) error {
	// principal is persisted as the "verified claims snapshot" [A5 §4.2,
	// ADR-0013] a workflow instance's resume path later rehydrates
	// ([07 §3.9.4], I12) — captured once, at open, never updated: a run's
	// principal is what it was asserted with, not a live value.
	principalJSON, err := json.Marshal(ec.Principal())
	if err != nil {
		return perr.New(perr.Internal, "RUN_PRINCIPAL_ENCODE_FAILED")
	}
	_, err = t.tx.Exec(ctx, `
		INSERT INTO runs (id, tenant_id, correlation_id, mode, state, workflow_instance_id, last_graph_seq, principal)
		VALUES ($1, $2, $3, $4, 'running', $5, 0, $6)`,
		run.ID, ec.Tenant().String(), run.CorrelationID, run.Mode, nullify(run.WorkflowInstanceID), principalJSON)
	if err != nil {
		return perr.New(perr.Unavailable, "RUN_OPEN_FAILED")
	}
	return nil
}

// GraphAppender: allocate sequences then insert, all in this transaction.
func (t *txScope) Append(ctx context.Context, ec *execctx.ExecutionContext, n ports.AppendNode) (execdom.Node, error) {
	var graphSeq int64
	if err := t.tx.QueryRow(ctx,
		`UPDATE runs SET last_graph_seq = last_graph_seq + 1 WHERE id = $1 RETURNING last_graph_seq`,
		n.RunID).Scan(&graphSeq); err != nil {
		return execdom.Node{}, perr.New(perr.Unavailable, "GRAPH_SEQ_ALLOC_FAILED")
	}

	var histSeq *int64
	if n.ReplayRelevant && n.WorkflowInstanceID != "" {
		var h int64
		if err := t.tx.QueryRow(ctx,
			`UPDATE workflow_instances SET last_history_seq = last_history_seq + 1 WHERE id = $1 RETURNING last_history_seq`,
			n.WorkflowInstanceID).Scan(&h); err != nil {
			return execdom.Node{}, perr.New(perr.Unavailable, "HISTORY_SEQ_ALLOC_FAILED")
		}
		histSeq = &h
	}

	node := execdom.Node{
		ID:                 ids.New("egn"),
		TenantID:           ec.Tenant().String(),
		RunID:              n.RunID,
		GraphSeq:           graphSeq,
		WorkflowInstanceID: n.WorkflowInstanceID,
		HistorySeq:         derefInt(histSeq),
		ReplayRelevant:     n.ReplayRelevant,
		ParentNodeID:       n.ParentNodeID,
		Type:               n.Type,
		Stage:              n.Stage,
		Payload:            n.Payload,
		OccurredAt:         ec.Clock().Now(),
	}
	_, err := t.tx.Exec(ctx, `
		INSERT INTO execution_graph_nodes
			(id, tenant_id, run_id, graph_seq, workflow_instance_id, history_seq,
			 replay_relevant, parent_node_id, node_type, stage, payload, occurred_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		node.ID, node.TenantID, node.RunID, node.GraphSeq, nullify(node.WorkflowInstanceID),
		histSeq, node.ReplayRelevant, nullify(node.ParentNodeID), string(node.Type),
		nullify(node.Stage), node.Payload, node.OccurredAt)
	if err != nil {
		return execdom.Node{}, perr.New(perr.Unavailable, "GRAPH_NODE_WRITE_FAILED")
	}
	t.appended = append(t.appended, node)
	return node, nil
}

// WorkflowTaskWriter.
func (t *txScope) WorkflowTasks() ports.WorkflowTaskWriter { return t }

// Enqueue inserts a workflow_tasks row in state 'ready' — [07 §3.9.1]'s
// "node becomes Ready" moment, in the SAME transaction as the AppendNode
// that recorded it ([07 I15]). A zero VisibleAt means "now" (immediate
// dispatch candidacy); a `timer` node's resume sets a future instant
// ([07 §3.12]) that WorkflowTaskReader.Unpublished's own visible_at <=
// now() filter then honors.
func (t *txScope) EnqueueTask(ctx context.Context, ec *execctx.ExecutionContext, task ports.WorkflowTask) error {
	visibleAt := task.VisibleAt
	if visibleAt.IsZero() {
		visibleAt = ec.Clock().Now()
	}
	_, err := t.tx.Exec(ctx, `
		INSERT INTO workflow_tasks (id, tenant_id, instance_id, node_id, state, attempt, visible_at)
		VALUES ($1, $2, $3, $4, 'ready', $5, $6)`,
		ids.New("wt"), ec.Tenant().String(), task.InstanceID, task.NodeID, task.Attempt, visibleAt)
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_TASK_WRITE_FAILED")
	}
	return nil
}

// WorkflowWaitWriter.
func (t *txScope) WorkflowWaits() ports.WorkflowWaitWriter { return t }

// Register inserts a workflow_waits row (migration 0012) recording what a
// node just transitioned Ready->Waiting is waiting for, in the SAME
// transaction as that AppendNode.
func (t *txScope) Register(ctx context.Context, ec *execctx.ExecutionContext, w ports.WorkflowWait) error {
	var fireAt *time.Time
	if !w.FireAt.IsZero() {
		fireAt = &w.FireAt
	}
	_, err := t.tx.Exec(ctx, `
		INSERT INTO workflow_waits (instance_id, node_id, tenant_id, kind, correlation_key, fire_at, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		w.InstanceID, w.NodeID, ec.Tenant().String(), w.Kind, nullify(w.CorrelationKey), fireAt, w.Detail)
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_WAIT_WRITE_FAILED")
	}
	return nil
}

// Resolve claims a still-pending wait, storing the captured outcome
// detail — WHERE resolved_at IS NULL makes this claim-once: a second
// caller (e.g. a duplicate event matching the same correlation key)
// affects zero rows and gets a real error rather than silently
// overwriting the first resolution.
func (t *txScope) Resolve(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string, detail []byte) error {
	tag, err := t.tx.Exec(ctx, `
		UPDATE workflow_waits SET detail = $3, resolved_at = $4
		WHERE instance_id = $1 AND node_id = $2 AND resolved_at IS NULL`,
		instanceID, nodeID, detail, ec.Clock().Now())
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_WAIT_RESOLVE_FAILED")
	}
	if tag.RowsAffected() == 0 {
		return perr.New(perr.FailedPrecondition, "WORKFLOW_WAIT_ALREADY_RESOLVED_OR_NOT_FOUND",
			perr.I("instance_id", instanceID), perr.I("node_id", nodeID))
	}
	return nil
}

// EventSink.
func (t *txScope) Enqueue(ctx context.Context, ec *execctx.ExecutionContext, ev ports.Event) error {
	_, err := t.tx.Exec(ctx, `
		INSERT INTO outbox_events
			(id, tenant_id, type, schema_version, run_id, correlation, causation_id,
			 occurred_at, producer, trace_context, graph_node_id, payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		ev.ID, ec.Tenant().String(), ev.Type, ev.SchemaVersion, nullify(ev.RunID), ev.Correlation,
		nullify(ev.CausationID), ev.OccurredAt, ev.Producer, nullify(ev.TraceContext), nullify(ev.GraphNodeID), ev.Payload)
	if err != nil {
		return perr.New(perr.Unavailable, "OUTBOX_WRITE_FAILED")
	}
	return nil
}

// AuditWriter.
func (t *txScope) Record(ctx context.Context, ec *execctx.ExecutionContext, r auditdom.Record) error {
	actor, err := json.Marshal(auditActor{Subject: r.Actor.Subject, AssertedBy: r.Actor.AssertedBy})
	if err != nil {
		return perr.New(perr.Internal, "AUDIT_ACTOR_ENCODE_FAILED")
	}
	resource, err := json.Marshal(r.Resource)
	if err != nil {
		return perr.New(perr.Internal, "AUDIT_RESOURCE_ENCODE_FAILED")
	}
	detail, err := json.Marshal(r.Detail)
	if err != nil {
		return perr.New(perr.Internal, "AUDIT_DETAIL_ENCODE_FAILED")
	}
	_, err = t.tx.Exec(ctx, `
		INSERT INTO audit_records
			(id, tenant_id, event_type, actor, decision, resource, detail, run_id, correlation_id, trace_id, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		r.ID, ec.Tenant().String(), string(r.EventType), actor, string(r.Decision), resource, detail,
		nullify(r.RunID), nullify(r.CorrelationID), nullify(r.TraceID), r.OccurredAt)
	if err != nil {
		return perr.New(perr.Unavailable, "AUDIT_WRITE_FAILED")
	}
	return nil
}

// auditActor is the JSONB shape written for audit_records.actor and
// platform_audit_records.actor.
type auditActor struct {
	Subject    string `json:"subject"`
	AssertedBy string `json:"asserted_by"`
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefInt(i *int64) int64 {
	if i == nil {
		return 0
	}
	return *i
}

func nullify(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
