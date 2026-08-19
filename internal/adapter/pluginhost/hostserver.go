// hostserver.go is the gRPC SERVER side of airuntime.plugin.v1.HostService
// ([05 §3.5.1]) — the inbound path a plugin calls back through. It is the
// transport wrapper over internal/app/pluginhost.Service, translating wire
// requests to the app service's calls and app outcomes back to wire
// responses, exactly the role ConversationServer/RunServer play for
// airuntime.v1 in internal/adapter/grpcapi.
//
// Identity derivation is the one genuinely new piece this file adds, and it
// exists because of a real gap in the frozen wire contract: only
// ResolveCapabilityRequest carries an explicit NarrowedContext field for
// the server to re-validate against ([05 §3.6] "Re-validation on receipt is
// mandatory") — InvokeCapabilityRequest, PublishEventRequest, LogRequest,
// RecordMetricRequest, and GetConfigurationRequest carry none. Every RPC
// here instead resolves the calling instance's ExecutionContext from a
// server-side SessionStore (sessions.go), keyed by the plugin instance
// identity carried in gRPC metadata — the same "verified transport claims,
// never a value the payload asserts" discipline
// internal/adapter/grpcapi.AuthInterceptor applies to external callers,
// with the instance identity itself established by mTLS / service-mesh
// identity injection at the network layer ([05 §3.5]'s enforcement table),
// a deployment concern this file does not implement.
package pluginhost

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	apppluginhost "github.com/airuntime/platform/internal/app/pluginhost"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/plan"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// mdInstanceID is the metadata key carrying the calling plugin instance's
// identity — set by the network layer (mTLS client identity / service-mesh
// header injection), read here exactly as AuthInterceptor reads
// airuntime-subject: extracted, never independently verified by this
// package, because verification is upstream's job.
const mdInstanceID = "airuntime-plugin-instance-id"

// HostServer implements airuntimepluginv1.HostServiceServer, delegating to
// the application service.
type HostServer struct {
	airuntimepluginv1.UnimplementedHostServiceServer
	svc      *apppluginhost.Service
	sessions SessionStore
	obs      obs.Facilities
}

// NewHostServer wires the adapter to its application service and session
// store.
func NewHostServer(svc *apppluginhost.Service, sessions SessionStore, o obs.Facilities) (*HostServer, error) {
	if svc == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_SERVER_SERVICE_REQUIRED")
	}
	if sessions == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_SERVER_SESSIONS_REQUIRED")
	}
	return &HostServer{svc: svc, sessions: sessions, obs: o}, nil
}

// Register attaches the service to a gRPC server.
func (s *HostServer) Register(g *grpc.Server) {
	airuntimepluginv1.RegisterHostServiceServer(g, s)
}

// sessionContext resolves the calling instance's current ExecutionContext
// from the SessionStore. Every RPC below calls this FIRST — an instance
// with no active session (never dispatched into, or already returned) gets
// a denial, never a guessed or zero-value context.
func (s *HostServer) sessionContext(ctx context.Context) (*execctx.ExecutionContext, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	var instance capreg.InstanceID
	if v := md.Get(mdInstanceID); len(v) > 0 {
		instance = capreg.InstanceID(v[0])
	}
	if instance == "" {
		return nil, perr.New(perr.Unauthenticated, "PLUGINHOST_NO_INSTANCE_IDENTITY")
	}
	sess, ok := s.sessions.Get(instance)
	if !ok {
		return nil, perr.New(perr.Unauthenticated, "PLUGINHOST_NO_ACTIVE_SESSION")
	}
	return sess.Context, nil
}

// verifyEchoedContext cross-checks ResolveCapabilityRequest's re-supplied
// context against the session's own record — it must AGREE with what the
// host itself established at dispatch time, never merely be present. A
// plugin that echoes back a different tenant or principal than the one it
// was actually dispatched under is attempting exactly the escalation
// [04 I8] exists to prevent.
func verifyEchoedContext(sessionEC *execctx.ExecutionContext, echoed *airuntimepluginv1.NarrowedContext) error {
	if echoed == nil {
		return nil // absent is tolerated; the session context is authoritative regardless
	}
	if echoed.GetTenantId() != sessionEC.Tenant().String() || echoed.GetPrincipalSubject() != sessionEC.Principal().Subject {
		return perr.New(perr.Denied, "PLUGINHOST_CONTEXT_MISMATCH")
	}
	return nil
}

