package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// RelayReader drains the outbox across ALL tenants for the Outbox Relay
// ([ADR-0032]). It connects on a pool authenticated as airuntime_relay — the
// one BYPASSRLS role — so it reads every tenant's unpublished rows and stamps
// published_at. It has no INSERT/DELETE grant, so its authority is exactly
// "mark platform events published" ([A5], migration 0006).
//
// It is intentionally NOT tenant-scoped and takes no ExecutionContext: the relay
// is infrastructure, not a per-request use case. It satisfies the relay's
// OutboxStore shape structurally.
type RelayReader struct {
	pool *pgxpool.Pool
}

// NewRelayReader wraps a relay-role pool.
func NewRelayReader(pool *pgxpool.Pool) *RelayReader { return &RelayReader{pool: pool} }

// Unpublished returns unpublished rows across tenants, oldest first, up to limit.
func (r *RelayReader) Unpublished(ctx context.Context, limit int) ([]ports.Event, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, tenant_id, type, schema_version, run_id, correlation, causation_id,
		       occurred_at, producer, trace_context, graph_node_id, payload
		FROM outbox_events
		WHERE published_at IS NULL
		ORDER BY occurred_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "OUTBOX_READ_FAILED")
	}
	defer rows.Close()

	var out []ports.Event
	for rows.Next() {
		var (
			e                                       ports.Event
			runID, causationID, traceCtx, graphNode *string
		)
		if err := rows.Scan(&e.ID, &e.TenantID, &e.Type, &e.SchemaVersion, &runID, &e.Correlation,
			&causationID, &e.OccurredAt, &e.Producer, &traceCtx, &graphNode, &e.Payload); err != nil {
			return nil, perr.New(perr.Unavailable, "OUTBOX_SCAN_FAILED")
		}
		e.RunID = deref(runID)
		e.CausationID = deref(causationID)
		e.TraceContext = deref(traceCtx)
		e.GraphNodeID = deref(graphNode)
		out = append(out, e)
	}
	return out, nil
}

// MarkPublished stamps published_at for the given ids. Idempotent: already-set
// rows are updated to the same effect, which is what at-least-once needs.
func (r *RelayReader) MarkPublished(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := r.pool.Exec(ctx,
		`UPDATE outbox_events SET published_at = now() WHERE id = ANY($1) AND published_at IS NULL`, ids)
	if err != nil {
		return perr.New(perr.Unavailable, "OUTBOX_MARK_FAILED")
	}
	return nil
}
