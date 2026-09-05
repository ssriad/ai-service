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
	"encoding/json"
	"strings"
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

// BusProtocolVersion is the subject grammar's leading token ([17 §3.5]
// "ai.v1...") — the bus PROTOCOL version, distinct from an event's own
// schema_version ([17 §3.4]).
const BusProtocolVersion = "ai.v1"

// runtimeNamespace is this platform's own namespace token ([17 §3.5]
// "<namespace> — runtime for platform events; a plugin's namespace
// otherwise"). Every event published through the outbox relay is a
// platform event; plugin events are a separate, not-yet-built publish path
// ([17 §3.12] "the runtime never emits a domain-specific event") and would
// carry their own plugin namespace instead of this constant.
const runtimeNamespace = "runtime"

// SubjectStreamPattern is what the stream subscribes to — every runtime
// event, any tenant, any entity/action ([17 §3.5]'s "Streams... per
// namespace, over ai.v1.*.runtime.>").
const SubjectStreamPattern = BusProtocolVersion + ".*." + runtimeNamespace + ".>"

// Publisher publishes relay messages to a JetStream stream.
type Publisher struct {
	js jetstream.JetStream
}

// JetStream returns the underlying connection, so a caller that already
// dialed via Connect can build a Consumer (NewConsumer) sharing the SAME
// connection rather than dialing NATS twice.
func (p *Publisher) JetStream() jetstream.JetStream { return p.js }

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
		Subjects:   []string{SubjectStreamPattern},
		Storage:    jetstream.FileStorage,
		Duplicates: dedupWindow,
	})
	if err != nil {
		return perr.New(perr.Unavailable, "STREAM_ENSURE_FAILED")
	}
	return nil
}

// Envelope is the JSON encoding of the full envelope ([17 §3.4]) on the NATS
// message body — no wire-encoding format is specified beyond "the
// envelope," so this follows the platform's existing convention
// (json.Marshal) for every other payload-carrying structure. Exported so a
// consumer (this package's Subscriber, or an operator inspecting the
// stream directly) decodes the identical shape Publish writes.
//
// Payload is plain []byte, NOT json.RawMessage: the payload is OPAQUE
// ([17 §3.2] "opaque payload; the bus distributes, it does not interpret")
// and is not guaranteed to already be valid JSON — encoding/json
// base64-encodes a []byte field automatically, which round-trips any byte
// sequence, whereas json.RawMessage would embed non-JSON bytes verbatim and
// produce a malformed envelope.
type Envelope struct {
	ID            string    `json:"event_id"`
	Type          string    `json:"event_type"`
	SchemaVersion int       `json:"schema_version"`
	TenantID      string    `json:"tenant_id"`
	RunID         string    `json:"run_id,omitempty"`
	Correlation   string    `json:"correlation_id"`
	CausationID   string    `json:"causation_id,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
	Producer      string    `json:"producer"`
	TraceContext  string    `json:"trace_context,omitempty"`
	GraphNodeID   string    `json:"graph_node_id,omitempty"`
	Payload       []byte    `json:"payload"`
}

// DecodeEnvelope parses one NATS message body back into an Envelope.
func DecodeEnvelope(data []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(data, &e); err != nil {
		return Envelope{}, perr.New(perr.Invalid, "EVENT_DECODE_FAILED")
	}
	return e, nil
}

// Publish sends one message, setting the JetStream msg-id to the event id so a
// re-published outbox row (after a relay restart) is deduplicated at the
// stream. The subject follows [17 §3.5]'s grammar exactly:
// ai.v1.<tenant_id>.runtime.<entity>.<action> — tenant is a first-class
// subject token, which is what makes cross-tenant isolation structural
// (broker-enforced subscription authorization, not a filter a consumer
// might forget).
func (p *Publisher) Publish(ctx context.Context, m relay.Message) error {
	subject, err := subjectFor(m)
	if err != nil {
		return err
	}
	body, err := json.Marshal(Envelope{
		ID: m.ID, Type: m.Type, SchemaVersion: m.SchemaVersion, TenantID: m.TenantID,
		RunID: m.RunID, Correlation: m.Correlation, CausationID: m.CausationID,
		OccurredAt: m.OccurredAt, Producer: m.Producer, TraceContext: m.TraceContext,
		GraphNodeID: m.GraphNodeID, Payload: m.Payload,
	})
	if err != nil {
		return perr.New(perr.Internal, "EVENT_ENCODE_FAILED", perr.I("event_id", m.ID))
	}
	if _, err := p.js.Publish(ctx, subject, body, jetstream.WithMsgID(m.ID)); err != nil {
		return perr.New(perr.Unavailable, "PUBLISH_FAILED", perr.I("event_id", m.ID))
	}
	return nil
}

// subjectFor builds ai.v1.<tenant_id>.runtime.<entity>.<action> from a
// message's tenant and type ([17 §3.5]). Type must already be
// "<entity>.<action>" ([17 §3.3]) — the closed taxonomy's own shape — so
// this only reshapes tokens, it does not invent them.
func subjectFor(m relay.Message) (string, error) {
	parts := strings.SplitN(m.Type, ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", perr.New(perr.Internal, "EVENT_TYPE_MALFORMED", perr.I("event_id", m.ID), perr.I("type", m.Type))
	}
	return strings.Join([]string{
		BusProtocolVersion, sanitize(m.TenantID), runtimeNamespace, sanitize(parts[0]), sanitize(parts[1]),
	}, "."), nil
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
