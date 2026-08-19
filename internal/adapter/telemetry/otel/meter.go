package otel

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	"github.com/airuntime/platform/internal/platform/obs"
)

// forbiddenLabels are identity/high-cardinality keys that MUST NOT appear as a
// metric label ([23 §3.6.2, §3.14], [ADR-0033]). Metrics are Zone 1: no tenant
// identity, no principal, no run/conversation, no free-text. The meter never
// receives an ExecutionContext, so identity cannot enter structurally; this set
// is defense in depth against a caller passing an identifier as an obs.Field.
var forbiddenLabels = map[string]bool{
	"tenant_id":       true,
	"tenant":          true,
	"principal":       true,
	"subject":         true,
	"user":            true,
	"user_id":         true,
	"run_id":          true,
	"conversation_id": true,
	"correlation_id":  true,
}

// meter implements obs.Meter over an OpenTelemetry meter. Instruments are
// created lazily by name and cached, so a metric name maps to exactly one
// instrument. Counters back obs.Count; histograms back obs.Observe (durations
// in milliseconds, per the SLI sources in [23 §3.15]).
type meter struct {
	inner otelmetric.Meter

	mu         sync.Mutex
	counters   map[string]otelmetric.Int64Counter
	histograms map[string]otelmetric.Float64Histogram
}

func newMeter(inner otelmetric.Meter) (*meter, error) {
	return &meter{
		inner:      inner,
		counters:   map[string]otelmetric.Int64Counter{},
		histograms: map[string]otelmetric.Float64Histogram{},
	}, nil
}

func (m *meter) Count(name string, labels ...obs.Field) {
	c, err := m.counter(name)
	if err != nil {
		return // observability never blocks or errors the caller ([23 §5])
	}
	c.Add(context.Background(), 1, otelmetric.WithAttributes(safeAttrs(labels)...))
}

func (m *meter) Observe(name string, millis float64, labels ...obs.Field) {
	h, err := m.histogram(name)
	if err != nil {
		return
	}
	h.Record(context.Background(), millis, otelmetric.WithAttributes(safeAttrs(labels)...))
}

func (m *meter) counter(name string) (otelmetric.Int64Counter, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.counters[name]; ok {
		return c, nil
	}
	c, err := m.inner.Int64Counter(name)
	if err != nil {
		return nil, err
	}
	m.counters[name] = c
	return c, nil
}

func (m *meter) histogram(name string) (otelmetric.Float64Histogram, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.histograms[name]; ok {
		return h, nil
	}
	h, err := m.inner.Float64Histogram(name)
	if err != nil {
		return nil, err
	}
	m.histograms[name] = h
	return h, nil
}

// safeAttrs converts obs fields to OTel attributes, DROPPING any forbidden
// identity/high-cardinality label ([23 I4, I5]). A dropped label is silent by
// design: the metric is still emitted (its aggregate value is correct), just
// without the offending dimension, so a mistaken caller degrades cardinality
// safety to nothing rather than leaking identity into a shared backend.
func safeAttrs(fields []obs.Field) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(fields))
	for _, f := range fields {
		if forbiddenLabels[f.Key] {
			continue
		}
		out = append(out, attribute.String(f.Key, f.Value))
	}
	return out
}
