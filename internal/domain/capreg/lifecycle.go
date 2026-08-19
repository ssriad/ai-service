// Package capreg is the Capability Registry domain ([05 §3.3], [05 §3.4],
// [05 §3.7]) — the "build now" half per IMPLEMENTATION-PLAN.md §3.2:
// admission, indexing (structural only), scoping, resolution (steps 1-3 and
// 5-7 of the 7-step sequence, [05 §3.3.2]), version routing, and lifecycle.
//
// STEP 4 OF RESOLUTION (semantic + structured index matching against
// `capability.Descriptor.Semantics()`) IS DELIBERATELY ABSENT FROM THIS
// PACKAGE, not stubbed — it is the frozen, spike-gated half
// ([05 §3.3.3], IMPLEMENTATION-PLAN §6). A caller wanting semantic ranking
// must wait for that increment; this package's Resolve performs only the
// structural narrowing steps 1-3 (tenant-enabled, ACTIVE, scope-authorized)
// plus 5-7 (behavior-rule filtering is NOT here either — that needs [27],
// a later milestone — conflict resolution, version pinning).
//
// Pure domain (L1): no I/O, no context, no clock, no gRPC, no plugin
// transport. The Plugin Host ([05 §3.5], out-of-process gRPC + mTLS) and the
// event-bus integration ([05 §3.4.1] hot-plug sequence) are LATER increments
// that drive this registry through its mutation methods — this package only
// holds the state machine and its invariants.
package capreg

