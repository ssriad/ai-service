package capreg

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validManifest() Manifest {
	return Manifest{
		Name: "com.example.crm", Publisher: "example", Version: "2.1.0",
		ABIVersion: 3, MinHostABI: 1, MaxHostABI: 3,
	}
}

func validDescriptor(t *testing.T, id capability.ID) capability.Descriptor {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: id, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test capability", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestNewPluginVersion_StartsDiscovered(t *testing.T) {
	v, err := NewPluginVersion(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	if v.State() != StateDiscovered {
		t.Fatalf("state = %q, want discovered", v.State())
	}
}

func TestNewPluginVersion_ManifestValidation(t *testing.T) {
	table := []struct {
		name string
		mut  func(*Manifest)
		code string
	}{
		{"missing_name", func(m *Manifest) { m.Name = "" }, "CAPREG_MANIFEST_NAME_REQUIRED"},
		{"missing_publisher", func(m *Manifest) { m.Publisher = "" }, "CAPREG_MANIFEST_PUBLISHER_REQUIRED"},
		{"missing_version", func(m *Manifest) { m.Version = "" }, "CAPREG_MANIFEST_VERSION_REQUIRED"},
		{"zero_abi", func(m *Manifest) { m.ABIVersion = 0 }, "CAPREG_MANIFEST_ABI_VERSION_INVALID"},
		{"zero_min_abi", func(m *Manifest) { m.MinHostABI = 0 }, "CAPREG_MANIFEST_ABI_RANGE_INVALID"},
		{"max_below_min", func(m *Manifest) { m.MinHostABI = 5; m.MaxHostABI = 2 }, "CAPREG_MANIFEST_ABI_RANGE_INVALID"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			m := validManifest()
			tc.mut(&m)
			_, err := NewPluginVersion(m)
			if err == nil || perr.AsError(err).Code() != tc.code {
				t.Fatalf("expected %q, got %v", tc.code, err)
			}
		})
	}
}

// --- The full happy-path sequence, mirroring [05 §3.4.1]'s hot-plug sequence ---

func TestPluginVersion_FullHappyPathSequence(t *testing.T) {
	v, err := NewPluginVersion(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginVerification()
	if err != nil || v.State() != StateVerifying {
		t.Fatalf("BeginVerification: state=%q err=%v", v.State(), err)
	}
	v, err = v.BeginValidation()
	if err != nil || v.State() != StateValidating {
		t.Fatalf("BeginValidation: state=%q err=%v", v.State(), err)
	}
	d := validDescriptor(t, "crm.send_email")
	v, err = v.Register(2, []capability.Descriptor{d})
	if err != nil || v.State() != StateRegistered {
		t.Fatalf("Register: state=%q err=%v", v.State(), err)
	}
	if len(v.Capabilities()) != 1 || v.Capabilities()[0].ID() != "crm.send_email" {
		t.Fatal("capabilities not attached at Register")
	}
	v, err = v.ActivateWithInstance("plugin-crm-2-1-0")
	if err != nil || v.State() != StateActive {
		t.Fatalf("ActivateWithInstance: state=%q err=%v", v.State(), err)
	}
	if v.Instance() != "plugin-crm-2-1-0" {
		t.Fatal("instance ID not recorded")
	}
	if !v.State().Routable() {
		t.Fatal("an Active version must be Routable")
	}
}

// --- Every state's LEGAL transitions succeed ---

func TestPluginVersion_LegalTransitionsSucceed(t *testing.T) {
	table := []struct {
		name string
		run  func(t *testing.T) (PluginVersion, error)
	}{
		{"discovered_to_verifying", func(t *testing.T) (PluginVersion, error) {
			v, _ := NewPluginVersion(validManifest())
			return v.BeginVerification()
		}},
		{"verifying_to_rejected", func(t *testing.T) (PluginVersion, error) {
			v, _ := NewPluginVersion(validManifest())
			v, _ = v.BeginVerification()
			return v.Reject("bad_signature")
		}},
		{"verifying_to_validating", func(t *testing.T) (PluginVersion, error) {
			v, _ := NewPluginVersion(validManifest())
			v, _ = v.BeginVerification()
			return v.BeginValidation()
		}},
		{"validating_to_rejected", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateValidating)
			return v.Reject("bad_manifest")
		}},
		{"registered_to_active", func(t *testing.T) (PluginVersion, error) {
			v := mustRegistered(t)
			return v.ActivateWithInstance("i1")
		}},
		{"active_to_degraded", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateActive)
			return v.Degrade()
		}},
		{"active_to_superseded", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateActive)
			return v.Supersede()
		}},
		{"active_to_draining", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateActive)
			return v.Drain()
		}},
		{"degraded_to_active", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateDegraded)
			return v.Recover()
		}},
		{"degraded_to_quarantined", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateDegraded)
			return v.Quarantine()
		}},
		{"quarantined_to_probation", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateQuarantined)
			return v.BeginProbation()
		}},
		{"quarantined_to_draining", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateQuarantined)
			return v.Drain()
		}},
		{"probation_clean_to_active", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateProbation)
			return v.EndProbation(true)
		}},
		{"probation_dirty_to_quarantined", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateProbation)
			return v.EndProbation(false)
		}},
		{"superseded_to_draining", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateSuperseded)
			return v.Drain()
		}},
		{"draining_to_retired", func(t *testing.T) (PluginVersion, error) {
			v := mustState(t, StateDraining)
			return v.Retire()
		}},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.run(t); err != nil {
				t.Fatalf("expected success: %v", err)
			}
		})
	}
}

