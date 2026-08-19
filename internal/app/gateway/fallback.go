package gateway

import (
	"errors"

	"github.com/airuntime/platform/internal/domain/model"
)

// FallbackPolicy governs the fallback ladder ([14 §3.8.1]). It is DEPLOYMENT
// configuration set by the composition root, never tenant configuration and never
// inferred at request time — so fallback behavior is deterministic and
// reproducible.
//
// This increment implements the TRANSPARENT tier — failover between deployments
// of the SAME model ([14 I6]) — and gates the DEGRADING tier — fallback to a
// DIFFERENT model ([14 I5], [14 §3.8.1] "permitted by policy?") — behind an
// off-by-default switch. Different-model fallback needs a tenant-configured,
// ordered model list from ConfigurationProvider ([14 §3.7.1]), which is not yet
// wired; per [ADR-0000 P8] the platform fails CLOSED, so it stays disabled until
// that policy source exists. Same-model failover needs no such policy — every
// candidate serves the same logical model, so choosing among them is
// semantically transparent.
type FallbackPolicy struct {
	// SameModelFailover enables walking the remaining deployments of the SAME
	// model on a fallback-eligible error ([14 §3.8.1]). Transparent; no
	// degradation flag. Default (zero value) is DISABLED — the composition root
	// opts in, keeping the primary deterministic routing behavior unchanged for
	// callers that do not configure fallback.
	SameModelFailover bool

	// MaxFailoverAttempts bounds how many deployments a single request may try,
	// INCLUDING the primary attempt ([ADR-0000 P6]: everything bounded). Zero
	// means "primary only" (no failover). The ladder also terminates on deadline
	// exhaustion regardless of this bound ([14 §3.8.1]).
	MaxFailoverAttempts int
}

// DefaultFallbackPolicy is the composition-root default: same-model failover
// enabled with a small bounded attempt count. Different-model fallback remains
// disabled (no field to enable it — it is a specified extension point, not built
// this increment).
func DefaultFallbackPolicy() FallbackPolicy {
	return FallbackPolicy{SameModelFailover: true, MaxFailoverAttempts: 3}
}

// attemptBudget returns the maximum number of deployment attempts a request may
// make under this policy: 1 (primary) when failover is off, else the configured
// bound (at least 1).
func (p FallbackPolicy) attemptBudget() int {
	if !p.SameModelFailover || p.MaxFailoverAttempts <= 0 {
		return 1
	}
	return p.MaxFailoverAttempts
}

// fallbackEligible reports whether a dispatch error permits failover to another
// deployment of the same model ([15 §3.5], [14 §3.8.1]). Only a canonical
// provider error whose CLASS is fallback-eligible qualifies: a ContentPolicy
// refusal, an auth failure, an invalid request, or a cancellation is NEVER worked
// around ([14 §3.8.1], [15 I6]). A non-provider error (a programming fault) is
// never eligible. The canonical model.ProviderError is the value the adapter
// returns as its error ([15 I3]).
func fallbackEligible(err error) (model.ProviderError, bool) {
	var pe model.ProviderError
	if !errors.As(err, &pe) {
		return model.ProviderError{}, false
	}
	return pe, pe.FallbackEligible()
}

// deploymentEligible reports whether a candidate deployment's model may receive a
// failover given the error class. Most eligible classes accept any same-model
// deployment; ContextLengthExceeded is FallbackLargerContextOnly ([15 §3.5]), so
// it may only fail over to a model with a strictly larger context window than the
// one that failed.
func deploymentEligible(errClass model.ProviderErrorClass, failedCtx, candidateCtx int) bool {
	if errClass.FallbackEligibility() == model.FallbackLargerContextOnly {
		return candidateCtx > failedCtx
	}
	return true
}
