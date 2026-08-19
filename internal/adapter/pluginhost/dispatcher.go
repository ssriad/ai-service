// dispatcher.go is the concrete, plugin-sourced implementation of two
// ports this platform has carried as injected interfaces since increments
// 6-8: internal/app/toolexec.Dispatcher (a resolved TOOL's out-of-process
// call) and internal/app/pluginhost.CapabilityInvoker (an already-resolved
// CAPABILITY's dispatch, called from InvokeCapability). Both boil down to
// the same real operation — call a live plugin instance's
// ports.PluginInstancePort.Invoke — so one type, PluginDispatcher,
// implements both interfaces rather than duplicating the lookup logic.
//
// The lookup this file performs — "given a tool/capability, which running
// instance implements it" — has no home anywhere else in the codebase.
// internal/domain/toolreg.Registration carries only a tool.Tool, with no
// instance linkage (tool.ID is documented as OPAQUE to every layer above
// the Tool Registry); internal/domain/capreg.Registry answers "which
// PluginVersion is Active for this capability" but was never asked to
// return a live CONNECTION, only a domain value. PluginDispatcher owns the
// one additional fact neither of those two packages holds: the map from a
// tool ID to the (capability ID, capability version) it was registered
// under, populated by RegisterTool — called at the same hot-plug moment a
// plugin-sourced tool.Tool is registered into toolreg.Registry (that
// registration call site does not exist yet either; the Lifecycle Manager,
// [05 §3.4.1], is a separate, later increment).
package pluginhost

import (
	"context"
	"sync"
	"time"

	apppluginhost "github.com/airuntime/platform/internal/app/pluginhost"
	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// CapabilityRegistrySource mirrors internal/app/pluginhost's own port —
// declared again here (not imported) because this package must not create
// an import cycle back to internal/app/pluginhost's dependents; the two
// interfaces are structurally identical by design, matching the "port
// per consumer, not a shared interface package" discipline used
// throughout this platform.
type CapabilityRegistrySource interface {
	Snapshot() capreg.Registry
}

// toolBinding is what RegisterTool records: which capability, at which
// version, a given tool ID was registered against.
type toolBinding struct {
	capabilityID      capability.ID
	capabilityVersion string
}

// PluginDispatcher implements both internal/app/toolexec.Dispatcher and
// internal/app/pluginhost.CapabilityInvoker over real plugin instances,
// via an InstanceDirectory (live connections) and a CapabilityRegistrySource
// (which instance is currently Active for a capability).
var (
	_ apptoolexec.Dispatcher          = (*PluginDispatcher)(nil)
	_ apppluginhost.CapabilityInvoker = (*PluginDispatcher)(nil)
)

type PluginDispatcher struct {
	directory *InstanceDirectory
	registry  CapabilityRegistrySource
	sessions  SessionStore
	timeout   time.Duration

	mu    sync.RWMutex
	tools map[tool.ID]toolBinding
}

// DispatcherConfig is PluginDispatcher's construction input.
type DispatcherConfig struct {
	// RequestTimeout bounds every dispatched call when the caller's own
	// context carries no deadline — the same "never unbounded" rule
	// client.go's own Config.RequestTimeout enforces one layer down.
	RequestTimeout time.Duration
}

// NewPluginDispatcher constructs a PluginDispatcher.
func NewPluginDispatcher(cfg DispatcherConfig, directory *InstanceDirectory, registry CapabilityRegistrySource, sessions SessionStore) (*PluginDispatcher, error) {
	if cfg.RequestTimeout <= 0 {
		return nil, perr.New(perr.Invalid, "PLUGINDISPATCHER_REQUEST_TIMEOUT_REQUIRED")
	}
	if directory == nil {
		return nil, perr.New(perr.Invalid, "PLUGINDISPATCHER_DIRECTORY_REQUIRED")
	}
	if registry == nil {
		return nil, perr.New(perr.Invalid, "PLUGINDISPATCHER_REGISTRY_REQUIRED")
	}
	if sessions == nil {
		return nil, perr.New(perr.Invalid, "PLUGINDISPATCHER_SESSIONS_REQUIRED")
	}
	return &PluginDispatcher{
		directory: directory, registry: registry, sessions: sessions, timeout: cfg.RequestTimeout,
		tools: make(map[tool.ID]toolBinding),
	}, nil
}

// RegisterTool records which capability (and version) a plugin-sourced
// tool ID was registered under — the missing link toolreg.Registration
// does not carry. Called at hot-plug registration time (not yet wired to
// any caller; see the package doc comment).
func (d *PluginDispatcher) RegisterTool(id tool.ID, capabilityID capability.ID, capabilityVersion string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tools[id] = toolBinding{capabilityID: capabilityID, capabilityVersion: capabilityVersion}
}

// DeregisterTool removes a tool's capability binding — called when a
// plugin-sourced tool is withdrawn (its owning PluginVersion leaves a
// routable state, [05 §3.4]).
func (d *PluginDispatcher) DeregisterTool(id tool.ID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.tools, id)
}

// Dispatch implements internal/app/toolexec.Dispatcher.
func (d *PluginDispatcher) Dispatch(ctx context.Context, ec *execctx.ExecutionContext, toolID tool.ID, arguments []byte) ([]byte, error) {
	d.mu.RLock()
	binding, ok := d.tools[toolID]
	d.mu.RUnlock()
	if !ok {
		return nil, perr.New(perr.FailedPrecondition, "PLUGINDISPATCHER_TOOL_NOT_REGISTERED")
	}
	return d.invoke(ctx, ec, binding.capabilityID, binding.capabilityVersion, arguments)
}

