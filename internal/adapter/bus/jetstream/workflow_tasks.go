// This file is the workflow task dispatch queue ([07 §3.9.1] "outbox relay
// publishes task" -> "Q as JetStream (task queue)") — a SEPARATE stream and
// subject grammar from Publisher/Consumer's domain-event bus ([17]).
//
// Deliberately separate, not reused: a node becoming Ready is internal
// scheduling plumbing, never something a consuming application subscribes
// to via EventService.Subscribe ([17 §3.2] "internal steps are recorded in
// the graph and not emitted" — the same principle that keeps the domain
// event taxonomy closed and consumer-facing applies here in reverse: this
// stream must NEVER be reachable from that surface). The underlying
// MECHANISM (outbox row -> relay.Relay -> JetStream, msg-id dedup, at-least-
// once) is the same one Publisher already uses — reused by construction,
// since WorkflowTaskPublisher implements the identical relay.Publisher
// interface.
package jetstream

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// WorkflowTaskStreamName is the durable stream backing workflow task
// dispatch — distinct from StreamName (the domain event bus).
const WorkflowTaskStreamName = "AIRUNTIME_WORKFLOW_TASKS"

// workflowTaskDedupWindow mirrors Publisher's dedupWindow reasoning exactly:
// must comfortably exceed the relay's publish->mark->restart gap.
const workflowTaskDedupWindow = 2 * time.Minute

// WorkflowTaskSubjectPrefix namespaces task subjects — "wf.v1" rather than
// "ai.v1" ([17 §3.5]'s protocol-version token) precisely so this can never
// be mistaken for, or accidentally matched by, a domain-event subscription
// pattern.
const WorkflowTaskSubjectPrefix = "wf.v1"

// WorkflowTaskSubjectPattern is what the stream subscribes to: every
// tenant's task traffic.
const WorkflowTaskSubjectPattern = WorkflowTaskSubjectPrefix + ".*.task.>"

// WorkflowTaskPublisher publishes relay messages (workflow tasks) to the
// task-dispatch stream. Implements relay.Publisher — the SAME interface
// Publisher implements — so relay.Relay drains workflow_tasks into
// JetStream with zero new orchestration code, only a different Reader
// (WorkflowTaskReader) and a different Publisher (this type).
type WorkflowTaskPublisher struct {
	js jetstream.JetStream
}

// ConnectWorkflowTasks dials NATS at url and ensures the task stream
// exists. Shares nothing with Connect/Publisher's own stream — a caller
// needing both connects twice (or reuses one *nats.Conn via
// NewWorkflowTaskPublisherWithJetStream, mirroring NewWithJetStream).
func ConnectWorkflowTasks(ctx context.Context, url string) (*WorkflowTaskPublisher, func(), error) {
	pub, closeFn, err := Connect(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	wtPub, err := NewWorkflowTaskPublisherWithJetStream(ctx, pub.JetStream())
	if err != nil {
		closeFn()
		return nil, nil, err
	}
	return wtPub, closeFn, nil
}

// NewWorkflowTaskPublisherWithJetStream wraps an existing JetStream
// context (shared with Publisher, or a test's embedded server) after
// ensuring the task stream exists.
func NewWorkflowTaskPublisherWithJetStream(ctx context.Context, js jetstream.JetStream) (*WorkflowTaskPublisher, error) {
	_, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       WorkflowTaskStreamName,
		Subjects:   []string{WorkflowTaskSubjectPattern},
		Storage:    jetstream.FileStorage,
		Duplicates: workflowTaskDedupWindow,
	})
	if err != nil {
		return nil, perr.New(perr.Unavailable, "WORKFLOW_TASK_STREAM_ENSURE_FAILED")
	}
	return &WorkflowTaskPublisher{js: js}, nil
}

// JetStream returns the underlying connection, so a Consumer can be built
// sharing it — mirroring Publisher.JetStream's own reason for existing.
func (p *WorkflowTaskPublisher) JetStream() jetstream.JetStream { return p.js }

