package grpcapi

import (
	"context"
	"testing"

	"google.golang.org/grpc/status"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	appaudit "github.com/airuntime/platform/internal/app/audit"
	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---
//
// A minimal, IN-PACKAGE fake of ports.UnitOfWork/Tx/AuditReader —
// internal/adapter/grpcapi must not import internal/adapter/store/memory
// (importboundary analyzer: "adapters must not import each other,
// [03 §3.6.3]"), matching internal/app/audit's and internal/app/orchestrator's
// own fake-construction discipline one layer up.

type fakeUnitOfWork struct {
	auditRecords []auditdom.Record
}

func (f *fakeUnitOfWork) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	return fn(fakeTx{f})
}

type fakeTx struct{ uow *fakeUnitOfWork }

func (t fakeTx) Conversations() ports.ConversationStore  { return nil }
func (t fakeTx) Runs() ports.RunStore                    { return nil }
func (t fakeTx) Graph() ports.GraphAppender              { return nil }
func (t fakeTx) Events() ports.EventSink                 { return nil }
func (t fakeTx) Audit() ports.AuditWriter                { return fakeAuditWriter{t.uow} }
func (t fakeTx) WorkflowTasks() ports.WorkflowTaskWriter { return nil }
func (t fakeTx) WorkflowWaits() ports.WorkflowWaitWriter { return nil }

type fakeAuditWriter struct{ uow *fakeUnitOfWork }

func (w fakeAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r auditdom.Record) error {
	w.uow.auditRecords = append(w.uow.auditRecords, r)
	return nil
}

type fakeAuditReader struct {
	page ports.AuditPage
}

func (f fakeAuditReader) List(ctx context.Context, ec *execctx.ExecutionContext, q ports.AuditQuery) (ports.AuditPage, error) {
	return f.page, nil
}

// errDetailCode extracts the platform error code carried in a gRPC status's
// ErrorDetail ([20 §6]) — the status message itself is always empty.
func errDetailCode(t *testing.T, err error) string {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("non-status error: %v", err)
	}
	for _, d := range st.Details() {
		if ed, ok := d.(*airuntimev1.ErrorDetail); ok {
			return ed.GetCode()
		}
	}
	t.Fatalf("expected an ErrorDetail on: %v", err)
	return ""
}

func ctxWithScopedClaims(tenant, subject string, scopes ...string) context.Context {
	ctx := ctxWithClaims(tenant, subject)
	return context.WithValue(ctx, claimsKey{}, claims{tenant: tenant, subject: subject, scopes: scopes})
}

func TestAuditServer_ListAuditRecords_RequiresTenant(t *testing.T) {
	uow := &fakeUnitOfWork{}
	svc, err := appaudit.New(uow, fakeAuditReader{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	s := NewAuditServer(svc, &fakePlatformAuditWriter{}, obs.NewNoop())

	_, err = s.ListAuditRecords(context.Background(), &airuntimev1.ListAuditRecordsRequest{})
	if err == nil {
		t.Fatal("expected an error when no tenant claim is present")
	}
	if code := errDetailCode(t, err); code != "TENANT_REQUIRED" {
		t.Fatalf("expected TENANT_REQUIRED, got %q", code)
	}
}

func TestAuditServer_ListAuditRecords_RequiresScope(t *testing.T) {
	uow := &fakeUnitOfWork{}
	svc, err := appaudit.New(uow, fakeAuditReader{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	s := NewAuditServer(svc, &fakePlatformAuditWriter{}, obs.NewNoop())

	_, err = s.ListAuditRecords(ctxWithScopedClaims("tnt", "p1"), &airuntimev1.ListAuditRecordsRequest{})
	if err == nil {
		t.Fatal("expected an error when the caller lacks audit.read")
	}
	if code := errDetailCode(t, err); code != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %q", code)
	}
}

func TestAuditServer_ListAuditRecords_MapsThePageOntoTheWire(t *testing.T) {
	uow := &fakeUnitOfWork{}
	reader := fakeAuditReader{page: ports.AuditPage{
		Records: []auditdom.Record{{
			ID: "aud_1", EventType: auditdom.EventInvocation, Decision: auditdom.Allow,
			Resource: map[string]string{"capability_id": "crm.send_email"},
		}},
		NextPageToken: "next-token",
	}}
	svc, err := appaudit.New(uow, reader, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	s := NewAuditServer(svc, &fakePlatformAuditWriter{}, obs.NewNoop())

	resp, err := s.ListAuditRecords(ctxWithScopedClaims("tnt", "p1", appaudit.ScopeReadAudit), &airuntimev1.ListAuditRecordsRequest{})
	if err != nil {
		t.Fatalf("ListAuditRecords failed: %v", err)
	}
	if len(resp.Records) != 1 || resp.Records[0].Id != "aud_1" {
		t.Fatalf("expected the reader's record mapped onto the wire, got %+v", resp.Records)
	}
	if resp.Records[0].EventType != airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_INVOCATION {
		t.Fatalf("expected the event type to round-trip, got %v", resp.Records[0].EventType)
	}
	if resp.Records[0].Resource["capability_id"] != "crm.send_email" {
		t.Fatalf("expected the resource map to round-trip, got %+v", resp.Records[0].Resource)
	}
	if resp.NextPageToken != "next-token" {
		t.Fatalf("expected the next page token to round-trip, got %q", resp.NextPageToken)
	}

	// [23 §3.8] I10: the read itself must be recorded.
	if len(uow.auditRecords) != 1 || uow.auditRecords[0].EventType != auditdom.EventAuditAccess {
		t.Fatalf("expected exactly 1 audit_access record for the read itself, got %+v", uow.auditRecords)
	}
}

func TestAuditServer_ListAuditRecords_NotConfiguredIsUnimplemented(t *testing.T) {
	s := NewAuditServer(nil, &fakePlatformAuditWriter{}, obs.NewNoop())
	_, err := s.ListAuditRecords(ctxWithScopedClaims("tnt", "p1", appaudit.ScopeReadAudit), &airuntimev1.ListAuditRecordsRequest{})
	if err == nil {
		t.Fatal("expected an error when the service is not configured")
	}
	if code := errDetailCode(t, err); code != "LIST_AUDIT_RECORDS_NOT_CONFIGURED" {
		t.Fatalf("expected LIST_AUDIT_RECORDS_NOT_CONFIGURED, got %q", code)
	}
}
