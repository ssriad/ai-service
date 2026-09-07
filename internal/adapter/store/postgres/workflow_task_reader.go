package postgres

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgxpool"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// WorkflowTaskReader drains workflow_tasks ([A5 §4.5], migration 0009)
// across all tenants for the workflow task dispatcher — [07 §3.9.1]'s
// "outbox relay publishes task", reusing the SAME relay.Relay mechanism
// the domain-event outbox already uses (relay.Reader/relay.Publisher),
// just pointed at a different source table and a different downstream
// JetStream stream. Deliberately NOT the same stream/subject grammar as
// the domain event bus ([17]): a node becoming Ready is internal
// scheduling plumbing, not a fact a consuming application subscribes to
// ([17 §3.2] "internal steps are recorded in the graph and not emitted").
//
// Like RelayReader, this connects on a BYPASSRLS pool (relay role) so it
// can read every tenant's ready tasks and stamp state across tenants —
// infrastructure, not a per-request use case, matching RelayReader's own
// reasoning exactly.
type WorkflowTaskReader struct {
	pool *pgxpool.Pool
}

// NewWorkflowTaskReader wraps a relay-role pool.
func NewWorkflowTaskReader(pool *pgxpool.Pool) *WorkflowTaskReader {
	return &WorkflowTaskReader{pool: pool}
}

// Unpublished returns workflow_tasks rows in state='ready' with no lease
// yet AND whose visible_at has already passed, oldest-visible first, up to
// limit — the dispatch candidates for this cycle. The visible_at <= now()
// filter is what makes visible_at meaningful at all: a `timer` node
// ([07 §3.12]) resumes by inserting a row with visible_at set to its fire
// instant, and without this filter that row would be dispatched on the
// relay's very next cycle regardless of how far in the future it is
// scheduled — the column's own migration comment ("timers [07 §3.12]")
// names exactly this use, so a reader that ignores it would silently
// defeat the one feature it exists for. Mirrors RelayReader.Unpublished's
// shape exactly, plus this one additional predicate.
func (r *WorkflowTaskReader) Unpublished(ctx context.Context, limit int) ([]relay.Message, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, tenant_id, instance_id, node_id, attempt
		FROM workflow_tasks
		WHERE state = 'ready' AND lease_owner IS NULL AND visible_at <= now()
		ORDER BY visible_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "WORKFLOW_TASK_READ_FAILED")
	}
	defer rows.Close()

	var out []relay.Message
	for rows.Next() {
		var id, tenantID, instanceID, nodeID string
		var attempt int
		if err := rows.Scan(&id, &tenantID, &instanceID, &nodeID, &attempt); err != nil {
			return nil, perr.New(perr.Unavailable, "WORKFLOW_TASK_SCAN_FAILED")
		}
		payload, err := json.Marshal(relay.TaskPayload{InstanceID: instanceID, NodeID: nodeID, Attempt: attempt})
		if err != nil {
			return nil, perr.New(perr.Internal, "WORKFLOW_TASK_ENCODE_FAILED")
		}
		out = append(out, relay.Message{
			ID: id, Type: "workflow.task_ready", TenantID: tenantID,
			RunID: "", Correlation: instanceID, Payload: payload,
		})
	}
	return out, nil
}

// MarkPublished moves each dispatched task from Ready to Scheduled
// ([07 §3.4.1] "Ready -> Scheduled: task enqueued" — dispatch to the queue
// IS the enqueue event). Idempotent: a row already moved past Ready
// (state != 'ready') is simply not matched again, the same
// crash-tolerant shape RelayReader.MarkPublished has.
func (r *WorkflowTaskReader) MarkPublished(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`UPDATE workflow_tasks SET state = 'scheduled' WHERE id = ANY($1) AND state = 'ready'`, ids)
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_TASK_MARK_FAILED")
	}
	return nil
}
