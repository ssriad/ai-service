// run_principal_test is the integration-level proof of [07 §3.9.4]/I12's
// ExecutionContext rehydration dependency: OpenRun persists a run's
// principal (migration 0010), and RunPrincipal reads it back unchanged,
// against a REAL migrated Postgres database. Set AIRUNTIME_PG_DSN, same
// hermetic-skip discipline as every other test in this package.
package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
)

func TestRunPrincipal_RoundTripsAgainstRealPostgres(t *testing.T) {
	dsn := os.Getenv("AIRUNTIME_PG_DSN")
	if dsn == "" {
		t.Skip("AIRUNTIME_PG_DSN not set; run under `make dev-up`")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	store := postgres.New(pool)
	tenant := "tnt_runprincipal_" + ids.New("t")
	want := shared.Principal{Subject: "user-1", Scopes: []string{"crm.read"}, AssertedBy: "svc-crm"}
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c1", Principal: want})
	if err != nil {
		t.Fatal(err)
	}

	runID := ids.New("run")
	if err := store.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(ctx, ec, ports.RunRecord{ID: runID, CorrelationID: "c1", Mode: "workflow"})
	}); err != nil {
		t.Fatalf("OpenRun: %v", err)
	}

	got, err := store.RunPrincipal(ctx, ec, runID)
	if err != nil {
		t.Fatalf("RunPrincipal: %v", err)
	}
	if got.Subject != want.Subject || got.AssertedBy != want.AssertedBy || len(got.Scopes) != 1 || got.Scopes[0] != "crm.read" {
		t.Fatalf("principal did not round-trip: got %+v, want %+v", got, want)
	}

	// A run opened before migration 0010 (or by a caller not yet updated)
	// would have principal IS NULL — simulate it directly and confirm the
	// distinct, honest error rather than a silently empty principal.
	nullRunID := ids.New("run")
	seedTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("seed tx begin: %v", err)
	}
	if _, err := seedTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("seed tenant bind: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO runs (id, tenant_id, correlation_id, mode, state, last_graph_seq) VALUES ($1, $2, 'c1', 'workflow', 'running', 0)`,
		nullRunID, tenant); err != nil {
		t.Fatalf("seed null-principal run: %v", err)
	}
	if err := seedTx.Commit(ctx); err != nil {
		t.Fatalf("seed tx commit: %v", err)
	}
	_, err = store.RunPrincipal(ctx, ec, nullRunID)
	if err == nil || perr.AsError(err).Code() != "RUN_PRINCIPAL_NOT_RECORDED" {
		t.Fatalf("expected RUN_PRINCIPAL_NOT_RECORDED for a NULL principal column, got %v", err)
	}

	// Cleanup.
	cleanupTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("cleanup tx begin: %v", err)
	}
	if _, err := cleanupTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("cleanup tenant bind: %v", err)
	}
	_, _ = cleanupTx.Exec(ctx, `DELETE FROM runs WHERE tenant_id = $1`, tenant)
	_ = cleanupTx.Commit(ctx)
}
