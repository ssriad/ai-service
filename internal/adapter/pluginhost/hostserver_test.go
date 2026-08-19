package pluginhost

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	appconfig "github.com/airuntime/platform/internal/app/config"
	apppluginhost "github.com/airuntime/platform/internal/app/pluginhost"
	appports "github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	domcfg "github.com/airuntime/platform/internal/domain/config"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- local fakes for the app-layer ports HostServer's Service depends on ---

type hsFakeRegistry struct{ snap capreg.Registry }

func (f hsFakeRegistry) Snapshot() capreg.Registry { return f.snap }

type hsFakeBindings struct{ issued []capability.ID }

func (f *hsFakeBindings) Issue(token apppluginhost.BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) {
	f.issued = append(f.issued, capabilityID)
}
func (f *hsFakeBindings) Validate(token apppluginhost.BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) bool {
	return true
}

type hsFakeInvoker struct {
	result apppluginhost.InvokeResult
	err    error
}

func (f *hsFakeInvoker) Invoke(ctx context.Context, ec *execctx.ExecutionContext, capabilityID capability.ID, arguments []byte) (apppluginhost.InvokeResult, error) {
	return f.result, f.err
}

type hsFakeEvents struct {
	calls []string
	err   error
}

func (f *hsFakeEvents) Publish(ctx context.Context, ec *execctx.ExecutionContext, eventType string, payload []byte) error {
	f.calls = append(f.calls, eventType)
	return f.err
}

type hsFakeConfigs struct {
	snap appconfig.Snapshot
	err  error
}

func (f *hsFakeConfigs) Resolve(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) (appconfig.Snapshot, error) {
	return f.snap, f.err
}

func newTestHostServer(t *testing.T) (*HostServer, *InMemorySessions) {
	t.Helper()
	reg, err := capreg.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	svc, err := apppluginhost.New(
		hsFakeRegistry{reg}, &hsFakeBindings{}, &hsFakeInvoker{result: apppluginhost.InvokeResult{Payload: []byte(`{"ok":true}`)}},
		&hsFakeEvents{}, &hsFakeConfigs{snap: appconfig.Snapshot{Config: appports.TenantConfig{Behaviors: map[string]string{"k": "v"}}}},
		func() apppluginhost.BindingToken { n++; return apppluginhost.BindingToken("tok") }, obs.NewNoop(),
	)
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewInMemorySessions()
	server, err := NewHostServer(svc, sessions, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}
	return server, sessions
}

func withInstanceMetadata(instance string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(mdInstanceID, instance))
}

func statusCode(err error) codes.Code {
	st, _ := status.FromError(err)
	return st.Code()
}

// --- construction ---

func TestNewHostServer_RequiresEveryDependency(t *testing.T) {
	svc, _ := apppluginhost.New(
		hsFakeRegistry{}, &hsFakeBindings{}, &hsFakeInvoker{}, &hsFakeEvents{}, &hsFakeConfigs{},
		func() apppluginhost.BindingToken { return "t" }, obs.NewNoop(),
	)
	sessions := NewInMemorySessions()

	if _, err := NewHostServer(nil, sessions, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_SERVER_SERVICE_REQUIRED" {
		t.Fatalf("expected service-required, got %v", err)
	}
	if _, err := NewHostServer(svc, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_SERVER_SESSIONS_REQUIRED" {
		t.Fatalf("expected sessions-required, got %v", err)
	}
}

// --- session resolution: the property every RPC below depends on ---

func TestSessionContext_NoInstanceIdentityIsUnauthenticated(t *testing.T) {
	server, _ := newTestHostServer(t)

	_, err := server.PublishEvent(context.Background(), &airuntimepluginv1.PublishEventRequest{EventType: "x"})
	if statusCode(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated with no instance metadata, got %v", err)
	}
}

func TestSessionContext_UnknownInstanceIsUnauthenticated(t *testing.T) {
	server, _ := newTestHostServer(t)

	ctx := withInstanceMetadata("never-began")
	_, err := server.PublishEvent(ctx, &airuntimepluginv1.PublishEventRequest{EventType: "x"})
	if statusCode(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated for an instance with no active session, got %v", err)
	}
}

// --- ResolveCapability ---

func TestResolveCapability_ValidSessionResolves(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	// No candidates in the registry: a real, typed failure, not a crash —
	// this test's point is that the RPC reaches the app service at all.
	_, err := server.ResolveCapability(withInstanceMetadata("instance-1"), &airuntimepluginv1.ResolveCapabilityRequest{
		Kind: airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL,
	})
	if statusCode(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition (no candidates), got %v", err)
	}
}

