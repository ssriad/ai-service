package config

import (
	"testing"
	"time"
)

// The class table must match [01 §3.12.2] exactly. This test is a transcription
// of the specification's table: if the code and the document ever disagree, one
// of them is wrong and this fails.
func TestPolicies_MatchSpecification(t *testing.T) {
	table := []struct {
		class       Class
		ttl         time.Duration
		staleWindow time.Duration
		expiry      ExpiryBehavior
		l2          bool
	}{
		{ClassGrants, 60 * time.Second, 5 * time.Minute, ExpiryFailClosed, true},
		{ClassPolicy, 60 * time.Second, 5 * time.Minute, ExpiryFailClosed, true},
		{ClassSecrets, 5 * time.Minute, 0, ExpiryFailClosed, false},
		{ClassProviders, 5 * time.Minute, 30 * time.Minute, ExpiryDegrade, true},
		{ClassPrompts, 5 * time.Minute, 30 * time.Minute, ExpiryDegrade, true},
		{ClassBudgets, 60 * time.Second, 5 * time.Minute, ExpiryFailClosed, true},
		{ClassComposition, 5 * time.Minute, 30 * time.Minute, ExpiryDegrade, true},
		{ClassBehaviors, 5 * time.Minute, 30 * time.Minute, ExpiryDegrade, true},
	}

	for _, want := range table {
		got, ok := PolicyFor(want.class)
		if !ok {
			t.Errorf("class %q has no policy", want.class)
			continue
		}
		if got.TTL != want.ttl {
			t.Errorf("%s TTL = %v, want %v", want.class, got.TTL, want.ttl)
		}
		if got.StaleWindow != want.staleWindow {
			t.Errorf("%s stale window = %v, want %v", want.class, got.StaleWindow, want.staleWindow)
		}
		if got.AtHardExpiry != want.expiry {
			t.Errorf("%s hard expiry = %q, want %q", want.class, got.AtHardExpiry, want.expiry)
		}
		if got.L2Cacheable != want.l2 {
			t.Errorf("%s L2Cacheable = %v, want %v", want.class, got.L2Cacheable, want.l2)
		}
	}

	if len(Classes()) != len(table) {
		t.Fatalf("class count = %d, want %d — a class was added or removed without updating the specification transcription",
			len(Classes()), len(table))
	}
}

// [ADR-0000 P8]: safety configuration fails closed, enrichment degrades. Stated
// as its own assertion because it is the rule the table implements, and a future
// edit could satisfy the table while violating the rule's intent.
func TestPolicies_SafetyClassesFailClosed(t *testing.T) {
	safety := []Class{ClassGrants, ClassPolicy, ClassSecrets, ClassBudgets}
	for _, c := range safety {
		p, _ := PolicyFor(c)
		if !p.FailsClosed() {
			t.Errorf("safety class %q must fail closed", c)
		}
	}

	enrichment := []Class{ClassProviders, ClassPrompts, ClassComposition, ClassBehaviors}
	for _, c := range enrichment {
		p, _ := PolicyFor(c)
		if p.FailsClosed() {
			t.Errorf("enrichment class %q must degrade, not fail closed", c)
		}
	}
}

// Secrets are never served stale: a revoked credential must stop working
// promptly, and the absent stale window is the bound on how long that takes.
func TestPolicies_SecretsNeverStaleNeverL2(t *testing.T) {
	p, ok := PolicyFor(ClassSecrets)
	if !ok {
		t.Fatal("secrets class missing")
	}
	if p.ServesStale() {
		t.Error("secrets must never be served stale")
	}
	if p.L2Cacheable {
		t.Error("secrets must never be written to L2 ([01 I20])")
	}
}

// Every other class DOES have a stale window — the availability bound P19's
// coupling depends on.
func TestPolicies_NonSecretClassesServeStale(t *testing.T) {
	for _, p := range Policies() {
		if p.Class == ClassSecrets {
			continue
		}
		if !p.ServesStale() {
			t.Errorf("class %q has no stale window", p.Class)
		}
	}
}

// An unknown class must NOT receive a guessed policy: a default could turn a
// safety class into a degrading one.
func TestPolicyFor_UnknownClassHasNoDefault(t *testing.T) {
	if _, ok := PolicyFor("not_a_class"); ok {
		t.Fatal("an unknown class must not resolve to a policy")
	}
}

// The returned slices are copies; a caller cannot mutate the table.
func TestPolicies_ReturnsCopy(t *testing.T) {
	first := Policies()
	first[0].TTL = time.Hour
	if second, _ := PolicyFor(first[0].Class); second.TTL == time.Hour {
		t.Fatal("mutating the returned slice corrupted the policy table")
	}

	classes := Classes()
	classes[0] = "mutated"
	if Classes()[0] == "mutated" {
		t.Fatal("mutating the returned classes corrupted the table")
	}
}
