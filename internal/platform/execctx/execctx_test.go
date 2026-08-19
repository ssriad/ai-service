package execctx

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/shared"
)

func root(t *testing.T) *ExecutionContext {
	t.Helper()
	ec, err := Root(Config{
		Tenant:     "tnt_local",
		Budget:     Budget{TokenLimit: 1000, CostLimitMicros: 500},
		Facilities: []string{"llm", "store"},
	})
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	return ec
}

func TestRoot_RequiresTenant(t *testing.T) {
	if _, err := Root(Config{}); err == nil {
		t.Fatal("expected ErrNoTenant for empty tenant")
	}
}

// System is the platform-internal path (plugin admission, [05 §3.4.1]) —
// it must NOT require a tenant, and the resulting context's tenant must be
// genuinely empty (not a disguised sentinel), so a tenant-scoped consumer
// correctly refuses to serve data through it.
func TestSystem_DoesNotRequireATenant(t *testing.T) {
	ec := System(Config{Correlation: "admission-1"})
	if ec == nil {
		t.Fatal("System must never fail construction")
	}
	if !ec.Tenant().Empty() {
		t.Fatalf("expected a genuinely empty tenant, got %q", ec.Tenant())
	}
	if ec.Correlation() != "admission-1" {
		t.Fatalf("correlation = %q, want admission-1", ec.Correlation())
	}
}

func TestSystem_ClockDefaultsTheSameAsRoot(t *testing.T) {
	ec := System(Config{})
	if ec.Clock() == nil {
		t.Fatal("System must default a clock exactly like Root does")
	}
}

func TestDerive_NarrowsBudgetNeverWidens(t *testing.T) {
	ec := root(t)
	// Ask for a larger budget; derivation must keep the smaller parent value.
	child := ec.Derive(Derivation{Budget: Budget{TokenLimit: 9999, CostLimitMicros: 100}})
	if child.Budget().TokenLimit != 1000 {
		t.Fatalf("token limit widened to %d", child.Budget().TokenLimit)
	}
	if child.Budget().CostLimitMicros != 100 {
		t.Fatalf("cost limit = %d, want tightened to 100", child.Budget().CostLimitMicros)
	}
}

func TestDerive_DropsFacilitiesCannotAdd(t *testing.T) {
	ec := root(t)
	child := ec.Derive(Derivation{DropFacilities: []string{"llm"}})
	if child.HasFacility("llm") {
		t.Fatal("dropped facility still present in child")
	}
	if !child.HasFacility("store") {
		t.Fatal("undropped facility missing from child")
	}
	// Parent is unaffected — derivation does not mutate the parent.
	if !ec.HasFacility("llm") {
		t.Fatal("derivation mutated the parent context")
	}
}

func TestDerive_TenantAndPrincipalInherit(t *testing.T) {
	ec, _ := Root(Config{Tenant: "tnt_local", Principal: shared.Principal{Subject: "s"}})
	child := ec.Derive(Derivation{})
	if child.Tenant() != "tnt_local" {
		t.Fatalf("tenant not inherited: %q", child.Tenant())
	}
	if child.Principal().Subject != "s" {
		t.Fatal("principal not inherited")
	}
}
