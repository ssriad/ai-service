// Package lifecycle implements the Lifecycle Manager ([05 §3.4.1]) — the
// ONE admission path every plugin source funnels into ([05 §3.12.1]):
// verify provenance → validate manifest/ABI/descriptors → start/handshake
// → health probe → register atomically. Identical regardless of which
// PluginSource is configured, which is what makes "add the marketplace
// later" a true claim rather than an aspiration.
//
// L2 application layer: orchestrates internal/domain/capreg's state
// machine and internal/app/ports' outbound seams (PluginSource,
// PluginInstancePort); no I/O, no gRPC types of its own.
//
// Scope, decided explicitly rather than guessed (see the increment's own
// notes): T1 structural admission (manifest, ABI range, every descriptor —
// [05 §3.13]) is fully real, reusing capability.New/capreg.PluginVersion's
// own construction-time validation. T2 behavioural admission (handshake,
// health) is real via the injected PluginInstancePort. Signature
// verification (also nominally T1, [05 §3.12.2]) is real for the key-based
// mode — Ed25519Verifier — via SignatureVerifier; keyless (Fulcio/Rekor) is
// a named, deferred extension ([ADR-0044]), since no PluginSource in this
// codebase produces a keyless bundle yet. SBOM scanning and build-provenance
// policy remain unenforced, marketplace/T4-T5 concerns ([05 §3.13]). T3
// (safety: scope escalation, egress allowlist) is a RUNTIME observation
// concern ([18 §8]), not a static admission-time check, and is out of scope
// here for the same reason it is out of scope for every other admission-time
// component.
package lifecycle