// ResolveCapability implements airuntimepluginv1.HostServiceServer.
//
// This RPC alone re-derives its ExecutionContext from the request's OWN
// context field rather than the session store — [05 §3.5.1] "scoped by the
// original principal" and this message's own doc comment ("re-supplied so
// the host can re-scope resolution by the ORIGINAL principal rather than
// trusting whatever the plugin asserts about itself") describe exactly
// this field's purpose, and it is independently re-validated against the
// session below rather than trusted outright — a plugin cannot widen its
// own scope by editing what it echoes back ([05 §3.6]).
func (s *HostServer) ResolveCapability(ctx context.Context, req *airuntimepluginv1.ResolveCapabilityRequest) (*airuntimepluginv1.ResolveCapabilityResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	if err := verifyEchoedContext(sessEC, req.GetContext()); err != nil {
		return nil, toPluginStatus(err)
	}

	kind, err := kindFromWire(req.GetKind())
	if err != nil {
		return nil, toPluginStatus(err)
	}
	var sideEffect capability.SideEffectClass
	if req.GetRequiredSideEffect() != airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_UNSPECIFIED {
		sideEffect, err = sideEffectFromWire(req.GetRequiredSideEffect())
		if err != nil {
			return nil, toPluginStatus(err)
		}
	}

	requirement, err := plan.NewRequirement(plan.RequirementConfig{
		ID: plan.RequirementID("host-resolve"), Kind: kind,
		SemanticIntent: req.GetSemanticIntent(), Tags: req.GetTags(),
		RequiredSideEffect: sideEffect,
	})
	if err != nil {
		return nil, toPluginStatus(err)
	}

	bindings, err := s.svc.ResolveCapability(ctx, sessEC, apppluginhost.ResolveRequest{Requirement: requirement})
	if err != nil {
		return nil, toPluginStatus(err)
	}

	wire := make([]*airuntimepluginv1.CapabilityBinding, 0, len(bindings))
	for _, b := range bindings {
		wire = append(wire, &airuntimepluginv1.CapabilityBinding{
			CapabilityId: string(b.CapabilityID), CapabilityVersion: b.CapabilityVersion,
			BindingToken: []byte(b.Token),
		})
	}
	return &airuntimepluginv1.ResolveCapabilityResponse{Bindings: wire}, nil
}

// InvokeCapability implements airuntimepluginv1.HostServiceServer.
func (s *HostServer) InvokeCapability(ctx context.Context, req *airuntimepluginv1.InvokeCapabilityRequest) (*airuntimepluginv1.InvokeCapabilityResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	b := req.GetBinding()
	if b == nil {
		return nil, toPluginStatus(perr.New(perr.Invalid, "PLUGINHOST_BINDING_REQUIRED"))
	}

	outcome, err := s.svc.InvokeCapability(ctx, sessEC, apppluginhost.InvokeRequest{
		CapabilityID: capability.ID(b.GetCapabilityId()), CapabilityVersion: b.GetCapabilityVersion(),
		Token: apppluginhost.BindingToken(b.GetBindingToken()), Arguments: req.GetArguments(),
	})
	if err != nil {
		return nil, toPluginStatus(err)
	}
	// A tool-level failure is still a successful RPC — the plugin receives
	// the failure classification as data, never a transport error, mirroring
	// [09 §3.11]'s "never a stack trace" discipline one layer up. This
	// server has no field to carry FailureCategory/RetryMayHelp today (the
	// wire message only has `result`); the plugin sees the failure via the
	// same opaque JSON its own Invoke result payload already carries.
	return &airuntimepluginv1.InvokeCapabilityResponse{Result: outcome.Payload}, nil
}

