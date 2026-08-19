// Package pluginhost is the application service backing
// airuntime.plugin.v1.HostService ([05 §3.5.1]) — all six RPCs a plugin
// calls back through: ResolveCapability, InvokeCapability, PublishEvent,
// Log, RecordMetric, GetConfiguration.
//
// GetConfiguration is narrower than [05 §3.10]'s full schema/value split:
// no plugin ever declares a configuration schema anywhere in this codebase
// yet (Handshake's manifest doesn't carry one), so there is nothing to
// validate resolved values against. This service returns the tenant's
// composition-class configuration opaquely, undocumented per-field, with
// schema validation left as a named extension point rather than guessed at
// — see GetConfiguration's own doc comment.
//
// PublishEvent is synchronous and in-process (an injected EventPublisher
// port), not the durable, at-least-once M1 Outbox Relay
// (internal/runtime/relay) — that pattern exists for the platform's own
// domain events, keyed to its own transactional-outbox table, and wiring a
// plugin-originated event into it is a separable increment. Rate-limiting
// ([05 §3.5.1] "rate-limited") is likewise not yet enforced here — flagged,
// not silently dropped.
//
// L2 application layer: no I/O, no gRPC types, no vendor SDKs. The gRPC
// server adapter (internal/adapter/pluginhost's HostServer) is a thin
// transport wrapper over this service, mirroring how RunServer/
// ConversationServer wrap internal/app/run and internal/app/conversation.
package pluginhost

import (
	"context"
	"encoding/json"

	"github.com/airuntime/platform/internal/app/config"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	domcfg "github.com/airuntime/platform/internal/domain/config"
	"github.com/airuntime/platform/internal/domain/plan"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// CapabilityRegistrySource supplies the current Capability Registry
// snapshot. An interface, not a concrete capreg.Registry field, so this
// service depends on a PORT rather than the domain package's own storage
// detail — the same boundary discipline the M3 gateway's ModelCatalog
// interface drew over the concrete model registry.
type CapabilityRegistrySource interface {
	Snapshot() capreg.Registry
}

// TokenGenerator mints cryptographically unforgeable binding tokens. This
// service does not generate randomness itself — internal/app is
// determinism-enforced ([25 §9], [ADR-0000 P9]; crypto/rand is banned here
// by the SAME analyzer rule that bans it in internal/domain) — so token
// minting is DELEGATED to an injected function, exactly how M3 delegated
// tool-call ID minting to platform/ids rather than inventing an algorithm
// inline ([15 increment 4]'s "did NOT invent an ID-generation algorithm"
// ruling, applied here to a security token instead of a display ID).
type TokenGenerator func() BindingToken

// BindingToken is an opaque, high-entropy value — never parsed, never
// decoded for meaning by anything that receives one, including this
// service. Its ONLY property that matters is that it cannot be guessed or
// constructed by a party that was not issued it; validity is established
// exclusively by a server-side lookup (Bindings.get below), never by
// inspecting the token's own bytes. This is the SAFER of the two readings
// available for [05 §3.5.1]'s underspecified "opaque handle" — a structured
// or predictable token would let a plugin construct or guess a binding it
// was never issued, exactly the confused-deputy escalation [04 I8] exists
// to prevent.
type BindingToken string

// Bindings is the server-side store validating and expiring issued
// binding tokens ([05 §3.3.2] "ranked CapabilityBindings (immutable,
// pinned)" — pinned once, at resolution time, and never re-resolved on
// invocation). Kept as a small, explicit interface rather than exposing the
// concrete map-based implementation, so a later increment can swap in a
// distributed store without changing this service.
type Bindings interface {
	// Issue records a NEW binding for one resolution, tied to the
	// requesting principal so a later Validate call can re-check "was this
	// issued to the caller now presenting it" without trusting the token's
	// own content.
	Issue(token BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string)

	// Validate re-checks a token against EVERY field it was issued for —
	// capability, version, and principal — before InvokeCapability is
	// allowed to spend it. A mismatch on any field, an unknown token, or an
	// expired one are all reported identically (false, nothing more
	// specific): telling a caller WHY a forged token failed would hand back
	// exactly the reconnaissance a confused-deputy attempt wants
	// ([04 I8]).
	Validate(token BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) bool
}

// CapabilityInvoker is the port to actual tool dispatch
// (internal/app/toolexec.Service.Invoke). A PORT, not a direct import of
// the sibling app/toolexec package — two app-layer services compose
// through an interface rather than importing each other directly, the same
// discipline that keeps internal/domain/capreg and internal/domain/toolreg
// independently testable despite serving one overall flow.
type CapabilityInvoker interface {
	Invoke(ctx context.Context, ec *execctx.ExecutionContext, capabilityID capability.ID, arguments []byte) (InvokeResult, error)
}

// InvokeResult is the port-level view of a dispatch outcome — declared
// here rather than importing app/toolexec.InvokeOutcome directly, for the
// same reason CapabilityInvoker is an interface and not a concrete type.
type InvokeResult struct {
	Payload []byte
	Failed  bool
	// FailureCategory/RetryMayHelp mirror tool.Failure's shape without
	// importing internal/domain/tool here — this package only needs to
	// pass the classification through to its own caller (the gRPC server
	// adapter, a later increment), never interpret it.
	FailureCategory string
	RetryMayHelp    bool
}

// EventPublisher is the port PublishEvent dispatches through — a
// synchronous, in-process seam, deliberately NOT the durable M1 Outbox
// Relay (internal/runtime/relay): that relay drains a transactional-outbox
// table keyed to the platform's own domain events, and routing a
// plugin-originated event into the same table is a separable increment
// (needs its own migration and dedup-id scheme, not invented here).
type EventPublisher interface {
	Publish(ctx context.Context, ec *execctx.ExecutionContext, eventType string, payload []byte) error
}

// ConfigResolver is the port GetConfiguration reads through — the existing
// internal/app/config.Resolver (tenant configuration, [01 §3.12]), not a
// new port. Declared as an interface here so this package depends on the
// resolver's BEHAVIOR, not its concrete caching/staleness implementation.
type ConfigResolver interface {
	Resolve(ctx context.Context, ec *execctx.ExecutionContext, class domcfg.Class) (config.Snapshot, error)
}

// Service implements HostService: ResolveCapability, InvokeCapability,
// PublishEvent, Log, RecordMetric, GetConfiguration.
type Service struct {
	registry CapabilityRegistrySource
	bindings Bindings
	invoker  CapabilityInvoker
	events   EventPublisher
	configs  ConfigResolver
	newToken TokenGenerator
	obs      obs.Facilities
}

// New constructs the service.
func New(registry CapabilityRegistrySource, bindings Bindings, invoker CapabilityInvoker, events EventPublisher, configs ConfigResolver, newToken TokenGenerator, o obs.Facilities) (*Service, error) {
	if registry == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_REGISTRY_REQUIRED")
	}
	if bindings == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_BINDINGS_REQUIRED")
	}
	if invoker == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_INVOKER_REQUIRED")
	}
	if events == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_EVENT_PUBLISHER_REQUIRED")
	}
	if configs == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_CONFIG_RESOLVER_REQUIRED")
	}
	if newToken == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_TOKEN_GENERATOR_REQUIRED")
	}
	return &Service{registry: registry, bindings: bindings, invoker: invoker, events: events, configs: configs, newToken: newToken, obs: o}, nil
}

