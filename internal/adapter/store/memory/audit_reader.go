package memory

import (
	"context"
	"encoding/base64"
	"sort"
	"strconv"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// defaultAuditPageSize mirrors A5/[20 §5]'s pagination discipline — bounded,
// never "return everything" ([ADR-0000 P6]).
const defaultAuditPageSize = 50

// List implements ports.AuditReader over the same tenant-partitioned
// auditRecords slice Record appends to.
func (s *Store) List(ctx context.Context, ec *execctx.ExecutionContext, q ports.AuditQuery) (ports.AuditPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tenant := ec.Tenant().String()
	var matched []int // indices into s.auditRecords, tenant- and type-filtered
	for i, r := range s.auditRecords {
		if r.TenantID != tenant {
			continue
		}
		if q.EventType != "" && r.EventType != q.EventType {
			continue
		}
		matched = append(matched, i)
	}
	sort.Slice(matched, func(a, b int) bool {
		return s.auditRecords[matched[a]].OccurredAt.Before(s.auditRecords[matched[b]].OccurredAt)
	})

	start, err := decodeAuditPageToken(q.PageToken)
	if err != nil {
		return ports.AuditPage{}, err
	}
	if start > len(matched) {
		start = len(matched)
	}
	size := q.PageSize
	if size <= 0 || size > defaultAuditPageSize {
		size = defaultAuditPageSize
	}
	end := start + size
	if end > len(matched) {
		end = len(matched)
	}

	page := ports.AuditPage{}
	for _, idx := range matched[start:end] {
		page.Records = append(page.Records, s.auditRecords[idx])
	}
	if end < len(matched) {
		page.NextPageToken = encodeAuditPageToken(end)
	}
	return page, nil
}

func encodeAuditPageToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeAuditPageToken(token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, perr.New(perr.Invalid, "AUDIT_PAGE_TOKEN_INVALID")
	}
	n, err := strconv.Atoi(string(raw))
	if err != nil || n < 0 {
		return 0, perr.New(perr.Invalid, "AUDIT_PAGE_TOKEN_INVALID")
	}
	return n, nil
}
