package lifecycle

import (
	"context"
	"crypto/ed25519"
	"testing"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/toolreg"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// --- fakes ---

type fakeAuditWriter struct {
	records []audit.PlatformRecord
}

func (f *fakeAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.PlatformRecord) error {
	f.records = append(f.records, r)
	return nil
}

type fakeSource struct {
	artifacts []ports.DiscoveredPlugin
	err       error
}

func (f fakeSource) Discover(ctx context.Context, ec *execctx.ExecutionContext) ([]ports.DiscoveredPlugin, error) {
	return f.artifacts, f.err
}

type fakeConn struct {
	handshakeResp ports.PluginManifest
	handshakeErr  error
	healthResp    ports.PluginHealth
	healthErr     error
}

func (f *fakeConn) Handshake(ctx context.Context, ec *execctx.ExecutionContext, hostABI int) (ports.PluginManifest, error) {
	return f.handshakeResp, f.handshakeErr
}
func (f *fakeConn) Health(ctx context.Context, ec *execctx.ExecutionContext) (ports.PluginHealth, error) {
	return f.healthResp, f.healthErr
}
func (f *fakeConn) Invoke(ctx context.Context, ec *execctx.ExecutionContext, req ports.PluginInvocation) ([]byte, error) {
	return nil, nil
}

type fakeRegistryPublisher struct {
	snap capreg.Registry
}

func (f *fakeRegistryPublisher) Snapshot() capreg.Registry    { return f.snap }
func (f *fakeRegistryPublisher) Refresh(next capreg.Registry) { f.snap = next }

type fakeInstances struct {
	registered []capreg.InstanceID
}

func (f *fakeInstances) Register(ctx context.Context, ec *execctx.ExecutionContext, instance capreg.InstanceID, conn ports.PluginInstancePort) {
	f.registered = append(f.registered, instance)
}

type fakeToolRegistryPublisher struct {
	snap toolreg.Registry
}

func (f *fakeToolRegistryPublisher) Snapshot() toolreg.Registry    { return f.snap }
func (f *fakeToolRegistryPublisher) Refresh(next toolreg.Registry) { f.snap = next }

type fakeToolRegistrar struct {
	registered []tool.ID
}

func (f *fakeToolRegistrar) RegisterTool(id tool.ID, capabilityID capability.ID, capabilityVersion string) {
	f.registered = append(f.registered, id)
}

func sequentialIDs() InstanceIDGenerator {
	n := 0
	return func() capreg.InstanceID {
		n++
		return capreg.InstanceID("inst-" + string(rune('0'+n)))
	}
}

func testDescriptor(t *testing.T, id capability.ID) capability.Descriptor {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: id, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func validManifest() ports.PluginManifest {
	return ports.PluginManifest{
		Name: "com.example.crm", DisplayName: "CRM", Publisher: "example",
		Version: "1.0.0", ABIVersion: 1, MinHostABI: 1, MaxHostABI: 1,
	}
}

func testEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	return execctx.System(execctx.Config{})
}

// --- construction ---

func TestNew_RequiresEveryDependency(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	ver := PermissiveVerifier{}
	gen := sequentialIDs()
	auditWriter := &fakeAuditWriter{}

	if _, err := New(Config{}, reg, inst, toolReg, toolRegistrar, ver, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_HOST_ABI_REQUIRED" {
		t.Fatalf("expected host-abi-required, got %v", err)
	}
	cfg := Config{HostABI: 1}
	if _, err := New(cfg, nil, inst, toolReg, toolRegistrar, ver, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_REGISTRY_REQUIRED" {
		t.Fatalf("expected registry-required, got %v", err)
	}
	if _, err := New(cfg, reg, nil, toolReg, toolRegistrar, ver, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_INSTANCES_REQUIRED" {
		t.Fatalf("expected instances-required, got %v", err)
	}
	if _, err := New(cfg, reg, inst, nil, toolRegistrar, ver, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_TOOL_REGISTRY_REQUIRED" {
		t.Fatalf("expected tool-registry-required, got %v", err)
	}
	if _, err := New(cfg, reg, inst, toolReg, nil, ver, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_TOOL_REGISTRAR_REQUIRED" {
		t.Fatalf("expected tool-registrar-required, got %v", err)
	}
	if _, err := New(cfg, reg, inst, toolReg, toolRegistrar, nil, gen, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_VERIFIER_REQUIRED" {
		t.Fatalf("expected verifier-required, got %v", err)
	}
	if _, err := New(cfg, reg, inst, toolReg, toolRegistrar, ver, nil, auditWriter, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_ID_GENERATOR_REQUIRED" {
		t.Fatalf("expected id-generator-required, got %v", err)
	}
	if _, err := New(cfg, reg, inst, toolReg, toolRegistrar, ver, gen, nil, obs.NewNoop()); err == nil || perr.AsError(err).Code() != "LIFECYCLE_AUDIT_WRITER_REQUIRED" {
		t.Fatalf("expected audit-writer-required, got %v", err)
	}
}

// --- happy path ---

func TestAdmitAll_ValidArtifactIsAdmittedAndPublished(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, err := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())
	if err != nil {
		t.Fatal(err)
	}

	manifest := validManifest()
	echoed := manifest
	echoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	conn := &fakeConn{
		handshakeResp: echoed,
		healthResp:    ports.PluginHealth{Live: true, Ready: true},
	}
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatalf("AdmitAll failed: %v", err)
	}
	if len(outcomes) != 1 || !outcomes[0].Admitted {
		t.Fatalf("expected exactly 1 admitted outcome, got %+v", outcomes)
	}
	if len(inst.registered) != 1 {
		t.Fatalf("expected the instance to be registered into the directory, got %v", inst.registered)
	}
	versions := reg.Snapshot().Versions()
	if len(versions) != 1 || versions[0].State() != capreg.StateActive {
		t.Fatalf("expected exactly 1 Active version published, got %+v", versions)
	}
	if len(versions[0].Capabilities()) != 1 || versions[0].Capabilities()[0].ID() != "crm.send_email" {
		t.Fatalf("expected the HANDSHAKE-echoed capability to be registered, got %+v", versions[0].Capabilities())
	}

	// The gap this increment closed: a capability admitted into capreg
	// must ALSO get a matching Tool Registry entry, or Tool Execution has
	// nothing to dispatch to even though Capability Resolution succeeds.
	toolVersions := toolReg.Snapshot().Resolve("crm.send_email", toolreg.RuntimeConditions{RemainingCostMicros: 1000000, RemainingDeadlineMs: 60000})
	if len(toolVersions.Candidates) != 1 {
		t.Fatalf("expected exactly 1 tool candidate registered for crm.send_email, got %+v", toolVersions.Candidates)
	}
	if len(toolRegistrar.registered) != 1 {
		t.Fatalf("expected PluginDispatcher.RegisterTool to be called exactly once, got %v", toolRegistrar.registered)
	}

	// [23 §3.8] "Plugin admission, quarantine, removal" — Always recorded.
	if len(auditWriter.records) != 1 {
		t.Fatalf("expected exactly 1 audit record for the admission, got %+v", auditWriter.records)
	}
	rec := auditWriter.records[0]
	if rec.EventType != audit.EventPluginAdmission || rec.Decision != audit.Allow {
		t.Fatalf("expected an Allow plugin_admission record, got %+v", rec)
	}
	if rec.Resource["plugin_name"] != "com.example.crm" || rec.Resource["plugin_version"] != "1.0.0" {
		t.Fatalf("expected the audit record to identify the admitted plugin, got %+v", rec.Resource)
	}
}

