package capability

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validConfig() Config {
	return Config{
		ID: "crm.send_email", Kind: KindTool, Version: "1.0.0",
		Summary:         "Sends an email via the CRM's mail provider",
		SideEffectClass: EffectExternal,
	}
}

func TestNew_ValidConfigSucceeds(t *testing.T) {
	d, err := New(validConfig())
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if d.ID() != "crm.send_email" || d.Kind() != KindTool || d.Version() != "1.0.0" {
		t.Fatal("fields not populated from config")
	}
}

func TestNew_RequiredFields(t *testing.T) {
	table := []struct {
		name string
		mut  func(*Config)
		code string
	}{
		{"missing_id", func(c *Config) { c.ID = "" }, "CAPABILITY_ID_REQUIRED"},
		{"missing_kind", func(c *Config) { c.Kind = "" }, "CAPABILITY_KIND_REQUIRED"},
		{"unknown_kind", func(c *Config) { c.Kind = "bogus" }, "CAPABILITY_KIND_UNKNOWN"},
		{"missing_version", func(c *Config) { c.Version = "" }, "CAPABILITY_VERSION_REQUIRED"},
		{"missing_summary", func(c *Config) { c.Summary = "" }, "CAPABILITY_SUMMARY_REQUIRED"},
		{"unknown_side_effect", func(c *Config) { c.SideEffectClass = "bogus" }, "CAPABILITY_SIDE_EFFECT_CLASS_UNKNOWN"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mut(&cfg)
			_, err := New(cfg)
			if err == nil {
				t.Fatal("expected rejection")
			}
			if code := perr.AsError(err).Code(); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestNew_AllKindsAccepted(t *testing.T) {
	for _, k := range AllKinds() {
		cfg := validConfig()
		cfg.Kind = k
		if _, err := New(cfg); err != nil {
			t.Fatalf("kind %q rejected: %v", k, err)
		}
	}
}

func TestNew_AllSideEffectClassesAccepted(t *testing.T) {
	for _, c := range []SideEffectClass{EffectRead, EffectWrite, EffectDestructive, EffectExternal} {
		cfg := validConfig()
		cfg.SideEffectClass = c
		if _, err := New(cfg); err != nil {
			t.Fatalf("side effect class %q rejected: %v", c, err)
		}
	}
}

func TestNew_NegativeHintsRejected(t *testing.T) {
	table := []struct {
		name string
		mut  func(*Config)
		code string
	}{
		{"negative_cost", func(c *Config) { c.CostHintMicros = -1 }, "CAPABILITY_COST_HINT_NEGATIVE"},
		{"negative_p50", func(c *Config) { c.LatencyHintP50Ms = -1 }, "CAPABILITY_LATENCY_HINT_NEGATIVE"},
		{"negative_p99", func(c *Config) { c.LatencyHintP99Ms = -1 }, "CAPABILITY_LATENCY_HINT_NEGATIVE"},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig()
			tc.mut(&cfg)
			_, err := New(cfg)
			if err == nil || perr.AsError(err).Code() != tc.code {
				t.Fatalf("expected %q, got %v", tc.code, err)
			}
		})
	}
}

func TestNew_P50ExceedsP99Rejected(t *testing.T) {
	cfg := validConfig()
	cfg.LatencyHintP50Ms = 500
	cfg.LatencyHintP99Ms = 100
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "CAPABILITY_LATENCY_HINT_P50_EXCEEDS_P99" {
		t.Fatalf("expected p50>p99 rejection, got %v", err)
	}
}

func TestNew_P50EqualsP99Allowed(t *testing.T) {
	cfg := validConfig()
	cfg.LatencyHintP50Ms = 100
	cfg.LatencyHintP99Ms = 100
	if _, err := New(cfg); err != nil {
		t.Fatalf("p50==p99 should be allowed: %v", err)
	}
}

func TestNew_DependencyValidation(t *testing.T) {
	cfg := validConfig()
	cfg.Dependencies = []Dependency{{Kind: "bogus"}}
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "CAPABILITY_DEPENDENCY_KIND_UNKNOWN" {
		t.Fatalf("expected dependency kind rejection, got %v", err)
	}

	cfg = validConfig()
	cfg.Dependencies = []Dependency{{SideEffectClass: "bogus"}}
	_, err = New(cfg)
	if err == nil || perr.AsError(err).Code() != "CAPABILITY_DEPENDENCY_SIDE_EFFECT_CLASS_UNKNOWN" {
		t.Fatalf("expected dependency side-effect rejection, got %v", err)
	}
}

func TestNew_DeprecationReplacementKindValidated(t *testing.T) {
	cfg := validConfig()
	cfg.Deprecation = &Deprecation{ReplacementKind: "bogus"}
	_, err := New(cfg)
	if err == nil || perr.AsError(err).Code() != "CAPABILITY_DEPRECATION_REPLACEMENT_KIND_UNKNOWN" {
		t.Fatalf("expected deprecation kind rejection, got %v", err)
	}
}

// --- Immutability: a Descriptor cannot be mutated via caller-held slices ---

func TestDescriptor_ImmutableAgainstInputMutation(t *testing.T) {
	tags := []string{"a", "b"}
	cfg := validConfig()
	cfg.Tags = tags
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tags[0] = "MUTATED"
	if got := d.Tags(); got[0] != "a" {
		t.Fatalf("descriptor's tags mutated via caller's input slice: %v", got)
	}
}

func TestDescriptor_ImmutableAgainstOutputMutation(t *testing.T) {
	cfg := validConfig()
	cfg.Tags = []string{"a", "b"}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := d.Tags()
	got[0] = "MUTATED"
	if again := d.Tags(); again[0] != "a" {
		t.Fatalf("descriptor's internal state mutated via a returned slice: %v", again)
	}
}

func TestDescriptor_SchemaBytesAreOpaqueAndCopied(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	cfg := validConfig()
	cfg.InputSchema = schema
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	schema[0] = 'X'
	if got := d.InputSchema(); string(got) != `{"type":"object"}` {
		t.Fatalf("input schema mutated via caller's slice: %s", got)
	}
}

// --- HasScopes: the exact structural check [05 §3.3.2] step 3 performs ---

func TestHasScopes_SupersetGranted(t *testing.T) {
	cfg := validConfig()
	cfg.RequiredScopes = []string{"crm.email.send"}
	d, _ := New(cfg)

	if !d.HasScopes([]string{"crm.email.send", "crm.contacts.read"}) {
		t.Fatal("a superset of granted scopes should satisfy the requirement")
	}
	if d.HasScopes([]string{"crm.contacts.read"}) {
		t.Fatal("missing required scope should NOT satisfy")
	}
	if d.HasScopes(nil) {
		t.Fatal("no granted scopes should never satisfy a non-empty requirement")
	}
}

func TestHasScopes_NoRequirementAlwaysSatisfied(t *testing.T) {
	d, _ := New(validConfig()) // no RequiredScopes set
	if !d.HasScopes(nil) {
		t.Fatal("an empty requirement must be satisfied by any grant set, including none")
	}
}

// --- Deprecation ---

func TestDescriptor_DeprecationRoundTrip(t *testing.T) {
	cfg := validConfig()
	cfg.Deprecation = &Deprecation{ReplacementKind: KindTool, SunsetAt: "2027-01-01", Reason: "superseded"}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Deprecated() {
		t.Fatal("Deprecated() should report true")
	}
	dep, ok := d.Deprecation()
	if !ok || dep.Reason != "superseded" {
		t.Fatalf("deprecation not round-tripped: %+v ok=%v", dep, ok)
	}
}

func TestDescriptor_NotDeprecatedByDefault(t *testing.T) {
	d, _ := New(validConfig())
	if d.Deprecated() {
		t.Fatal("a descriptor with no Deprecation config should not report deprecated")
	}
	if _, ok := d.Deprecation(); ok {
		t.Fatal("Deprecation() ok should be false when absent")
	}
}

// --- Kind closed-set totality ---

func TestAllKinds_MatchesNineRegistrationSurfaces(t *testing.T) {
	// [05 §3.1]: "the nine registration surfaces" — a count check so an
	// accidental addition/removal is caught here rather than discovered by a
	// consumer iterating a different set.
	if got := len(AllKinds()); got != 9 {
		t.Fatalf("AllKinds() has %d entries, want 9 per [05 §3.1]", got)
	}
}
