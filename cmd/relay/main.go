// Command relay runs the Outbox Relay ([ADR-0032]) as a standalone daemon: it
// drains outbox_events to JetStream at-least-once, AND (same daemon, same
// role, same mechanism, [07 §3.9.1] "outbox relay publishes task") drains
// workflow_tasks to the SEPARATE task-dispatch stream. Composition root
// only — it wires the relay-role Postgres readers and the JetStream
// publishers and loops both.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/adapter/bus/jetstream"
	"github.com/airuntime/platform/internal/adapter/store/postgres"
	"github.com/airuntime/platform/internal/runtime/relay"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("RELAY_DATABASE_URL") // must authenticate as airuntime_relay
	if dsn == "" {
		log.Fatal("RELAY_DATABASE_URL is required (airuntime_relay role)")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		log.Fatalf("relay pool: %v", err)
	}
	defer pool.Close()

	pub, closePub, err := jetstream.Connect(ctx, envOr("NATS_URL", "nats://localhost:4222"))
	if err != nil {
		log.Fatalf("jetstream: %v", err)
	}
	defer closePub()

	// The workflow-task publisher shares the SAME JetStream connection
	// (pub.JetStream()) but ensures a SEPARATE stream/subject grammar
	// ([07 §3.9.1], deliberately distinct from the domain-event bus, [17]).
	wfPub, err := jetstream.NewWorkflowTaskPublisherWithJetStream(ctx, pub.JetStream())
	if err != nil {
		log.Fatalf("workflow task jetstream: %v", err)
	}

	eventRelay := relay.New(relay.FromOutbox(postgres.NewRelayReader(pool)), pub, stdlog{}, 100)
	workflowTaskRelay := relay.New(postgres.NewWorkflowTaskReader(pool), wfPub, stdlog{}, 100)

	interval := 500 * time.Millisecond
	log.Printf("relay draining outbox + workflow tasks every %s", interval)
	for {
		select {
		case <-ctx.Done():
			log.Print("relay shutting down")
			return
		default:
		}
		if _, err := eventRelay.RunOnce(ctx); err != nil {
			log.Printf("event relay cycle error: %v", err)
		}
		if _, err := workflowTaskRelay.RunOnce(ctx); err != nil {
			log.Printf("workflow task relay cycle error: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

type stdlog struct{}

func (stdlog) Event(event string, fields map[string]string) {
	log.Printf("%s %v", event, fields)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
