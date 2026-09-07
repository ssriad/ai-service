// Package relay is the Outbox Relay ([ADR-0032]): a system-level daemon that
// drains the transactional outbox and publishes each event to the bus.
//
// It lives in internal/runtime — the composition/runtime layer — because it is
// infrastructure, not a tenant-scoped use case: it reads every tenant's
// unpublished rows and is not bound to a per-request ExecutionContext.
//
// Delivery is AT-LEAST-ONCE ([ADR-0032]). The invariant that makes restart safe
// is ordering: publish first, mark published only after the broker acks. A
// crash between the two re-publishes the row on restart; the publisher carries a
// stable dedup id so the broker collapses the duplicate at the stream, while
// downstream consumers still treat delivery as at-least-once and stay
// idempotent. State is never marked ahead of the side effect.
package relay

import (
	"context"
	"time"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Message is one event to publish — the full envelope ([17 §3.4], [17 I4]).
// ID is the stable dedup key ([17 §3.6]); the broker uses it to collapse
// re-publishes after a relay restart.
type Message struct {
	ID            string
	Type          string
	SchemaVersion int
	TenantID      string
	RunID         string
	Correlation   string
	CausationID   string
	OccurredAt    time.Time
	Producer      string
	TraceContext  string
	GraphNodeID   string
	Payload       []byte
}

// TaskPayload is what rides in a workflow task's Message.Payload
// ([07 §3.9.1] "outbox relay publishes task") — just enough for a worker
// to load the right instance's history and act on the right node
// ("W->>PG: load history, fold to state, verify node still Ready" — the
// worker re-derives everything else itself; this payload is not a cache
// of node state). Lives here, not in the postgres Reader that produces it
// or the jetstream Consumer that decodes it, because both are adapters
// that must agree on ONE wire shape without importing each other; relay
// is the neutral package both already depend on.
type TaskPayload struct {
	InstanceID string `json:"instance_id"`
	NodeID     string `json:"node_id"`
	Attempt    int    `json:"attempt"`
}

// Reader is the outbox side. Unpublished returns rows in append order (oldest
// first) so publish order matches production order. MarkPublished is idempotent.
type Reader interface {
	Unpublished(ctx context.Context, limit int) ([]Message, error)
	MarkPublished(ctx context.Context, ids []string) error
}

// Publisher is the bus side. Publish must be effectively idempotent on Message.ID
// (e.g. JetStream msg-id dedup), so a re-published row does not duplicate at the
// stream.
type Publisher interface {
	Publish(ctx context.Context, m Message) error
}

// Logger is the minimal observability the relay needs, kept local so the package
// depends on no tenant-scoped facility.
type Logger interface {
	Event(event string, fields map[string]string)
}

// Relay drains the outbox to the bus.
type Relay struct {
	reader    Reader
	publisher Publisher
	log       Logger
	batch     int
}

// New constructs a Relay. batch <= 0 defaults to 100.
func New(r Reader, p Publisher, log Logger, batch int) *Relay {
	if batch <= 0 {
		batch = 100
	}
	return &Relay{reader: r, publisher: p, log: log, batch: batch}
}

// RunOnce drains at most one batch and returns the number of events published.
// It publishes each event, then marks THAT event published before moving on, so
// a failure part-way through leaves only the unprocessed tail unpublished — the
// processed prefix is durably marked, and the failed event is retried next
// cycle. Ordering is preserved: events publish oldest-first and the loop stops
// at the first failure rather than skipping ahead.
func (r *Relay) RunOnce(ctx context.Context) (int, error) {
	msgs, err := r.reader.Unpublished(ctx, r.batch)
	if err != nil {
		return 0, err
	}
	published := 0
	for _, m := range msgs {
		if err := r.publisher.Publish(ctx, m); err != nil {
			// Do NOT mark: the event stays unpublished and is retried. Stopping
			// here preserves order for the remaining tail.
			r.logEvent("relay.publish.failed", m, perr.AsError(err).Code())
			return published, err
		}
		if err := r.reader.MarkPublished(ctx, []string{m.ID}); err != nil {
			// Published but not marked: on restart this row re-publishes and the
			// broker dedups by ID. At-least-once, never at-most-once.
			r.logEvent("relay.mark.failed", m, perr.AsError(err).Code())
			return published, err
		}
		published++
	}
	return published, nil
}

func (r *Relay) logEvent(event string, m Message, code string) {
	if r.log == nil {
		return
	}
	r.log.Event(event, map[string]string{
		"event_id": m.ID, "type": m.Type, "tenant": m.TenantID, "err": code,
	})
}