// ResolveRequest is the requirement a plugin (or any other host-service
// caller) is asking to be satisfied — the SAME plan.Requirement shape the
// planner itself uses, so a plugin cannot express something the planner
// could not ([05 §3.3.2] "Requirement = kind + semantic intent +
// side-effect constraints + tags. NEVER an id").
type ResolveRequest struct {
	Requirement plan.Requirement
	// TenantPreference, when set, is checked first by capreg.Pin's conflict
	// resolution ([05 §3.3.4] rule 1) — carried here rather than derived,
	// since only the CALLER (the planner, ultimately reading tenant
	// configuration) knows a tenant's expressed preference; this service
	// does not read ConfigurationProvider itself.
	TenantPreference capability.ID
}

// ResolvedBinding is what ResolveCapability returns: an opaque, pinned
// handle — never the descriptor's full content, and never another plugin's
// identity beyond what the descriptor itself already discloses (its own
// capability ID).
type ResolvedBinding struct {
	CapabilityID      capability.ID
	CapabilityVersion string
	Token             BindingToken
}

// ResolveCapability implements [05 §3.5.1]'s ResolveCapability host
// service: "Scoped by the original principal — no confused-deputy
// escalation" ([04 I8]). The AUTHORIZATION INPUT — ec.Principal().Scopes()
// — is read from the ExecutionContext the CALLING PLUGIN'S INVOCATION
// carries, which the gRPC server adapter (a later increment) is
// responsible for constructing from the plugin's narrowed context rather
// than anything the plugin's request message could assert on its own. This
// is what makes "original principal" true: the scopes checked here are
// never a value the plugin's ResolveCapabilityRequest supplies directly.
func (s *Service) ResolveCapability(ctx context.Context, ec *execctx.ExecutionContext, req ResolveRequest) ([]ResolvedBinding, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "pluginhost.ResolveCapability")
	defer span.End()

	scope := capreg.ScopeContext{
		AllPluginsEnabled: true, // tenant-enablement filtering: deferred, see package note
		GrantedScopes:     ec.Principal().Scopes,
	}
	result := s.registry.Snapshot().Resolve(req.Requirement, scope)

	s.obs.Log.Info(ctx, ec, "pluginhost.resolve_capability",
		obs.F("candidate_count", itoa(len(result.Candidates))),
		obs.F("rejected_count", itoa(len(result.Rejected))))
	s.obs.Meter.Count("pluginhost_resolve_total")

	if len(result.Candidates) == 0 {
		return nil, perr.New(perr.FailedPrecondition, "PLUGINHOST_NO_CAPABILITY_SATISFIES_REQUIREMENT")
	}

	// [05 §3.3.2] step 7 "pin concrete version per candidate" — Pin selects
	// exactly one winner per [05 §3.3.4]'s total conflict-resolution order;
	// ResolveCapability returns a SINGLE pinned binding (matching
	// InvokeCapability's single-binding input shape), not the full ranked
	// set — the ranked set is the PLANNER's concern at planning-time
	// Capability Resolution ([06] stage 5); a plugin calling back through
	// this host service is asking "give me one to use now," not planning.
	winner, ok := capreg.Pin(result.Candidates, req.TenantPreference)
	if !ok {
		return nil, perr.New(perr.FailedPrecondition, "PLUGINHOST_NO_CAPABILITY_SATISFIES_REQUIREMENT")
	}

	token := s.newToken()
	s.bindings.Issue(token, winner.Descriptor.ID(), winner.Descriptor.Version(), ec.Principal().Subject)

	return []ResolvedBinding{{
		CapabilityID: winner.Descriptor.ID(), CapabilityVersion: winner.Descriptor.Version(), Token: token,
	}}, nil
}

