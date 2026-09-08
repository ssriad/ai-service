// run_service_workflow_test is the real-Postgres proof of Increment 10's
// run-scoped wrappers (workflowexec.Service.CancelRun/
// ResolveApprovalForRun — RunService.CancelRun/ResolveApproval's own
// application-layer counterparts, [20 §3]): given only a run_id, resolve
// runs.workflow_instance_id (postgres.Store.RunWorkflowInstance) and
// operate on that instance, exactly as the real gRPC transport does. Set
// AIRUNTIME_PG_DSN and RELAY_DATABASE_URL, same hermetic-skip discipline
// as every other test in this package.
package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

func TestRunServiceWorkflow_CancelRunResolvesInstanceAgainstRealPostgres(t *testing.T) {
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

	tenant := "tnt_runsvc_" + ids.New("t")
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	callerEC, err := execctx.Root(execctx.Config{
		Tenant: shared.TenantID(tenant), Correlation: "c1",
		Principal: shared.Principal{Subject: "operator-1", Scopes: []string{workflowexec.ScopeCancelRun, workflowexec.ScopeResolveApproval}},
	})
	if err != nil {
		t.Fatal(err)
	}

	node, err := workflow.NewNode(workflow.NodeConfig{
		ID: "n1", Type: workflow.NodeWaitApproval,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
		Timeout:   tool.TimeoutPolicy{DefaultMillis: 86_400_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: workflow.DefinitionID("wfd_runsvc_" + ids.New("d") + "@1"), Source: workflow.SourceStatic,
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

	// OpenRun WITH WorkflowInstanceID set — the real "a Run acquires a
	// workflow instance" moment ([07 §3.13]) — is what makes
	// RunWorkflowInstance resolvable at all.
	if err := st.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Runs().OpenRun(ctx, ec, ports.RunRecord{ID: runID, WorkflowInstanceID: instanceID, CorrelationID: "c1", Mode: "workflow"})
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

	// Confirm RunWorkflowInstance actually resolves the run -> instance
	// link over real Postgres before exercising the wrapper that depends
	// on it.
	gotInstanceID, err := st.RunWorkflowInstance(ctx, ec, runID)
	if err != nil {
		t.Fatalf("RunWorkflowInstance: %v", err)
	}
	if gotInstanceID != instanceID {
		t.Fatalf("RunWorkflowInstance = %q, want %q", gotInstanceID, instanceID)
	}

	bootstrapEC := execctx.System(execctx.Config{})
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

	// CancelRun, given ONLY the run id, must resolve the instance and
	// cancel the currently-Waiting node.
	if err := svc.CancelRun(ctx, callerEC, runID, "operator requested via RunService"); err != nil {
		t.Fatalf("CancelRun: %v", err)
	}
	history, err = st.History(ctx, ec, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	if history[len(history)-1].Type != execution.NodeCancelled {
		t.Fatalf("expected the instance to reach Cancelled, final history entry was %v", history[len(history)-1].Type)
	}

	// A caller lacking the scope is denied, not silently allowed.
	unscopedEC, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c1", Principal: shared.Principal{Subject: "no-scope"}})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.CancelRun(ctx, unscopedEC, runID, "should be denied")
	if err == nil || perr.AsError(err).Code() != "SCOPE_REQUIRED" {
		t.Fatalf("expected SCOPE_REQUIRED, got %v", err)
	}

	// No cleanup DELETE — see workflow_suspend_resume_test.go's own
	// comment: these tables grant no DELETE to airuntime_app/
	// airuntime_relay by design.
}