import (
	"context"
	"crypto/ed25519"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/tool"
	"github.com/airuntime/platform/internal/domain/toolreg"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// SignatureVerifier gates provenance ([05 §3.12.2] "Unsigned → rejected").
// Two implementations ship: PermissiveVerifier (dev-only, see its own doc
// comment) and Ed25519Verifier (real, key-based — [ADR-0044]). Kept as an
// interface specifically so a keyless (Fulcio/Rekor) implementation can be
// added later without changing Manager's admission logic.
type SignatureVerifier interface {
	Verify(ctx context.Context, ec *execctx.ExecutionContext, provenance ports.Provenance) error
}

// PermissiveVerifier accepts every artifact. Used ONLY by dev-only sources
// (LocalSource), which construct an empty ports.Provenance and so have
// nothing for a real verifier to check — this makes that admission path
// honest about doing no verification, rather than silently pretending to.
// Any source intended for a real deployment MUST be paired with
// Ed25519Verifier (or a future keyless implementation), never this one.
type PermissiveVerifier struct{}

func (PermissiveVerifier) Verify(ctx context.Context, ec *execctx.ExecutionContext, provenance ports.Provenance) error {
	return nil
}

// TrustedPublisher binds a publisher identity to the Ed25519 public key
// Ed25519Verifier checks that publisher's signatures against. Deployment
// configuration ([18 §3.13] "publisher trust — a deployment-level policy"),
// never tenant configuration and never persisted by the runtime itself
// ([ADR-0000 P19]) — loaded the same way HostABI is, at the composition
// root.
type TrustedPublisher struct {
	Identity  string
	PublicKey ed25519.PublicKey
}

// Ed25519Verifier is the real, key-based SignatureVerifier ([ADR-0044]).
// Keyless (Fulcio/Rekor) verification is deferred — no PluginSource in this
// codebase produces that kind of bundle yet ([ADR-0000 P23] scope
// discipline).
type Ed25519Verifier struct {
	trusted map[string]ed25519.PublicKey
}

// NewEd25519Verifier builds the verifier from a deployment's trust policy.
// An empty list is valid — every artifact is then rejected as
// PLUGIN_PUBLISHER_NOT_TRUSTED, which is the correct fail-closed behavior
// for a deployment that has not yet configured any trusted publisher
// ([ADR-0000 P8]).
func NewEd25519Verifier(trusted []TrustedPublisher) Ed25519Verifier {
	m := make(map[string]ed25519.PublicKey, len(trusted))
	for _, t := range trusted {
		m[t.Identity] = t.PublicKey
	}
	return Ed25519Verifier{trusted: m}
}

// Verify checks provenance.Signature against provenance.ManifestDigest
// using the public key configured for provenance.PublisherIdentity. An
// identity absent from the trust policy, a missing digest/signature, or a
// signature that does not verify are all rejected ([ADR-0000 P8] fail
// closed) — never a partial or best-effort pass.
func (v Ed25519Verifier) Verify(ctx context.Context, ec *execctx.ExecutionContext, provenance ports.Provenance) error {
	key, ok := v.trusted[provenance.PublisherIdentity]
	if !ok {
		return perr.New(perr.Denied, "PLUGIN_PUBLISHER_NOT_TRUSTED")
	}
	if len(provenance.Signature) == 0 || len(provenance.ManifestDigest) == 0 {
		return perr.New(perr.Denied, "PLUGIN_UNSIGNED")
	}
	if !ed25519.Verify(key, provenance.ManifestDigest, provenance.Signature) {
		return perr.New(perr.Denied, "PLUGIN_SIGNATURE_INVALID")
	}
	return nil
}

// CapabilityRegistryPublisher is the port the Manager publishes a
// successful admission through — deliberately narrower than
// pluginhost.CapabilityRegistryHolder's full type (Snapshot+Refresh), an
// interface so this package depends on the BEHAVIOR the adapter holder
// provides, not the concrete atomic-pointer implementation.
type CapabilityRegistryPublisher interface {
	Snapshot() capreg.Registry
	Refresh(next capreg.Registry)
}

// InstanceRegistrar is the port the Manager registers a newly-Active
// instance's live connection through. A narrow interface (not the full
// InstanceDirectory type) for the same reason CapabilityRegistryPublisher
// is narrow: this package depends on behavior, not the concrete adapter.
// Carries (ctx, ec) per [25 §8]'s signature convention, which applies here
// because Register takes a port-typed parameter (conn) even though this
// particular operation performs no I/O of its own — the convention is
// about auditability of every port-touching call, not just ones that
// happen to need ec's fields.
type InstanceRegistrar interface {
	Register(ctx context.Context, ec *execctx.ExecutionContext, instance capreg.InstanceID, conn ports.PluginInstancePort)
}

// InstanceIDGenerator mints instance identities. Injected, not computed —
// internal/app is determinism-enforced ([25 §9]) and this package invents
// no ID-generation algorithm, the same "never invent an ID scheme"
// discipline every prior increment applied (binding tokens, tool-call
// IDs).
type InstanceIDGenerator func() capreg.InstanceID

// ToolRegistryPublisher is the port the Manager publishes a NEWLY ADMITTED
// capability's matching tool registration through — the same
// Snapshot+Refresh shape CapabilityRegistryPublisher uses, over
// internal/domain/toolreg.Registry instead. Without this, Capability
// Resolution ([06] stage 5) could find a capability that Tool Execution
// ([06] stage 13) then has nothing registered to dispatch to — the gap
// this increment closes.
type ToolRegistryPublisher interface {
	Snapshot() toolreg.Registry
	Refresh(next toolreg.Registry)
}

// PluginToolRegistrar is the port the Manager records a tool ID's
// (capability, version) binding through —
// internal/adapter/pluginhost.PluginDispatcher.RegisterTool implements
// this. Exempt from [25 §8]'s (ctx, ec) convention: none of its
// parameters are context.Context or an interface type, so it is a "pure
// helper" by the execctxsig analyzer's own structural test — matching
// RegisterTool's real shape (in-process map mutation, no I/O, no port).
type PluginToolRegistrar interface {
	RegisterTool(id tool.ID, capabilityID capability.ID, capabilityVersion string)
}

// Manager runs the admission sequence ([05 §3.4.1]).
type Manager struct {
	registry      CapabilityRegistryPublisher
	instances     InstanceRegistrar
	toolRegistry  ToolRegistryPublisher
	toolRegistrar PluginToolRegistrar
	verifier      SignatureVerifier
	newID         InstanceIDGenerator
	hostABI       int
	obs           obs.Facilities
	audit         ports.PlatformAuditWriter
}

// Config is Manager's construction input.
type Config struct {
	// HostABI is this running host's own ABI version ([ADR-0000 V2]),
	// checked against every candidate's declared [MinHostABI, MaxHostABI]
	// range. A platform build fact, not a deployment-tunable value — there
	// is exactly one correct value for a given build of this binary.
	HostABI int
}

// New constructs a Manager.
func New(cfg Config, registry CapabilityRegistryPublisher, instances InstanceRegistrar, toolRegistry ToolRegistryPublisher, toolRegistrar PluginToolRegistrar, verifier SignatureVerifier, newID InstanceIDGenerator, auditWriter ports.PlatformAuditWriter, o obs.Facilities) (*Manager, error) {
	if cfg.HostABI <= 0 {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_HOST_ABI_REQUIRED")
	}
	if registry == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_REGISTRY_REQUIRED")
	}
	if instances == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_INSTANCES_REQUIRED")
	}
	if toolRegistry == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_TOOL_REGISTRY_REQUIRED")
	}
	if toolRegistrar == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_TOOL_REGISTRAR_REQUIRED")
	}
	if verifier == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_VERIFIER_REQUIRED")
	}
	if newID == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_ID_GENERATOR_REQUIRED")
	}
	if auditWriter == nil {
		return nil, perr.New(perr.Invalid, "LIFECYCLE_AUDIT_WRITER_REQUIRED")
	}
	return &Manager{
		registry: registry, instances: instances, toolRegistry: toolRegistry, toolRegistrar: toolRegistrar,
		verifier: verifier, newID: newID, hostABI: cfg.HostABI, obs: o, audit: auditWriter,
	}, nil
}

