package pluginhost

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/airuntime/platform/internal/app/config"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	domcfg "github.com/airuntime/platform/internal/domain/config"
	"github.com/airuntime/platform/internal/domain/plan"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// fakeRegistrySource wraps a fixed capreg.Registry snapshot.
type fakeRegistrySource struct{ snap capreg.Registry }

func (f fakeRegistrySource) Snapshot() capreg.Registry { return f.snap }

// fakeBindings records Issue calls and validates ONLY against exactly what
// was issued — a minimal, faithful-enough fake; the real BindingStore's
// full expiry/mismatch behavior is tested separately in the adapter
// package.
type fakeBindings struct {
	issued []issuedBinding
}
type issuedBinding struct {
	token             BindingToken
	capabilityID      capability.ID
	capabilityVersion string
	principalSubject  string
}

func (f *fakeBindings) Issue(token BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) {
	f.issued = append(f.issued, issuedBinding{token, capabilityID, capabilityVersion, principalSubject})
}

func (f *fakeBindings) Validate(token BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) bool {
	for _, b := range f.issued {
		if b.token == token && b.capabilityID == capabilityID && b.capabilityVersion == capabilityVersion && b.principalSubject == principalSubject {
			return true
		}
	}
	return false
}

// fakeInvoker scripts InvokeCapability's dispatch outcome.
type fakeInvoker struct {
	result InvokeResult
	err    error
	calls  []capability.ID
}

func (f *fakeInvoker) Invoke(ctx context.Context, ec *execctx.ExecutionContext, capabilityID capability.ID, arguments []byte) (InvokeResult, error) {
	f.calls = append(f.calls, capabilityID)
	return f.result, f.err
}

// fakeEvents scripts PublishEvent's outcome and records every call.
type fakeEvents struct {
	err   error
	calls []publishedEvent
}
type publishedEvent struct {
	eventType string
	payload   []byte
}

func (f *fakeEvents) Publish(ctx context.Context, ec *execctx.ExecutionContext, eventType string, payload []byte) error {
	f.calls = append(f.calls, publishedEvent{eventType, payload})
	return f.err
}

// fakeConfigs scripts GetConfiguration's underlying config.Resolver.Resolve
// outcome.
type fakeConfigs struct {
	snap config.Snapshot
	err  error
}

func (f *fakeConfigs) Resolve(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) (config.Snapshot, error) {
	return f.snap, f.err
}

func ecWithScopes(subject string, scopes ...string) *execctx.ExecutionContext {
	e, err := execctx.Root(execctx.Config{
		Tenant: "tnt", Correlation: "c",
		Principal: shared.Principal{Subject: subject, Scopes: scopes},
	})
	if err != nil {
		panic(err)
	}
	return e
}

