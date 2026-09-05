// This file implements ports.EventConsumer ([17 §3.8], [17 §3.10], [17
// §3.11], [03 §3.5.1]) over a JetStream pull consumer. It is the sibling of
// publisher.go's Publisher — together they are the only place a broker
// client, subject grammar, or consumer-group primitive is visible
// ([17 §3.14]).
package jetstream

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// dlqSubjectPrefix namespaces DLQ subjects, one per consumer name, on the
// SAME stream — a consumer whose max-deliveries is exceeded moves there
// with its failure reason and delivery count ([17 §3.11]).
const dlqSubjectPrefix = "ai.v1.dlq"

// maxDeliver bounds redelivery attempts before an event moves to the DLQ
// ([17 §3.8] "Max deliveries: bounded; exceeded -> DLQ").
const maxDeliver = 5

// replayBatchSize bounds replay throughput per fetch ([17 §3.10.1] "Replay
// is rate-limited") — batches are fetched and fully handled sequentially,
// so this is also the effective in-flight cap.
const replayBatchSize = 50

// replayFetchMaxWait bounds how long one replay Fetch call waits for the
// batch to fill. Short deliberately: replay reads only already-durable
// history, so an under-full batch means "no more remain," not "still
// arriving" — unlike a live consumer's Fetch, which legitimately waits for
// new messages.
const replayFetchMaxWait = 2 * time.Second

// registration is what Subscribe records for a live consumer, so Replay can
// invoke the SAME handler for replayed messages — targeted replay feeds the
// consumer's own processing path, not a separate one ([17 §3.10.1]).
type registration struct {
	spec    ports.ConsumerSpec
	handler ports.Handler
}

// Consumer implements ports.EventConsumer over JetStream.
type Consumer struct {
	js jetstream.JetStream

	mu  sync.Mutex
	reg map[string]registration // keyed by ConsumerSpec.Name
}

// NewConsumer wraps an existing JetStream context. Shares the same
// connection Publisher would use; the stream is assumed to already exist
// (Publisher's Connect/NewWithJetStream ensures it).
func NewConsumer(js jetstream.JetStream) *Consumer {
	return &Consumer{js: js, reg: map[string]registration{}}
}

var _ ports.EventConsumer = (*Consumer)(nil)

// Subscribe registers (or resumes) a durable JetStream pull consumer and
// delivers events to handler until ctx is cancelled ([17 §3.8]).
func (c *Consumer) Subscribe(ctx context.Context, ec *execctx.ExecutionContext, spec ports.ConsumerSpec, handler ports.Handler) error {
	if spec.Name == "" {
		return perr.New(perr.Invalid, "CONSUMER_NAME_REQUIRED")
	}
	if handler == nil {
		return perr.New(perr.Invalid, "CONSUMER_HANDLER_REQUIRED")
	}

	c.mu.Lock()
	c.reg[spec.Name] = registration{spec: spec, handler: handler}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.reg, spec.Name)
		c.mu.Unlock()
	}()

	cfg := jetstream.ConsumerConfig{
		Durable:       spec.Name,
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    maxDeliver,
		FilterSubject: filterSubjectFor(spec),
	}
	// DeliverPolicy/OptStartSeq only take effect when JetStream CREATES the
	// consumer — a later CreateOrUpdateConsumer call for a name that
	// already exists ignores them, which is exactly what makes the
	// server's tracked position, not a client-supplied FromSequence, the
	// authoritative resume point after the first Subscribe.
	if spec.FromSequence > 0 {
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = uint64(spec.FromSequence)
	}
	cons, err := c.js.CreateOrUpdateConsumer(ctx, StreamName, cfg)
	if err != nil {
		return perr.New(perr.Unavailable, "CONSUMER_ENSURE_FAILED", perr.I("consumer", spec.Name))
	}

	consumeCtx, err := cons.Consume(func(msg jetstream.Msg) {
		c.deliver(ctx, spec, msg, handler, false)
	})
	if err != nil {
		return perr.New(perr.Unavailable, "CONSUME_START_FAILED", perr.I("consumer", spec.Name))
	}
	defer consumeCtx.Stop()

	<-ctx.Done()
	return nil
}

