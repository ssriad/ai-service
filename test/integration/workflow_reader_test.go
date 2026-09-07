// workflow_reader_test is the integration-level proof of
// workflowexec.DefinitionReader (WorkflowReader.Definition, RLS-scoped)
// and workflowexec.InstanceReader (InstanceLookup, deliberately
// cross-tenant BYPASSRLS — see its own doc comment) against real
// Postgres, including DecodeDefinition's re-validation of a stored
// graph. Set AIRUNTIME_PG_DSN (airuntime_app role) and RELAY_DATABASE_URL
// (airuntime_relay role, migration 0013 applied), same hermetic-skip
// discipline as every other test in this package.
package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
)

func TestWorkflowReader_RoundTripsAgainstRealPostgres(t *testing.T) {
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

	reader := postgres.NewWorkflowReader(pool)
	instances := postgres.NewInstanceLookup(relayPool)
	tenant := "tnt_wfreader_" + ids.New("t")
	ec, err := execctx.Root(execctx.Config{Tenant: shared.TenantID(tenant), Correlation: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	// InstanceLookup is deliberately cross-tenant/BYPASSRLS — its own
	// calls below pass a tenant-less bootstrap context, exactly as
	// workflowexec.Service's real entry points do (the tenant is not yet
	// known at this lookup).
	bootstrapEC := execctx.System(execctx.Config{})

	// Build and encode a real Definition through the validating
	// constructors, exactly as a definition-authoring caller would.
	node, err := workflow.NewNode(workflow.NodeConfig{
		ID: "n1", Type: workflow.NodeCapability, CapabilityKind: capability.KindTool,
		OnFailure: workflow.OnFailurePolicy{Action: workflow.OnFailureFail},
	})
	if err != nil {
		t.Fatal(err)
	}
	def, err := workflow.NewDefinition(workflow.DefinitionConfig{
		ID: workflow.DefinitionID("wfd_test_" + ids.New("d") + "@1"), Source: workflow.SourceStatic,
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

	// Seeding goes through the SAME airuntime_app, RLS-subject pool the
	// reader itself uses — the whole point of this test is proving
	// WorkflowReader against real RLS, so seeding must bind
	// app.tenant_id exactly as bindTenant does, not bypass RLS.
	seedTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("seed tx begin: %v", err)
	}
	if _, err := seedTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("seed tenant bind: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_definitions (id, tenant_id, source, content_hash, graph) VALUES ($1, $2, 'static', 'n/a', $3)`,
		string(def.ID()), tenant, graph); err != nil {
		t.Fatalf("seed definition: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO runs (id, tenant_id, correlation_id, mode, state, last_graph_seq) VALUES ($1, $2, 'c1', 'workflow', 'running', 0)`,
		runID, tenant); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_instances (id, tenant_id, state, last_history_seq, definition_id, originating_run_id) VALUES ($1, $2, 'running', 0, $3, $4)`,
		instanceID, tenant, string(def.ID()), runID); err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	if err := seedTx.Commit(ctx); err != nil {
		t.Fatalf("seed tx commit: %v", err)
	}

	info, err := instances.Instance(ctx, bootstrapEC, instanceID)
	if err != nil {
		t.Fatalf("Instance: %v", err)
	}
	if info.TenantID != tenant || info.OriginatingRunID != runID || info.DefinitionID != string(def.ID()) {
		t.Fatalf("instance info mismatch: %+v", info)
	}

	gotDef, err := reader.Definition(ctx, ec, info.DefinitionID)
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if gotDef.ID() != def.ID() || len(gotDef.Nodes()) != 1 || gotDef.Nodes()[0].ID() != "n1" {
		t.Fatalf("definition did not round trip: %+v", gotDef)
	}

	// An instance seeded without originating_run_id (pre-migration-0010
	// caller, or one not yet updated) must fail honestly, not silently
	// resolve to an empty run id ([ADR-0000 P8] fail closed).
	nullInstanceID := ids.New("wi")
	seedTx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("seed2 tx begin: %v", err)
	}
	if _, err := seedTx2.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("seed2 tenant bind: %v", err)
	}
	if _, err := seedTx2.Exec(ctx,
		`INSERT INTO workflow_instances (id, tenant_id, state, last_history_seq, definition_id) VALUES ($1, $2, 'running', 0, $3)`,
		nullInstanceID, tenant, string(def.ID())); err != nil {
		t.Fatalf("seed null-originating-run instance: %v", err)
	}
	if err := seedTx2.Commit(ctx); err != nil {
		t.Fatalf("seed2 tx commit: %v", err)
	}
	_, err = instances.Instance(ctx, bootstrapEC, nullInstanceID)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_INSTANCE_ORIGINATING_RUN_NOT_RECORDED" {
		t.Fatalf("expected WORKFLOW_INSTANCE_ORIGINATING_RUN_NOT_RECORDED, got %v", err)
	}

	// No cleanup DELETE here: workflow_instances, runs, and
	// workflow_definitions grant airuntime_app no DELETE at all
	// (confirmed via \dp against the real schema — only
	// airuntime_migrate has it), so a DELETE attempt would fail with
	// "permission denied," abort the transaction, and silently no-op
	// every statement after it. Every ID here is freshly generated
	// (ids.New) per run, so leftover rows across runs are harmless test
	// residue — the same append-only acceptance execution_graph_nodes
	// already has, since no test in this package cleans that up either.
}
