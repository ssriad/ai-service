package pluginhost

import (
	"sync"
	"time"

	"github.com/airuntime/platform/internal/app/pluginhost"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/platform/clock"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// entry is one issued binding token's server-side record — the ONLY place
// a token's validity is established; the token's own bytes carry no
// meaning ([internal/app/pluginhost.BindingToken]'s doc comment).
type entry struct {
	capabilityID      capability.ID
	capabilityVersion string
	principalSubject  string
	expiresAt         time.Time
}

// BindingStore is the concrete, in-process implementation of
// app/pluginhost.Bindings. Bounded by TTL expiry — an issued-but-never-used
// binding must not accumulate forever ([ADR-0000 P6] everything bounded).
//
// In-process only, matching the current single-runtime-instance deployment
// this platform ships at ([01 §3.10]'s cardinality-one discussion) — a
// later increment moves this to a shared store (Redis, mirroring the M3
// stream-resume buffer's own in-process→Redis evolution) if the runtime is
// ever horizontally scaled with a plugin's ResolveCapability and
// InvokeCapability landing on different pods. Flagged, not silently
// assumed permanent.
type BindingStore struct {
	ttl   time.Duration
	clock clock.Clock

	mu      sync.Mutex
	entries map[pluginhost.BindingToken]entry
}

// BindingStoreConfig is BindingStore's construction input.
type BindingStoreConfig struct {
	// TTL bounds how long an issued binding remains valid before it must be
	// re-resolved — matching [05 §3.3.2]'s "pinned" property having a
	// lifetime, not being valid indefinitely (an indefinitely-valid binding
	// would let a plugin invoke a capability long after the authorization
	// context that produced it may have changed).
	TTL time.Duration
}

// NewBindingStore constructs a BindingStore. Fails closed on a missing TTL
// — no default that would make bindings unbounded ([ADR-0000 P8]).
func NewBindingStore(cfg BindingStoreConfig, c clock.Clock) (*BindingStore, error) {
	if cfg.TTL <= 0 {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_BINDING_TTL_REQUIRED")
	}
	if c == nil {
		return nil, perr.New(perr.Invalid, "PLUGINHOST_CLOCK_REQUIRED")
	}
	return &BindingStore{ttl: cfg.TTL, clock: c, entries: make(map[pluginhost.BindingToken]entry)}, nil
}

var _ pluginhost.Bindings = (*BindingStore)(nil)

// Issue implements pluginhost.Bindings.
func (s *BindingStore) Issue(token pluginhost.BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[token] = entry{
		capabilityID: capabilityID, capabilityVersion: capabilityVersion,
		principalSubject: principalSubject, expiresAt: s.clock.Now().Add(s.ttl),
	}
}

// Validate reports whether token is a live, unexpired binding issued to
// principalSubject for exactly (capabilityID, capabilityVersion) — the
// full re-check a later increment's InvokeCapability performs before
// dispatch. A mismatch on ANY field (principal, capability, version) or an
// expired/unknown token is treated identically: invalid. This is
// deliberately NOT more informative to the caller than "invalid" — telling
// a plugin WHY a forged or expired token failed would hand back exactly
// the information a confused-deputy attempt would want.
func (s *BindingStore) Validate(token pluginhost.BindingToken, capabilityID capability.ID, capabilityVersion string, principalSubject string) bool {
	s.mu.Lock()
	e, ok := s.entries[token]
	s.mu.Unlock()
	if !ok {
		return false
	}
	if s.clock.Now().After(e.expiresAt) {
		return false
	}
	return e.capabilityID == capabilityID && e.capabilityVersion == capabilityVersion && e.principalSubject == principalSubject
}

// Sweep removes expired entries — called on an operator-owned interval by a
// composition root, matching [14 increment 11]'s cache eviction pattern
// (bounded store, explicit sweep, no background goroutine this package
// starts on its own — starting one would be an unbounded lifetime
// commitment this small package should not make for its caller).
func (s *BindingStore) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	for token, e := range s.entries {
		if now.After(e.expiresAt) {
			delete(s.entries, token)
		}
	}
}

// Len reports the current entry count — for tests and operator metrics.
func (s *BindingStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}