func TestAdmitAll_MultipleArtifactsEachGetIndependentOutcomes(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	good := validManifest()
	goodEchoed := good
	goodEchoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	goodConn := &fakeConn{handshakeResp: goodEchoed, healthResp: ports.PluginHealth{Live: true, Ready: true}}

	bad := validManifest()
	bad.Name = "com.example.broken"
	badConn := &fakeConn{handshakeErr: perr.New(perr.Unavailable, "TRANSPORT_DOWN")}

	source := fakeSource{artifacts: []ports.DiscoveredPlugin{
		{Manifest: good, Conn: goodConn},
		{Manifest: bad, Conn: badConn},
	}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("expected 2 outcomes, got %d", len(outcomes))
	}
	if !outcomes[0].Admitted {
		t.Fatalf("expected the good artifact to be admitted, got %+v", outcomes[0])
	}
	if outcomes[1].Admitted || outcomes[1].RejectionReason != "handshake_failed" {
		t.Fatalf("expected the broken artifact to be rejected with handshake_failed, got %+v", outcomes[1])
	}
}

// --- rejection paths, each a DISTINCT reason ---

func TestAdmitAll_InvalidManifestIsRejected(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	manifest := validManifest()
	manifest.Name = "" // invalid: capreg.Manifest requires a name
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: &fakeConn{}}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "manifest_invalid" {
		t.Fatalf("expected manifest_invalid, got %+v", outcomes[0])
	}
	if len(inst.registered) != 0 {
		t.Fatal("an invalid manifest must never reach instance registration")
	}

	// [23 §3.8]/[18 I15]: denials MUST be audited as completely as approvals.
	if len(auditWriter.records) != 1 {
		t.Fatalf("expected exactly 1 audit record for the rejection, got %+v", auditWriter.records)
	}
	rec := auditWriter.records[0]
	if rec.EventType != audit.EventPluginAdmission || rec.Decision != audit.Deny || rec.Detail["reason"] != "manifest_invalid" {
		t.Fatalf("expected a Deny plugin_admission record with reason manifest_invalid, got %+v", rec)
	}
}