// --- Illegal transitions from EVERY state are rejected. This is where a
// state machine's actual value lives — a machine that can't reject anything
// isn't enforcing anything. ---

func TestPluginVersion_IllegalTransitionsRejected(t *testing.T) {
	allStates := []State{
		StateDiscovered, StateVerifying, StateValidating, StateRegistered,
		StateActive, StateDegraded, StateQuarantined, StateProbation,
		StateSuperseded, StateDraining, StateRetired, StateRejected,
	}
	allTargets := allStates

	for _, from := range allStates {
		for _, to := range allTargets {
			if CanTransition(from, to) {
				continue // legal; covered by the happy-path table above
			}
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				v := forceState(from)
				var err error
				switch to {
				case StateVerifying:
					_, err = v.BeginVerification()
				case StateValidating:
					_, err = v.BeginValidation()
				case StateRegistered:
					_, err = v.Register(2, []capability.Descriptor{validDescriptor(t, "x")})
				case StateActive:
					if from == StateProbation {
						_, err = v.EndProbation(true)
					} else if from == StateDegraded {
						_, err = v.Recover()
					} else {
						_, err = v.ActivateWithInstance("i1")
					}
				case StateDegraded:
					// EndProbation(false) targets Quarantined, not Degraded — Probation
					// has no path to Degraded at all, so probing "probation_to_degraded"
					// correctly goes through Degrade(), which Probation must reject.
					_, err = v.Degrade()
				case StateQuarantined:
					_, err = v.Quarantine()
				case StateSuperseded:
					_, err = v.Supersede()
				case StateDraining:
					_, err = v.Drain()
				case StateRetired:
					_, err = v.Retire()
				case StateRejected:
					_, err = v.Reject("reason")
				default:
					t.Skip("no direct mutator for this target state")
				}
				if err == nil {
					t.Fatalf("transition %s -> %s should have been rejected", from, to)
				}
				if code := perr.AsError(err).Code(); code != "CAPREG_ILLEGAL_TRANSITION" {
					t.Fatalf("code = %q, want CAPREG_ILLEGAL_TRANSITION", code)
				}
			})
		}
	}
}

func TestPluginVersion_TerminalStatesAcceptNoTransition(t *testing.T) {
	for _, terminal := range []State{StateRetired, StateRejected} {
		t.Run(string(terminal), func(t *testing.T) {
			for _, to := range []State{StateVerifying, StateActive, StateDraining, StateQuarantined} {
				if CanTransition(terminal, to) {
					t.Fatalf("terminal state %q must accept no transitions, but allows -> %q", terminal, to)
				}
			}
		})
	}
}

// --- Register: atomicity and ABI overlap ---

func TestRegister_RequiresABIOverlap(t *testing.T) {
	v := mustState(t, StateValidating)
	_, err := v.Register(99, []capability.Descriptor{validDescriptor(t, "x")}) // outside [1,3]
	if err == nil || perr.AsError(err).Code() != "CAPREG_ABI_RANGE_NO_OVERLAP" {
		t.Fatalf("expected ABI range rejection, got %v", err)
	}
}

func TestRegister_RequiresAtLeastOneCapability(t *testing.T) {
	v := mustState(t, StateValidating)
	_, err := v.Register(2, nil)
	if err == nil || perr.AsError(err).Code() != "CAPREG_NO_CAPABILITIES" {
		t.Fatalf("expected no-capabilities rejection, got %v", err)
	}
}

func TestRegister_DuplicateCapabilityIDRejected(t *testing.T) {
	v := mustState(t, StateValidating)
	d1 := validDescriptor(t, "crm.send_email")
	d2 := validDescriptor(t, "crm.send_email") // same ID
	_, err := v.Register(2, []capability.Descriptor{d1, d2})
	if err == nil || perr.AsError(err).Code() != "CAPREG_DUPLICATE_CAPABILITY_ID" {
		t.Fatalf("expected duplicate-capability-id rejection, got %v", err)
	}
}

func TestRegister_MultipleDistinctCapabilitiesAdmitted(t *testing.T) {
	v := mustState(t, StateValidating)
	d1 := validDescriptor(t, "crm.send_email")
	d2 := validDescriptor(t, "crm.search_contacts")
	v, err := v.Register(2, []capability.Descriptor{d1, d2})
	if err != nil {
		t.Fatalf("distinct capabilities should register together: %v", err)
	}
	if len(v.Capabilities()) != 2 {
		t.Fatalf("got %d capabilities, want 2", len(v.Capabilities()))
	}
}