// Invoke implements internal/app/pluginhost.CapabilityInvoker. Unlike
// Dispatch, InvokeCapability's caller supplies only a capability ID with no
// version pinned by this call (the version was pinned earlier, at
// ResolveCapability time, and travels inside the binding token the app
// service already validated before reaching here) — so this resolves
// whichever version is CURRENTLY ROUTABLE for the capability, the same
// step-2 rule capreg.Registry.Resolve itself applies.
func (d *PluginDispatcher) Invoke(ctx context.Context, ec *execctx.ExecutionContext, capabilityID capability.ID, arguments []byte) (apppluginhost.InvokeResult, error) {
	version, instance, err := d.resolveRoutableInstance(capabilityID)
	if err != nil {
		return apppluginhost.InvokeResult{}, err
	}
	payload, err := d.invokeInstance(ctx, ec, instance, capabilityID, version, arguments)
	if err != nil {
		return apppluginhost.InvokeResult{}, err
	}
	return apppluginhost.InvokeResult{Payload: payload}, nil
}

// invoke resolves capabilityID@capabilityVersion to its OWNING instance —
// exact version match, since a Dispatch call is always for a version
// pinned earlier (Tool Registry resolution, [09 §3.6.1]) — then dispatches
// to it.
func (d *PluginDispatcher) invoke(ctx context.Context, ec *execctx.ExecutionContext, capabilityID capability.ID, capabilityVersion string, arguments []byte) ([]byte, error) {
	instance, ok := d.resolveExactInstance(capabilityID, capabilityVersion)
	if !ok {
		return nil, perr.New(perr.FailedPrecondition, "PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE")
	}
	return d.invokeInstance(ctx, ec, instance, capabilityID, capabilityVersion, arguments)
}

// resolveExactInstance finds the instance whose registered capabilities
// include EXACTLY capabilityID@capabilityVersion, among ROUTABLE versions
// only ([05 §3.4] "Quarantined... capabilities leave the catalogue" — an
// unroutable version must not be dispatched to even if its instance
// connection is technically still present in the directory).
func (d *PluginDispatcher) resolveExactInstance(capabilityID capability.ID, capabilityVersion string) (capreg.InstanceID, bool) {
	for _, v := range d.registry.Snapshot().Versions() {
		if !v.State().Routable() || string(v.Version()) != capabilityVersion {
			continue
		}
		for _, desc := range v.Capabilities() {
			if desc.ID() == capabilityID {
				return v.Instance(), true
			}
		}
	}
	return "", false
}

// resolveRoutableInstance finds the (version, instance) currently ROUTABLE
// for capabilityID, with no version pinned by the caller — used only by
// Invoke (InvokeCapability's path), where the pin already happened earlier
// and this call trusts the app service's own binding validation rather
// than re-deriving it.
func (d *PluginDispatcher) resolveRoutableInstance(capabilityID capability.ID) (string, capreg.InstanceID, error) {
	for _, v := range d.registry.Snapshot().Versions() {
		if !v.State().Routable() {
			continue
		}
		for _, desc := range v.Capabilities() {
			if desc.ID() == capabilityID {
				return string(v.Version()), v.Instance(), nil
			}
		}
	}
	return "", "", perr.New(perr.FailedPrecondition, "PLUGINDISPATCHER_CAPABILITY_NOT_ROUTABLE")
}

// invokeInstance is the one place that actually calls a live connection —
// brackets the call with SessionStore.Begin/End so the instance's own
// host-service callbacks during this invocation resolve against the SAME
// narrowed context it was just dispatched under (the mechanism
// hostserver.go's HostServer was built to consume), then tears the session
// down unconditionally once the call returns.
func (d *PluginDispatcher) invokeInstance(ctx context.Context, ec *execctx.ExecutionContext, instance capreg.InstanceID, capabilityID capability.ID, capabilityVersion string, arguments []byte) ([]byte, error) {
	conn, ok := d.directory.Get(instance)
	if !ok {
		return nil, errInstanceNotConnected
	}

	d.sessions.Begin(instance, ec)
	defer d.sessions.End(instance)

	ctx, cancel := d.boundTimeout(ctx)
	defer cancel()

	return conn.Invoke(ctx, ec, ports.PluginInvocation{
		CapabilityID: capabilityID, CapabilityVersion: capabilityVersion,
		Arguments: arguments, Context: narrowedContextFrom(ctx, ec),
	})
}

// boundTimeout mirrors client.go's own rule: never extend a caller's
// deadline, only ever bound it.
func (d *PluginDispatcher) boundTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d.timeout)
}

// narrowedContextFrom projects an ExecutionContext to the port-level
// NarrowedContext a dispatch call sends onward ([05 §3.6]'s field table).
// RecursionDepth is always 0 here — ExecutionContext carries no recursion
// depth field today (a genuine gap flagged since increment 6 part 3, not
// silently invented here); a real bound on plugin→host→plugin chains needs
// a canonical-contract change to ExecutionContext itself, which is outside
// this adapter's authority to make.
func narrowedContextFrom(ctx context.Context, ec *execctx.ExecutionContext) ports.NarrowedContext {
	var deadlineMs int64
	if dl, ok := ctx.Deadline(); ok {
		deadlineMs = dl.UnixMilli()
	}
	return ports.NarrowedContext{
		TenantID: ec.Tenant().String(), PrincipalSubject: ec.Principal().Subject,
		GrantedScopes: ec.Principal().Scopes, CorrelationID: ec.Correlation(),
		DeadlineUnixMillis: deadlineMs, BudgetCostMicros: ec.Budget().CostLimitMicros,
		RecursionDepth: 0,
	}
}
