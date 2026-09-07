package memory

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

func mustECWithPrincipal(t *testing.T, tenant string, p shared.Principal) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: tid(tenant), Principal: p})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

// TestOpenRun_PrincipalRoundTrips proves [07 §3.9.4]/I12's rehydration
// dependency: OpenRun persists the ExecutionContext's principal, and
// RunPrincipal reads back the IDENTICAL value — the property the whole
// resume path depends on.
func TestOpenRun_PrincipalRoundTrips(t *testing.T) {
	s := New()
	ctx := context.Background()
	want := shared.Principal{Subject: "user-1", Scopes: []string{"crm.read", "crm.write"}, AssertedBy: "svc-crm"}
	ec := mustECWithPrincipal(t, "tnt_a", want)

	if err := s.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(ctx, ec, ports.RunRecord{ID: "run_1", CorrelationID: "c1", Mode: "workflow"})
	}); err != nil {
		t.Fatalf("OpenRun: %v", err)
	}

	got, err := s.RunPrincipal(ctx, ec, "run_1")
	if err != nil {
		t.Fatalf("RunPrincipal: %v", err)
	}
	if got.Subject != want.Subject || got.AssertedBy != want.AssertedBy || len(got.Scopes) != 2 {
		t.Fatalf("principal did not round-trip: got %+v, want %+v", got, want)
	}
}

func TestRunPrincipal_UnknownRunIsNotFound(t *testing.T) {
	s := New()
	ec := mustEC(t, "tnt_a")
	_, err := s.RunPrincipal(context.Background(), ec, "run_does_not_exist")
	if err == nil || perr.AsError(err).Code() != "RUN_NOT_FOUND" {
		t.Fatalf("expected RUN_NOT_FOUND, got %v", err)
	}
}

// TestRunPrincipal_CrossTenantIsNotFound proves tenant isolation applies
// to run principals exactly like every other tenant-scoped read in this
// store — a run opened under one tenant is invisible to another's
// RunPrincipal call, mirroring RLS's tenant_id predicate.
func TestRunPrincipal_CrossTenantIsNotFound(t *testing.T) {
	s := New()
	ctx := context.Background()
	ecA := mustECWithPrincipal(t, "tnt_a", shared.Principal{Subject: "user-1"})

	if err := s.Do(ctx, ecA, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(ctx, ecA, ports.RunRecord{ID: "run_1", CorrelationID: "c1", Mode: "workflow"})
	}); err != nil {
		t.Fatalf("OpenRun: %v", err)
	}

	ecB := mustEC(t, "tnt_b")
	_, err := s.RunPrincipal(ctx, ecB, "run_1")
	if err == nil || perr.AsError(err).Code() != "RUN_NOT_FOUND" {
		t.Fatalf("expected RUN_NOT_FOUND for a cross-tenant read, got %v", err)
	}
}
