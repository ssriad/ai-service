// Package eventconsumer is the application service backing EventService
// ([20 §3.2], [17 Q2]) — the ONLY sanctioned way anything outside the
// runtime touches the event bus ("the bus stays internal. Consumers
// subscribe through EventService.Subscribe"). It bridges one gRPC
// subscription to a durable ports.EventConsumer registration, so a caller's
// resumable cursor survives a reconnect: the durable consumer identity is
// derived from tenant + principal, not invented per call.
//
// No transport types, no broker client, no subject grammar cross this
// boundary ([17 §3.14]).
package eventconsumer

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeSubscribe is the authorization scope required to subscribe to
// platform events ([18 §3.4]).
const ScopeSubscribe = "event.subscribe"

// SubscribeRequest is one EventService.Subscribe call's input.
type SubscribeRequest struct {
	EventTypes   []string
	FromSequence int64
}

// Service serves event subscriptions over the EventConsumer port.
type Service struct {
	consumer ports.EventConsumer
	obs      obs.Facilities
}

// New constructs the service (constructors are exempt from the ec-signature
// rule, [ADR-0012 §6]).
func New(consumer ports.EventConsumer, o obs.Facilities) (*Service, error) {
	if consumer == nil {
		return nil, perr.New(perr.Invalid, "EVENTCONSUMER_PORT_REQUIRED")
	}
	return &Service{consumer: consumer, obs: o}, nil
}

// Subscribe streams platform events to the caller's tenant via send, until
// ctx is cancelled ([20 §3.2] "Delivery: at-least-once, with a resumable
// cursor"). The durable consumer identity is tenant + principal subject —
// the SAME caller reconnecting resumes the SAME position; a different
// caller never shares another's cursor. send is the transport sink; the
// service stays transport-agnostic, matching appstream.Service.Stream's
// own shape.
func (s *Service) Subscribe(ctx context.Context, ec *execctx.ExecutionContext, req SubscribeRequest, send func(ports.Delivery) error) error {
	ctx, span := s.obs.Trace.Start(ctx, ec, "eventconsumer.Subscribe")
	defer span.End()

	if !ec.Principal().HasScope(ScopeSubscribe) {
		s.obs.Log.Error(ctx, ec, "eventconsumer.subscribe.denied")
		return perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeSubscribe))
	}

	spec := ports.ConsumerSpec{
		Name:       consumerName(ec),
		EventTypes: req.EventTypes,
		TenantID:   ec.Tenant().String(),
		// A gRPC-subscribed consumer's handling is "deliver over the
		// wire" — safely repeatable: redelivering an already-sent event
		// after a reconnect is exactly what the resumable cursor is FOR
		// ([20 §3.2] "at-least-once, with a resumable cursor").
		ReplaySafe: true,
		// Only seeds this consumer's position the FIRST time this
		// tenant+principal subscribes; ignored thereafter — the server's
		// own tracked position is authoritative on reconnect
		// (ports.ConsumerSpec.FromSequence's own doc comment).
		FromSequence: req.FromSequence,
	}

	var sendErr error
	handlerErr := s.consumer.Subscribe(ctx, execctx.System(execctx.Config{Correlation: ec.Correlation()}), spec, func(hctx context.Context, d ports.Delivery) error {
		if err := send(d); err != nil {
			sendErr = err
			return err // nack: the transport failed, not the handling — do not lose the event
		}
		s.obs.Meter.Count("eventconsumer_delivered_total")
		return nil
	})
	if sendErr != nil {
		return sendErr
	}
	return handlerErr
}

func consumerName(ec *execctx.ExecutionContext) string {
	return "sub_" + ec.Tenant().String() + "_" + ec.Principal().Subject
}