// Publish sends one workflow task, setting the JetStream msg-id to the
// task id so a re-published workflow_tasks row (after a relay restart) is
// deduplicated at the stream — the exact same dedup contract Publisher's
// own Publish provides for domain events.
func (p *WorkflowTaskPublisher) Publish(ctx context.Context, m relay.Message) error {
	subject := WorkflowTaskSubjectPrefix + "." + sanitize(m.TenantID) + ".task." + sanitize(m.Correlation)
	if _, err := p.js.Publish(ctx, subject, m.Payload, jetstream.WithMsgID(m.ID)); err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_TASK_PUBLISH_FAILED", perr.I("task_id", m.ID))
	}
	return nil
}

var _ relay.Publisher = (*WorkflowTaskPublisher)(nil)

// workflowTaskMaxDeliver bounds redelivery attempts for a workflow task —
// same value as maxDeliver (the domain-event Consumer's own bound); a
// task exceeding it is terminated rather than redelivered forever
// ([07 §3.10.1] "attempts exhausted... Fail the node").
const workflowTaskMaxDeliver = 5

// WorkflowTaskHandler processes one dispatched workflow task. Returning
// nil acks (the task was picked up successfully — the EXECUTOR's own
// success/failure of the underlying node is recorded separately, in the
// Execution Graph, not by nacking this delivery); returning an error nacks
// for redelivery.
type WorkflowTaskHandler func(ctx context.Context, task relay.TaskPayload, deliveryCount int) error

// WorkflowTaskConsumer picks up dispatched workflow tasks — [07 §3.9.1]'s
// "Q->>W: deliver (lease acquired)". Deliberately simpler than the
// domain-event Consumer: there is exactly one logical consumer group
// (workers pulling from one shared task queue), not per-tenant
// subscriptions with a filter-subject authorization boundary — tenant
// scoping already happened at PUBLISH time (the subject itself carries
// the tenant), and every worker is equally entitled to pick up any
// tenant's ready task, the same "platform-internal, not per-request"
// reasoning RelayReader/WorkflowTaskReader already use.
type WorkflowTaskConsumer struct {
	js jetstream.JetStream
}

// NewWorkflowTaskConsumer wraps an existing JetStream context — typically
// shared with a WorkflowTaskPublisher via its own JetStream() accessor.
func NewWorkflowTaskConsumer(js jetstream.JetStream) *WorkflowTaskConsumer {
	return &WorkflowTaskConsumer{js: js}
}

// Consume registers (or resumes) the ONE durable consumer over the task
// stream and delivers tasks to handler until ctx is cancelled. A malformed
// payload is terminated (a producer defect, matching the domain-event
// Consumer's own "poison message" handling) rather than redelivered
// forever.
func (c *WorkflowTaskConsumer) Consume(ctx context.Context, handler WorkflowTaskHandler) error {
	if handler == nil {
		return perr.New(perr.Invalid, "WORKFLOW_TASK_HANDLER_REQUIRED")
	}
	cons, err := c.js.CreateOrUpdateConsumer(ctx, WorkflowTaskStreamName, jetstream.ConsumerConfig{
		Durable:       "workflow_executor",
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    workflowTaskMaxDeliver,
		FilterSubject: WorkflowTaskSubjectPattern,
	})
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_TASK_CONSUMER_ENSURE_FAILED")
	}

	consumeCtx, err := cons.Consume(func(msg jetstream.Msg) {
		deliveryCount := 1
		if meta, err := msg.Metadata(); err == nil {
			deliveryCount = int(meta.NumDelivered)
		}
		var task relay.TaskPayload
		if err := json.Unmarshal(msg.Data(), &task); err != nil {
			_ = msg.TermWithReason("task payload decode failed")
			return
		}
		if err := handler(ctx, task, deliveryCount); err != nil {
			_ = msg.Nak()
			return
		}
		_ = msg.Ack()
	})
	if err != nil {
		return perr.New(perr.Unavailable, "WORKFLOW_TASK_CONSUME_START_FAILED")
	}
	defer consumeCtx.Stop()

	<-ctx.Done()
	return nil
}
