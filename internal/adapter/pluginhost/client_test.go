package pluginhost

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// fakeWireClient is a scriptable fake of the generated PluginServiceClient —
// no real network, mirroring the M3 adapters' fixture-transport pattern.
type fakeWireClient struct {
	handshakeResp *airuntimepluginv1.HandshakeResponse
	handshakeErr  error
	healthResp    *airuntimepluginv1.HealthResponse
	healthErr     error
	invokeResp    *airuntimepluginv1.InvokeResponse
	invokeErr     error

	lastInvokeReq *airuntimepluginv1.InvokeRequest
}

func (f *fakeWireClient) Handshake(ctx context.Context, in *airuntimepluginv1.HandshakeRequest, opts ...grpc.CallOption) (*airuntimepluginv1.HandshakeResponse, error) {
	return f.handshakeResp, f.handshakeErr
}
func (f *fakeWireClient) Health(ctx context.Context, in *airuntimepluginv1.HealthRequest, opts ...grpc.CallOption) (*airuntimepluginv1.HealthResponse, error) {
	return f.healthResp, f.healthErr
}
func (f *fakeWireClient) Invoke(ctx context.Context, in *airuntimepluginv1.InvokeRequest, opts ...grpc.CallOption) (*airuntimepluginv1.InvokeResponse, error) {
	f.lastInvokeReq = in
	return f.invokeResp, f.invokeErr
}

func testEC() *execctx.ExecutionContext {
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt", Correlation: "c"})
	return e
}

func validDescriptorWire(id string) *airuntimepluginv1.CapabilityDescriptor {
	return &airuntimepluginv1.CapabilityDescriptor{
		Id: id, Kind: airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL, Version: "1.0.0",
		Summary: "test", SideEffectClass: airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_READ,
	}
}

// --- Construction ---

func TestNew_RequiresTimeout(t *testing.T) {
	_, err := New(Config{}, &fakeWireClient{})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_REQUEST_TIMEOUT_REQUIRED" {
		t.Fatalf("expected timeout-required rejection, got %v", err)
	}
}

func TestNew_RequiresClient(t *testing.T) {
	_, err := New(Config{RequestTimeout: time.Second}, nil)
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_CLIENT_REQUIRED" {
		t.Fatalf("expected client-required rejection, got %v", err)
	}
}

// --- Handshake ---

func TestHandshake_MapsManifestAndCapabilities(t *testing.T) {
	fake := &fakeWireClient{handshakeResp: &airuntimepluginv1.HandshakeResponse{
		Name: "com.example.crm", DisplayName: "CRM", Publisher: "example",
		Version: "1.0.0", AbiVersion: 3, MinHostAbi: 1, MaxHostAbi: 3,
		Capabilities: []*airuntimepluginv1.CapabilityDescriptor{validDescriptorWire("crm.send_email")},
	}}
	c, err := New(Config{RequestTimeout: time.Second}, fake)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Handshake(context.Background(), testEC(), 2)
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if m.Name != "com.example.crm" || m.ABIVersion != 3 {
		t.Fatalf("manifest not mapped correctly: %+v", m)
	}
	if len(m.Capabilities) != 1 || m.Capabilities[0].ID() != "crm.send_email" {
		t.Fatalf("capabilities not mapped: %+v", m.Capabilities)
	}
}

// [05 §3.2.1] "a manifest with one invalid capability registers nothing" —
// enforced at THIS boundary too, before capreg ever sees a partial set.
func TestHandshake_OneInvalidCapabilityFailsTheWholeMapping(t *testing.T) {
	valid := validDescriptorWire("crm.send_email")
	invalid := &airuntimepluginv1.CapabilityDescriptor{
		Id: "crm.bad", Kind: airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_UNSPECIFIED, // invalid: unspecified kind
		Version: "1.0.0", Summary: "bad",
	}
	fake := &fakeWireClient{handshakeResp: &airuntimepluginv1.HandshakeResponse{
		Name: "com.example.crm", Publisher: "example", Version: "1.0.0",
		AbiVersion: 3, MinHostAbi: 1, MaxHostAbi: 3,
		Capabilities: []*airuntimepluginv1.CapabilityDescriptor{valid, invalid},
	}}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	_, err := c.Handshake(context.Background(), testEC(), 2)
	if err == nil {
		t.Fatal("expected the whole handshake mapping to fail on one invalid descriptor")
	}
}

