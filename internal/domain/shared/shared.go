// Package shared holds the cross-context value objects from [02 §3.2.7]:
// TenantID, Principal, and the identifiers that thread through every layer.
//
// Domain purity: this package imports only the standard library and
// permitted-shared platform packages ([03 §3.2.1]). No ports, no context.
package shared

import perr "github.com/airuntime/platform/internal/platform/errors"

// TenantID is the isolation boundary ([ADR-0000 P14]). Present on every
// tenant-scoped operation, at any cardinality ([ADR-0000 P21]). Never a
// sentinel any code compares against a default.
type TenantID string

func (t TenantID) String() string { return string(t) }
func (t TenantID) Empty() bool    { return t == "" }

// Principal is the verified, ceiling-capped claim set a run acts under
// ([ADR-0013]). A value object derived per request, never a stored entity.
type Principal struct {
	Subject    string
	Scopes     []string
	AssertedBy string // the consuming application's service identity
}

// HasScope reports whether the principal holds a capability scope. Scopes are
// opaque strings the platform matches but never interprets ([18 §3.4.2]).
func (p Principal) HasScope(scope string) bool {
	for _, s := range p.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// ErrNoTenant is returned when a tenant-scoped value is required but absent.
// A missing tenant is a hard failure, never a silent global scope
// ([ADR-0000 P14]). Typed per [A7]; comparable via errors.Is.
var ErrNoTenant = perr.New(perr.FailedPrecondition, "TENANT_REQUIRED")
