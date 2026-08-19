// Command relay runs the Outbox Relay ([ADR-0032]) as a standalone daemon: it
// drains outbox_events to JetStream at-least-once. Composition root only — it
// wires the relay-role Postgres reader and the JetStream publisher and loops.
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

	r := relay.New(relay.FromOutbox(postgres.NewRelayReader(pool)), pub, stdlog{}, 100)
	interval := 500 * time.Millisecond
	log.Printf("relay draining outbox every %s", interval)
	for {
		select {
		case <-ctx.Done():
			log.Print("relay shutting down")
			return
		default:
		}
		if _, err := r.RunOnce(ctx); err != nil {
			log.Printf("relay cycle error: %v", err)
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
