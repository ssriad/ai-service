package pluginhost

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// --- fakes ---

type fakeInstanceConn struct {
	invokeResp []byte
	invokeErr  error
	lastReq    ports.PluginInvocation
	calls      int
}

func (f *fakeInstanceConn) Handshake(ctx context.Context, ec *execctx.ExecutionContext, hostABI int) (ports.PluginManifest, error) {
	return ports.PluginManifest{}, nil
}
func (f *fakeInstanceConn) Health(ctx context.Context, ec *execctx.ExecutionContext) (ports.PluginHealth, error) {
	return ports.PluginHealth{Live: true, Ready: true}, nil
}
func (f *fakeInstanceConn) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req ports.PluginInvocation) ([]byte, error) {
	f.calls++
	f.lastReq = req
	return f.invokeResp, f.invokeErr
}

var _ ports.PluginInstancePort = (*fakeInstanceConn)(nil)

type dispatcherFakeRegistry struct{ snap capreg.Registry }

func (f dispatcherFakeRegistry) Snapshot() capreg.Registry { return f.snap }

// activeVersion builds an Active PluginVersion@1.0.0 exposing one
// capability, pinned to the given instance ID — mirrors the
// activeVersionWithCap helper in the app-layer tests, kept local here
// since it is unexported there.
func activeVersion(t *testing.T, instance capreg.InstanceID, capID capability.ID) capreg.PluginVersion {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := capreg.Manifest{Name: "com.example.test", Publisher: "example", Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1}
	v, err := capreg.NewPluginVersion(m)
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginVerification()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginValidation()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.Register(1, []capability.Descriptor{d})
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.ActivateWithInstance(instance)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func testExecCtx(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{Tenant: "tnt", Principal: shared.Principal{Subject: "p1", Scopes: []string{"s1"}}})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

// --- construction ---

func TestNewPluginDispatcher_RequiresEveryDependency(t *testing.T) {
	dir := NewInstanceDirectory()
	reg := dispatcherFakeRegistry{}
	sessions := NewInMemorySessions()

	if _, err := NewPluginDispatcher(DispatcherConfig{}, dir, reg, sessions); err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_REQUEST_TIMEOUT_REQUIRED" {
		t.Fatalf("expected timeout-required, got %v", err)
	}
	cfg := DispatcherConfig{RequestTimeout: 1}
	if _, err := NewPluginDispatcher(cfg, nil, reg, sessions); err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_DIRECTORY_REQUIRED" {
		t.Fatalf("expected directory-required, got %v", err)
	}
	if _, err := NewPluginDispatcher(cfg, dir, nil, sessions); err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := NewPluginDispatcher(cfg, dir, reg, nil); err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_SESSIONS_REQUIRED" {
		t.Fatalf("expected sessions-required, got %v", err)
	}
}

// --- Dispatch (toolexec.Dispatcher) ---

func TestDispatch_UnregisteredToolIsATypedFailure(t *testing.T) {
	dir := NewInstanceDirectory()
	reg, _ := capreg.NewRegistry(nil)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())

	_, err := d.Dispatch(context.Background(), testExecCtx(t), "unknown.tool", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_TOOL_NOT_REGISTERED" {
		t.Fatalf("expected PLUGINDISPATCHER_TOOL_NOT_REGISTERED, got %v", err)
	}
}

func TestDispatch_CapabilityNotRoutableIsATypedFailure(t *testing.T) {
	dir := NewInstanceDirectory()
	reg, _ := capreg.NewRegistry(nil) // no versions at all: nothing is routable
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")

	_, err := d.Dispatch(context.Background(), testExecCtx(t), "plugin.crm.send_email@1.0.0", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE" {
		t.Fatalf("expected PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE, got %v", err)
	}
}

func TestDispatch_InstanceNotConnectedIsATypedFailure(t *testing.T) {
	dir := NewInstanceDirectory() // registry knows the instance; directory has no live connection for it
	v := activeVersion(t, "instance-1", "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")

	_, err := d.Dispatch(context.Background(), testExecCtx(t), "plugin.crm.send_email@1.0.0", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_INSTANCE_NOT_CONNECTED" {
		t.Fatalf("expected PLUGINHOST_INSTANCE_NOT_CONNECTED, got %v", err)
	}
}

func TestDispatch_ValidRegistrationCallsTheConnection(t *testing.T) {
	v := activeVersion(t, "instance-1", "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	dir := NewInstanceDirectory()
	conn := &fakeInstanceConn{invokeResp: []byte(`{"sent":true}`)}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	sessions := NewInMemorySessions()
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, sessions)
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")

	out, err := d.Dispatch(context.Background(), testExecCtx(t), "plugin.crm.send_email@1.0.0", []byte(`{"to":"x"}`))
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if string(out) != `{"sent":true}` {
		t.Fatalf("result = %s, want passthrough", out)
	}
	if conn.calls != 1 {
		t.Fatalf("expected exactly one Invoke call, got %d", conn.calls)
	}
	if conn.lastReq.CapabilityID != "crm.send_email" || conn.lastReq.CapabilityVersion != "1.0.0" {
		t.Fatalf("unexpected invocation target: %+v", conn.lastReq)
	}
	// The session must be torn down once the call returns — a later,
	// unrelated callback from the same instance must find nothing.
	if _, ok := sessions.Get("instance-1"); ok {
		t.Fatal("expected the session to be cleared after the call completes")
	}
}

