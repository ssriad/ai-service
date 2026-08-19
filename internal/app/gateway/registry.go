// Package gateway is the AI Gateway's routing application service (L2, [14
// §3.7]). It resolves a canonical request to a single deployment and dispatches
// exactly one provider adapter, returning the canonical response. It is
// provider-agnostic ([14 I1]): it holds ports.LLMPort values keyed by provider,
// never a concrete adapter type, and imports no transport, HTTP, or vendor SDK.
//
// This increment implements DETERMINISTIC selection only ([14 §3.7.2] baseline):
// capability-match filtering (via the Registry) plus a stable-order deployment
// pick. It uses NO latency, health, cost, historical success, load-balancing,
// randomness, region, tenant preference, fallback, or retry — those are later
// increments, layered behind this same seam without changing the contract.
package gateway

import (
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// AdapterRegistry is an immutable map from a provider to its LLMPort, plus the
// deployment→provider binding the composition root establishes at registration.
//
// The catalog models deployments as bare IDs ([A5], M3 catalog increment); which
// PROVIDER serves a deployment is deployment configuration the composition root
// owns ([14 §3.2]: a deployment is "one concrete way to reach one model through
// one provider"). So that binding lives here, alongside the injected adapters —
// NOT in the canonical catalog contract, which this increment does not modify.
//
// It is immutable after construction: built once via NewAdapterRegistry, then
// only queried. Immutability makes it safe for lock-free concurrent routing.
type AdapterRegistry struct {
	byProvider   map[model.ProviderID]ports.LLMPort
	byDeployment map[model.DeploymentID]model.ProviderID
}

// Registration binds one provider's adapter to the deployments it serves. The
// composition root supplies one per registered provider.
type Registration struct {
	Provider    model.ProviderID
	Adapter     ports.LLMPort
	Deployments []model.DeploymentID
}

// NewAdapterRegistry builds the immutable registry from registrations, validating
// strongly ([increment requirement §2]): a nil adapter, an empty provider id, a
// duplicate provider, an empty deployment id, or a deployment claimed by two
// providers is rejected at construction. A misconfigured routing table must fail
// at boot, not at dispatch.
func NewAdapterRegistry(regs ...Registration) (*AdapterRegistry, error) {
	r := &AdapterRegistry{
		byProvider:   make(map[model.ProviderID]ports.LLMPort, len(regs)),
		byDeployment: make(map[model.DeploymentID]model.ProviderID),
	}
	for _, reg := range regs {
		if reg.Provider == "" {
			return nil, perr.New(perr.Invalid, "ADAPTER_PROVIDER_ID_REQUIRED")
		}
		if reg.Adapter == nil {
			return nil, perr.New(perr.Invalid, "ADAPTER_NIL", perr.I("provider", reg.Provider.String()))
		}
		if _, dup := r.byProvider[reg.Provider]; dup {
			return nil, perr.New(perr.Invalid, "ADAPTER_PROVIDER_DUPLICATE",
				perr.I("provider", reg.Provider.String()))
		}
		r.byProvider[reg.Provider] = reg.Adapter

		for _, dep := range reg.Deployments {
			if dep == "" {
				return nil, perr.New(perr.Invalid, "ADAPTER_DEPLOYMENT_ID_EMPTY",
					perr.I("provider", reg.Provider.String()))
			}
			if existing, claimed := r.byDeployment[dep]; claimed {
				return nil, perr.New(perr.Invalid, "ADAPTER_DEPLOYMENT_CONFLICT",
					perr.I("deployment", dep.String()),
					perr.I("provider", reg.Provider.String()),
					perr.I("existing_provider", existing.String()))
			}
			r.byDeployment[dep] = reg.Provider
		}
	}
	return r, nil
}

// ProviderFor returns the provider serving a deployment. A deployment with no
// registered provider is a typed error — a routable deployment must have an
// adapter, and the absence is a configuration fault, not a routing outcome.
func (r *AdapterRegistry) ProviderFor(dep model.DeploymentID) (model.ProviderID, error) {
	p, ok := r.byDeployment[dep]
	if !ok {
		return "", perr.New(perr.FailedPrecondition, "DEPLOYMENT_NO_PROVIDER",
			perr.T("deployment", dep.String()))
	}
	return p, nil
}

// Adapter returns the LLMPort for a provider, or a typed error if none is
// registered ([increment requirement §2]: missing provider rejected).
func (r *AdapterRegistry) Adapter(p model.ProviderID) (ports.LLMPort, error) {
	a, ok := r.byProvider[p]
	if !ok {
		return nil, perr.New(perr.FailedPrecondition, "PROVIDER_NOT_REGISTERED",
			perr.I("provider", p.String()))
	}
	return a, nil
}

// AdapterForDeployment resolves a deployment to its provider's adapter in one
// step — the router's common lookup.
func (r *AdapterRegistry) AdapterForDeployment(dep model.DeploymentID) (ports.LLMPort, error) {
	p, err := r.ProviderFor(dep)
	if err != nil {
		return nil, err
	}
	return r.Adapter(p)
}

// Serves reports whether a deployment has a registered provider.
func (r *AdapterRegistry) Serves(dep model.DeploymentID) bool {
	_, ok := r.byDeployment[dep]
	return ok
}
