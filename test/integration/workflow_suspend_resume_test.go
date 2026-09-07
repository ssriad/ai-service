// workflow_suspend_resume_test is the end-to-end integration proof of
// Increment 9 ([07 §3.12] suspension): a real workflow instance with a
// single wait_approval node is advanced (registers the wait, node goes
// Ready->Waiting), approved via ResumeApproval (Waiting->Ready, task
// re-enqueued), and picked back up by ExecuteTask (Scheduled->Running->
// Completed) — the exact mechanism the HITL approval workflow needs, all
// against REAL Postgres, no fakes. Set AIRUNTIME_PG_DSN (airuntime_app
// role, migration 0012 applied) and RELAY_DATABASE_URL (airuntime_relay
// role, migration 0013 applied — workflowexec.InstanceReader is a
// deliberately cross-tenant, BYPASSRLS read; see postgres.InstanceLookup's
// own doc comment for why), same hermetic-skip discipline as every other
// test in this package.
package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/workflow"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// fakeInvoker is never actually called in this test (a wait_approval node
// never invokes a capability), but workflowexec.New requires one non-nil.
type fakeInvokerNeverCalled struct{}

func (fakeInvokerNeverCalled) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req toolexec.InvokeRequest) (toolexec.InvokeOutcome, error) {
	panic("invoker must never be called for a wait_approval node")
}

type fakeCapRegistry struct{ snap capreg.Registry }

func (f fakeCapRegistry) Snapshot() capreg.Registry { return f.snap }

