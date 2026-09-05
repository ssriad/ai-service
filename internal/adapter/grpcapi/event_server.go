package grpcapi

import (
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	appeventconsumer "github.com/airuntime/platform/internal/app/eventconsumer"
	"github.com/airuntime/platform/internal/app/ports"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/obs"
)

// EventServer implements the generated EventServiceServer ([20 §3.2]) — the
// ONLY sanctioned way anything outside the runtime touches the event bus.
// Pure transport: builds the ExecutionContext, invokes the use case, maps
// each delivery onto the wire.
type EventServer struct {
	airuntimev1.UnimplementedEventServiceServer
	svc           *appeventconsumer.Service
	platformAudit ports.PlatformAuditWriter
	obs           obs.Facilities
}

// NewEventServer wires the adapter to its application service. svc may be
// nil — Subscribe is then Unimplemented, matching how RunServer leaves
// StartRun Unimplemented when its own service is nil.
func NewEventServer(svc *appeventconsumer.Service, platformAudit ports.PlatformAuditWriter, o obs.Facilities) *EventServer {
	return &EventServer{svc: svc, platformAudit: platformAudit, obs: o}
}

// Register attaches the service to a gRPC server.
func (s *EventServer) Register(g *grpc.Server) {
	airuntimev1.RegisterEventServiceServer(g, s)
}

// Subscribe server-streams the caller's tenant's platform events.
func (s *EventServer) Subscribe(req *airuntimev1.SubscribeRequest, srv grpc.ServerStreamingServer[airuntimev1.SubscribeResponse]) error {
	ctx := srv.Context()
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "Subscribe")
	if err != nil {
		return toStatus(nil, err)
	}
	if s.svc == nil {
		return toStatus(ec, perr.New(perr.Unimplemented, "SUBSCRIBE_NOT_CONFIGURED"))
	}

	err = s.svc.Subscribe(ctx, ec, appeventconsumer.SubscribeRequest{
		EventTypes:   req.GetEventTypes(),
		FromSequence: req.GetFromSequence(),
	}, func(d ports.Delivery) error {
		return srv.Send(&airuntimev1.SubscribeResponse{Event: toWireEventEnvelope(d)})
	})
	if err != nil {
		return toStatus(ec, err)
	}
	return nil
}

func toWireEventEnvelope(d ports.Delivery) *airuntimev1.EventEnvelope {
	e := d.Event
	return &airuntimev1.EventEnvelope{
		EventId:       e.ID,
		EventType:     e.Type,
		SchemaVersion: int32(e.SchemaVersion),
		RunId:         e.RunID,
		CorrelationId: e.Correlation,
		CausationId:   e.CausationID,
		OccurredAt:    timestamppb.New(e.OccurredAt),
		Producer:      e.Producer,
		TraceContext:  e.TraceContext,
		GraphNodeId:   e.GraphNodeID,
		Payload:       e.Payload,
		Sequence:      d.StreamSequence,
	}
}
