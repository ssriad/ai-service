// Package jetstream is the NATS JetStream publisher adapter (L4, [15], [ADR-0032]).
// It implements the relay's Publisher: events land on a durable stream, and the
// per-message dedup id collapses re-publishes after a relay restart, giving the
// stream effective-once storage over the relay's at-least-once delivery.
//
// The vendor SDK is confined to this adapter ([25 §4] bans vendor identifiers in
// core); the relay and the rest of the platform see only the Publisher interface.
package jetstream

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// StreamName is the durable stream backing platform events.
const StreamName = "AIRUNTIME_EVENTS"

// dedupWindow is how long JetStream remembers a msg-id for deduplication. It
// must comfortably exceed the relay's publish→mark→restart gap so a re-published
// outbox row is recognised as a duplicate ([ADR-0032]).
const dedupWindow = 2 * time.Minute

// SubjectPrefix namespaces event subjects. A message's subject is
// <prefix>.<tenant>.<type>, so consumers can filter by tenant or type.
const SubjectPrefix = "airuntime.events"

// Publisher publishes relay messages to a JetStream stream.
type Publisher struct {
	js jetstream.JetStream
}

// Connect dials NATS at url and ensures the events stream exists. The stream is
// configured with a dedup window so WithMsgID collapses duplicate publishes.
func Connect(ctx context.Context, url string) (*Publisher, func(), error) {
	nc, err := nats.Connect(url)
	if err != nil {
		return nil, nil, perr.New(perr.Unavailable, "NATS_CONNECT_FAILED")
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, perr.New(perr.Unavailable, "JETSTREAM_INIT_FAILED")
	}
	if err := ensureStream(ctx, js); err != nil {
		nc.Close()
		return nil, nil, err
	}
	return &Publisher{js: js}, nc.Close, nil
}

// NewWithJetStream wraps an existing JetStream context (used by tests running an
// embedded server) after ensuring the stream exists.
func NewWithJetStream(ctx context.Context, js jetstream.JetStream) (*Publisher, error) {
	if err := ensureStream(ctx, js); err != nil {
		return nil, err
	}
	return &Publisher{js: js}, nil
}

func ensureStream(ctx context.Context, js jetstream.JetStream) error {
	_, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{SubjectPrefix + ".>"},
		Storage:    jetstream.FileStorage,
		Duplicates: dedupWindow,
	})
	if err != nil {
		return perr.New(perr.Unavailable, "STREAM_ENSURE_FAILED")
	}
	return nil
}

// Publish sends one message, setting the JetStream msg-id to the event id so a
// re-published outbox row (after a relay restart) is deduplicated at the stream.
func (p *Publisher) Publish(ctx context.Context, m relay.Message) error {
	subject := SubjectPrefix + "." + sanitize(m.TenantID) + "." + sanitize(m.Type)
	_, err := p.js.Publish(ctx, subject, m.Payload, jetstream.WithMsgID(m.ID))
	if err != nil {
		return perr.New(perr.Unavailable, "PUBLISH_FAILED", perr.I("event_id", m.ID))
	}
	return nil
}

// sanitize replaces NATS subject-token separators/wildcards so a tenant or type
// value cannot inject extra subject tokens.
func sanitize(s string) string {
	if s == "" {
		return "_"
	}
	out := []byte(s)
	for i, b := range out {
		switch b {
		case '.', '*', '>', ' ':
			out[i] = '_'
		}
	}
	return string(out)
}
