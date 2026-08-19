package capreg

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/plan"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func activeVersion(t *testing.T, name PluginName, ver Version, descriptors ...capability.Descriptor) PluginVersion {
	t.Helper()
	m := Manifest{Name: name, Publisher: "example", Version: ver, ABIVersion: 3, MinHostABI: 1, MaxHostABI: 3}
	v, err := NewPluginVersion(m)
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginVerification()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.BeginValidation()
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.Register(2, descriptors)
	if err != nil {
		t.Fatal(err)
	}
	v, err = v.ActivateWithInstance(InstanceID(string(name) + "-instance"))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func descriptorWithHints(t *testing.T, id capability.ID, costMicros, latencyP99 int64, scopes ...string) capability.Descriptor {
	t.Helper()
	d, err := capability.New(capability.Config{
		ID: id, Kind: capability.KindTool, Version: "1.0.0",
		Summary: "test", SideEffectClass: capability.EffectRead,
		RequiredScopes: scopes, CostHintMicros: costMicros, LatencyHintP99Ms: latencyP99,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func toolRequirement(t *testing.T) plan.Requirement {
	t.Helper()
	r, err := plan.NewRequirement(plan.RequirementConfig{ID: "r1", Kind: capability.KindTool})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func allEnabled() ScopeContext { return ScopeContext{AllPluginsEnabled: true} }

// --- NewRegistry / WithVersion ---

func TestNewRegistry_RejectsDuplicatePluginVersion(t *testing.T) {
	v := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	_, err := NewRegistry([]PluginVersion{v, v})
	if err == nil || perr.AsError(err).Code() != "CAPREG_DUPLICATE_PLUGIN_VERSION" {
		t.Fatalf("expected duplicate rejection, got %v", err)
	}
}

func TestRegistry_WithVersion_AddsOrReplaces(t *testing.T) {
	v1 := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	reg, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg = reg.WithVersion(v1)
	if len(reg.Versions()) != 1 {
		t.Fatalf("expected 1 version after add, got %d", len(reg.Versions()))
	}

	// Replace with a transitioned copy of the SAME (name, version).
	degraded, err := v1.Degrade()
	if err != nil {
		t.Fatal(err)
	}
	reg2 := reg.WithVersion(degraded)
	if len(reg2.Versions()) != 1 {
		t.Fatalf("expected replacement not addition, got %d versions", len(reg2.Versions()))
	}
	if reg2.Versions()[0].State() != StateDegraded {
		t.Fatal("WithVersion did not replace the existing entry")
	}
	// The ORIGINAL registry value must be unaffected — immutability.
	if reg.Versions()[0].State() != StateActive {
		t.Fatal("WithVersion mutated the receiver's snapshot")
	}
}

// --- Resolve: step 1, tenant enablement ---

func TestResolve_ExcludesNonEnabledPlugins(t *testing.T) {
	v := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), ScopeContext{AllPluginsEnabled: false, EnabledPlugins: map[PluginName]bool{}})
	if len(result.Candidates) != 0 {
		t.Fatalf("expected 0 candidates for a non-enabled plugin, got %d", len(result.Candidates))
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "plugin_not_enabled" {
		t.Fatalf("expected a plugin_not_enabled rejection, got %+v", result.Rejected)
	}
}

func TestResolve_EnabledPluginByExplicitSet(t *testing.T) {
	v := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), ScopeContext{EnabledPlugins: map[PluginName]bool{"com.example.crm": true}})
	if len(result.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d: rejected=%+v", len(result.Candidates), result.Rejected)
	}
}

// --- Resolve: step 2, routability ---

func TestResolve_ExcludesNonRoutableVersions(t *testing.T) {
	m := Manifest{Name: "com.example.crm", Publisher: "example", Version: "1.0.0", ABIVersion: 3, MinHostABI: 1, MaxHostABI: 3}
	v, _ := NewPluginVersion(m)
	// Still Discovered — never reached Active.
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), allEnabled())
	if len(result.Candidates) != 0 {
		t.Fatalf("expected 0 candidates for a non-routable version, got %d", len(result.Candidates))
	}
}

func TestResolve_IncludesDegradedButStillRoutable(t *testing.T) {
	active := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	degraded, err := active.Degrade()
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := NewRegistry([]PluginVersion{degraded})

	result := reg.Resolve(toolRequirement(t), allEnabled())
	if len(result.Candidates) != 1 {
		t.Fatalf("a Degraded (still Routable) version should be resolvable, got %d candidates", len(result.Candidates))
	}
}