func TestWorkflowSuspendResume_ApprovalEndToEndAgainstRealPostgres(t *testing.T) {
	dsn := os.Getenv("AIRUNTIME_PG_DSN")
	relayDSN := os.Getenv("RELAY_DATABASE_URL")
	if dsn == "" || relayDSN == "" {
		t.Skip("AIRUNTIME_PG_DSN and RELAY_DATABASE_URL not set; run under `make dev-up`")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()
	relayPool, err := pgxpool.New(ctx, relayDSN)
	if err != nil {
		t.Fatalf("relay pool: %v", err)
	}
	defer relayPool.Close()

	st := postgres.New(pool)
	reader := postgres.NewWorkflowReader(pool)
	instances := postgres.NewInstanceLookup(relayPool)
	reg, err := capreg.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := workflowexec.New(st, instances, reader, reader, st, st, fakeCapRegistry{reg}, fakeInvokerNeverCalled{}, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	tenant := "tnt_suspend_" + ids.New("t")
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c1"})
	if err != nil {
		t.Fatal(err)
	}

	// Build a one-node wait_approval definition through the validating
	// constructors.
	node, err := workflow.NewNode(workflow.NodeConfig{
		ID: "n1", Type: workflow.NodeWaitApproval,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 86_400_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: workflow.DefinitionID("wfd_suspend_" + ids.New("d") + "@1"), Source: workflow.SourceStatic,
		Nodes: []workflow.Node{node},
	})
	if err != nil {
		t.Fatal(err)
	}
	graph, err := workflow.EncodeDefinition(def)
	if err != nil {
		t.Fatal(err)
	}

	runID := ids.New("run")
	instanceID := ids.New("wi")

	if err := st.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(ctx, ec, ports.RunRecord{ID: runID, CorrelationID: "c1", Mode: "workflow"})
	}); err != nil {
		t.Fatalf("OpenRun: %v", err)
	}

	seedTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_definitions (id, tenant_id, source, content_hash, graph) VALUES ($1, $2, 'static', 'n/a', $3)`,
		string(def.ID()), tenant, graph); err != nil {
		t.Fatalf("seed definition: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_instances (id, tenant_id, state, last_history_seq, definition_id, originating_run_id) VALUES ($1, $2, 'running', 0, $3, $4)`,
		instanceID, tenant, string(def.ID()), runID); err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	if err := seedTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	bootstrapEC := execctx.System(execctx.Config{})

	// 1. Advance: the entry-point wait_approval node goes Ready->Waiting,
	// registering its wait — no task enqueued (nothing dispatches while
	// waiting).
	if err := svc.AdvanceInstance(ctx, bootstrapEC, instanceID); err != nil {
		t.Fatalf("AdvanceInstance: %v", err)
	}
	history, err := st.History(ctx, ec, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Type != execution.NodeReady || history[1].Type != execution.NodeWaiting {
		t.Fatalf("expected Ready then Waiting history, got %+v", history)
	}

	// pool is the airuntime_app, RLS-subject pool — every direct read
	// below must bind app.tenant_id first (tenantQueryRow), the same
	// discipline every other read in this package's seed/cleanup blocks
	// already follows; an unbound read would see zero rows under RLS,
	// not a real absence. Each call runs its OWN short-lived transaction,
	// committed immediately after Scan — holding it open until test
	// cleanup (as a first draft of this helper did) starves the pool,
	// since ExecuteTask/ResumeApproval below need their own connections
	// concurrently.
	tenantQueryRow := func(dest any, sql string, args ...any) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("tenant query tx begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
			t.Fatalf("tenant query bind: %v", err)
		}
		if err := tx.QueryRow(ctx, sql, args...).Scan(dest); err != nil {
			t.Fatalf("tenant query: %v", err)
		}
	}

	var taskCount int
	tenantQueryRow(&taskCount, `SELECT count(*) FROM workflow_tasks WHERE instance_id = $1`, instanceID)
	if taskCount != 0 {
		t.Fatalf("expected no task enqueued while waiting, got %d", taskCount)
	}

	// 2. Resume: a human approves.
	if err := svc.ResumeApproval(ctx, bootstrapEC, instanceID, "n1", true, "human-1"); err != nil {
		t.Fatalf("ResumeApproval: %v", err)
	}
	tenantQueryRow(&taskCount, `SELECT count(*) FROM workflow_tasks WHERE instance_id = $1 AND state = 'ready'`, instanceID)
	if taskCount != 1 {
		t.Fatalf("expected exactly 1 ready task enqueued after approval, got %d", taskCount)
	}
	var resolvedAt *string
	tenantQueryRow(&resolvedAt, `SELECT resolved_at::text FROM workflow_waits WHERE instance_id = $1 AND node_id = 'n1'`, instanceID)
	if resolvedAt == nil {
		t.Fatal("expected the wait to be marked resolved")
	}

	// This test calls ExecuteTask directly, bypassing the real
	// relay+JetStream+consumer transport entirely (it proves the
	// executor, not the transport — WorkflowTaskDispatch/
	// WorkflowTaskConsumer tests already cover that separately). Because
	// nothing else will ever call the real relay's MarkPublished for
	// this row, mark it scheduled here — otherwise it stays state='ready'
	// forever and workflow_task_dispatch_test.go's own cross-tenant
	// Unpublished scan (by design, airuntime_relay reads every tenant's
	// ready rows) would pick it up as an extra, unexpected dispatch.
	markTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := markTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := markTx.Exec(ctx, `UPDATE workflow_tasks SET state = 'scheduled' WHERE instance_id = $1 AND state = 'ready'`, instanceID); err != nil {
		t.Fatal(err)
	}
	if err := markTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// 3. The dispatched task is picked up and executed to completion.
	if err := svc.ExecuteTask(ctx, bootstrapEC, workflowexec.InstanceTask{InstanceID: instanceID, NodeID: "n1"}); err != nil {
		t.Fatalf("ExecuteTask: %v", err)
	}
	history, err = st.History(ctx, ec, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	finalType := history[len(history)-1].Type
	if finalType != execution.NodeCompleted {
		t.Fatalf("expected the instance to reach Completed, final history entry was %v (full history: %+v)", finalType, history)
	}

	// Duplicate resume must be rejected — claim-once ([07 §3.12]).
	err = svc.ResumeApproval(ctx, bootstrapEC, instanceID, "n1", true, "human-2")
	if err == nil {
		t.Fatal("expected a duplicate ResumeApproval to fail")
	}

	// No cleanup DELETE here: workflow_definitions, workflow_instances,
	// runs, workflow_tasks, and workflow_waits are ALL append-only from
	// airuntime_app's (and airuntime_relay's) own grants — none of the
	// five tables this test writes to grants DELETE to either role
	// (confirmed via \dp against the real schema; only airuntime_migrate
	// has it). A DELETE attempt here would fail with "permission denied"
	// and abort the whole cleanup transaction, silently no-op'ing every
	// statement after it — which is exactly what earlier drafts of this
	// cleanup block, and workflow_reader_test.go's/
	// workflow_task_dispatch_test.go's own pre-existing cleanup blocks,
	// were unknowingly doing. Every ID in this test is freshly generated
	// (ids.New) per run, so leftover rows across runs are harmless test
	// residue, not a correctness risk — the same append-only design
	// already accepted for execution_graph_nodes, which no test in this
	// package attempts to clean up either.
}