// AdmissionOutcome is one artifact's result — [05 §3.2.1]'s atomicity
// applies per-artifact, so a source offering several artifacts in one
// Discover call gets an independent outcome for each; one bad artifact
// never blocks the others.
type AdmissionOutcome struct {
	Name     capreg.PluginName
	Version  capreg.Version
	Admitted bool
	// RejectionReason is set when Admitted is false — a stable code, never
	// free text (matching capreg.PluginVersion.Reject's own "this package
	// does not interpret it" discipline).
	RejectionReason string
}

// AdmitAll runs the full [05 §3.4.1] sequence for every artifact a source
// offers: verify provenance → validate manifest/ABI/descriptors → confirm
// via handshake → health probe → register atomically → publish the new
// registry snapshot. The caller supplies ec via execctx.System — admission
// is deployment-wide, never a single tenant's request ([01 §3.12.3]:
// enablement is a SEPARATE, later, tenant-scoped concern layered on an
// already-admitted catalogue) — so every artifact in ONE admission pass
// shares the SAME correlation, rather than each minting its own.
func (m *Manager) AdmitAll(ctx context.Context, ec *execctx.ExecutionContext, source ports.PluginSource) ([]AdmissionOutcome, error) {
	ctx, span := m.obs.Trace.Start(ctx, ec, "lifecycle.AdmitAll")
	defer span.End()

	artifacts, err := source.Discover(ctx, ec)
	if err != nil {
		return nil, err
	}

	outcomes := make([]AdmissionOutcome, 0, len(artifacts))
	for _, artifact := range artifacts {
		outcomes = append(outcomes, m.admitOne(ctx, ec, artifact))
	}
	return outcomes, nil
}

