package pluginhost

import (
	"sync"

	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Session is the narrowed context a running plugin instance is currently
// authorized under — the SERVER-SIDE record HostServer looks up on every
// inbound host-service call, rather than trusting anything the plugin's
// own request message asserts ([05 §3.6] "Re-validation on receipt is
// mandatory").
//
// This exists because of a real asymmetry in the frozen airuntime.plugin.v1
// wire contract: ResolveCapabilityRequest carries an explicit context field
// a plugin re-supplies, but InvokeCapabilityRequest, PublishEventRequest,
// LogRequest, RecordMetricRequest, and GetConfigurationRequest carry none —
// there is nothing in those 5 request bodies to re-validate against. The
// resolution: the host itself tracks each live instance's current narrowed
// context, set at DISPATCH time (immediately before the host calls that
// instance's PluginService.Invoke, which is what triggers this instance to
// call back through HostService) and looked up by instance identity on
// every callback, rather than reconstructed from the request.
type Session struct {
	Context *execctx.ExecutionContext
}

// SessionStore is the port HostServer resolves a calling instance's current
// session through. Kept as an interface (like Bindings in
// internal/app/pluginhost) so the concrete in-process implementation below
// can later be swapped for a distributed one without changing the server.
type SessionStore interface {
	// Begin records instance's session for the duration of one dispatch —
	// called by the (not yet built) concrete Dispatcher immediately before
	// invoking the plugin, so any host-service callback the plugin makes
	// during that invocation resolves against the SAME narrowed context the
	// plugin itself was just handed.
	Begin(instance capreg.InstanceID, ec *execctx.ExecutionContext)
	// End clears the session — called by the same Dispatcher once the
	// invocation completes, so a session never outlives the call that
	// created it and a later, unrelated callback from the same instance
	// (outside any active dispatch) finds nothing to resolve.
	End(instance capreg.InstanceID)
	// Get resolves the current session for instance, if one is active.
	Get(instance capreg.InstanceID) (Session, bool)
}

// InMemorySessions is the in-process SessionStore implementation — bounded
// by this platform's current cardinality-one deployment, the same
// explicitly-flagged limitation BindingStore documents (bindings.go): not
// assumed to survive horizontal scaling without a later shared-store
// increment.
type InMemorySessions struct {
	mu       sync.RWMutex
	sessions map[capreg.InstanceID]Session
}

// NewInMemorySessions constructs an empty session store.
func NewInMemorySessions() *InMemorySessions {
	return &InMemorySessions{sessions: make(map[capreg.InstanceID]Session)}
}

var _ SessionStore = (*InMemorySessions)(nil)

func (s *InMemorySessions) Begin(instance capreg.InstanceID, ec *execctx.ExecutionContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[instance] = Session{Context: ec}
}

func (s *InMemorySessions) End(instance capreg.InstanceID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, instance)
}

func (s *InMemorySessions) Get(instance capreg.InstanceID) (Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[instance]
	return sess, ok
}
