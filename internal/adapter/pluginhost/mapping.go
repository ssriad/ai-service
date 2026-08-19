// Package pluginhost is the concrete gRPC client for the
// airuntime.plugin.v1.PluginService contract (L4, [05 §3.5]) — one instance
// per running plugin PROCESS ([05 §3.7.1]), implementing
// ports.PluginInstancePort. It is the ONLY place the generated plugin
// protobuf types appear; callers above this boundary see only
// ports.PluginManifest/PluginHealth/PluginInvocation and
// internal/domain/capability.Descriptor, never a wire type ([03 §9.1]).
//
// mTLS, connection management, and process/network isolation enforcement
// (NetworkPolicy, service account, resource limits — [05 §3.5]'s
// enforcement-layer table) are DEPLOYMENT concerns layered around the
// *grpc.ClientConn this adapter is constructed with, not this package's own
// responsibility — mirroring how the M3 gateway's HTTP transport left
// TLS/credential material to its own Config rather than inventing a
// certificate model.
package pluginhost

import (
	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// kindToWire / kindFromWire map the closed CapabilityKind set. TOTAL in both
// directions: an unmapped wire value becomes a typed error rather than a
// silently-dropped capability ([05 §3.2.1] "all must pass or none are
// admitted" — a capability the runtime cannot classify must not be
// silently treated as absent, which would misrepresent what the plugin
// declared).
func kindToWire(k capability.Kind) airuntimepluginv1.CapabilityKind {
	switch k {
	case capability.KindTool:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL
	case capability.KindKnowledgeSource:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_KNOWLEDGE_SOURCE
	case capability.KindPrompt:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_PROMPT
	case capability.KindAgent:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_AGENT
	case capability.KindEventHandler:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_EVENT_HANDLER
	case capability.KindMemoryProvider:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_MEMORY_PROVIDER
	case capability.KindPolicy:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_POLICY
	case capability.KindWorkflowNode:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_WORKFLOW_NODE
	case capability.KindValidator:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_VALIDATOR
	default:
		return airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_UNSPECIFIED
	}
}

func kindFromWire(k airuntimepluginv1.CapabilityKind) (capability.Kind, error) {
	switch k {
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_TOOL:
		return capability.KindTool, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_KNOWLEDGE_SOURCE:
		return capability.KindKnowledgeSource, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_PROMPT:
		return capability.KindPrompt, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_AGENT:
		return capability.KindAgent, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_EVENT_HANDLER:
		return capability.KindEventHandler, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_MEMORY_PROVIDER:
		return capability.KindMemoryProvider, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_POLICY:
		return capability.KindPolicy, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_WORKFLOW_NODE:
		return capability.KindWorkflowNode, nil
	case airuntimepluginv1.CapabilityKind_CAPABILITY_KIND_VALIDATOR:
		return capability.KindValidator, nil
	default:
		return "", perr.New(perr.Invalid, "PLUGINHOST_CAPABILITY_KIND_UNKNOWN",
			perr.I("wire_value", itoa(int(k))))
	}
}

func sideEffectToWire(c capability.SideEffectClass) airuntimepluginv1.SideEffectClass {
	switch c {
	case capability.EffectRead:
		return airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_READ
	case capability.EffectWrite:
		return airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_WRITE
	case capability.EffectDestructive:
		return airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_DESTRUCTIVE
	case capability.EffectExternal:
		return airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_EXTERNAL_EFFECT
	default:
		return airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_UNSPECIFIED
	}
}

func sideEffectFromWire(c airuntimepluginv1.SideEffectClass) (capability.SideEffectClass, error) {
	switch c {
	case airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_READ:
		return capability.EffectRead, nil
	case airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_WRITE:
		return capability.EffectWrite, nil
	case airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_DESTRUCTIVE:
		return capability.EffectDestructive, nil
	case airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_EXTERNAL_EFFECT:
		return capability.EffectExternal, nil
	default:
		return "", perr.New(perr.Invalid, "PLUGINHOST_SIDE_EFFECT_CLASS_UNKNOWN",
			perr.I("wire_value", itoa(int(c))))
	}
}

// descriptorFromWire maps one wire CapabilityDescriptor to the domain type,
// running domain construction's OWN validation (capability.New) rather than
// re-implementing field checks here — a descriptor invalid by the domain's
// own rules must be rejected the same way regardless of whether it arrived
// over the wire or was constructed directly in a test.
func descriptorFromWire(w *airuntimepluginv1.CapabilityDescriptor) (capability.Descriptor, error) {
	kind, err := kindFromWire(w.GetKind())
	if err != nil {
		return capability.Descriptor{}, perr.Wrap(perr.AsError(err), perr.Invalid, "PLUGINHOST_DESCRIPTOR_INVALID",
			perr.P("capability_id", w.GetId()))
	}
	sideEffect, err := sideEffectFromWire(w.GetSideEffectClass())
	if err != nil {
		return capability.Descriptor{}, perr.Wrap(perr.AsError(err), perr.Invalid, "PLUGINHOST_DESCRIPTOR_INVALID",
			perr.P("capability_id", w.GetId()))
	}

	deps := make([]capability.Dependency, 0, len(w.GetDependencies()))
	for _, d := range w.GetDependencies() {
		depKind, err := kindFromWire(d.GetKind())
		if err != nil {
			return capability.Descriptor{}, perr.Wrap(perr.AsError(err), perr.Invalid, "PLUGINHOST_DEPENDENCY_INVALID",
				perr.P("capability_id", w.GetId()))
		}
		var depEffect capability.SideEffectClass
		if d.GetSideEffectClass() != airuntimepluginv1.SideEffectClass_SIDE_EFFECT_CLASS_UNSPECIFIED {
			depEffect, err = sideEffectFromWire(d.GetSideEffectClass())
			if err != nil {
				return capability.Descriptor{}, perr.Wrap(perr.AsError(err), perr.Invalid, "PLUGINHOST_DEPENDENCY_INVALID",
					perr.P("capability_id", w.GetId()))
			}
		}
		deps = append(deps, capability.Dependency{
			Kind: depKind, RequiredScopes: d.GetRequiredScopes(), SideEffectClass: depEffect,
		})
	}

	examples := make([]capability.Example, 0, len(w.GetExamples()))
	for _, e := range w.GetExamples() {
		examples = append(examples, capability.Example{Input: e.GetInput(), Output: e.GetOutput(), Note: e.GetNote()})
	}

	var deprecation *capability.Deprecation
	if w.GetDeprecation() != nil {
		replKind, err := kindFromWire(w.GetDeprecation().GetReplacementKind())
		if err != nil {
			return capability.Descriptor{}, perr.Wrap(perr.AsError(err), perr.Invalid, "PLUGINHOST_DEPRECATION_INVALID",
				perr.P("capability_id", w.GetId()))
		}
		deprecation = &capability.Deprecation{
			ReplacementKind: replKind, ReplacementTags: w.GetDeprecation().GetReplacementTags(),
			SunsetAt: w.GetDeprecation().GetSunsetAt(), Reason: w.GetDeprecation().GetReason(),
		}
	}

	d, err := capability.New(capability.Config{
		ID: capability.ID(w.GetId()), Kind: kind, Version: w.GetVersion(),
		Summary: w.GetSummary(), Semantics: w.GetSemantics(), Tags: w.GetTags(),
		InputSchema: w.GetInputSchema(), OutputSchema: w.GetOutputSchema(),
		SideEffectClass: sideEffect, Idempotent: w.GetIdempotent(),
		RequiredScopes:   w.GetRequiredScopes(),
		CostHintMicros:   w.GetCostHintMicros(),
		LatencyHintP50Ms: w.GetLatencyHintP50Ms(), LatencyHintP99Ms: w.GetLatencyHintP99Ms(),
		Dependencies: deps, Examples: examples, Deprecation: deprecation,
	})
	if err != nil {
		return capability.Descriptor{}, err // already a typed perr.Error from capability.New
	}
	return d, nil
}

// manifestFromWire maps a HandshakeResponse to the port-level PluginManifest.
// ATOMIC per [05 §3.2.1]: the first invalid descriptor fails the WHOLE
// mapping — "a manifest with one invalid capability registers nothing" is
// honored here at the adapter boundary, before capreg ever sees a partial
// set.
func manifestFromWire(resp *airuntimepluginv1.HandshakeResponse) (ports.PluginManifest, error) {
	caps := make([]capability.Descriptor, 0, len(resp.GetCapabilities()))
	for _, w := range resp.GetCapabilities() {
		d, err := descriptorFromWire(w)
		if err != nil {
			return ports.PluginManifest{}, err
		}
		caps = append(caps, d)
	}
	return ports.PluginManifest{
		Name: resp.GetName(), DisplayName: resp.GetDisplayName(), Publisher: resp.GetPublisher(),
		Version: resp.GetVersion(), ABIVersion: int(resp.GetAbiVersion()),
		MinHostABI: int(resp.GetMinHostAbi()), MaxHostABI: int(resp.GetMaxHostAbi()),
		Capabilities: caps,
	}, nil
}

func healthFromWire(resp *airuntimepluginv1.HealthResponse) ports.PluginHealth {
	switch resp.GetStatus() {
	case airuntimepluginv1.HealthStatus_HEALTH_STATUS_HEALTHY:
		return ports.PluginHealth{Live: true, Ready: true}
	case airuntimepluginv1.HealthStatus_HEALTH_STATUS_DEGRADED:
		// Degraded is still ROUTABLE ([05 §3.4] "still bindable, ranked
		// lower") — Live+Ready both true, Detail carries the signal a
		// caller may use to deprioritize without excluding.
		return ports.PluginHealth{Live: true, Ready: true, Detail: resp.GetDetail()}
	case airuntimepluginv1.HealthStatus_HEALTH_STATUS_UNHEALTHY:
		return ports.PluginHealth{Live: false, Ready: false, Detail: resp.GetDetail()}
	default:
		// UNSPECIFIED is treated as NOT ready — [ADR-0000 P8] fail closed: an
		// instance that cannot even report a status is not evidence of
		// health.
		return ports.PluginHealth{Live: false, Ready: false, Detail: resp.GetDetail()}
	}
}

func narrowedContextToWire(c ports.NarrowedContext) *airuntimepluginv1.NarrowedContext {
	return &airuntimepluginv1.NarrowedContext{
		TenantId: c.TenantID, PrincipalSubject: c.PrincipalSubject, GrantedScopes: c.GrantedScopes,
		CorrelationId: c.CorrelationID, TraceId: c.TraceID,
		DeadlineUnixMillis: c.DeadlineUnixMillis, BudgetCostMicrosRemaining: c.BudgetCostMicros,
		RecursionDepth: int32(c.RecursionDepth),
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
