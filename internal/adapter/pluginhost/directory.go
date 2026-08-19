package pluginhost

import (
	"context"
	"sync"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/capreg"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// InstanceDirectory is the "Plugin Host Client" connection registry
// ([05 §3.5]'s diagram: "Plugin Host Client — proxy · breaker · budget ·
// context narrowing") — the live map from a running plugin instance's
// identity to the dialed connection that reaches it. It holds NO lifecycle
// logic of its own (admission, health probing, hot-plug sequencing —
// [05 §3.4.1]'s Lifecycle Manager is a separate, not-yet-built component);
// this is only the address book a Dispatcher consults to turn "which
// instance serves this capability" into "a live ports.PluginInstancePort to
// call."
//
// Registration is deliberately NOT wired to any hot-plug event yet — a
// caller (today, only tests; eventually the Lifecycle Manager) calls
// Register/Deregister directly. That is a real, named gap, not a silent
// one: see PluginDispatcher's package-level doc comment.
type InstanceDirectory struct {
	mu        sync.RWMutex
	instances map[capreg.InstanceID]ports.PluginInstancePort
}

// NewInstanceDirectory constructs an empty directory.
func NewInstanceDirectory() *InstanceDirectory {
	return &InstanceDirectory{instances: make(map[capreg.InstanceID]ports.PluginInstancePort)}
}

// Register records the live connection for a running instance, replacing
// any prior connection for the same instance ID. Implements
// internal/app/lifecycle.InstanceRegistrar — carries (ctx, ec) per that
// interface's signature convention even though this operation is pure map
// mutation with no I/O of its own; neither parameter is used here.
func (d *InstanceDirectory) Register(ctx context.Context, ec *execctx.ExecutionContext, instance capreg.InstanceID, conn ports.PluginInstancePort) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.instances[instance] = conn
}

// Deregister removes an instance's connection — called once the instance is
// retired ([05 §3.4] Retired: "Instance torn down"), so a later lookup
// fails closed rather than reaching a dead process.
func (d *InstanceDirectory) Deregister(instance capreg.InstanceID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.instances, instance)
}

// Get resolves the live connection for a running instance.
func (d *InstanceDirectory) Get(instance capreg.InstanceID) (ports.PluginInstancePort, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	conn, ok := d.instances[instance]
	return conn, ok
}

// errInstanceNotConnected is returned when a capability resolves to an
// instance ID the directory holds no live connection for — a real,
// distinguishable failure (the registry and the directory have drifted
// apart), never silently treated as "unhealthy" the way a transport-level
// health check failure is ([05 §3.4]'s health signal is a DIFFERENT
// concern from "do we even have a connection").
var errInstanceNotConnected = perr.New(perr.Unavailable, "PLUGINHOST_INSTANCE_NOT_CONNECTED")
