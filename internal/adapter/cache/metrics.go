package cache

import "github.com/airuntime/platform/internal/platform/obs"

// ObsMetrics reports the cache's internal lifecycle events to the platform
// meter. It exists because stores, evictions, expiries, and size rejections
// happen INSIDE the store and are invisible at the port — the gateway can count
// hits and misses, but only the store knows that an entry was evicted to honour
// the bound.
//
// Eviction rate is the operationally important one: a cache evicting steadily
// is too small for its traffic, and that is only visible from here.
//
// Labels are a fixed tier string; no key, tenant, or content reaches a metric
// ([ADR-0033]). Counters are the meter's concern to make concurrency-safe,
// which obs.Meter implementations already are.
type ObsMetrics struct {
	meter obs.Meter
	tier  string
}

var _ Metrics = (*ObsMetrics)(nil)

// NewObsMetrics builds the reporter for Config.Metrics.
//
// It returns the Metrics INTERFACE, not *ObsMetrics, and returns an untyped nil
// when there is no meter. Returning a typed nil pointer would produce a
// non-nil interface value on assignment — the cache's nil check would pass and
// every report would panic on a nil receiver. Returning the interface type
// keeps "no meter" genuinely nil at the call site.
func NewObsMetrics(meter obs.Meter, tier string) Metrics {
	if meter == nil {
		return nil
	}
	return &ObsMetrics{meter: meter, tier: tier}
}

func (m *ObsMetrics) Stored() {
	m.meter.Count("gateway_cache_stores_total", obs.F("tier", m.tier))
}

func (m *ObsMetrics) Evicted() {
	m.meter.Count("gateway_cache_evictions_total", obs.F("tier", m.tier))
}

func (m *ObsMetrics) Expired() {
	m.meter.Count("gateway_cache_expirations_total", obs.F("tier", m.tier))
}

func (m *ObsMetrics) Rejected() {
	m.meter.Count("gateway_cache_rejections_total", obs.F("tier", m.tier))
}
