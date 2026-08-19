package pluginhost

import (
	"context"

	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// jetstreamPublisher is the minimal surface this adapter needs from
// internal/adapter/bus/jetstream.Publisher — an interface rather than the
// concrete type, so this file (and its tests) do not need a real NATS
// connection.
type jetstreamPublisher interface {
	Publish(ctx context.Context, m relay.Message) error
}

// EventPublisherAdapter implements internal/app/pluginhost.EventPublisher
// over the SAME JetStream publisher the M1 Outbox Relay uses
// (internal/adapter/bus/jetstream), but calling Publish DIRECTLY rather
// than through the relay's transactional-outbox table — this is the
// synchronous, in-process path increment 9's package doc already named as
// deliberately NOT the durable, at-least-once relay pattern. A plugin
// event published through this adapter is therefore best-effort exactly
// like any other direct JetStream publish: if the process crashes between
// this call and the broker ack, the event is lost, with no outbox row to
// replay it from. Wiring plugin events into the durable relay path instead
// is the separable increment increment 9 flagged, still not built.
type EventPublisherAdapter struct {
	pub jetstreamPublisher
}

// NewEventPublisherAdapter constructs the adapter over an already-connected
// publisher.
func NewEventPublisherAdapter(pub jetstreamPublisher) EventPublisherAdapter {
	return EventPublisherAdapter{pub: pub}
}

// Publish implements internal/app/pluginhost.EventPublisher. The dedup ID
// relay.Message carries (for the relay's at-least-once collapsing) is
// generated fresh per call here since this path has no outbox row to reuse
// an ID from — a re-published DUPLICATE at the JetStream level is possible
// on a retried Publish call, unlike the relay's own restart-safe reuse of
// a stable row ID.
func (a EventPublisherAdapter) Publish(ctx context.Context, ec *execctx.ExecutionContext, eventType string, payload []byte) error {
	return a.pub.Publish(ctx, relay.Message{
		ID: ids.New("evt"), Type: eventType, TenantID: ec.Tenant().String(),
		Correlation: ec.Correlation(), Payload: payload,
	})
}