// PublishEvent implements airuntimepluginv1.HostServiceServer.
func (s *HostServer) PublishEvent(ctx context.Context, req *airuntimepluginv1.PublishEventRequest) (*airuntimepluginv1.PublishEventResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	if err := s.svc.PublishEvent(ctx, sessEC, apppluginhost.PublishEventRequest{
		EventType: req.GetEventType(), Payload: req.GetPayload(),
	}); err != nil {
		return nil, toPluginStatus(err)
	}
	return &airuntimepluginv1.PublishEventResponse{}, nil
}

// Log implements airuntimepluginv1.HostServiceServer.
func (s *HostServer) Log(ctx context.Context, req *airuntimepluginv1.LogRequest) (*airuntimepluginv1.LogResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	fields := make([]obs.Field, 0, len(req.GetFields()))
	for k, v := range req.GetFields() {
		fields = append(fields, obs.F(k, v))
	}
	if err := s.svc.Log(ctx, sessEC, apppluginhost.LogRequest{
		Error: req.GetLevel() == airuntimepluginv1.LogLevel_LOG_LEVEL_ERROR,
		Event: req.GetEvent(), Fields: fields,
	}); err != nil {
		return nil, toPluginStatus(err)
	}
	return &airuntimepluginv1.LogResponse{}, nil
}

// RecordMetric implements airuntimepluginv1.HostServiceServer.
func (s *HostServer) RecordMetric(ctx context.Context, req *airuntimepluginv1.RecordMetricRequest) (*airuntimepluginv1.RecordMetricResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	labels := make([]obs.Field, 0, len(req.GetLabels()))
	for k, v := range req.GetLabels() {
		labels = append(labels, obs.F(k, v))
	}
	if err := s.svc.RecordMetric(ctx, sessEC, apppluginhost.RecordMetricRequest{
		Name: req.GetName(), Value: req.GetValue(), Labels: labels,
	}); err != nil {
		return nil, toPluginStatus(err)
	}
	return &airuntimepluginv1.RecordMetricResponse{}, nil
}

// GetConfiguration implements airuntimepluginv1.HostServiceServer.
func (s *HostServer) GetConfiguration(ctx context.Context, req *airuntimepluginv1.GetConfigurationRequest) (*airuntimepluginv1.GetConfigurationResponse, error) {
	sessEC, err := s.sessionContext(ctx)
	if err != nil {
		return nil, toPluginStatus(err)
	}
	out, err := s.svc.GetConfiguration(ctx, sessEC, req.GetSchemaRef())
	if err != nil {
		return nil, toPluginStatus(err)
	}
	return &airuntimepluginv1.GetConfigurationResponse{Values: out.Values}, nil
}

// toPluginStatus maps a platform error to a bare gRPC status — class only,
// no ErrorDetail, matching classifyTransportError's client-side mirror in
// client.go: airuntime.plugin.v1 must not import airuntime.v1's ErrorDetail
// type ([21 §6.2] classification boundary), so a plugin sees a status code
// and nothing else, never a structured business error.
func toPluginStatus(err error) error {
	e := perr.AsError(err)
	return status.New(codeFromClass(e.Class()), "").Err()
}

// codeFromClass is the server-side inverse of classFromCode (client.go) —
// mapping a platform error class TO a gRPC status code, the same table
// grpcapi.grpcCode uses for the public airuntime.v1 surface, kept local to
// this package rather than shared, since sharing would require this
// package to import airuntime.v1 or grpcapi to import this one — neither
// of which the classification boundary permits.
func codeFromClass(c perr.Class) codes.Code {
	switch c {
	case perr.Invalid:
		return codes.InvalidArgument
	case perr.NotFound:
		return codes.NotFound
	case perr.Conflict:
		return codes.Aborted
	case perr.FailedPrecondition:
		return codes.FailedPrecondition
	case perr.Unauthenticated:
		return codes.Unauthenticated
	case perr.Denied:
		return codes.PermissionDenied
	case perr.ResourceExhausted, perr.Overloaded:
		return codes.ResourceExhausted
	case perr.DeadlineExceeded:
		return codes.DeadlineExceeded
	case perr.Cancelled:
		return codes.Canceled
	case perr.Unavailable:
		return codes.Unavailable
	case perr.Unimplemented:
		return codes.Unimplemented
	default:
		return codes.Internal
	}
}
