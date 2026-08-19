package model

// Health is a deployment's liveness/readiness/degradation state ([15 §3.2]),
// aggregated into gateway routing ([14 §3.18]). A value object reported by an
// adapter; the gateway removes an unhealthy deployment from routing candidates
// (an open circuit breaker, [14 §3.18]) rather than sending it traffic.
type Health struct {
	// Live reports the adapter can reach the provider at all.
	Live bool
	// Ready reports the deployment is verified and accepting requests.
	Ready bool
	// Degraded reports the deployment works but with reduced capability (e.g. a
	// demoted capability, [15 §3.3.3]) — routable, but a signal to prefer others.
	Degraded bool
	// Detail is a short, stable, content-free reason for a not-ready/degraded
	// state (e.g. "verification_failed"). Not free-form message text or content.
	Detail string
}

// Routable reports whether the deployment may receive traffic: live and ready.
// Degraded deployments are routable but deprioritized by the gateway.
func (h Health) Routable() bool { return h.Live && h.Ready }