func TestResolveCapability_EchoedContextMismatchIsDenied(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: "real-principal"}})
	sessions.Begin("instance-1", ec)

	_, err := server.ResolveCapability(withInstanceMetadata("instance-1"), &airuntimepluginv1.ResolveCapabilityRequest{
		Kind: airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL,
		Context: &airuntimepluginv1.NarrowedContext{
			TenantId: "tnt", PrincipalSubject: "spoofed-principal",
		},
	})
	if statusCode(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for a context that disagrees with the session, got %v", err)
	}
}

func TestResolveCapability_AbsentEchoedContextIsTolerated(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	// No Context field set at all — must fall through to the session's own
	// context rather than being rejected as a mismatch.
	_, err := server.ResolveCapability(withInstanceMetadata("instance-1"), &airuntimepluginv1.ResolveCapabilityRequest{
		Kind: airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL,
	})
	if statusCode(err) == codes.PermissionDenied {
		t.Fatal("an absent context field must not be treated as a mismatch")
	}
}

// --- InvokeCapability ---

func TestInvokeCapability_RequiresBinding(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	_, err := server.InvokeCapability(withInstanceMetadata("instance-1"), &airuntimepluginv1.InvokeCapabilityRequest{})
	if statusCode(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for a missing binding, got %v", err)
	}
}

func TestInvokeCapability_ValidSessionDispatchesAndMapsResult(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	resp, err := server.InvokeCapability(withInstanceMetadata("instance-1"), &airuntimepluginv1.InvokeCapabilityRequest{
		Binding:   &airuntimepluginv1.CapabilityBinding{CapabilityId: "crm.send_email", CapabilityVersion: "1.0.0", BindingToken: []byte("tok")},
		Arguments: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("InvokeCapability failed: %v", err)
	}
	if string(resp.GetResult()) != `{"ok":true}` {
		t.Fatalf("result = %s, want passthrough of the invoker's payload", resp.GetResult())
	}
}

// --- PublishEvent / Log / RecordMetric / GetConfiguration ---

func TestPublishEvent_ValidSessionDispatches(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	_, err := server.PublishEvent(withInstanceMetadata("instance-1"), &airuntimepluginv1.PublishEventRequest{
		EventType: "order.created", Payload: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("PublishEvent failed: %v", err)
	}
}

func TestLog_ValidSessionDispatches(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	_, err := server.Log(withInstanceMetadata("instance-1"), &airuntimepluginv1.LogRequest{
		Level: airuntimepluginv1.LogLevel_LOG_LEVEL_ERROR, Event: "plugin.failed", Fields: map[string]string{"k": "v"},
	})
	if err != nil {
		t.Fatalf("Log failed: %v", err)
	}
}

func TestRecordMetric_ValidSessionDispatches(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	_, err := server.RecordMetric(withInstanceMetadata("instance-1"), &airuntimepluginv1.RecordMetricRequest{
		Name: "plugin.latency_ms", Value: 12.5,
	})
	if err != nil {
		t.Fatalf("RecordMetric failed: %v", err)
	}
}

func TestGetConfiguration_ValidSessionReturnsValues(t *testing.T) {
	server, sessions := newTestHostServer(t)
	ec, _ := execctx.Root(execctx.Config{Tenant: "tnt"})
	sessions.Begin("instance-1", ec)

	resp, err := server.GetConfiguration(withInstanceMetadata("instance-1"), &airuntimepluginv1.GetConfigurationRequest{})
	if err != nil {
		t.Fatalf("GetConfiguration failed: %v", err)
	}
	if len(resp.GetValues()) == 0 {
		t.Fatal("expected non-empty resolved configuration values")
	}
}

// --- error class -> gRPC code mapping ---

func TestCodeFromClass_KnownClasses(t *testing.T) {
	cases := map[perr.Class]codes.Code{
		perr.Invalid: codes.InvalidArgument, perr.NotFound: codes.NotFound,
		perr.Denied: codes.PermissionDenied, perr.Unauthenticated: codes.Unauthenticated,
		perr.FailedPrecondition: codes.FailedPrecondition, perr.Unavailable: codes.Unavailable,
	}
	for class, want := range cases {
		if got := codeFromClass(class); got != want {
			t.Errorf("codeFromClass(%v) = %v, want %v", class, got, want)
		}
	}
}

func TestCodeFromClass_UnknownDefaultsToInternal(t *testing.T) {
	if got := codeFromClass(perr.Class("something-new")); got != codes.Internal {
		t.Fatalf("expected Internal for an unmapped class, got %v", got)
	}
}