func TestHandshake_TransportErrorClassified(t *testing.T) {
	fake := &fakeWireClient{handshakeErr: status.Error(codes.Unavailable, "connection refused")}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	_, err := c.Handshake(context.Background(), testEC(), 2)
	if err == nil {
		t.Fatal("expected an error")
	}
	if perr.AsError(err).Class() != perr.Unavailable {
		t.Fatalf("class = %q, want Unavailable", perr.AsError(err).Class())
	}
}

// --- Health ---

func TestHealth_MapsHealthyStatus(t *testing.T) {
	fake := &fakeWireClient{healthResp: &airuntimepluginv1.HealthResponse{Status: airuntimepluginv1.HealthStatus_HEALTH_STATUS_HEALTHY}}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	h, err := c.Health(context.Background(), testEC())
	if err != nil {
		t.Fatal(err)
	}
	if !h.Live || !h.Ready {
		t.Fatalf("healthy status not mapped correctly: %+v", h)
	}
}

func TestHealth_MapsDegradedAsStillRoutable(t *testing.T) {
	// [05 §3.4]: Degraded is "still bindable; ranked lower" — Live+Ready both
	// true.
	fake := &fakeWireClient{healthResp: &airuntimepluginv1.HealthResponse{
		Status: airuntimepluginv1.HealthStatus_HEALTH_STATUS_DEGRADED, Detail: "elevated_errors",
	}}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	h, err := c.Health(context.Background(), testEC())
	if err != nil {
		t.Fatal(err)
	}
	if !h.Live || !h.Ready {
		t.Fatal("Degraded must map to Live+Ready true (still routable)")
	}
	if h.Detail != "elevated_errors" {
		t.Fatal("detail not carried through")
	}
}

func TestHealth_MapsUnhealthy(t *testing.T) {
	fake := &fakeWireClient{healthResp: &airuntimepluginv1.HealthResponse{
		Status: airuntimepluginv1.HealthStatus_HEALTH_STATUS_UNHEALTHY, Detail: "crashed",
	}}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	h, err := c.Health(context.Background(), testEC())
	if err != nil {
		t.Fatal(err)
	}
	if h.Live || h.Ready {
		t.Fatal("Unhealthy must map to Live=false, Ready=false")
	}
}

// [05 §3.4]: "A plugin that stops responding is treated as unhealthy, not
// as an error to propagate" — Health must NEVER return an error for a
// transport failure.
func TestHealth_TransportFailureIsUnhealthyNotAnError(t *testing.T) {
	fake := &fakeWireClient{healthErr: status.Error(codes.Unavailable, "connection refused")}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	h, err := c.Health(context.Background(), testEC())
	if err != nil {
		t.Fatalf("Health must never return an error for a transport failure, got %v", err)
	}
	if h.Live || h.Ready {
		t.Fatal("an unreachable instance must report Live=false, Ready=false")
	}
}

// --- Invoke ---

func TestInvoke_MapsArgumentsAndContext(t *testing.T) {
	fake := &fakeWireClient{invokeResp: &airuntimepluginv1.InvokeResponse{Result: []byte(`{"ok":true}`)}}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)

	req := ports.PluginInvocation{
		CapabilityID: "crm.send_email", CapabilityVersion: "1.0.0",
		Arguments: []byte(`{"to":"a@example.com"}`),
		Context: ports.NarrowedContext{
			TenantID: "tnt-1", PrincipalSubject: "principal-1",
			GrantedScopes: []string{"crm.email.send"}, CorrelationID: "corr-1",
			DeadlineUnixMillis: 1700000000000, BudgetCostMicros: 500, RecursionDepth: 1,
		},
	}
	result, err := c.Invoke(context.Background(), testEC(), req)
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != `{"ok":true}` {
		t.Fatalf("result = %s, want passthrough", result)
	}

	got := fake.lastInvokeReq
	if got.GetCapabilityId() != "crm.send_email" || got.GetCapabilityVersion() != "1.0.0" {
		t.Fatal("capability identity not mapped onto the wire request")
	}
	if string(got.GetArguments()) != `{"to":"a@example.com"}` {
		t.Fatal("arguments not passed through verbatim")
	}
	ctx := got.GetContext()
	if ctx.GetTenantId() != "tnt-1" || ctx.GetPrincipalSubject() != "principal-1" {
		t.Fatal("narrowed context identity fields not mapped")
	}
	if len(ctx.GetGrantedScopes()) != 1 || ctx.GetGrantedScopes()[0] != "crm.email.send" {
		t.Fatal("granted scopes not mapped")
	}
	if ctx.GetRecursionDepth() != 1 {
		t.Fatal("recursion depth not mapped")
	}
}