// deliver runs handler for one message and translates the result into an
// ack/nack/DLQ decision ([17 §3.7.1] "Ack only after durable handling").
func (c *Consumer) deliver(ctx context.Context, spec ports.ConsumerSpec, msg jetstream.Msg, handler ports.Handler, replayed bool) {
	deliveryCount := 1
	var streamSeq int64
	if meta, err := msg.Metadata(); err == nil {
		deliveryCount = int(meta.NumDelivered)
		streamSeq = int64(meta.Sequence.Stream)
	}

	env, err := DecodeEnvelope(msg.Data())
	if err != nil {
		// A malformed message on a durable stream cannot be handled by any
		// consumer — this is a producer defect ([17 §5] "Poison message"),
		// not something redelivery fixes. Terminate rather than
		// nack-forever.
		_ = msg.TermWithReason("envelope decode failed")
		return
	}

	handlerErr := handler(ctx, ports.Delivery{
		StreamSequence: streamSeq,
		Event:          eventFromEnvelope(env),
		DeliveryCount:  deliveryCount,
		Replayed:       replayed,
	})
	if handlerErr == nil {
		_ = msg.Ack()
		return
	}
	if deliveryCount >= maxDeliver {
		c.deadLetter(ctx, spec, env, deliveryCount, handlerErr)
		_ = msg.TermWithReason("max deliveries exceeded")
		return
	}
	_ = msg.Nak()
}

// deadLetter republishes a permanently-failing event to that consumer's DLQ
// subject, with the failure reason and delivery count ([17 §3.11]).
func (c *Consumer) deadLetter(ctx context.Context, spec ports.ConsumerSpec, env Envelope, deliveryCount int, cause error) {
	entry := dlqEntry{Envelope: env, DeliveryCount: deliveryCount, Reason: perr.AsError(cause).Code()}
	body, err := json.Marshal(entry)
	if err != nil {
		return
	}
	subject := dlqSubjectPrefix + "." + sanitize(spec.Name)
	_, _ = c.js.Publish(ctx, subject, body)
}

// dlqEntry is what lands on a consumer's DLQ subject — the failed event
// plus its failure context ([17 §3.11] "with the failure reason and
// delivery count").
type dlqEntry struct {
	Envelope
	DeliveryCount int    `json:"delivery_count"`
	Reason        string `json:"reason"`
}

// filterSubjectFor derives this consumer's JetStream filter subject from
// its spec — the AUTHORIZATION boundary ([17 §3.8] "Filter subject:
// restricts what a consumer receives; the authorization boundary"). A
// consumer with no tenant restriction and no single event type receives
// every runtime event under its tenant filter; EventTypes narrowing beyond
// exactly one type is applied by the consumer's own handler, not the
// subject — JetStream filter subjects are a single pattern.
func filterSubjectFor(spec ports.ConsumerSpec) string {
	tenant := "*"
	if spec.TenantID != "" {
		tenant = sanitize(spec.TenantID)
	}
	if len(spec.EventTypes) == 1 {
		if parts := strings.SplitN(spec.EventTypes[0], ".", 2); len(parts) == 2 {
			return strings.Join([]string{BusProtocolVersion, tenant, runtimeNamespace, sanitize(parts[0]), sanitize(parts[1])}, ".")
		}
	}
	return strings.Join([]string{BusProtocolVersion, tenant, runtimeNamespace, ">"}, ".")
}

func eventFromEnvelope(e Envelope) ports.Event {
	return ports.Event{
		ID: e.ID, Type: e.Type, SchemaVersion: e.SchemaVersion, TenantID: e.TenantID,
		RunID: e.RunID, Correlation: e.Correlation, CausationID: e.CausationID,
		OccurredAt: e.OccurredAt, Producer: e.Producer, TraceContext: e.TraceContext,
		GraphNodeID: e.GraphNodeID, Payload: e.Payload,
	}
}

