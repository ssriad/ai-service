package memory

import (
	"context"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func writeAuditRecord(t *testing.T, s *Store, tenant, id, eventType string, occurredAt time.Time) {
	t.Helper()
	ec := mustEC(t, tenant)
	err := s.Do(context.Background(), ec, func(tx ports.Tx) error {
		return tx.Audit().Record(context.Background(), ec, audit.Record{
			ID: id, EventType: audit.EventType(eventType), Decision: audit.Allow,
			Resource: map[string]string{}, Detail: map[string]string{}, OccurredAt: occurredAt,
		})
	})
	if err != nil {
		t.Fatalf("seed audit record: %v", err)
	}
}

func TestAuditList_TenantIsolation(t *testing.T) {
	s := New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeAuditRecord(t, s, "tnt_a", "aud_1", "invocation", base)
	writeAuditRecord(t, s, "tnt_b", "aud_2", "invocation", base)

	page, err := s.List(context.Background(), mustEC(t, "tnt_a"), ports.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].ID != "aud_1" {
		t.Fatalf("expected only tnt_a's own record, got %+v", page.Records)
	}
}

func TestAuditList_FiltersByEventType(t *testing.T) {
	s := New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeAuditRecord(t, s, "tnt_a", "aud_1", "invocation", base)
	writeAuditRecord(t, s, "tnt_a", "aud_2", "auth_decision", base.Add(time.Second))

	page, err := s.List(context.Background(), mustEC(t, "tnt_a"), ports.AuditQuery{EventType: audit.EventAuthDecision})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].ID != "aud_2" {
		t.Fatalf("expected only the auth_decision record, got %+v", page.Records)
	}
}

func TestAuditList_PaginatesOldestFirst(t *testing.T) {
	s := New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeAuditRecord(t, s, "tnt_a", "aud_1", "invocation", base)
	writeAuditRecord(t, s, "tnt_a", "aud_2", "invocation", base.Add(time.Second))
	writeAuditRecord(t, s, "tnt_a", "aud_3", "invocation", base.Add(2*time.Second))

	ec := mustEC(t, "tnt_a")
	page1, err := s.List(context.Background(), ec, ports.AuditQuery{PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Records) != 2 || page1.Records[0].ID != "aud_1" || page1.Records[1].ID != "aud_2" {
		t.Fatalf("expected [aud_1, aud_2] oldest-first, got %+v", page1.Records)
	}
	if page1.NextPageToken == "" {
		t.Fatal("expected a next page token — a third record remains")
	}

	page2, err := s.List(context.Background(), ec, ports.AuditQuery{PageSize: 2, PageToken: page1.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Records) != 1 || page2.Records[0].ID != "aud_3" {
		t.Fatalf("expected [aud_3] on the second page, got %+v", page2.Records)
	}
	if page2.NextPageToken != "" {
		t.Fatal("expected no further page token — the listing is exhausted")
	}
}

func TestAuditList_InvalidPageTokenIsRejected(t *testing.T) {
	s := New()
	_, err := s.List(context.Background(), mustEC(t, "tnt_a"), ports.AuditQuery{PageToken: "not-valid-base64!!"})
	if err == nil || perr.AsError(err).Code() != "AUDIT_PAGE_TOKEN_INVALID" {
		t.Fatalf("expected AUDIT_PAGE_TOKEN_INVALID, got %v", err)
	}
}