func TestAdmitAll_ProvenanceVerificationFailureIsRejected(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	failingVerifier := verifierFunc(func(ctx context.Context, ec *execctx.ExecutionContext, p ports.Provenance) error {
		return perr.New(perr.Denied, "UNTRUSTED_PUBLISHER")
	})
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, failingVerifier, sequentialIDs(), auditWriter, obs.NewNoop())

	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: validManifest(), Conn: &fakeConn{}}}}
	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "provenance_verification_failed" {
		t.Fatalf("expected provenance_verification_failed, got %+v", outcomes[0])
	}
}

// TestAdmitAll_Ed25519SignedArtifactIsAdmitted proves the real, key-based
// SignatureVerifier ([ADR-0044]) end to end through AdmitAll — not just the
// verifier in isolation (verifier_test.go) — for a correctly signed
// artifact from a trusted publisher.
func TestAdmitAll_Ed25519SignedArtifactIsAdmitted(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, verifier, sequentialIDs(), auditWriter, obs.NewNoop())

	manifest := validManifest()
	echoed := manifest
	echoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	d := digest(manifest.Name + "@" + manifest.Version)
	sig := ed25519.Sign(priv, d)
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{
		Manifest:   manifest,
		Provenance: ports.Provenance{PublisherIdentity: "acme", ManifestDigest: d, Signature: sig},
		Conn:       &fakeConn{handshakeResp: echoed, healthResp: ports.PluginHealth{Live: true, Ready: true}},
	}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if !outcomes[0].Admitted {
		t.Fatalf("expected a validly-signed artifact from a trusted publisher to be admitted, got %+v", outcomes[0])
	}
}

// TestAdmitAll_Ed25519UnsignedArtifactIsRejected mirrors the above for the
// fail-closed path: no signature at all.
func TestAdmitAll_Ed25519UnsignedArtifactIsRejected(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewEd25519Verifier([]TrustedPublisher{{Identity: "acme", PublicKey: pub}})

	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, verifier, sequentialIDs(), auditWriter, obs.NewNoop())

	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{
		Manifest:   validManifest(),
		Provenance: ports.Provenance{PublisherIdentity: "acme"}, // no digest, no signature
		Conn:       &fakeConn{},
	}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "provenance_verification_failed" {
		t.Fatalf("expected an unsigned artifact to be rejected as provenance_verification_failed, got %+v", outcomes[0])
	}
}

func TestAdmitAll_HandshakeManifestMismatchIsRejected(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	declared := validManifest()
	echoed := declared
	echoed.Version = "2.0.0" // the running instance claims a DIFFERENT version than declared
	conn := &fakeConn{handshakeResp: echoed}
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: declared, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "handshake_manifest_mismatch" {
		t.Fatalf("expected handshake_manifest_mismatch, got %+v", outcomes[0])
	}
	if len(inst.registered) != 0 {
		t.Fatal("a mismatched instance must never be registered")
	}
}

