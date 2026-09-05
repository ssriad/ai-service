package relay

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
)

// OutboxStore is the store-side shape the relay drains: cross-tenant reads of
// unpublished events and idempotent marking. Both the Postgres relay reader and
// the in-memory store satisfy it structurally.
type OutboxStore interface {
	Unpublished(ctx context.Context, limit int) ([]ports.Event, error)
	MarkPublished(ctx context.Context, ids []string) error
}

// FromOutbox adapts an OutboxStore to the relay's Reader, mapping the platform
// event type to the relay message (identical fields; the ID doubles as the
// broker dedup key). Keeping this the only place that bridges the two types
// lets the relay core stay decoupled from the application ports.
func FromOutbox(s OutboxStore) Reader { return outboxReader{s: s} }

type outboxReader struct{ s OutboxStore }

func (o outboxReader) Unpublished(ctx context.Context, limit int) ([]Message, error) {
	evs, err := o.s.Unpublished(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Message, len(evs))
	for i, e := range evs {
		out[i] = Message{
			ID:            e.ID,
			Type:          e.Type,
			SchemaVersion: e.SchemaVersion,
			TenantID:      e.TenantID,
			RunID:         e.RunID,
			Correlation:   e.Correlation,
			CausationID:   e.CausationID,
			OccurredAt:    e.OccurredAt,
			Producer:      e.Producer,
			TraceContext:  e.TraceContext,
			GraphNodeID:   e.GraphNodeID,
			Payload:       e.Payload,
		}
	}
	return out, nil
}

func (o outboxReader) MarkPublished(ctx context.Context, ids []string) error {
	return o.s.MarkPublished(ctx, ids)
}
