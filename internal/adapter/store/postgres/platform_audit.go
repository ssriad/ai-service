package postgres

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// PlatformAudit is the standalone (non-Tx) writer for tenant-less audit
// records ([A5 §4.8b], [ADR-0043]): plugin admission and any denial recorded
// before a tenant claim resolves. Neither caller has an open UnitOfWork
// transaction to share, so this writes its own single-statement transaction
// directly against the pool.
type PlatformAudit struct {
	pool *pgxpool.Pool
}

// NewPlatformAudit wraps a pool. The pool must authenticate as airuntime_app,
// same as Store — platform_audit_records carries no RLS policy, but the role
// is still granted INSERT/SELECT only, never UPDATE ([A5 §4.8b] I6).
func NewPlatformAudit(pool *pgxpool.Pool) *PlatformAudit {
	return &PlatformAudit{pool: pool}
}

var _ ports.PlatformAuditWriter = (*PlatformAudit)(nil)

func (p *PlatformAudit) Record(ctx context.Context, ec *execctx.ExecutionContext, r auditdom.PlatformRecord) error {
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
	_, err = p.pool.Exec(ctx, `
		INSERT INTO platform_audit_records
			(id, event_type, actor, decision, resource, detail, run_id, correlation_id, trace_id, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		r.ID, string(r.EventType), actor, string(r.Decision), resource, detail,
		nullify(r.RunID), nullify(r.CorrelationID), nullify(r.TraceID), r.OccurredAt)
	if err != nil {
		return perr.New(perr.Unavailable, "PLATFORM_AUDIT_WRITE_FAILED")
	}
	return nil
}
