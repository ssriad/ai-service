package grpcapi

import (
	"context"

	"google.golang.org/grpc"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	"github.com/airuntime/platform/internal/app/ports"
	domain "github.com/airuntime/platform/internal/domain/conversation"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ConversationServer implements the generated ConversationServiceServer
// ([20 §3]), delegating to the application service. It builds the
// ExecutionContext, invokes the use case, and projects the outcome to the wire
// contract — no orchestration logic here.
type ConversationServer struct {
	airuntimev1.UnimplementedConversationServiceServer
	svc           *appconv.Service
	platformAudit ports.PlatformAuditWriter
	obs           obs.Facilities
}

// NewConversationServer wires the adapter to its application service.
// platformAudit records the [23 §3.8] auth-decision denial contextFrom can
// itself produce (no tenant claim resolved at all — [A5 §4.8b], [ADR-0043]).
func NewConversationServer(svc *appconv.Service, platformAudit ports.PlatformAuditWriter, o obs.Facilities) *ConversationServer {
	return &ConversationServer{svc: svc, platformAudit: platformAudit, obs: o}
}

// Register attaches the service to a gRPC server.
func (s *ConversationServer) Register(g *grpc.Server) {
	airuntimev1.RegisterConversationServiceServer(g, s)
}

// CreateConversation opens a conversation. Per [20 §4.1] this Create RPC
// requires an idempotency_key; that check is enforced centrally by the
// validation interceptor ([20 §10 pos 9], interceptors.go), so by the time the
// handler runs the key is guaranteed present.
func (s *ConversationServer) CreateConversation(ctx context.Context, req *airuntimev1.CreateConversationRequest) (*airuntimev1.CreateConversationResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "CreateConversation")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	conv, err := s.svc.Start(ctx, ec, req.GetSubject())
	if err != nil {
		return nil, toStatus(ec, err)
	}
	return &airuntimev1.CreateConversationResponse{
		ConversationId: conv.ID,
		State:          protoState(conv.State),
	}, nil
}

// GetConversation loads a conversation, tenant-scoped through the context.
func (s *ConversationServer) GetConversation(ctx context.Context, req *airuntimev1.GetConversationRequest) (*airuntimev1.GetConversationResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "GetConversation")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	conv, err := s.svc.Get(ctx, ec, req.GetConversationId())
	if err != nil {
		return nil, toStatus(ec, err)
	}
	return &airuntimev1.GetConversationResponse{
		ConversationId: conv.ID,
		Subject:        conv.Subject,
		State:          protoState(conv.State),
		TurnCount:      int32(conv.TurnCount),
	}, nil
}

// protoState maps the domain lifecycle to the wire enum. The server never emits
// UNSPECIFIED.
func protoState(s domain.State) airuntimev1.ConversationState {
	switch s {
	case domain.StateActive:
		return airuntimev1.ConversationState_CONVERSATION_STATE_ACTIVE
	case domain.StateClosed:
		return airuntimev1.ConversationState_CONVERSATION_STATE_CLOSED
	default:
		return airuntimev1.ConversationState_CONVERSATION_STATE_UNSPECIFIED
	}
}