func TestResolve_ExcludesQuarantined(t *testing.T) {
	active := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.a", 0, 0))
	degraded, _ := active.Degrade()
	quarantined, err := degraded.Quarantine()
	if err != nil {
		t.Fatal(err)
	}
	reg, _ := NewRegistry([]PluginVersion{quarantined})

	result := reg.Resolve(toolRequirement(t), allEnabled())
	if len(result.Candidates) != 0 {
		t.Fatal("a Quarantined version's capabilities must be withdrawn from resolution — the design's core safety property")
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "version_not_routable" {
		t.Fatalf("expected version_not_routable rejection, got %+v", result.Rejected)
	}
}

// --- Resolve: step 3, authorization BEFORE anything is returned ---

func TestResolve_ExcludesInsufficientScope(t *testing.T) {
	v := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.send_email", 0, 0, "crm.email.send"))
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), ScopeContext{AllPluginsEnabled: true, GrantedScopes: []string{"crm.contacts.read"}})
	if len(result.Candidates) != 0 {
		t.Fatal("a capability requiring an ungranted scope must never be returned — authorization happens before presentation")
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "insufficient_scope" {
		t.Fatalf("expected insufficient_scope rejection, got %+v", result.Rejected)
	}
}

func TestResolve_IncludesWithSufficientScope(t *testing.T) {
	v := activeVersion(t, "com.example.crm", "1.0.0", descriptorWithHints(t, "crm.send_email", 0, 0, "crm.email.send"))
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), ScopeContext{AllPluginsEnabled: true, GrantedScopes: []string{"crm.email.send", "crm.other"}})
	if len(result.Candidates) != 1 {
		t.Fatalf("expected 1 candidate with sufficient (superset) scopes, got %d", len(result.Candidates))
	}
}

// --- Requirement mismatch is also rejected with an explainable reason ---

func TestResolve_RequirementMismatchRejected(t *testing.T) {
	d, err := capability.New(capability.Config{
		ID: "crm.a", Kind: capability.KindKnowledgeSource, Version: "1.0.0",
		Summary: "wrong kind", SideEffectClass: capability.EffectRead,
	})
	if err != nil {
		t.Fatal(err)
	}
	v := activeVersion(t, "com.example.crm", "1.0.0", d)
	reg, _ := NewRegistry([]PluginVersion{v})

	result := reg.Resolve(toolRequirement(t), allEnabled()) // requirement wants KindTool
	if len(result.Candidates) != 0 {
		t.Fatal("a kind-mismatched descriptor must not be a candidate")
	}
	if len(result.Rejected) != 1 || result.Rejected[0].Reason != "requirement_not_satisfied" {
		t.Fatalf("expected requirement_not_satisfied rejection, got %+v", result.Rejected)
	}
}

// --- Ranking: cost, then latency, then version ---

func TestResolve_RanksByCostThenLatencyThenVersion(t *testing.T) {
	cheap := activeVersion(t, "com.example.a", "1.0.0", descriptorWithHints(t, "a.x", 10, 100))
	expensive := activeVersion(t, "com.example.b", "1.0.0", descriptorWithHints(t, "b.x", 50, 50))
	reg, _ := NewRegistry([]PluginVersion{expensive, cheap}) // deliberately out of cost order

	result := reg.Resolve(toolRequirement(t), allEnabled())
	if len(result.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(result.Candidates))
	}
	if result.Candidates[0].Descriptor.ID() != "a.x" {
		t.Fatalf("first candidate = %q, want the lower-cost one (a.x)", result.Candidates[0].Descriptor.ID())
	}
}

func TestResolve_LatencyBreaksCostTie(t *testing.T) {
	slow := activeVersion(t, "com.example.a", "1.0.0", descriptorWithHints(t, "a.x", 10, 500))
	fast := activeVersion(t, "com.example.b", "1.0.0", descriptorWithHints(t, "b.x", 10, 50))
	reg, _ := NewRegistry([]PluginVersion{slow, fast})

	result := reg.Resolve(toolRequirement(t), allEnabled())
	if result.Candidates[0].Descriptor.ID() != "b.x" {
		t.Fatalf("first candidate = %q, want the lower-latency one on a cost tie (b.x)", result.Candidates[0].Descriptor.ID())
	}
}

// --- Pin: [05 §3.3.4] conflict resolution ---

func TestPin_EmptyCandidatesReturnsFalse(t *testing.T) {
	_, ok := Pin(nil, "")
	if ok {
		t.Fatal("Pin on an empty candidate set must report ok=false")
	}
}

