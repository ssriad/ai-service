package audit

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---
//
// A minimal, IN-PACKAGE fake of ports.UnitOfWork/Tx/AuditReader — internal/app
// is forbidden from importing internal/adapter (importboundary analyzer),
// matching internal/app/orchestrator's own fake-construction discipline.

type fakeUnitOfWork struct {
	auditRecords []audit.Record
	failCommit   bool
}

func (f *fakeUnitOfWork) Do(ctx context.Context, ec *execctx.ExecutionContext, fn func(ports.Tx) error) error {
	return fn(&fakeTx{uow: f})
}

type fakeTx struct{ uow *fakeUnitOfWork }

func (t *fakeTx) Conversations() ports.ConversationStore  { return nil }
func (t *fakeTx) Runs() ports.RunStore                    { return nil }
func (t *fakeTx) Graph() ports.GraphAppender              { return nil }
func (t *fakeTx) Events() ports.EventSink                 { return nil }
func (t *fakeTx) Audit() ports.AuditWriter                { return fakeAuditWriter{t.uow} }
func (t *fakeTx) WorkflowTasks() ports.WorkflowTaskWriter { return nil }
func (t *fakeTx) WorkflowWaits() ports.WorkflowWaitWriter { return nil }

type fakeAuditWriter struct{ uow *fakeUnitOfWork }

func (w fakeAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.Record) error {
	if w.uow.failCommit {
		return perr.New(perr.Unavailable, "AUDIT_STORE_DOWN")
	}
	w.uow.auditRecords = append(w.uow.auditRecords, r)
	return nil
}

type fakeAuditReader struct {
	page ports.AuditPage
	err  error
	// lastQuery captures the most recent List call's query, for tests to
	// assert the request was passed through unmodified.
	lastQuery ports.AuditQuery
}

func (f *fakeAuditReader) List(ctx context.Context, ec *execctx.ExecutionContext, q ports.AuditQuery) (ports.AuditPage, error) {
	f.lastQuery = q
	return f.page, f.err
}

func ecWithScope(t *testing.T, scopes ...string) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: "p1", Scopes: scopes}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

// --- construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	if _, err := New(nil, &fakeAuditReader{}, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "AUDIT_UOW_REQUIRED" {
		t.Fatalf("expected AUDIT_UOW_REQUIRED, got %v", err)
	}
	if _, err := New(&fakeUnitOfWork{}, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "AUDIT_READER_REQUIRED" {
		t.Fatalf("expected AUDIT_READER_REQUIRED, got %v", err)
	}
}

// --- List ---

func TestList_RequiresScope(t *testing.T) {
	svc, err := New(&fakeUnitOfWork{}, &fakeAuditReader{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.List(context.Background(), ecWithScope(t), ports.AuditQuery{})
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}
}

func TestList_ReturnsThePageAndRecordsAccessAsAnAuditFact(t *testing.T) {
	uow := &fakeUnitOfWork{}
	reader := &fakeAuditReader{page: ports.AuditPage{
		Records: []audit.Record{{ID: "aud_1", EventType: audit.EventInvocation, Decision: audit.Allow}},
	}}
	svc, err := New(uow, reader, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	page, err := svc.List(context.Background(), ecWithScope(t, ScopeReadAudit), ports.AuditQuery{EventType: audit.EventInvocation})
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(page.Records) != 1 || page.Records[0].ID != "aud_1" {
		t.Fatalf("expected the reader's page to be returned unmodified, got %+v", page)
	}
	if reader.lastQuery.EventType != audit.EventInvocation {
		t.Fatalf("expected the query to be passed through unmodified, got %+v", reader.lastQuery)
	}

	// [23 §3.8] I10: "Zone 3 access MUST be audited" — a read of the audit
	// trail is itself an audit-worthy fact.
	if len(uow.auditRecords) != 1 {
		t.Fatalf("expected exactly 1 audit_access record for the read itself, got %+v", uow.auditRecords)
	}
	rec := uow.auditRecords[0]
	if rec.EventType != audit.EventAuditAccess || rec.Decision != audit.Allow {
		t.Fatalf("expected an Allow audit_access record, got %+v", rec)
	}
}

// TestList_AccessAuditWriteFailureFailsTheRead proves [23 §3.8]'s "audit
// write fails -> fail the operation" applies to reads exactly as it does to
// writes: a read whose own access-audit record could not be written must
// not succeed.
func TestList_AccessAuditWriteFailureFailsTheRead(t *testing.T) {
	uow := &fakeUnitOfWork{failCommit: true}
	reader := &fakeAuditReader{page: ports.AuditPage{Records: []audit.Record{{ID: "aud_1"}}}}
	svc, err := New(uow, reader, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.List(context.Background(), ecWithScope(t, ScopeReadAudit), ports.AuditQuery{})
	if err == nil || perr.AsError(err).Code() != "AUDIT_STORE_DOWN" {
		t.Fatalf("expected the access-audit write failure to fail the read, got %v", err)
	}
}