func TestAdmitAll_UnhealthyInstanceIsRejectedBeforeRegistration(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	manifest := validManifest()
	echoed := manifest
	echoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	conn := &fakeConn{handshakeResp: echoed, healthResp: ports.PluginHealth{Live: false, Ready: false}}
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "health_probe_failed" {
		t.Fatalf("expected health_probe_failed, got %+v", outcomes[0])
	}
	if len(reg.Snapshot().Versions()) != 0 {
		t.Fatal("an unhealthy instance must never reach the registry — health is checked BEFORE registration, [05 §3.4.1]'s sequence")
	}
}

func TestAdmitAll_NoCapabilitiesInHandshakeIsRejected(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	manifest := validManifest()
	conn := &fakeConn{handshakeResp: manifest, healthResp: ports.PluginHealth{Live: true, Ready: true}} // no capabilities
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "registration_failed" {
		t.Fatalf("expected registration_failed for an empty capability set, got %+v", outcomes[0])
	}
}

func TestAdmitAll_SourceErrorPropagates(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	source := fakeSource{err: perr.New(perr.Unavailable, "SOURCE_DOWN")}
	_, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err == nil || perr.AsError(err).Code() != "SOURCE_DOWN" {
		t.Fatalf("expected the source's own error to propagate, got %v", err)
	}
}

// TestAdmitAll_AuditWriteFailureBlocksPublication proves [23 §3.8]'s "audit
// write fails -> fail the operation — an unauditable action must not
// proceed" literally: instances.Register/registry.Refresh are synchronous,
// void, and unrollbackable, so the audit write MUST run, and succeed,
// before either — never after.
func TestAdmitAll_AuditWriteFailureBlocksPublication(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &failingAuditWriter{}
	m, _ := New(Config{HostABI: 1}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop())

	manifest := validManifest()
	echoed := manifest
	echoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	conn := &fakeConn{handshakeResp: echoed, healthResp: ports.PluginHealth{Live: true, Ready: true}}
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatalf("AdmitAll failed: %v", err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "audit_write_failed" {
		t.Fatalf("expected audit_write_failed to block admission, got %+v", outcomes[0])
	}
	if len(inst.registered) != 0 {
		t.Fatal("instances.Register must never run when the admission audit write failed")
	}
	if len(reg.Snapshot().Versions()) != 0 {
		t.Fatal("registry.Refresh must never publish when the admission audit write failed")
	}
}

type failingAuditWriter struct{}

func (failingAuditWriter) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.PlatformRecord) error {
	return perr.New(perr.Unavailable, "AUDIT_STORE_DOWN")
}

// --- ABI overlap, exercised end to end through the manager (not just capreg's own unit tests) ---

func TestAdmitAll_ABIOutOfRangeIsRejected(t *testing.T) {
	reg := &fakeRegistryPublisher{}
	inst := &fakeInstances{}
	toolReg := &fakeToolRegistryPublisher{}
	toolRegistrar := &fakeToolRegistrar{}
	auditWriter := &fakeAuditWriter{}
	m, _ := New(Config{HostABI: 99}, reg, inst, toolReg, toolRegistrar, PermissiveVerifier{}, sequentialIDs(), auditWriter, obs.NewNoop()) // host ABI far outside the manifest's declared range

	manifest := validManifest() // MinHostABI=1, MaxHostABI=1
	echoed := manifest
	echoed.Capabilities = []capability.Descriptor{testDescriptor(t, "crm.send_email")}
	conn := &fakeConn{handshakeResp: echoed, healthResp: ports.PluginHealth{Live: true, Ready: true}}
	source := fakeSource{artifacts: []ports.DiscoveredPlugin{{Manifest: manifest, Conn: conn}}}

	outcomes, err := m.AdmitAll(context.Background(), testEC(t), source)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Admitted || outcomes[0].RejectionReason != "registration_failed" {
		t.Fatalf("expected registration_failed for an ABI range that does not overlap the host, got %+v", outcomes[0])
	}
}

// verifierFunc adapts a plain function to SignatureVerifier, for tests that
// need a scripted failure without a dedicated named type.
type verifierFunc func(ctx context.Context, ec *execctx.ExecutionContext, provenance ports.Provenance) error

func (f verifierFunc) Verify(ctx context.Context, ec *execctx.ExecutionContext, provenance ports.Provenance) error {
	return f(ctx, ec, provenance)
}