func (m *Manager) admitOne(ctx context.Context, ec *execctx.ExecutionContext, artifact ports.DiscoveredPlugin) AdmissionOutcome {
	name := capreg.PluginName(artifact.Manifest.Name)
	version := capreg.Version(artifact.Manifest.Version)

	v, err := capreg.NewPluginVersion(capreg.Manifest{
		Name: name, DisplayName: artifact.Manifest.DisplayName, Publisher: artifact.Manifest.Publisher,
		Version: version, ABIVersion: artifact.Manifest.ABIVersion,
		MinHostABI: artifact.Manifest.MinHostABI, MaxHostABI: artifact.Manifest.MaxHostABI,
	})
	if err != nil {
		return m.reject(ctx, ec, name, version, "manifest_invalid", err)
	}

	// --- Verifying: provenance / publisher trust ([05 §3.4] "fetch + provenance check") ---
	v, err = v.BeginVerification()
	if err != nil {
		return m.reject(ctx, ec, name, version, "verification_transition_failed", err)
	}
	if err := m.verifier.Verify(ctx, ec, artifact.Provenance); err != nil {
		v, _ = v.Reject("provenance_verification_failed")
		m.observeRejection(ctx, ec, name, version, "provenance_verification_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "provenance_verification_failed"}
	}

	// --- Validating: manifest, ABI range, handshake confirmation ([05 §3.4] "provenance OK") ---
	v, err = v.BeginValidation()
	if err != nil {
		return m.reject(ctx, ec, name, version, "validation_transition_failed", err)
	}

	manifest, err := artifact.Conn.Handshake(ctx, ec, m.hostABI)
	if err != nil {
		v, _ = v.Reject("handshake_failed")
		m.observeRejection(ctx, ec, name, version, "handshake_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "handshake_failed"}
	}
	if !identityMatches(artifact.Manifest, manifest) {
		v, _ = v.Reject("handshake_manifest_mismatch")
		m.observeRejection(ctx, ec, name, version, "handshake_manifest_mismatch")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "handshake_manifest_mismatch"}
	}

	// --- health probe, BEFORE registration ([05 §3.4.1]'s sequence: handshake
	// → "LM->>INST: health probe" → "INST-->>LM: ready" → THEN "LM->>REG:
	// register capabilities... (atomic)") ---
	health, err := artifact.Conn.Health(ctx, ec)
	if err != nil || !health.Live || !health.Ready {
		m.observeRejection(ctx, ec, name, version, "health_probe_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "health_probe_failed"}
	}

	v, err = v.Register(m.hostABI, manifest.Capabilities)
	if err != nil {
		v, _ = v.Reject("registration_failed")
		m.observeRejection(ctx, ec, name, version, "registration_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "registration_failed"}
	}

	instance := m.newID()
	v, err = v.ActivateWithInstance(instance)
	if err != nil {
		m.observeRejection(ctx, ec, name, version, "activation_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "activation_failed"}
	}

	// --- audit BEFORE the atomic publish below ([23 §3.8] "audit write
	// fails -> fail the operation — an unauditable action must not
	// proceed"). instances.Register/registry.Refresh are synchronous,
	// void, and have no rollback: once they run, admission cannot be
	// un-published. This is therefore the last point at which "fail the
	// operation" can still be honored literally, so the audit write gates
	// the publish rather than following it. ---
	if err := m.recordAdmission(ctx, ec, name, version, audit.Allow, ""); err != nil {
		m.observeRejection(ctx, ec, name, version, "audit_write_failed")
		return AdmissionOutcome{Name: name, Version: version, RejectionReason: "audit_write_failed"}
	}

	// --- publish atomically ([05 §3.4.1] "LM->>REG: register capabilities... (atomic)") ---
	m.instances.Register(ctx, ec, instance, artifact.Conn)
	m.registry.Refresh(m.registry.Snapshot().WithVersion(v))

	// --- register a matching Tool Registry entry for every admitted
	// capability, so Tool Execution ([06] stage 13) has something to
	// dispatch to — without this, Capability Resolution (stage 5) can
	// find a capability that never resolves to a live tool. One
	// capability admitted through the Capability Registry always gets
	// exactly one corresponding Tool Registry entry: a plugin-sourced
	// tool never fulfils more than the single capability it was built
	// from ([09 §3.2] "the Tool Registry is deliberately separate").
	toolSnap := m.toolRegistry.Snapshot()
	for _, d := range manifest.Capabilities {
		t, terr := toolFromCapability(d, version)
		if terr != nil {
			// A capability admitted into capreg but not representable as a
			// tool is a real gap, not silently ignored — logged, and this
			// capability simply has no dispatchable tool until it is
			// fixed, exactly like an excluded resolution candidate
			// elsewhere in this platform.
			m.obs.Log.Error(ctx, ec, "lifecycle.tool_registration_failed",
				obs.F("capability_id", d.ID().String()), obs.F("reason", perr.AsError(terr).Code()))
			continue
		}
		toolSnap = toolSnap.WithRegistration(toolreg.Registration{Tool: t, Health: toolreg.HealthHealthy})
		m.toolRegistrar.RegisterTool(t.ID(), d.ID(), string(version))
	}
	m.toolRegistry.Refresh(toolSnap)

	m.obs.Log.Info(ctx, ec, "lifecycle.admitted",
		obs.F("plugin_name", string(name)), obs.F("plugin_version", string(version)), obs.F("instance_id", string(instance)))
	m.obs.Meter.Count("lifecycle_admission_total", obs.F("outcome", "admitted"))

	return AdmissionOutcome{Name: name, Version: version, Admitted: true}
}

// recordAdmission writes the [23 §3.8] "Plugin admission, quarantine,
// removal" audit fact ([A5 §4.8b], [ADR-0043]). Admission runs under
// execctx.System — deployment-wide, not a single tenant's request — so this
// always goes to the tenant-less platform_audit_records table, never
// audit_records. Its error return is load-bearing: [23 §3.8] "audit write
// fails -> fail the operation — an unauditable action must not proceed"
// means an admission whose audit fact could not be written must not be
// published, so callers on the Allow path must treat a non-nil return as a
// rejection. Rejection-path callers (already failing the operation for an
// unrelated reason) log-only on a nested audit failure — there is no
// separate "operation" left to fail twice.
func (m *Manager) recordAdmission(ctx context.Context, ec *execctx.ExecutionContext, name capreg.PluginName, version capreg.Version, decision audit.Decision, reason string) error {
	detail := map[string]string{}
	if reason != "" {
		detail["reason"] = reason
	}
	err := m.audit.Record(ctx, ec, audit.PlatformRecord{
		ID:            ids.New("aud"),
		EventType:     audit.EventPluginAdmission,
		Actor:         audit.Actor{Subject: ec.Principal().Subject, AssertedBy: ec.Principal().AssertedBy},
		Decision:      decision,
		Resource:      map[string]string{"plugin_name": string(name), "plugin_version": string(version)},
		Detail:        detail,
		CorrelationID: ec.Correlation(),
		OccurredAt:    ec.Clock().Now(),
	})
	if err != nil {
		m.obs.Log.Error(ctx, ec, "lifecycle.audit_write_failed", obs.F("plugin_name", string(name)), obs.F("plugin_version", string(version)))
	}
	return err
}

// toolFromCapability builds the tool.Tool that dispatches a plugin-admitted
// capability. A plugin's CapabilityDescriptor carries none of
// tool.Tool's execution characteristics (cost basis, timeout, retry,
// cacheability, concurrency, partial-failure) — they are a TOOL-level
// concept ([09 §3.3]/[09 §3.4]), not a capability-level one, and the wire
// manifest has no field for them. Every default chosen here is the
// CONSERVATIVE, fail-closed reading ([ADR-0000 P8]) of "we were not told":
// non-deterministic (never assume safe to cache), never cacheable,
// exclusive concurrency (never assume parallel-safe), atomic partial
// failure (never assume a half-effect is recoverable), zero retries
// (never auto-retry a dispatch this package knows nothing else about).
func toolFromCapability(d capability.Descriptor, capVersion capreg.Version) (tool.Tool, error) {
	toolID := tool.ID(string(tool.SourcePlugin) + "." + d.ID().String() + "@" + string(capVersion))

	inputSchema, outputSchema := d.InputSchema(), d.OutputSchema()
	if len(inputSchema) == 0 {
		inputSchema = []byte(`{}`)
	}
	if len(outputSchema) == 0 {
		outputSchema = []byte(`{}`)
	}

	timeoutMs := d.LatencyHintP99Ms()
	if timeoutMs <= 0 {
		timeoutMs = 30000 // 30s — a bound is mandatory ([ADR-0000 P6]); the descriptor's own hint is preferred when present.
	}

	cost := tool.CostMetadata{Basis: tool.CostBasisFixed}
	if d.CostHintMicros() > 0 {
		cost.FixedMicros = d.CostHintMicros()
		cost.Currency = "USD" // the platform's own micros convention has no currency field to read this from; USD is the documented default basis elsewhere in this codebase (money package).
	}

	return tool.New(tool.Config{
		ID: toolID, Source: tool.SourcePlugin, Fulfils: []capability.ID{d.ID()},
		InputSchema: inputSchema, OutputSchema: outputSchema,
		Idempotent: d.Idempotent(), SideEffectClass: d.SideEffectClass(),
		Cost:      cost,
		Timeout:   tool.TimeoutPolicy{DefaultMillis: timeoutMs},
		Retry:     tool.RetryPolicy{Attempts: 0},
		Streaming: tool.StreamingNone,
		Execution: tool.ExecutionCharacteristics{
			Mode: tool.ExecSync, Determinism: tool.NonDeterministic, Cacheability: tool.CacheNever,
			Concurrency: tool.ConcurrencyExclusive, PartialFailure: tool.FailureAtomic,
		},
		Approval: tool.ApprovalPolicy{Required: false},
	})
}

// identityMatches cross-checks the source-declared manifest against the
// instance's own handshake echo ([05 §3.4.1] "handshake: abi, manifest
// echo") — the safety check that the running instance actually IS what
// was pre-declared and verified, not a different artifact substituted at
// start time. Deliberately narrow: identity + version fields only, not a
// deep comparison of every capability descriptor — the capabilities THE
// INSTANCE reports are what gets registered (Register takes
// manifest.Capabilities from the handshake response, never from the
// source's own pre-declaration), so there is nothing to cross-check there
// beyond the identity that authorizes registering them at all.
func identityMatches(declared, echoed ports.PluginManifest) bool {
	return declared.Name == echoed.Name && declared.Version == echoed.Version &&
		declared.ABIVersion == echoed.ABIVersion &&
		declared.MinHostABI == echoed.MinHostABI && declared.MaxHostABI == echoed.MaxHostABI
}

// reject is used for rejections that carry an underlying platform error
// (a *perr.Error from capability/capreg construction) worth attaching as
// detail; observeRejection alone is used where the rejection reason is
// already the complete story (e.g. a health probe returning false, which
// has no separate error value).
func (m *Manager) reject(ctx context.Context, ec *execctx.ExecutionContext, name capreg.PluginName, version capreg.Version, reason string, cause error) AdmissionOutcome {
	m.obs.Log.Error(ctx, ec, "lifecycle.rejected",
		obs.F("plugin_name", string(name)), obs.F("plugin_version", string(version)),
		obs.F("reason", reason), obs.F("cause", cause.Error()))
	m.obs.Meter.Count("lifecycle_admission_total", obs.F("outcome", "rejected"), obs.F("reason", reason))
	_ = m.recordAdmission(ctx, ec, name, version, audit.Deny, reason)
	return AdmissionOutcome{Name: name, Version: version, RejectionReason: reason}
}

func (m *Manager) observeRejection(ctx context.Context, ec *execctx.ExecutionContext, name capreg.PluginName, version capreg.Version, reason string) {
	m.obs.Log.Error(ctx, ec, "lifecycle.rejected",
		obs.F("plugin_name", string(name)), obs.F("plugin_version", string(version)), obs.F("reason", reason))
	m.obs.Meter.Count("lifecycle_admission_total", obs.F("outcome", "rejected"), obs.F("reason", reason))
	_ = m.recordAdmission(ctx, ec, name, version, audit.Deny, reason)
}