// InvokeRequest is one InvokeCapability call's input — a binding a caller
// previously received from ResolveCapability, plus the arguments to
// dispatch with.
type InvokeRequest struct {
	CapabilityID      capability.ID
	CapabilityVersion string
	Token             BindingToken
	Arguments         []byte
}

// InvokeCapability implements [05 §3.5.1]'s InvokeCapability host service:
// "invokes a previously resolved binding. Budget, deadline, depth, and
// audit apply to this call exactly as they do to the original invocation."
//
// The binding is RE-VALIDATED here, against the SAME (capability, version,
// principal) triple it was issued for — "pinned once, at resolution time,
// and never re-resolved on invocation" ([05 §3.3.2]) means the token
// proves WHICH resolution authorized this call; it does not grant a
// caller license to invoke anything matching the capability ID alone.
// Re-validating against the CURRENT principal (not merely "some principal
// once held this token") is what makes this the second half of [04 I8]'s
// confused-deputy protection — ResolveCapability established that this
// principal COULD resolve the capability; InvokeCapability confirms the
// SAME principal is the one spending it.
func (s *Service) InvokeCapability(ctx context.Context, ec *execctx.ExecutionContext, req InvokeRequest) (InvokeResult, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "pluginhost.InvokeCapability")
	defer span.End()

	if !s.bindings.Validate(req.Token, req.CapabilityID, req.CapabilityVersion, ec.Principal().Subject) {
		s.obs.Log.Error(ctx, ec, "pluginhost.invoke_capability.invalid_binding")
		s.obs.Meter.Count("pluginhost_invoke_total", obs.F("outcome", "invalid_binding"))
		// A single, undifferentiated denial — [04 I8]'s protection would be
		// weakened by telling the caller WHICH check failed (expired vs.
		// wrong principal vs. never issued), the same reasoning
		// BindingStore.Validate itself documents.
		return InvokeResult{}, perr.New(perr.Denied, "PLUGINHOST_INVALID_BINDING")
	}

	outcome, err := s.invoker.Invoke(ctx, ec, req.CapabilityID, req.Arguments)
	if err != nil {
		return InvokeResult{}, err
	}

	s.obs.Meter.Count("pluginhost_invoke_total", obs.F("outcome", invokeOutcomeLabel(outcome)))
	return outcome, nil
}

func invokeOutcomeLabel(o InvokeResult) string {
	if o.Failed {
		return "failed"
	}
	return "success"
}

