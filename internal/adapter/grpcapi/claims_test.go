package grpcapi

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

type fakePlatformAuditWriter struct {
	records []audit.PlatformRecord
	err     error
}

func (f *fakePlatformAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.PlatformRecord) error {
	if f.err != nil {
		return f.err
	}
	f.records = append(f.records, r)
	return nil
}

// ctxWithClaims injects claims directly under claimsKey{}, bypassing the
// interceptor and its JWT verification entirely — these tests exercise
// contextFrom/auditedContext's own logic given already-resolved claims, not
// how claims got there ([ADR-0045] moved that mechanism into
// verifyClaims/AuthInterceptor, which have their own tests).
func ctxWithClaims(tenant, subject string) context.Context {
	return context.WithValue(context.Background(), claimsKey{}, claims{tenant: tenant, subject: subject})
}

func TestAuditedContext_TenantPresentSkipsAudit(t *testing.T) {
	w := &fakePlatformAuditWriter{}
	ec, err := auditedContext(ctxWithClaims("tnt_1", "user-1"), w, obs.NewNoop(), "GetRun")
	if err != nil {
		t.Fatalf("expected a valid ExecutionContext, got error: %v", err)
	}
	if ec.Tenant().String() != "tnt_1" {
		t.Fatalf("expected tenant tnt_1, got %q", ec.Tenant())
	}
	if len(w.records) != 0 {
		t.Fatalf("expected no audit record when the tenant resolves, got %+v", w.records)
	}
}

// TestAuditedContext_NoTenantIsAuditedAsADenial proves [23 §3.8]'s
// "Authentication and authorization decisions, including denials" for the
// ONE denial contextFrom itself can produce: no tenant claim at all
// ([01 I31], execctx.Root's ErrNoTenant). This must land in
// platform_audit_records ([A5 §4.8b], [ADR-0043]), never audit_records —
// there is no tenant to bind a tenant-scoped row to.
func TestAuditedContext_NoTenantIsAuditedAsADenial(t *testing.T) {
	w := &fakePlatformAuditWriter{}
	_, err := auditedContext(ctxWithClaims("", "user-1"), w, obs.NewNoop(), "GetRun")
	if err == nil || perr.AsError(err).Code() != "TENANT_REQUIRED" {
		t.Fatalf("expected TENANT_REQUIRED, got %v", err)
	}
	if len(w.records) != 1 {
		t.Fatalf("expected exactly 1 platform audit record for the denial, got %+v", w.records)
	}
	rec := w.records[0]
	if rec.EventType != audit.EventAuthDecision || rec.Decision != audit.Deny {
		t.Fatalf("expected a Deny auth_decision record, got %+v", rec)
	}
	if rec.Resource["rpc"] != "GetRun" {
		t.Fatalf("expected the record to name the denied RPC, got %+v", rec.Resource)
	}
	if rec.Actor.Subject != "user-1" {
		t.Fatalf("expected the record to carry whatever claims WERE present, got %+v", rec.Actor)
	}
}

// TestAuditedContext_AuditWriteFailureStillReturnsTheOriginalDenial proves
// the original TENANT_REQUIRED denial is what the caller sees even when the
// audit write itself also fails — there is no not-yet-taken action left to
// gate (unlike lifecycle admission's Allow path), only the original denial
// to surface.
func TestAuditedContext_AuditWriteFailureStillReturnsTheOriginalDenial(t *testing.T) {
	w := &fakePlatformAuditWriter{err: perr.New(perr.Unavailable, "AUDIT_STORE_DOWN")}
	_, err := auditedContext(ctxWithClaims("", "user-1"), w, obs.NewNoop(), "GetRun")
	if err == nil || perr.AsError(err).Code() != "TENANT_REQUIRED" {
		t.Fatalf("expected the original TENANT_REQUIRED denial to still surface, got %v", err)
	}
}