func activeVersionWithCap(t *testing.T, name capreg.PluginName, capID capability.ID, scopes ...string) capreg.PluginVersion {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: capID, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead, RequiredScopes: scopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := capreg.Manifest{Name: name, Publisher: "example", Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1}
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
	v, err = v.ActivateWithInstance("i1")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func toolRequirement(t *testing.T) plan.Requirement {
	t.Helper()
	r, err := plan.NewRequirement(plan.RequirementConfig{ID: "r1", Kind: capability.KindTool})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func sequentialTokens() TokenGenerator {
	n := 0
	return func() BindingToken {
		n++
		return BindingToken("tok-" + itoa(n))
	}
}

// --- Construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	reg := fakeRegistrySource{}
	binds := &fakeBindings{}
	inv := &fakeInvoker{}
	events := &fakeEvents{}
	configs := &fakeConfigs{}
	gen := sequentialTokens()

	if _, err := New(nil, binds, inv, events, configs, gen, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(reg, nil, inv, events, configs, gen, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_BINDINGS_REQUIRED" {
		t.Fatalf("expected bindings-required, got %v", err)
	}
	if _, err := New(reg, binds, nil, events, configs, gen, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_INVOKER_REQUIRED" {
		t.Fatalf("expected invoker-required, got %v", err)
	}
	if _, err := New(reg, binds, inv, nil, configs, gen, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_EVENT_PUBLISHER_REQUIRED" {
		t.Fatalf("expected event-publisher-required, got %v", err)
	}
	if _, err := New(reg, binds, inv, events, nil, gen, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_CONFIG_RESOLVER_REQUIRED" {
		t.Fatalf("expected config-resolver-required, got %v", err)
	}
	if _, err := New(reg, binds, inv, events, configs, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "PLUGINHOST_TOKEN_GENERATOR_REQUIRED" {
		t.Fatalf("expected token-generator-required, got %v", err)
	}
}

// --- ResolveCapability ---

func TestResolveCapability_ReturnsAPinnedBindingAndIssuesAToken(t *testing.T) {
	v := activeVersionWithCap(t, "com.example.crm", "crm.send_email")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{v})
	if err != nil {
		t.Fatal(err)
	}
	binds := &fakeBindings{}
	svc, err := New(fakeRegistrySource{reg}, binds, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	out, err := svc.ResolveCapability(context.Background(), ecWithScopes("principal-1"), ResolveRequest{Requirement: toolRequirement(t)})
	if err != nil {
		t.Fatalf("ResolveCapability failed: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("expected exactly 1 pinned binding, got %d", len(out))
	}
	if out[0].CapabilityID != "crm.send_email" {
		t.Fatalf("capability_id = %q, want crm.send_email", out[0].CapabilityID)
	}
	if out[0].Token == "" {
		t.Fatal("no token issued")
	}
	if len(binds.issued) != 1 {
		t.Fatalf("expected exactly 1 Issue call, got %d", len(binds.issued))
	}
	if binds.issued[0].principalSubject != "principal-1" {
		t.Fatal("binding issued to the wrong principal")
	}
}

// [04 I8]: "A plugin-initiated capability request MUST be authorized
// against the ORIGINAL principal" — the granted scopes checked here come
// from ec.Principal(), never from anything the ResolveRequest itself
// carries (ResolveRequest has no scopes field at all).
func TestResolveCapability_ScopedByOriginalPrincipal_InsufficientScopeExcludes(t *testing.T) {
	v := activeVersionWithCap(t, "com.example.crm", "crm.send_email", "crm.email.send")
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{v})
	binds := &fakeBindings{}
	svc, _ := New(fakeRegistrySource{reg}, binds, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	// Principal lacks the required scope.
	_, err := svc.ResolveCapability(context.Background(), ecWithScopes("principal-1", "unrelated.scope"), ResolveRequest{Requirement: toolRequirement(t)})
	if err == nil {
		t.Fatal("expected resolution to fail: the principal lacks the required scope")
	}
	if len(binds.issued) != 0 {
		t.Fatal("no token should be issued when nothing was authorized")
	}
}

func TestResolveCapability_NoCandidatesIsATypedFailure(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil) // empty registry
	binds := &fakeBindings{}
	svc, _ := New(fakeRegistrySource{reg}, binds, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	_, err := svc.ResolveCapability(context.Background(), ecWithScopes("principal-1"), ResolveRequest{Requirement: toolRequirement(t)})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_NO_CAPABILITY_SATISFIES_REQUIREMENT" {
		t.Fatalf("expected PLUGINHOST_NO_CAPABILITY_SATISFIES_REQUIREMENT, got %v", err)
	}
}

// Tenant preference ([05 §3.3.4] rule 1) is honored via Pin.
func TestResolveCapability_HonorsTenantPreference(t *testing.T) {
	cheap := activeVersionWithCap(t, "com.example.a", "a.cheap")
	preferred := activeVersionWithCap(t, "com.example.b", "b.preferred")
	reg, err := capreg.NewRegistry([]capreg.PluginVersion{cheap, preferred})
	if err != nil {
		t.Fatal(err)
	}
	binds := &fakeBindings{}
	svc, _ := New(fakeRegistrySource{reg}, binds, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	out, err := svc.ResolveCapability(context.Background(), ecWithScopes("principal-1"),
		ResolveRequest{Requirement: toolRequirement(t), TenantPreference: "b.preferred"})
	if err != nil {
		t.Fatal(err)
	}
	if out[0].CapabilityID != "b.preferred" {
		t.Fatalf("expected the tenant-preferred capability to win, got %q", out[0].CapabilityID)
	}
}

// A quarantined version's capability must never be resolvable — the same
// "most important safety property" tested at the capreg layer, confirmed
// end to end through this service.
func TestResolveCapability_QuarantinedVersionNeverResolvable(t *testing.T) {
	v := activeVersionWithCap(t, "com.example.crm", "crm.send_email")
	degraded, err := v.Degrade()
	if err != nil {
		t.Fatal(err)
	}
	quarantined, err := degraded.Quarantine()
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := capreg.NewRegistry([]capreg.PluginVersion{quarantined})
	binds := &fakeBindings{}
	svc, _ := New(fakeRegistrySource{reg}, binds, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	_, err = svc.ResolveCapability(context.Background(), ecWithScopes("principal-1"), ResolveRequest{Requirement: toolRequirement(t)})
	if err == nil {
		t.Fatal("a quarantined version's capability must not resolve")
	}
}

// --- InvokeCapability ---

func TestInvokeCapability_ValidBindingDispatches(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	binds := &fakeBindings{}
	inv := &fakeInvoker{result: InvokeResult{Payload: []byte(`{"ok":true}`)}}
	svc, _ := New(fakeRegistrySource{reg}, binds, inv, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	ec := ecWithScopes("principal-1")
	binds.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	out, err := svc.InvokeCapability(context.Background(), ec, InvokeRequest{
		CapabilityID: "crm.send_email", CapabilityVersion: "1.0.0", Token: "tok-1", Arguments: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("InvokeCapability failed: %v", err)
	}
	if string(out.Payload) != `{"ok":true}` {
		t.Fatalf("payload = %s, want passthrough", out.Payload)
	}
	if len(inv.calls) != 1 || inv.calls[0] != "crm.send_email" {
		t.Fatalf("expected exactly one invoke call for crm.send_email, got %v", inv.calls)
	}
}

// The core confused-deputy protection this method exists for: an unissued,
// expired, or wrong-principal token must never reach dispatch.
func TestInvokeCapability_InvalidBindingNeverDispatches(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	binds := &fakeBindings{}
	inv := &fakeInvoker{result: InvokeResult{Payload: []byte(`{"ok":true}`)}}
	svc, _ := New(fakeRegistrySource{reg}, binds, inv, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	_, err := svc.InvokeCapability(context.Background(), ecWithScopes("principal-1"), InvokeRequest{
		CapabilityID: "crm.send_email", CapabilityVersion: "1.0.0", Token: "never-issued", Arguments: []byte(`{}`),
	})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_INVALID_BINDING" {
		t.Fatalf("expected PLUGINHOST_INVALID_BINDING, got %v", err)
	}
	if len(inv.calls) != 0 {
		t.Fatal("dispatch must never be called for an invalid binding")
	}
}

func TestInvokeCapability_WrongPrincipalNeverDispatches(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	binds := &fakeBindings{}
	inv := &fakeInvoker{result: InvokeResult{Payload: []byte(`{"ok":true}`)}}
	svc, _ := New(fakeRegistrySource{reg}, binds, inv, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	// Issued to principal-1, but principal-2 presents the token.
	binds.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	_, err := svc.InvokeCapability(context.Background(), ecWithScopes("principal-2"), InvokeRequest{
		CapabilityID: "crm.send_email", CapabilityVersion: "1.0.0", Token: "tok-1", Arguments: []byte(`{}`),
	})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_INVALID_BINDING" {
		t.Fatalf("expected PLUGINHOST_INVALID_BINDING for a mismatched principal, got %v", err)
	}
	if len(inv.calls) != 0 {
		t.Fatal("dispatch must never be called when the presenting principal differs from the issuing one")
	}
}

func TestInvokeCapability_WrongCapabilityOrVersionNeverDispatches(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	binds := &fakeBindings{}
	inv := &fakeInvoker{result: InvokeResult{Payload: []byte(`{"ok":true}`)}}
	svc, _ := New(fakeRegistrySource{reg}, binds, inv, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())
	binds.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")
	ec := ecWithScopes("principal-1")

	// Wrong capability ID.
	if _, err := svc.InvokeCapability(context.Background(), ec, InvokeRequest{
		CapabilityID: "crm.delete_all", CapabilityVersion: "1.0.0", Token: "tok-1", Arguments: []byte(`{}`),
	}); err == nil {
		t.Fatal("a token bound to one capability must not authorize a different one")
	}

	// Wrong version.
	if _, err := svc.InvokeCapability(context.Background(), ec, InvokeRequest{
		CapabilityID: "crm.send_email", CapabilityVersion: "2.0.0", Token: "tok-1", Arguments: []byte(`{}`),
	}); err == nil {
		t.Fatal("a token bound to one version must not authorize a different version")
	}
	if len(inv.calls) != 0 {
		t.Fatal("dispatch must never be called for a mismatched capability or version")
	}
}

func TestInvokeCapability_DispatchFailurePropagatesAsResult(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	binds := &fakeBindings{}
	inv := &fakeInvoker{result: InvokeResult{Failed: true, FailureCategory: "timeout"}}
	svc, _ := New(fakeRegistrySource{reg}, binds, inv, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())
	binds.Issue("tok-1", "crm.send_email", "1.0.0", "principal-1")

	out, err := svc.InvokeCapability(context.Background(), ecWithScopes("principal-1"), InvokeRequest{
		CapabilityID: "crm.send_email", CapabilityVersion: "1.0.0", Token: "tok-1", Arguments: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("a tool-level failure must be returned as a result, not a Go error: %v", err)
	}
	if !out.Failed || out.FailureCategory != "timeout" {
		t.Fatalf("expected a failed result with category timeout, got %+v", out)
	}
}

// --- PublishEvent ---

func TestPublishEvent_DispatchesTenantScopedThroughThePort(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	events := &fakeEvents{}
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, events, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.PublishEvent(context.Background(), ecWithScopes("principal-1"), PublishEventRequest{
		EventType: "order.created", Payload: []byte(`{"id":1}`),
	})
	if err != nil {
		t.Fatalf("PublishEvent failed: %v", err)
	}
	if len(events.calls) != 1 || events.calls[0].eventType != "order.created" {
		t.Fatalf("expected exactly one publish call for order.created, got %v", events.calls)
	}
}

func TestPublishEvent_RequiresEventType(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	events := &fakeEvents{}
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, events, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.PublishEvent(context.Background(), ecWithScopes("principal-1"), PublishEventRequest{Payload: []byte(`{}`)})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_EVENT_TYPE_REQUIRED" {
		t.Fatalf("expected PLUGINHOST_EVENT_TYPE_REQUIRED, got %v", err)
	}
	if len(events.calls) != 0 {
		t.Fatal("the port must never be called for an invalid request")
	}
}

func TestPublishEvent_PortErrorPropagates(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	events := &fakeEvents{err: perr.New(perr.Unavailable, "PUBLISH_FAILED")}
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, events, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.PublishEvent(context.Background(), ecWithScopes("principal-1"), PublishEventRequest{EventType: "x", Payload: []byte(`{}`)})
	if err == nil || perr.AsError(err).Code() != "PUBLISH_FAILED" {
		t.Fatalf("expected the port's error to propagate, got %v", err)
	}
}

// --- Log ---

func TestLog_RequiresEvent(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.Log(context.Background(), ecWithScopes("principal-1"), LogRequest{})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_LOG_EVENT_REQUIRED" {
		t.Fatalf("expected PLUGINHOST_LOG_EVENT_REQUIRED, got %v", err)
	}
}

func TestLog_InfoAndErrorBothSucceed(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())
	ec := ecWithScopes("principal-1")

	if err := svc.Log(context.Background(), ec, LogRequest{Event: "plugin.did_thing"}); err != nil {
		t.Fatalf("info log failed: %v", err)
	}
	if err := svc.Log(context.Background(), ec, LogRequest{Event: "plugin.failed_thing", Error: true, Fields: []obs.Field{obs.F("k", "v")}}); err != nil {
		t.Fatalf("error log failed: %v", err)
	}
}

// --- RecordMetric ---

func TestRecordMetric_RequiresName(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.RecordMetric(context.Background(), ecWithScopes("principal-1"), RecordMetricRequest{Value: 1})
	if err == nil || perr.AsError(err).Code() != "PLUGINHOST_METRIC_NAME_REQUIRED" {
		t.Fatalf("expected PLUGINHOST_METRIC_NAME_REQUIRED, got %v", err)
	}
}

func TestRecordMetric_Succeeds(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, &fakeConfigs{}, sequentialTokens(), obs.NewNoop())

	err := svc.RecordMetric(context.Background(), ecWithScopes("principal-1"), RecordMetricRequest{
		Name: "plugin.latency_ms", Value: 42.5, Labels: []obs.Field{obs.F("outcome", "ok")},
	})
	if err != nil {
		t.Fatalf("RecordMetric failed: %v", err)
	}
}

// --- GetConfiguration ---

func TestGetConfiguration_ReturnsResolvedValuesAsJSON(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	configs := &fakeConfigs{snap: config.Snapshot{
		Class:  domcfg.ClassComposition,
		Config: ports.TenantConfig{TenantID: "tnt", Behaviors: map[string]string{"tone": "formal"}},
	}}
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, configs, sequentialTokens(), obs.NewNoop())

	out, err := svc.GetConfiguration(context.Background(), ecWithScopes("principal-1"), "")
	if err != nil {
		t.Fatalf("GetConfiguration failed: %v", err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(out.Values, &decoded); err != nil {
		t.Fatalf("values were not valid JSON: %v", err)
	}
	if decoded["tone"] != "formal" {
		t.Fatalf("expected tone=formal in resolved values, got %v", decoded)
	}
}

func TestGetConfiguration_ResolverErrorPropagates(t *testing.T) {
	reg, _ := capreg.NewRegistry(nil)
	configs := &fakeConfigs{err: perr.New(perr.FailedPrecondition, "CONFIG_TENANT_REQUIRED")}
	svc, _ := New(fakeRegistrySource{reg}, &fakeBindings{}, &fakeInvoker{}, &fakeEvents{}, configs, sequentialTokens(), obs.NewNoop())

	_, err := svc.GetConfiguration(context.Background(), ecWithScopes("principal-1"), "")
	if err == nil || perr.AsError(err).Code() != "CONFIG_TENANT_REQUIRED" {
		t.Fatalf("expected the resolver's error to propagate, got %v", err)
	}
}