// PublishEventRequest is one PublishEvent call's input.
type PublishEventRequest struct {
	EventType string
	Payload   []byte
}

// PublishEvent implements [05 §3.5.1]'s PublishEvent host service:
// "tenant-scoped subject; rate-limited." Tenant scoping is structural — the
// EventPublisher port takes ec, and every implementation derives the
// subject from ec.Tenant(), never from anything the plugin's request could
// assert — matching ResolveCapability's "never trust what the plugin
// asserts about itself" discipline. Rate-limiting is NOT enforced here yet
// (see package doc); this is a real, dispatching implementation, not a
// stub, with that one constraint explicitly outstanding.
func (s *Service) PublishEvent(ctx context.Context, ec *execctx.ExecutionContext, req PublishEventRequest) error {
	ctx, span := s.obs.Trace.Start(ctx, ec, "pluginhost.PublishEvent")
	defer span.End()

	if req.EventType == "" {
		return perr.New(perr.Invalid, "PLUGINHOST_EVENT_TYPE_REQUIRED")
	}

	if err := s.events.Publish(ctx, ec, req.EventType, req.Payload); err != nil {
		s.obs.Meter.Count("pluginhost_publish_event_total", obs.F("outcome", "failed"))
		return err
	}
	s.obs.Meter.Count("pluginhost_publish_event_total", obs.F("outcome", "success"))
	return nil
}

// LogRequest is one Log call's input — a plugin's structured log record,
// merged into the runtime's own trace ([05 §3.5.1], [23 §2]).
type LogRequest struct {
	Error  bool
	Event  string
	Fields []obs.Field
}

// Log implements [05 §3.5.1]'s Log host service. A plugin never holds a
// logger object ([05 §3.6] "As host services. Not as objects") — this
// method IS the plugin's only path to structured telemetry, delegating
// straight to obs.Facilities so a plugin's log record is correlated
// exactly like the runtime's own ([20 §2]).
func (s *Service) Log(ctx context.Context, ec *execctx.ExecutionContext, req LogRequest) error {
	if req.Event == "" {
		return perr.New(perr.Invalid, "PLUGINHOST_LOG_EVENT_REQUIRED")
	}
	if req.Error {
		s.obs.Log.Error(ctx, ec, req.Event, req.Fields...)
	} else {
		s.obs.Log.Info(ctx, ec, req.Event, req.Fields...)
	}
	return nil
}

// RecordMetricRequest is one RecordMetric call's input.
type RecordMetricRequest struct {
	Name   string
	Value  float64
	Labels []obs.Field
}

// RecordMetric implements [05 §3.5.1]'s RecordMetric host service,
// delegating to obs.Meter — a plugin-reported observation merges into the
// runtime's own observability pipeline exactly like RecordMetric's
// sibling, Log, does for structured logs.
func (s *Service) RecordMetric(ctx context.Context, ec *execctx.ExecutionContext, req RecordMetricRequest) error {
	if req.Name == "" {
		return perr.New(perr.Invalid, "PLUGINHOST_METRIC_NAME_REQUIRED")
	}
	s.obs.Meter.Observe(req.Name, req.Value, req.Labels...)
	return nil
}

// GetConfigurationResult is GetConfiguration's output — opaque JSON values,
// matching the plugin's own configuration ([05 §3.10]).
type GetConfigurationResult struct {
	Values []byte
}

// GetConfiguration implements [05 §3.5.1]'s GetConfiguration host service,
// narrower than [05 §3.10]'s full schema/value split — see the package doc
// comment for why: no plugin configuration schema exists anywhere in this
// codebase to validate against yet, so this returns the tenant's
// composition-class configuration (internal/app/config, ClassComposition
// — "enabled plugins and pipeline overrides") opaquely, as JSON, rather
// than filtered to a per-plugin schema. SchemaRef is accepted on the
// request (matching the wire contract) but not yet used to filter the
// result — a named, not silent, gap: once a plugin can declare a
// configuration schema, this is the method that gains the filter step.
func (s *Service) GetConfiguration(ctx context.Context, ec *execctx.ExecutionContext, schemaRef string) (GetConfigurationResult, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "pluginhost.GetConfiguration")
	defer span.End()

	snap, err := s.configs.Resolve(ctx, ec, domcfg.ClassComposition)
	if err != nil {
		return GetConfigurationResult{}, err
	}

	// map[string]string always marshals — no cycles, no unsupported types.
	values, _ := json.Marshal(snap.Config.Behaviors)
	return GetConfigurationResult{Values: values}, nil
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