func TestPin_TenantPreferenceWinsFirst(t *testing.T) {
	cheap := Candidate{Descriptor: descriptorWithHints(t, "a.cheap", 1, 1), PluginName: "a", Version: "1.0.0"}
	preferred := Candidate{Descriptor: descriptorWithHints(t, "b.preferred", 100, 100), PluginName: "b", Version: "1.0.0"}

	winner, ok := Pin([]Candidate{cheap, preferred}, "b.preferred")
	if !ok || winner.Descriptor.ID() != "b.preferred" {
		t.Fatalf("tenant preference should win even over lower cost, got %+v ok=%v", winner, ok)
	}
}

func TestPin_PreferenceNotInSetFallsThroughToRanking(t *testing.T) {
	cheap := Candidate{Descriptor: descriptorWithHints(t, "a.cheap", 1, 1), PluginName: "a", Version: "1.0.0"}
	expensive := Candidate{Descriptor: descriptorWithHints(t, "b.exp", 100, 100), PluginName: "b", Version: "1.0.0"}

	winner, ok := Pin([]Candidate{expensive, cheap}, "nonexistent.id")
	if !ok || winner.Descriptor.ID() != "a.cheap" {
		t.Fatalf("expected fallback to cost ranking, got %+v ok=%v", winner, ok)
	}
}

func TestPin_HigherVersionPreferredOnFullTie(t *testing.T) {
	v1 := Candidate{Descriptor: descriptorWithHints(t, "a.x", 10, 10), PluginName: "a", Version: "1.0.0"}
	v2 := Candidate{Descriptor: descriptorWithHints(t, "a.x", 10, 10), PluginName: "a", Version: "2.0.0"}

	winner, ok := Pin([]Candidate{v1, v2}, "")
	if !ok || winner.Version != "2.0.0" {
		t.Fatalf("expected the higher version to win a full tie, got %+v ok=%v", winner, ok)
	}
}

func TestPin_CapabilityIDIsTheFinalTotalizingTiebreak(t *testing.T) {
	// Identical cost, latency, AND version — only the capability ID differs.
	// [05 §3.3.4]: "the tiebreak that guarantees totality."
	a := Candidate{Descriptor: descriptorWithHints(t, "z.last", 10, 10), PluginName: "z", Version: "1.0.0"}
	b := Candidate{Descriptor: descriptorWithHints(t, "a.first", 10, 10), PluginName: "a", Version: "1.0.0"}

	winner, ok := Pin([]Candidate{a, b}, "")
	if !ok || winner.Descriptor.ID() != "a.first" {
		t.Fatalf("expected ascending capability-ID tiebreak to pick a.first, got %+v ok=%v", winner, ok)
	}
}

func TestPin_IsDeterministicRegardlessOfInputSequence(t *testing.T) {
	a := Candidate{Descriptor: descriptorWithHints(t, "a.x", 5, 5), PluginName: "a", Version: "1.0.0"}
	b := Candidate{Descriptor: descriptorWithHints(t, "b.x", 3, 3), PluginName: "b", Version: "1.0.0"}
	c := Candidate{Descriptor: descriptorWithHints(t, "c.x", 8, 8), PluginName: "c", Version: "1.0.0"}

	w1, _ := Pin([]Candidate{a, b, c}, "")
	w2, _ := Pin([]Candidate{c, a, b}, "")
	w3, _ := Pin([]Candidate{b, c, a}, "")
	if w1.Descriptor.ID() != w2.Descriptor.ID() || w2.Descriptor.ID() != w3.Descriptor.ID() {
		t.Fatalf("Pin must be order-independent, got %q %q %q", w1.Descriptor.ID(), w2.Descriptor.ID(), w3.Descriptor.ID())
	}
}

// --- Immutability of Resolve's ranking (no shared backing array corruption) ---

func TestResolve_ConcurrentCallsDoNotRaceOrCorrupt(t *testing.T) {
	v1 := activeVersion(t, "com.example.a", "1.0.0", descriptorWithHints(t, "a.x", 30, 30))
	v2 := activeVersion(t, "com.example.b", "1.0.0", descriptorWithHints(t, "b.x", 10, 10))
	reg, _ := NewRegistry([]PluginVersion{v1, v2})
	req := toolRequirement(t)

	done := make(chan bool, 16)
	for i := 0; i < 16; i++ {
		go func() {
			result := reg.Resolve(req, allEnabled())
			done <- len(result.Candidates) == 2 && result.Candidates[0].Descriptor.ID() == "b.x"
		}()
	}
	for i := 0; i < 16; i++ {
		if !<-done {
			t.Fatal("concurrent Resolve calls produced an inconsistent or corrupted result")
		}
	}
}