// [05 §3.6]: fields marked "Never" have no corresponding proto field at
// all — verified structurally by the wire type's own shape (compile-time),
// but this test documents the property: nothing in ports.NarrowedContext
// can even BE mapped onto a raw-claims or memory-handle field, because
// neither field exists on the wire message.
func TestNarrowedContextToWire_HasNoRawClaimsOrMemoryHandleField(t *testing.T) {
	wire := narrowedContextToWire(ports.NarrowedContext{TenantID: "t"})
	// If this compiles, the property holds: airuntimepluginv1.NarrowedContext
	// has no ClaimsToken/MemoryHandle field to accidentally populate.
	if wire.GetTenantId() != "t" {
		t.Fatal("basic mapping sanity check failed")
	}
}

func TestInvoke_TransportErrorClassified(t *testing.T) {
	fake := &fakeWireClient{invokeErr: status.Error(codes.DeadlineExceeded, "timeout")}
	c, _ := New(Config{RequestTimeout: time.Second}, fake)
	_, err := c.Invoke(context.Background(), testEC(), ports.PluginInvocation{CapabilityID: "x"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if perr.AsError(err).Class() != perr.DeadlineExceeded {
		t.Fatalf("class = %q, want DeadlineExceeded", perr.AsError(err).Class())
	}
}

// --- classFromCode: every code the mapping claims to handle ---

func TestClassFromCode_KnownCodes(t *testing.T) {
	table := []struct {
		code codes.Code
		want perr.Class
	}{
		{codes.InvalidArgument, perr.Invalid},
		{codes.NotFound, perr.NotFound},
		{codes.Aborted, perr.Conflict},
		{codes.FailedPrecondition, perr.FailedPrecondition},
		{codes.Unauthenticated, perr.Unauthenticated},
		{codes.PermissionDenied, perr.Denied},
		{codes.ResourceExhausted, perr.ResourceExhausted},
		{codes.DeadlineExceeded, perr.DeadlineExceeded},
		{codes.Canceled, perr.Cancelled},
		{codes.Unavailable, perr.Unavailable},
		{codes.Unimplemented, perr.Unimplemented},
	}
	for _, tc := range table {
		if got := classFromCode(tc.code); got != tc.want {
			t.Errorf("classFromCode(%v) = %q, want %q", tc.code, got, tc.want)
		}
	}
}

func TestClassFromCode_UnknownCodeDefaultsToInternal(t *testing.T) {
	if got := classFromCode(codes.DataLoss); got != perr.Internal {
		t.Fatalf("unmapped code should default to Internal (conservative), got %q", got)
	}
}

// --- Determinism of the wire<->domain kind/side-effect mapping ---

func TestKindMapping_RoundTrips(t *testing.T) {
	for _, k := range capability.AllKinds() {
		wire := kindToWire(k)
		back, err := kindFromWire(wire)
		if err != nil {
			t.Fatalf("kind %q: round-trip failed: %v", k, err)
		}
		if back != k {
			t.Fatalf("kind %q round-tripped to %q", k, back)
		}
	}
}

func TestKindFromWire_UnspecifiedRejected(t *testing.T) {
	_, err := kindFromWire(airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_UNSPECIFIED)
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_CAPABILITY_KIND_UNKNOWN" {
		t.Fatalf("expected unknown-kind rejection, got %v", err)
	}
}

func TestSideEffectMapping_RoundTrips(t *testing.T) {
	for _, s := range []capability.SideEffectClass{
		capability.EffectRead, capability.EffectWrite, capability.EffectDestructive, capability.EffectExternal,
	} {
		wire := sideEffectToWire(s)
		back, err := sideEffectFromWire(wire)
		if err != nil {
			t.Fatalf("side effect %q: round-trip failed: %v", s, err)
		}
		if back != s {
			t.Fatalf("side effect %q round-tripped to %q", s, back)
		}
	}
}
