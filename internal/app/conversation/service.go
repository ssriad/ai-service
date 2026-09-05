// Package conversation is the application service for the Conversation
// aggregate (L2, [03 §3.1]). It orchestrates the domain, the outbound ports,
// and observability. No transport types, no SQL, no vendor SDKs cross this
// boundary.
//
// Every method's second parameter is *execctx.ExecutionContext ([ADR-0000 P18],
// enforced by the execctxsig analyzer).
package conversation

import (
	"context"
	"encoding/json"

	"github.com/airuntime/platform/internal/app/ports"
	domain "github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/domain/execution"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeStartConversation is the authorization scope required to open a
// conversation ([18 §3.4]). The service checks it; it does not define policy.
const ScopeStartConversation = "conversation.start"

// eventProducer names this component for every event's Producer field
// ([17 §3.4] "component and version that emitted it") — component only, no
// build version yet available to app-layer code.
const eventProducer = "conversation.Service"

// Service coordinates conversation use cases over the outbound ports.
type Service struct {
	uow ports.UnitOfWork
	obs obs.Facilities
}

// New constructs the service (constructors are exempt from the ec-signature
// rule, [ADR-0012 §6]).
func New(uow ports.UnitOfWork, o obs.Facilities) *Service {
	return &Service{uow: uow, obs: o}
}

// Start opens a conversation and, in one transaction, records the run's
// Execution Graph — a StageTransition node then a terminal Outcome node, both
// replay-relevant — alongside the conversation row and the creation event. The
// conversation is the durable timeline (the workflow instance); each Start is a
// run against it. State, graph, and event commit atomically ([ADR-0021],
// [ADR-0032]).
func (s *Service) Start(ctx context.Context, ec *execctx.ExecutionContext, subject string) (*domain.Conversation, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "conversation.Start")
	defer span.End()

	if !ec.Principal().HasScope(ScopeStartConversation) {
		s.obs.Log.Error(ctx, ec, "conversation.start.denied")
		return nil, perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeStartConversation))
	}

	conv, err := domain.New(ids.New("conv"), ec.Tenant(), subject)
	if err != nil {
		return nil, perr.New(perr.Invalid, "CONVERSATION_INVALID")
	}
	runID := ids.New("run")

	err = s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		if err := tx.Runs().OpenInstance(ctx, ec, conv.ID); err != nil {
			return err
		}
		if err := tx.Runs().OpenRun(ctx, ec, ports.RunRecord{
			ID:                 runID,
			WorkflowInstanceID: conv.ID,
			CorrelationID:      ec.Correlation(),
			Mode:               "chat",
		}); err != nil {
			return err
		}
		if err := tx.Conversations().Save(ctx, ec, conv); err != nil {
			return err
		}
		if _, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID:              runID,
			WorkflowInstanceID: conv.ID,
			Type:               execution.NodeStageTransition,
			Stage:              "conversation.start",
			ReplayRelevant:     true,
		}); err != nil {
			return err
		}
		outcome, err := json.Marshal(execution.OutcomePayload{Success: true, Reason: "started"})
		if err != nil {
			return perr.New(perr.Internal, "OUTCOME_ENCODE_FAILED")
		}
		outcomeNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID:              runID,
			WorkflowInstanceID: conv.ID,
			Type:               execution.NodeOutcome,
			Stage:              "conversation.start",
			ReplayRelevant:     true,
			Payload:            outcome,
		})
		if err != nil {
			return err
		}
		return tx.Events().Enqueue(ctx, ec, ports.Event{
			ID:            ids.New("evt"),
			Type:          "conversation.started",
			SchemaVersion: 1,
			TenantID:      ec.Tenant().String(),
			RunID:         runID,
			Correlation:   ec.Correlation(),
			OccurredAt:    ec.Clock().Now(),
			Producer:      eventProducer,
			TraceContext:  span.TraceContext(),
			GraphNodeID:   outcomeNode.ID,
			Payload:       []byte(conv.ID),
		})
	})
	if err != nil {
		s.obs.Log.Error(ctx, ec, "conversation.start.failed", obs.F("err", perr.AsError(err).Code()))
		return nil, err
	}

	span.SetAttr("conversation_id", conv.ID)
	span.SetAttr("run_id", runID)
	s.obs.Log.Info(ctx, ec, "conversation.started", obs.F("conversation_id", conv.ID))
	s.obs.Meter.Count("conversation_started_total")
	return conv, nil
}

// Get loads a conversation, tenant-scoped through the ExecutionContext.
func (s *Service) Get(ctx context.Context, ec *execctx.ExecutionContext, id string) (*domain.Conversation, error) {
	var conv *domain.Conversation
	err := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		got, err := tx.Conversations().Get(ctx, ec, id)
		if err != nil {
			return err
		}
		conv = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return conv, nil
}
