package grpcapi

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	appaudit "github.com/airuntime/platform/internal/app/audit"
	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/obs"
)

// AuditServer implements the generated AuditServiceServer ([20 §3], [23
// §3.8]). Pure transport: builds the ExecutionContext, invokes the use
// case, maps the domain page onto the wire.
type AuditServer struct {
	airuntimev1.UnimplementedAuditServiceServer
	svc           *appaudit.Service
	platformAudit ports.PlatformAuditWriter
	obs           obs.Facilities
}

// NewAuditServer wires the adapter to its application service. svc may be
// nil — ListAuditRecords is then Unimplemented, matching how RunServer
// leaves StartRun Unimplemented when its own service is nil.
func NewAuditServer(svc *appaudit.Service, platformAudit ports.PlatformAuditWriter, o obs.Facilities) *AuditServer {
	return &AuditServer{svc: svc, platformAudit: platformAudit, obs: o}
}

// Register attaches the service to a gRPC server.
func (s *AuditServer) Register(g *grpc.Server) {
	airuntimev1.RegisterAuditServiceServer(g, s)
}

// ListAuditRecords returns one page of the caller's tenant's audit trail.
func (s *AuditServer) ListAuditRecords(ctx context.Context, req *airuntimev1.ListAuditRecordsRequest) (*airuntimev1.ListAuditRecordsResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "ListAuditRecords")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	if s.svc == nil {
		return nil, toStatus(ec, perr.New(perr.Unimplemented, "LIST_AUDIT_RECORDS_NOT_CONFIGURED"))
	}

	page, err := s.svc.List(ctx, ec, ports.AuditQuery{
		EventType: fromWireEventType(req.GetEventType()),
		PageSize:  int(req.GetPageSize()),
		PageToken: req.GetPageToken(),
	})
	if err != nil {
		return nil, toStatus(ec, err)
	}

	records := make([]*airuntimev1.AuditRecord, 0, len(page.Records))
	for _, r := range page.Records {
		records = append(records, toWireAuditRecord(r))
	}
	return &airuntimev1.ListAuditRecordsResponse{Records: records, NextPageToken: page.NextPageToken}, nil
}

func toWireAuditRecord(r auditdom.Record) *airuntimev1.AuditRecord {
	return &airuntimev1.AuditRecord{
		Id:              r.ID,
		EventType:       toWireEventType(r.EventType),
		ActorSubject:    r.Actor.Subject,
		ActorAssertedBy: r.Actor.AssertedBy,
		Decision:        toWireDecision(r.Decision),
		Resource:        r.Resource,
		Detail:          r.Detail,
		RunId:           r.RunID,
		CorrelationId:   r.CorrelationID,
		TraceId:         r.TraceID,
		OccurredAt:      timestamppb.New(r.OccurredAt),
	}
}

func fromWireEventType(t airuntimev1.AuditEventType) auditdom.EventType {
	switch t {
	case airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_AUTH_DECISION:
		return auditdom.EventAuthDecision
	case airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_CAPABILITY_RESOLUTION:
		return auditdom.EventCapabilityResolution
	case airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_INVOCATION:
		return auditdom.EventInvocation
	case airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_PLUGIN_ADMISSION:
		return auditdom.EventPluginAdmission
	case airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_AUDIT_ACCESS:
		return auditdom.EventAuditAccess
	default:
		return ""
	}
}

func toWireEventType(t auditdom.EventType) airuntimev1.AuditEventType {
	switch t {
	case auditdom.EventAuthDecision:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_AUTH_DECISION
	case auditdom.EventCapabilityResolution:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_CAPABILITY_RESOLUTION
	case auditdom.EventInvocation:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_INVOCATION
	case auditdom.EventPluginAdmission:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_PLUGIN_ADMISSION
	case auditdom.EventAuditAccess:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_AUDIT_ACCESS
	default:
		return airuntimev1.AuditEventType_AUDIT_EVENT_TYPE_UNSPECIFIED
	}
}

func toWireDecision(d auditdom.Decision) airuntimev1.AuditDecision {
	switch d {
	case auditdom.Allow:
		return airuntimev1.AuditDecision_AUDIT_DECISION_ALLOW
	case auditdom.Deny:
		return airuntimev1.AuditDecision_AUDIT_DECISION_DENY
	default:
		return airuntimev1.AuditDecision_AUDIT_DECISION_UNSPECIFIED
	}
}
