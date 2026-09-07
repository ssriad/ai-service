package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// FiredTimer names one unresolved timer wait whose fire_at instant has
// already passed ([07 §3.12] "Durable timer; survives restarts; fires at
// least once").
type FiredTimer struct {
	InstanceID string
	NodeID     string
}

// FiredTimerReader finds fired timers ACROSS EVERY TENANT in one query —
// the same cross-tenant, BYPASSRLS (airuntime_relay) infrastructure
// pattern WorkflowTaskReader already uses ([07 §3.9.1]'s own dispatcher),
// for the identical reason: a single poll cycle must see every tenant's
// fired timers, not iterate tenant by tenant.
type FiredTimerReader struct {
	pool *pgxpool.Pool
}

// NewFiredTimerReader wraps a relay-role (airuntime_relay) pool.
func NewFiredTimerReader(pool *pgxpool.Pool) *FiredTimerReader {
	return &FiredTimerReader{pool: pool}
}

// Fired returns every timer wait with kind='timer', unresolved, whose
// fire_at has passed, up to limit.
func (r *FiredTimerReader) Fired(ctx context.Context, limit int) ([]FiredTimer, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.pool.Query(ctx, `
		SELECT instance_id, node_id FROM workflow_waits
		WHERE kind = 'timer' AND resolved_at IS NULL AND fire_at <= now()
		ORDER BY fire_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, perr.New(perr.Unavailable, "FIRED_TIMER_READ_FAILED")
	}
	defer rows.Close()

	var out []FiredTimer
	for rows.Next() {
		var ft FiredTimer
		if err := rows.Scan(&ft.InstanceID, &ft.NodeID); err != nil {
			return nil, perr.New(perr.Unavailable, "FIRED_TIMER_SCAN_FAILED")
		}
		out = append(out, ft)
	}
	return out, nil
}
