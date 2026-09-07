// workflow_task_dispatch_test is the integration-level proof of [07
// §3.9.1]'s "outbox relay publishes task": a workflow_tasks row in state
// 'ready' is drained by relay.Relay through WorkflowTaskReader and
// published to the dedicated task-dispatch JetStream stream via
// WorkflowTaskPublisher, deliberately SEPARATE from the domain event bus
// ([17]). Set AIRUNTIME_PG_DSN to a migrated database (airuntime_app
// role, migration 0009 applied) for tenant-scoped seeding/read-back, and
// RELAY_DATABASE_URL (airuntime_relay role, BYPASSRLS — the same env var
// cmd/relay itself requires) for WorkflowTaskReader, which reads across
// every tenant with no app.tenant_id bound, exactly as it does in
// production. Real Postgres AND a real embedded JetStream server,
// matching graph_uniqueness_test's "skip unless configured" discipline
// for the Postgres half.
package integration

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	busjs "github.com/airuntime/platform/internal/adapter/bus/jetstream"
	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// startEmbeddedJetStream mirrors test/recovery's own helper — an embedded
// NATS server with JetStream, no external dependency.
func startEmbeddedJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	dir := t.TempDir()
	srv, err := server.NewServer(&server.Options{Port: -1, JetStream: true, StoreDir: dir})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS not ready")
	}
	t.Cleanup(srv.Shutdown)

	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return js
}

func TestWorkflowTaskDispatch_ReadyTaskIsPublishedAndMarkedScheduled(t *testing.T) {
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

	js := startEmbeddedJetStream(t)
	pub, err := busjs.NewWorkflowTaskPublisherWithJetStream(ctx, js)
	if err != nil {
		t.Fatalf("workflow task publisher: %v", err)
	}

	tenant := "tnt_wftask_" + ids.New("t")
	instanceID := ids.New("wi")
	taskID := ids.New("wt")

	// Seed a real workflow_instances + workflow_tasks row via the migrated
	// schema. AIRUNTIME_PG_DSN is the airuntime_app (RLS-subject) role, so
	// seeding binds app.tenant_id first, same as bindTenant does in the
	// real store — WorkflowTaskReader itself, under test below, connects
	// on a SEPARATE relay-role (BYPASSRLS) pool in production; this test
	// only needs BYPASSRLS for reading across tenants, not for seeding one
	// tenant's own rows.
	seedTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("seed tx begin: %v", err)
	}
	if _, err := seedTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("seed tenant bind: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_instances (id, tenant_id, state, last_history_seq) VALUES ($1, $2, 'running', 0)`,
		instanceID, tenant); err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	if _, err := seedTx.Exec(ctx,
		`INSERT INTO workflow_tasks (id, tenant_id, instance_id, node_id, state, attempt) VALUES ($1, $2, $3, 'n1', 'ready', 0)`,
		taskID, tenant, instanceID); err != nil {
		t.Fatalf("seed task: %v", err)
	}
	if err := seedTx.Commit(ctx); err != nil {
		t.Fatalf("seed tx commit: %v", err)
	}

	reader := postgres.NewWorkflowTaskReader(relayPool)
	r := relay.New(reader, pub, nil, 10)
	n, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if n != 1 {
		t.Fatalf("dispatched %d tasks, want 1", n)
	}

	// The row moved Ready -> Scheduled ([07 §3.4.1] "task enqueued") —
	// read back through the tenant-bound app-role pool, same as the seed.
	readTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("read tx begin: %v", err)
	}
	if _, err := readTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenant); err != nil {
		t.Fatalf("read tenant bind: %v", err)
	}
	var state string
	if err := readTx.QueryRow(ctx, `SELECT state FROM workflow_tasks WHERE id = $1`, taskID).Scan(&state); err != nil {
		t.Fatalf("read back task state: %v", err)
	}
	_ = readTx.Rollback(ctx)
	if state != "scheduled" {
		t.Fatalf("task state = %q, want scheduled", state)
	}

	// The message actually landed on the SEPARATE task stream, under the
	// SEPARATE wf.v1 subject grammar — never ai.v1 (the domain event bus).
	cons, err := js.CreateOrUpdateConsumer(ctx, busjs.WorkflowTaskStreamName, jetstream.ConsumerConfig{
		Durable: "test_pickup", AckPolicy: jetstream.AckExplicitPolicy,
		FilterSubject: busjs.WorkflowTaskSubjectPattern,
	})
	if err != nil {
		t.Fatalf("consumer: %v", err)
	}
	batch, err := cons.Fetch(1, jetstream.FetchMaxWait(3*time.Second))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	var got int
	for msg := range batch.Messages() {
		got++
		var p relay.TaskPayload
		if err := json.Unmarshal(msg.Data(), &p); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if p.InstanceID != instanceID || p.NodeID != "n1" || p.Attempt != 0 {
			t.Fatalf("unexpected payload: %+v", p)
		}
		_ = msg.Ack()
	}
	if got != 1 {
		t.Fatalf("received %d messages on the task stream, want 1", got)
	}

	// No cleanup DELETE here: workflow_tasks and workflow_instances grant
	// neither airuntime_app nor airuntime_relay any DELETE (confirmed via
	// \dp against the real schema — only airuntime_migrate has it), so a
	// DELETE attempt would fail with "permission denied," abort the
	// transaction, and silently no-op every statement after it. Every ID
	// here is freshly generated (ids.New) per run, so leftover rows
	// across runs are harmless test residue — the same append-only
	// acceptance execution_graph_nodes already has, since no test in
	// this package cleans that up either.
}