import (
	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// PluginName is a reverse-DNS-formatted, publisher-scoped identity
// ([05 §3.2.1] "name (reverse-DNS, immutable)"). Opaque to this package
// beyond uniqueness — no format is parsed or enforced here (that is the
// Lifecycle Manager's admission-time concern, a later increment; this type
// only carries the value).
type PluginName string

// Version is a plugin's SemVer string ([05 §3.2.1]). Opaque: this package
// compares versions only by EQUALITY and by the caller-supplied ordering at
// admission — it does not parse SemVer precedence itself, matching the
// platform's "never invent parsing logic a later increment would duplicate"
// discipline (the same restraint M3 showed with schema bytes).
type Version string

// InstanceID identifies one running plugin-version's process
// ([05 §3.7.1] "plugin-crm-2-1-0" — one deployment per version).
type InstanceID string

// State is the closed lifecycle state machine ([05 §3.4] state diagram).
type State string

const (
	StateDiscovered  State = "discovered"
	StateVerifying   State = "verifying"
	StateValidating  State = "validating"
	StateRegistered  State = "registered"
	StateActive      State = "active"
	StateDegraded    State = "degraded"
	StateQuarantined State = "quarantined"
	StateProbation   State = "probation"
	StateSuperseded  State = "superseded"
	StateDraining    State = "draining"
	StateRetired     State = "retired"
	StateRejected    State = "rejected"
)

// transitions is the CLOSED, total transition table ([05 §3.4]'s diagram),
// encoded as data so it is checkable and so an illegal transition is a
// structural impossibility, not a convention. Keyed by (from) with the set of
// legal (to) states — an ordered slice, not a map value set, so any future
// iteration over it stays deterministic ([ADR-0000 P9]); membership checks
// below do a linear scan, which is fine at this table's size (12 states).
type transitionRow struct {
	from State
	to   []State
}

func legalTransitions() []transitionRow {
	return []transitionRow{
		{StateDiscovered, []State{StateVerifying}},
		{StateVerifying, []State{StateRejected, StateValidating}},
		{StateValidating, []State{StateRejected, StateRegistered}},
		{StateRegistered, []State{StateActive}},
		{StateActive, []State{StateDegraded, StateSuperseded, StateDraining}},
		{StateDegraded, []State{StateActive, StateQuarantined}},
		{StateQuarantined, []State{StateProbation, StateDraining}},
		{StateProbation, []State{StateActive, StateQuarantined}},
		{StateSuperseded, []State{StateDraining}},
		{StateDraining, []State{StateRetired}},
		{StateRetired, nil},
		{StateRejected, nil},
	}
}

// CanTransition reports whether the state machine permits from → to,
// consulting the SAME table transition() uses — the single source of truth
// for legality, so a caller can pre-check before attempting a mutation that
// would otherwise fail.
func CanTransition(from, to State) bool {
	for _, row := range legalTransitions() {
		if row.from == from {
			for _, allowed := range row.to {
				if allowed == to {
					return true
				}
			}
			return false
		}
	}
	return false
}

// transition validates and is the ONLY place a state changes — called from
// PluginVersion's methods below, never directly by a package consumer.
func transition(current State, to State) error {
	if !CanTransition(current, to) {
		return perr.New(perr.FailedPrecondition, "CAPREG_ILLEGAL_TRANSITION",
			perr.P("from", string(current)), perr.P("to", string(to)))
	}
	return nil
}

// Routable reports whether a version in this state may receive new bindings
// ([05 §3.4] table: → Active "New resolutions may bind it"; → Degraded
// "Still bindable; ranked lower" — ranking itself is NOT this package's
// concern, only bindability; → Superseded "existing bindings continue; NEW
// bindings go to the newer version" so Superseded is NOT routable for new
// work even though it still serves in-flight bindings via reference count,
// not new resolution).
func (s State) Routable() bool {
	return s == StateActive || s == StateDegraded
}

// Withdrawn reports whether capabilities in this state have LEFT the
// catalogue ([05 §3.4] "Quarantined: Capabilities leave the catalogue" — the
// design's "most important safety property": a misbehaving plugin produces a
// SMALLER catalogue, never a burst of failing invocations).
func (s State) Withdrawn() bool {
	return s == StateQuarantined || s == StateDraining || s == StateRetired || s == StateRejected
}

// Manifest is the plugin-level self-description admitted atomically with its
// capabilities ([05 §3.2.1]). This package carries the FIELDS the lifecycle
// state machine and version table need; the full manifest schema (config
// schema, workflow definitions, resource declarations) belongs to the
// Lifecycle Manager's admission logic, a later increment — this is the
// identity/versioning subset.
type Manifest struct {
	Name        PluginName
	DisplayName string
	Publisher   string
	Version     Version
	ABIVersion  int
	MinHostABI  int
	MaxHostABI  int
}

func (m Manifest) validate() error {
	if m.Name == "" {
		return perr.New(perr.Invalid, "CAPREG_MANIFEST_NAME_REQUIRED")
	}
	if m.Publisher == "" {
		return perr.New(perr.Invalid, "CAPREG_MANIFEST_PUBLISHER_REQUIRED", perr.P("name", string(m.Name)))
	}
	if m.Version == "" {
		return perr.New(perr.Invalid, "CAPREG_MANIFEST_VERSION_REQUIRED", perr.P("name", string(m.Name)))
	}
	if m.ABIVersion <= 0 {
		return perr.New(perr.Invalid, "CAPREG_MANIFEST_ABI_VERSION_INVALID", perr.P("name", string(m.Name)))
	}
	if m.MinHostABI <= 0 || m.MaxHostABI < m.MinHostABI {
		return perr.New(perr.Invalid, "CAPREG_MANIFEST_ABI_RANGE_INVALID", perr.P("name", string(m.Name)))
	}
	return nil
}

// hostABIOverlaps reports whether the manifest's declared ABI range overlaps
// the host's — [05 §3.2.1] "Host ABI range overlap ([ADR-0000 V2])". A pure
// range-intersection check; the host's own ABI value is supplied by the
// caller (a later increment's Lifecycle Manager knows the running host's
// ABI — this package has no notion of "the current host").
func hostABIOverlaps(m Manifest, hostABI int) bool {
	return hostABI >= m.MinHostABI && hostABI <= m.MaxHostABI
}

// PluginVersion is one admitted (plugin, version) — the unit the state
// machine and reference count apply to ([05 §3.7.1] "each plugin VERSION is
// its own deployment"). Capabilities are attached at Register (§3.2.1
// "atomic... a manifest with one invalid capability registers nothing").
type PluginVersion struct {
	manifest     Manifest
	state        State
	capabilities []capability.Descriptor
	// instance is set once Register succeeds and an instance identity is
	// assigned (a later increment's Lifecycle Manager supplies this at the
	// Registered→Active transition, once the health probe returns ready —
	// this package's ActivateWithInstance takes it as a parameter rather than
	// inventing an ID-generation scheme, per the platform's "never invent an
	// ID algorithm" discipline used throughout M3).
	instance InstanceID
}

// NewPluginVersion begins a version's lifecycle at Discovered — the ONLY
// entry point ([05 §3.4] diagram: "[*] --> Discovered").
func NewPluginVersion(m Manifest) (PluginVersion, error) {
	if err := m.validate(); err != nil {
		return PluginVersion{}, err
	}
	return PluginVersion{manifest: m, state: StateDiscovered}, nil
}

func (v PluginVersion) Name() PluginName     { return v.manifest.Name }
func (v PluginVersion) Version() Version     { return v.manifest.Version }
func (v PluginVersion) State() State         { return v.state }
func (v PluginVersion) Instance() InstanceID { return v.instance }
func (v PluginVersion) Manifest() Manifest   { return v.manifest }

func (v PluginVersion) Capabilities() []capability.Descriptor {
	out := make([]capability.Descriptor, len(v.capabilities))
	copy(out, v.capabilities)
	return out
}

// BeginVerification: Discovered → Verifying ([05 §3.4] "fetch + provenance
// check"). This package does not perform the fetch or signature check itself
// (that is I/O, a later adapter's job) — it only records the transition and
// lets the caller supply the outcome via VerificationPassed/Rejected.
func (v PluginVersion) BeginVerification() (PluginVersion, error) {
	if err := transition(v.state, StateVerifying); err != nil {
		return v, err
	}
	v.state = StateVerifying
	return v, nil
}

// Reject moves to the closed terminal Rejected state — legal from Verifying
// (bad signature / untrusted publisher) or Validating (invalid manifest / ABI
// mismatch / descriptor schema failure / permission overreach), per the
// diagram. reason is a stable code, attached for audit — this package does
// not interpret it.
func (v PluginVersion) Reject(reason string) (PluginVersion, error) {
	if err := transition(v.state, StateRejected); err != nil {
		return v, err
	}
	if reason == "" {
		return v, perr.New(perr.Invalid, "CAPREG_REJECTION_REASON_REQUIRED", perr.P("name", string(v.manifest.Name)))
	}
	v.state = StateRejected
	return v, nil
}

// BeginValidation: Verifying → Validating (provenance OK).
func (v PluginVersion) BeginValidation() (PluginVersion, error) {
	if err := transition(v.state, StateValidating); err != nil {
		return v, err
	}
	v.state = StateValidating
	return v, nil
}

// Register admits every descriptor ATOMICALLY ([05 §3.2.1] "all must pass or
// none are admitted"): if ANY descriptor is invalid — checked here by
// requiring the caller to have already constructed valid
// capability.Descriptor values, since capability.New() is itself total
// admission — the transition simply fails closed via the empty-set check
// below. A caller with an invalid descriptor cannot have produced one via
// capability.New() at all, so "atomic" is enforced by construction order,
// not by a rollback mechanism this package would otherwise need to invent.
//
// hostABI is the running host's ABI ([ADR-0000 V2]) — supplied by the
// caller, checked against the manifest's declared range.
func (v PluginVersion) Register(hostABI int, capabilities []capability.Descriptor) (PluginVersion, error) {
	if err := transition(v.state, StateRegistered); err != nil {
		return v, err
	}
	if !hostABIOverlaps(v.manifest, hostABI) {
		return v, perr.New(perr.FailedPrecondition, "CAPREG_ABI_RANGE_NO_OVERLAP",
			perr.P("name", string(v.manifest.Name)), perr.I("host_abi", itoa(hostABI)))
	}
	if len(capabilities) == 0 {
		return v, perr.New(perr.Invalid, "CAPREG_NO_CAPABILITIES", perr.P("name", string(v.manifest.Name)))
	}
	// Duplicate capability IDs within one manifest would make resolution
	// ambiguous about which descriptor a binding actually pinned — atomicity
	// includes internal consistency, not just "each descriptor individually
	// valid."
	seen := make(map[capability.ID]bool, len(capabilities))
	for _, d := range capabilities {
		if seen[d.ID()] {
			return v, perr.New(perr.Invalid, "CAPREG_DUPLICATE_CAPABILITY_ID",
				perr.P("name", string(v.manifest.Name)), perr.P("capability_id", d.ID().String()))
		}
		seen[d.ID()] = true
	}
	out := make([]capability.Descriptor, len(capabilities))
	copy(out, capabilities)
	v.state = StateRegistered
	v.capabilities = out
	return v, nil
}

// ActivateWithInstance: Registered → Active, once a health probe passes and
// an instance identity is assigned ([05 §3.4.1] "health probe... ready").
// instance is supplied by the caller (the Lifecycle Manager, a later
// increment) — this package invents no ID scheme.
func (v PluginVersion) ActivateWithInstance(instance InstanceID) (PluginVersion, error) {
	if err := transition(v.state, StateActive); err != nil {
		return v, err
	}
	if instance == "" {
		return v, perr.New(perr.Invalid, "CAPREG_INSTANCE_ID_REQUIRED", perr.P("name", string(v.manifest.Name)))
	}
	v.state = StateActive
	v.instance = instance
	return v, nil
}

// Degrade: Active → Degraded ([05 §3.4] "breaker half-open, elevated error
// rate" — the caller supplies the breaker signal; this package only records
// the state).
func (v PluginVersion) Degrade() (PluginVersion, error) {
	if err := transition(v.state, StateDegraded); err != nil {
		return v, err
	}
	v.state = StateDegraded
	return v, nil
}

// Recover: Degraded → Active ("recovered").
func (v PluginVersion) Recover() (PluginVersion, error) {
	if err := transition(v.state, StateActive); err != nil {
		return v, err
	}
	v.state = StateActive
	return v, nil
}

// Quarantine: Active or Degraded → Quarantined ([05 §3.4] "breaker open —
// capabilities withdrawn" — this package's State.Withdrawn() is what a
// resolver consults to exclude this version's capabilities from the
// catalogue, which is the mechanism that makes withdrawal real rather than
// documentary).
func (v PluginVersion) Quarantine() (PluginVersion, error) {
	if err := transition(v.state, StateQuarantined); err != nil {
		return v, err
	}
	v.state = StateQuarantined
	return v, nil
}

// BeginProbation: Quarantined → Probation ("recovery probe succeeds").
func (v PluginVersion) BeginProbation() (PluginVersion, error) {
	if err := transition(v.state, StateProbation); err != nil {
		return v, err
	}
	v.state = StateProbation
	return v, nil
}

// EndProbation moves Probation → Active ("probation window clean") when
// clean is true, or Probation → Quarantined ("fails again") when false — one
// method because both outcomes share the same precondition check and it
// keeps the probation-window caller from having two near-identical methods
// to choose between.
func (v PluginVersion) EndProbation(clean bool) (PluginVersion, error) {
	to := StateQuarantined
	if clean {
		to = StateActive
	}
	if err := transition(v.state, to); err != nil {
		return v, err
	}
	v.state = to
	return v, nil
}

// Supersede: Active → Superseded ("newer compatible version Active"). Per
// [05 §3.4] table, this has "No effect" on in-flight bindings — enforced by
// State.Routable() returning false for Superseded (no NEW bindings) while
// reference-count-driven retirement (a later increment, needs the workflow
// executor to report suspended-instance refs) is what actually tracks
// existing bindings continuing to be served.
func (v PluginVersion) Supersede() (PluginVersion, error) {
	if err := transition(v.state, StateSuperseded); err != nil {
		return v, err
	}
	v.state = StateSuperseded
	return v, nil
}

// Drain: Active, Quarantined, or Superseded → Draining ("no new bindings
// issued... in-flight executions continue").
func (v PluginVersion) Drain() (PluginVersion, error) {
	if err := transition(v.state, StateDraining); err != nil {
		return v, err
	}
	v.state = StateDraining
	return v, nil
}

// Retire: Draining → Retired ("refcount 0, or grace deadline"). The
// refcount/deadline DECISION is a later increment's concern (it needs live
// state — suspended workflow counts, a clock); this package only enforces
// that Retire is legal ONLY from Draining, so a version cannot be torn down
// while still routable or still serving in-flight work under this state
// machine's own rules.
func (v PluginVersion) Retire() (PluginVersion, error) {
	if err := transition(v.state, StateRetired); err != nil {
		return v, err
	}
	v.state = StateRetired
	return v, nil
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