// --- Reject requires a reason ---

func TestReject_RequiresReason(t *testing.T) {
	v := mustState(t, StateVerifying)
	_, err := v.Reject("")
	if err == nil || perr.AsError(err).Code() != "CAPREG_REJECTION_REASON_REQUIRED" {
		t.Fatalf("expected rejection-reason-required, got %v", err)
	}
}

// --- ActivateWithInstance requires an instance ID (never invents one) ---

func TestActivateWithInstance_RequiresInstanceID(t *testing.T) {
	v := mustRegistered(t)
	_, err := v.ActivateWithInstance("")
	if err == nil || perr.AsError(err).Code() != "CAPREG_INSTANCE_ID_REQUIRED" {
		t.Fatalf("expected instance-id-required, got %v", err)
	}
}

// --- The design's "most important safety property" ([05 §3.4]) ---

func TestState_QuarantinedWithdrawsCapabilitiesFromCatalogue(t *testing.T) {
	if !StateQuarantined.Withdrawn() {
		t.Fatal("Quarantined must be Withdrawn — the design's core safety property")
	}
	if StateQuarantined.Routable() {
		t.Fatal("Quarantined must not be Routable — capabilities left the catalogue")
	}
}

func TestState_SupersededIsNotRoutableButNotWithdrawn(t *testing.T) {
	// "No effect" on existing bindings, but "new bindings go to the newer
	// version" — Superseded is neither a withdrawal (it still serves what it
	// already has) nor routable for new work.
	if StateSuperseded.Routable() {
		t.Fatal("Superseded must not accept new bindings")
	}
	if StateSuperseded.Withdrawn() {
		t.Fatal("Superseded must not be treated as withdrawn — it still serves in-flight bindings")
	}
}

func TestState_ActiveAndDegradedAreRoutable(t *testing.T) {
	if !StateActive.Routable() {
		t.Fatal("Active must be Routable")
	}
	if !StateDegraded.Routable() {
		t.Fatal("Degraded must be Routable — 'still bindable; ranked lower'")
	}
}

// --- Immutability: PluginVersion methods return NEW values, never mutate in place ---

func TestPluginVersion_TransitionsReturnNewValueNotMutateReceiver(t *testing.T) {
	original, err := NewPluginVersion(validManifest())
	if err != nil {
		t.Fatal(err)
	}
	advanced, err := original.BeginVerification()
	if err != nil {
		t.Fatal(err)
	}
	if original.State() != StateDiscovered {
		t.Fatalf("original value was mutated: state=%q", original.State())
	}
	if advanced.State() != StateVerifying {
		t.Fatalf("advanced value state=%q, want verifying", advanced.State())
	}
}

func TestPluginVersion_CapabilitiesReturnsCopy(t *testing.T) {
	v := mustRegistered(t)
	got := v.Capabilities()
	got = append(got, capability.Descriptor{}) // mutate the returned slice
	if again := v.Capabilities(); len(again) != 1 {
		t.Fatalf("internal capabilities slice affected by mutating a returned slice: %d", len(again))
	}
}

// --- helpers ---

func mustState(t *testing.T, target State) PluginVersion {
	t.Helper()
	switch target {
	case StateVerifying:
		v, _ := NewPluginVersion(validManifest())
		v, err := v.BeginVerification()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateValidating:
		v := mustState(t, StateVerifying)
		v, err := v.BeginValidation()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateActive:
		v := mustRegistered(t)
		v, err := v.ActivateWithInstance("i1")
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateDegraded:
		v := mustState(t, StateActive)
		v, err := v.Degrade()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateQuarantined:
		v := mustState(t, StateDegraded)
		v, err := v.Quarantine()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateProbation:
		v := mustState(t, StateQuarantined)
		v, err := v.BeginProbation()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateSuperseded:
		v := mustState(t, StateActive)
		v, err := v.Supersede()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateDraining:
		v := mustState(t, StateActive)
		v, err := v.Drain()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateRetired:
		v := mustState(t, StateDraining)
		v, err := v.Retire()
		if err != nil {
			t.Fatal(err)
		}
		return v
	case StateRejected:
		v := mustState(t, StateVerifying)
		v, err := v.Reject("reason")
		if err != nil {
			t.Fatal(err)
		}
		return v
	default:
		t.Fatalf("mustState: no path constructed for %q", target)
		return PluginVersion{}
	}
}

func mustRegistered(t *testing.T) PluginVersion {
	t.Helper()
	v := mustState(t, StateValidating)
	v, err := v.Register(2, []capability.Descriptor{validDescriptor(t, "crm.send_email")})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// forceState builds a PluginVersion directly in the target state WITHOUT
// walking legal transitions — used only to probe illegal-transition
// rejection from every state, including ones mustState's real transition
// path cannot reach in every direction (e.g. asserting Discovered rejects
// everything except BeginVerification). Deliberately bypasses the exported
// API since this is testing that API's own guard, not exercising it.
func forceState(s State) PluginVersion {
	return PluginVersion{manifest: validManifest(), state: s}
}
