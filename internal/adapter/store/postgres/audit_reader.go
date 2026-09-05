package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// defaultAuditPageSize mirrors the memory adapter's bound ([ADR-0000 P6]).
const defaultAuditPageSize = 50

// List implements ports.AuditReader with a keyset cursor on
// (occurred_at, id) — never OFFSET, which drifts under concurrent inserts
// into the same partition ([20 §5]).
func (s *Store) List(ctx context.Context, ec *execctx.ExecutionContext, q ports.AuditQuery) (ports.AuditPage, error) {
	after, err := decodeAuditPageToken(q.PageToken)
	if err != nil {
		return ports.AuditPage{}, err
	}
	size := q.PageSize
	if size <= 0 || size > defaultAuditPageSize {
		size = defaultAuditPageSize
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ports.AuditPage{}, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return ports.AuditPage{}, err
	}

	var conds []string
	args := []any{}
	args = append(args, size+1)
	if after != nil {
		args = append(args, after.occurredAt, after.id)
		conds = append(conds, "(occurred_at, id) > ($2, $3)")
	}
	if q.EventType != "" {
		args = append(args, string(q.EventType))
		conds = append(conds, "event_type = $"+strconv.Itoa(len(args)))
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	rows, err := tx.Query(ctx, `
		SELECT id, tenant_id, event_type, actor, decision, resource, detail,
		       run_id, correlation_id, trace_id, occurred_at
		FROM audit_records `+where+`
		ORDER BY occurred_at ASC, id ASC
		LIMIT $1`, args...)
	if err != nil {
		return ports.AuditPage{}, perr.New(perr.Unavailable, "AUDIT_READ_FAILED")
	}
	defer rows.Close()

	page, err := scanAuditRecords(rows, size)
	if err != nil {
		return ports.AuditPage{}, err
	}
	return page, nil
}

// scanAuditRecords reads up to size+1 rows (the caller queried LIMIT
// size+1), using the (size+1)th row only to detect "more remain" and derive
// NextPageToken from the LAST row actually returned to the caller.
func scanAuditRecords(rows pgx.Rows, size int) (ports.AuditPage, error) {
	var page ports.AuditPage
	var lastOccurredAt time.Time
	var lastID string
	for rows.Next() {
		var (
			r                                   auditdom.Record
			actorJSON, resourceJSON, detailJSON []byte
			runID, correlationID, traceID       *string
		)
		if err := rows.Scan(&r.ID, &r.TenantID, &r.EventType, &actorJSON, &r.Decision,
			&resourceJSON, &detailJSON, &runID, &correlationID, &traceID, &r.OccurredAt); err != nil {
			return ports.AuditPage{}, perr.New(perr.Unavailable, "AUDIT_SCAN_FAILED")
		}
		if len(page.Records) == size {
			// This is the lookahead row: more remain, but it is not returned.
			page.NextPageToken = encodeAuditPageToken(lastOccurredAt, lastID)
			return page, nil
		}
		var actor auditActor
		if err := json.Unmarshal(actorJSON, &actor); err != nil {
			return ports.AuditPage{}, perr.New(perr.Internal, "AUDIT_ACTOR_DECODE_FAILED")
		}
		r.Actor = auditdom.Actor{Subject: actor.Subject, AssertedBy: actor.AssertedBy}
		if err := json.Unmarshal(resourceJSON, &r.Resource); err != nil {
			return ports.AuditPage{}, perr.New(perr.Internal, "AUDIT_RESOURCE_DECODE_FAILED")
		}
		if err := json.Unmarshal(detailJSON, &r.Detail); err != nil {
			return ports.AuditPage{}, perr.New(perr.Internal, "AUDIT_DETAIL_DECODE_FAILED")
		}
		r.RunID = deref(runID)
		r.CorrelationID = deref(correlationID)
		r.TraceID = deref(traceID)
		page.Records = append(page.Records, r)
		lastOccurredAt, lastID = r.OccurredAt, r.ID
	}
	return page, nil
}

type auditCursor struct {
	occurredAt time.Time
	id         string
}

func encodeAuditPageToken(occurredAt time.Time, id string) string {
	raw := occurredAt.UTC().Format(time.RFC3339Nano) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeAuditPageToken(token string) (*auditCursor, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, perr.New(perr.Invalid, "AUDIT_PAGE_TOKEN_INVALID")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return nil, perr.New(perr.Invalid, "AUDIT_PAGE_TOKEN_INVALID")
	}
	occurredAt, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil || parts[1] == "" {
		return nil, perr.New(perr.Invalid, "AUDIT_PAGE_TOKEN_INVALID")
	}
	return &auditCursor{occurredAt: occurredAt, id: parts[1]}, nil
}