// Replay re-delivers history to ONE already-registered, live consumer
// ([17 §3.10.1], [17 I12]) — targeting a bare name with no active
// Subscribe call is refused, since replay feeds that consumer's own
// handler, which only exists while Subscribe is running ([17 I15]:
// replayed deliveries are marked, via the SAME deliver path Subscribe
// uses). Refuses a consumer declared replay_safe:false ([17 I13]). Never
// writes to the Execution Graph ([17 I14]) — this function only reads from
// JetStream and calls the consumer's handler.
func (c *Consumer) Replay(ctx context.Context, ec *execctx.ExecutionContext, req ports.ReplayRequest) error {
	c.mu.Lock()
	reg, ok := c.reg[req.ConsumerName]
	c.mu.Unlock()
	if !ok {
		return perr.New(perr.NotFound, "CONSUMER_NOT_REGISTERED", perr.I("consumer", req.ConsumerName))
	}
	if !reg.spec.ReplaySafe {
		return perr.New(perr.FailedPrecondition, "CONSUMER_NOT_REPLAY_SAFE", perr.I("consumer", req.ConsumerName))
	}

	// An EPHEMERAL consumer for the replay pass — it shares the target's
	// filter subject (so it sees exactly what that consumer is authorized
	// to see) but its own position, so replay never disturbs the durable
	// consumer's live delivery cursor ([17 §3.10.1] "never affect runtime
	// correctness").
	ephemeral, err := c.js.CreateOrUpdateConsumer(ctx, StreamName, jetstream.ConsumerConfig{
		AckPolicy:     jetstream.AckNonePolicy,
		FilterSubject: filterSubjectFor(reg.spec),
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:   uint64(req.FromSequence),
	})
	if err != nil {
		return perr.New(perr.Unavailable, "REPLAY_CONSUMER_FAILED", perr.I("consumer", req.ConsumerName))
	}

	for {
		// fetchCtx bounds each Fetch call to replayFetchMaxWait: replay
		// reads only what is already durably stored, so there is nothing
		// to wait for beyond normal broker response latency — the SDK
		// default (30s, meant for a live consumer awaiting NEW messages)
		// would make an end-of-history fetch block for 30s before
		// returning the empty batch that ends this loop. FetchContext and
		// FetchMaxWait are mutually exclusive options in this SDK, so the
		// deadline is expressed on the context instead.
		fetchCtx, cancel := context.WithTimeout(ctx, replayFetchMaxWait)
		batch, err := ephemeral.Fetch(replayBatchSize, jetstream.FetchContext(fetchCtx))
		if err != nil {
			cancel()
			return perr.New(perr.Unavailable, "REPLAY_FETCH_FAILED", perr.I("consumer", req.ConsumerName))
		}
		delivered := 0
		for msg := range batch.Messages() {
			delivered++
			env, err := DecodeEnvelope(msg.Data())
			if err != nil {
				continue // a malformed historical message is skipped, not fatal to the replay pass
			}
			var streamSeq int64
			if meta, err := msg.Metadata(); err == nil {
				streamSeq = int64(meta.Sequence.Stream)
			}
			_ = reg.handler(ctx, ports.Delivery{
				Event:          eventFromEnvelope(env),
				DeliveryCount:  1,
				Replayed:       true,
				StreamSequence: streamSeq,
			})
		}
		// cancel only AFTER draining Messages(): the channel is fed by an
		// in-flight subscription that Fetch's own goroutine keeps alive
		// past Fetch's return — cancelling fetchCtx before the channel
		// closes tears down that subscription mid-delivery and surfaces
		// as a spurious "context canceled" batch error even when messages
		// were available.
		cancel()
		if err := batch.Error(); err != nil {
			return perr.New(perr.Unavailable, "REPLAY_BATCH_FAILED", perr.I("consumer", req.ConsumerName))
		}
		if delivered == 0 {
			return nil
		}
	}
}