func TestDispatch_SessionIsActiveDuringTheCall(t *testing.T) {
	v := activeVersion(t, "instance-1", "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	dir := NewInstanceDirectory()
	sessions := NewInMemorySessions()
	var sawSession bool
	conn := &recordingConn{during: func() {
		_, sawSession = sessions.Get("instance-1")
	}}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, sessions)
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")

	ec := testExecCtx(t)
	if _, err := d.Dispatch(context.Background(), ec, "plugin.crm.send_email@1.0.0", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if !sawSession {
		t.Fatal("expected the session to be active for the duration of the dispatched call")
	}
}

type recordingConn struct {
	during func()
}

func (f *recordingConn) Handshake(ctx context.Context, ec *execctx.ExecutionContext, hostABI int) (ports.PluginManifest, error) {
	return ports.PluginManifest{}, nil
}
func (f *recordingConn) Health(ctx context.Context, ec *execctx.ExecutionContext) (ports.PluginHealth, error) {
	return ports.PluginHealth{}, nil
}
func (f *recordingConn) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req ports.PluginInvocation) ([]byte, error) {
	f.during()
	return []byte(`{}`), nil
}

func TestDispatch_NarrowedContextCarriesTenantAndPrincipal(t *testing.T) {
	v := activeVersion(t, "instance-1", "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	dir := NewInstanceDirectory()
	conn := &fakeInstanceConn{invokeResp: []byte(`{}`)}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")

	ec := testExecCtx(t)
	if _, err := d.Dispatch(context.Background(), ec, "plugin.crm.send_email@1.0.0", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if conn.lastReq.Context.TenantID != "tnt" || conn.lastReq.Context.PrincipalSubject != "p1" {
		t.Fatalf("unexpected narrowed context: %+v", conn.lastReq.Context)
	}
}

func TestDeregisterTool_RemovesTheBinding(t *testing.T) {
	dir := NewInstanceDirectory()
	reg, _ := capreg.NewRegistry(nil)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())
	d.RegisterTool("plugin.crm.send_email@1.0.0", "crm.send_email", "1.0.0")
	d.DeregisterTool("plugin.crm.send_email@1.0.0")

	_, err := d.Dispatch(context.Background(), testExecCtx(t), "plugin.crm.send_email@1.0.0", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_TOOL_NOT_REGISTERED" {
		t.Fatalf("expected PLUGINDISPATCHER_TOOL_NOT_REGISTERED after deregistration, got %v", err)
	}
}

// --- Invoke (pluginhost.CapabilityInvoker) ---

func TestInvoke_ResolvesTheCurrentlyRoutableVersion(t *testing.T) {
	v := activeVersion(t, "instance-1", "crm.send_email")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	dir := NewInstanceDirectory()
	conn := &fakeInstanceConn{invokeResp: []byte(`{"ok":true}`)}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())

	out, err := d.Invoke(context.Background(), testExecCtx(t), "crm.send_email", []byte(`{}`))
	if err != nil {
		t.Fatalf("Invoke failed: %v", err)
	}
	if string(out.Payload) != `{"ok":true}` {
		t.Fatalf("payload = %s, want passthrough", out.Payload)
	}
	if conn.lastReq.CapabilityVersion != "1.0.0" {
		t.Fatalf("expected the resolved version 1.0.0, got %q", conn.lastReq.CapabilityVersion)
	}
}

func TestInvoke_NoRoutableVersionIsATypedFailure(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	dir := NewInstanceDirectory()
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())

	_, err := d.Invoke(context.Background(), testExecCtx(t), "crm.send_email", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE" {
		t.Fatalf("expected PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE, got %v", err)
	}
}

func TestInvoke_QuarantinedVersionIsNeverRoutedTo(t *testing.T) {
	v := activeVersion(t, "instance-1", "crm.send_email")
	degraded, err := v.Degrade()
	if err != nil {
		t.Fatal(err)
	}
	quarantined, err := degraded.Quarantine()
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{quarantined})
	dir := NewInstanceDirectory()
	conn := &fakeInstanceConn{invokeResp: []byte(`{}`)}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	d, _ := NewPluginDispatcher(DispatcherConfig{RequestTimeout: 5000000000}, dir, dispatcherFakeRegistry{reg}, NewInMemorySessions())

	_, err = d.Invoke(context.Background(), testExecCtx(t), "crm.send_email", []byte(`{}`))
	if err == nil || perr.AsError(err).Code() != "PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE" {
		t.Fatalf("a quarantined version's capability must not be routed to, got %v", err)
	}
	if conn.calls != 0 {
		t.Fatal("the connection must never be called for a non-routable version")
	}
}

// --- InstanceDirectory ---

func TestInstanceDirectory_RegisterGetDeregister(t *testing.T) {
	dir := NewInstanceDirectory()
	conn := &fakeInstanceConn{}

	if _, ok := dir.Get("instance-1"); ok {
		t.Fatal("expected no connection before Register")
	}
	dir.Register(context.Background(), testExecCtx(t), "instance-1", conn)
	got, ok := dir.Get("instance-1")
	if !ok || got != conn {
		t.Fatal("expected Get to return the registered connection")
	}
	dir.Deregister("instance-1")
	if _, ok := dir.Get("instance-1"); ok {
		t.Fatal("expected no connection after Deregister")
	}
}
