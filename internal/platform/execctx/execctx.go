// Package execctx is the ExecutionContext ([ADR-0012], [ADR-0000 P18]).
//
// ExecutionContext is the mandatory second parameter of every application-layer
// method — enforced by the execctxsig analyzer. It carries the derived,
// per-request truth: tenant, principal, correlation, budgets, and the
// facilities a run is permitted to touch. It is *derived, never widened*:
// deriving a child can only narrow authority ([ADR-0012 §4]).
//
// go.Context still travels as the first parameter for cancellation and
// deadlines. ExecutionContext is platform state; context.Context is Go
// plumbing. Keeping them separate is deliberate ([ADR-0012 §3.1]).
package execctx

import (
	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/clock"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// Budget caps a consumable resource for the lifetime of a run ([ADR-0012 §5]).
// A child may inherit or reduce, never raise.
type Budget struct {
	TokenLimit      int64
	CostLimitMicros int64
	WallClockMillis int64
}

// tighten returns the more restrictive of two budgets, field by field. Zero
// means "unset"; any set value beats unset, and the smaller set value wins.
func (b Budget) tighten(other Budget) Budget {
	return Budget{
		TokenLimit:      minPositive(b.TokenLimit, other.TokenLimit),
		CostLimitMicros: minPositive(b.CostLimitMicros, other.CostLimitMicros),
		WallClockMillis: minPositive(b.WallClockMillis, other.WallClockMillis),
	}
}

func minPositive(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

// ExecutionContext is the per-request platform truth. Constructed once at the
// gRPC boundary from verified transport claims, then threaded, derived, and
// narrowed — never rebuilt from ambient state deeper in the stack.
type ExecutionContext struct {
	tenant      shared.TenantID
	principal   shared.Principal
	correlation string
	runID       string
	budget      Budget
	facilities  map[string]struct{}
	clock       clock.Clock
}

// Config is the input to Root. Every field is a verified claim from the
// transport boundary; nothing here is trusted from within the platform.
type Config struct {
	Tenant      shared.TenantID
	Principal   shared.Principal
	Correlation string
	RunID       string
	Budget      Budget
	Facilities  []string
	Clock       clock.Clock
}

// ErrNoTenant mirrors the domain invariant: a root context must be tenant-bound.
var ErrNoTenant = perr.New(perr.FailedPrecondition, "TENANT_REQUIRED")

// Root builds the top-level ExecutionContext at the request boundary — the
// EXTERNAL-REQUEST path, always tenant-bound ([01 I31] "TenantId MUST be
// non-empty in every ExecutionContext... MUST NOT be treated as a
// sentinel"). Every caller reachable from a tenant's own request MUST use
// Root, never System below.
func Root(cfg Config) (*ExecutionContext, error) {
	if cfg.Tenant.Empty() {
		return nil, ErrNoTenant
	}
	return newContext(cfg), nil
}

// System builds an ExecutionContext for PLATFORM-INTERNAL operations that
// have no tenant to bind to — plugin admission ([05 §3.4.1]'s Lifecycle
// Manager) is the first caller: registering a capability is a
// deployment-wide act, never a single tenant's request, and [01 §3.12.3]
// "which plugins a TENANT has enabled" is a separate, later concern
// (ConfigurationProvider) layered on top of an already-admitted catalogue.
//
// This is a STRUCTURALLY DIFFERENT path from Root, not Root with its check
// skipped: [01 I31]'s prohibition is on treating TenantId as a sentinel —
// smuggling a fake "system" tenant value through the ordinary tenant-bound
// path so it reads as tenant data when it is not. System instead leaves
// Tenant() genuinely empty, which is exactly why every tenant-scoped
// consumer (e.g. config.Resolver.Resolve's own CONFIG_TENANT_REQUIRED
// check) correctly REFUSES to serve tenant data through a System context —
// the emptiness is the signal, not a value to compare against.
func System(cfg Config) *ExecutionContext {
	return newContext(cfg)
}

func newContext(cfg Config) *ExecutionContext {
	cl := cfg.Clock
	if cl == nil {
		cl = clock.System{}
	}
	fac := make(map[string]struct{}, len(cfg.Facilities))
	for _, f := range cfg.Facilities {
		fac[f] = struct{}{}
	}
	return &ExecutionContext{
		tenant:      cfg.Tenant,
		principal:   cfg.Principal,
		correlation: cfg.Correlation,
		runID:       cfg.RunID,
		budget:      cfg.Budget,
		facilities:  fac,
		clock:       cl,
	}
}

func (e *ExecutionContext) Tenant() shared.TenantID     { return e.tenant }
func (e *ExecutionContext) Principal() shared.Principal { return e.principal }
func (e *ExecutionContext) Correlation() string         { return e.correlation }
func (e *ExecutionContext) RunID() string               { return e.runID }
func (e *ExecutionContext) Budget() Budget              { return e.budget }
func (e *ExecutionContext) Clock() clock.Clock          { return e.clock }

// HasFacility reports whether a facility is permitted in this context. A
// facility absent from the set is denied; there is no implicit grant.
func (e *ExecutionContext) HasFacility(name string) bool {
	_, ok := e.facilities[name]
	return ok
}

// Derivation narrows a child context. Every field either inherits or reduces;
// there is no field that grants more than the parent holds.
type Derivation struct {
	// Budget, if set, is intersected with the parent's (tightened only).
	Budget Budget
	// DropFacilities removes facilities from the child. There is no
	// AddFacilities: authority cannot be widened by derivation ([ADR-0012 §4]).
	DropFacilities []string
	// RunID, if set, labels a nested run; correlation always inherits.
	RunID string
}

// Derive returns a child context with narrowed authority. Tenant, principal,
// correlation, and clock always inherit unchanged.
func (e *ExecutionContext) Derive(d Derivation) *ExecutionContext {
	fac := make(map[string]struct{}, len(e.facilities))
	for f := range e.facilities {
		fac[f] = struct{}{}
	}
	for _, drop := range d.DropFacilities {
		delete(fac, drop)
	}
	runID := e.runID
	if d.RunID != "" {
		runID = d.RunID
	}
	return &ExecutionContext{
		tenant:      e.tenant,
		principal:   e.principal,
		correlation: e.correlation,
		runID:       runID,
		budget:      e.budget.tighten(d.Budget),
		facilities:  fac,
		clock:       e.clock,
	}
}
