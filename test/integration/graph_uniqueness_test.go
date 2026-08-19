// Package integration holds tests that require live infrastructure. They skip
// unless their backing service is configured, so `make verify` stays
// hermetic; they run under `make dev-up` against real Postgres.
//
// graph_uniqueness_test is the integration-level form of the A5 I5 /
// [ADR-0041] uniqueness property test: since the Execution Graph's unique
// indexes are partition-local (they must include occurred_at), this asserts on
// a REAL, time-partitioned table that the transactional allocator still yields
// globally-unique (run, graph_seq) and (instance, history_seq) across
// partitions. Set AIRUNTIME_PG_DSN to a migrated database (airuntime_app role).
package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
)

func TestGraphSequenceUniqueness_CrossPartition(t *testing.T) {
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
	tenant := "tnt_uniq_" + ids.New("t")
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c"})
	if err != nil {
		t.Fatal(err)
	}

	instance := ids.New("conv")
	const runs, perRun = 8, 12
	for r := 0; r < runs; r++ {
		runID := ids.New("run")
		if err := store.Do(ctx, ec, func(tx ports.Tx) error {
			if err := tx.Runs().OpenInstance(ctx, ec, instance); err != nil {
				return err
			}
			if err := tx.Runs().OpenRun(ctx, ec, ports.RunRecord{
				ID: runID, WorkflowInstanceID: instance, CorrelationID: "c", Mode: "chat",
			}); err != nil {
				return err
			}
			for i := 0; i < perRun; i++ {
				if _, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
					RunID: runID, WorkflowInstanceID: instance,
					Type: execution.NodeStageTransition, ReplayRelevant: true,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("append run %d: %v", r, err)
		}
	}

	// Bind the tenant for these read queries and run the cross-partition
	// uniqueness aggregates. Any duplicate sequence key is a hard failure.
	bind := func(q string) int {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
			t.Fatal(err)
		}
		var dups int
		if err := tx.QueryRow(ctx, q).Scan(&dups); err != nil {
			t.Fatal(err)
		}
		return dups
	}

	graphDups := bind(`
		SELECT count(*) FROM (
			SELECT tenant_id, run_id, graph_seq
			FROM execution_graph_nodes
			WHERE run_id IS NOT NULL AND graph_seq IS NOT NULL
			GROUP BY tenant_id, run_id, graph_seq
			HAVING count(*) > 1
		) d`)
	if graphDups != 0 {
		t.Fatalf("found %d duplicate (tenant,run,graph_seq) groups across partitions", graphDups)
	}

	histDups := bind(`
		SELECT count(*) FROM (
			SELECT tenant_id, workflow_instance_id, history_seq
			FROM execution_graph_nodes
			WHERE workflow_instance_id IS NOT NULL AND history_seq IS NOT NULL
			GROUP BY tenant_id, workflow_instance_id, history_seq
			HAVING count(*) > 1
		) d`)
	if histDups != 0 {
		t.Fatalf("found %d duplicate (tenant,instance,history_seq) groups across partitions", histDups)
	}

	// History is contiguous 1..runs*perRun.
	hist, err := store.History(ctx, ec, instance)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist) != runs*perRun {
		t.Fatalf("history len %d, want %d", len(hist), runs*perRun)
	}
	for i, n := range hist {
		if n.HistorySeq != int64(i+1) {
			t.Fatalf("history_seq not contiguous at %d: got %d", i, n.HistorySeq)
		}
	}
}
