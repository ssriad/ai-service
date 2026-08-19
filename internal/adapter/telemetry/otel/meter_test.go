package otel

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/airuntime/platform/internal/platform/obs"
)

// recordingMeter returns a meter backed by a manual reader so tests inspect the
// collected metric data directly.
func recordingMeter(t *testing.T) (*meter, *sdkmetric.ManualReader) {
	t.Helper()
	rd := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(rd))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m, err := newMeter(mp.Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	return m, rd
}

func collect(t *testing.T, rd *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := rd.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	return rm
}

// findMetric returns the data points' attribute sets for a named metric.
func findMetricAttrs(rm metricdata.ResourceMetrics, name string) []map[string]string {
	var out []map[string]string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					out = append(out, attrsToMap(dp.Attributes.ToSlice()))
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					out = append(out, attrsToMap(dp.Attributes.ToSlice()))
				}
			}
		}
	}
	return out
}

func attrsToMap(kvs []attribute.KeyValue) map[string]string {
	m := map[string]string{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value.AsString()
	}
	return m
}

// A counter is emitted with its bounded labels intact.
func TestMeter_CountEmitsWithLabels(t *testing.T) {
	m, rd := recordingMeter(t)
	m.Count("grpc_requests_total", obs.F("method", "/svc/Read"), obs.F("code", "OK"))

	got := findMetricAttrs(collect(t, rd), "grpc_requests_total")
	if len(got) != 1 {
		t.Fatalf("got %d data points, want 1", len(got))
	}
	if got[0]["method"] != "/svc/Read" || got[0]["code"] != "OK" {
		t.Fatalf("labels = %+v", got[0])
	}
}

// A histogram observation is emitted.
func TestMeter_ObserveEmitsHistogram(t *testing.T) {
	m, rd := recordingMeter(t)
	m.Observe("grpc_request_duration_ms", 12.5, obs.F("method", "/svc/Read"))
	got := findMetricAttrs(collect(t, rd), "grpc_request_duration_ms")
	if len(got) != 1 || got[0]["method"] != "/svc/Read" {
		t.Fatalf("histogram data = %+v", got)
	}
}

// Forbidden identity/high-cardinality labels are DROPPED, never emitted — the
// core ADR-0033 guarantee, tested for every forbidden key.
func TestMeter_DropsForbiddenLabels(t *testing.T) {
	m, rd := recordingMeter(t)
	m.Count("runs_total",
		obs.F("mode", "chat"),          // allowed, bounded
		obs.F("tenant_id", "tnt_a"),    // forbidden
		obs.F("run_id", "run_1"),       // forbidden
		obs.F("principal", "u"),        // forbidden
		obs.F("correlation_id", "c-1"), // forbidden
	)
	got := findMetricAttrs(collect(t, rd), "runs_total")
	if len(got) != 1 {
		t.Fatalf("got %d data points", len(got))
	}
	if got[0]["mode"] != "chat" {
		t.Fatalf("allowed label lost: %+v", got[0])
	}
	for _, forbidden := range []string{"tenant_id", "run_id", "principal", "correlation_id"} {
		if _, present := got[0][forbidden]; present {
			t.Fatalf("forbidden label %q leaked into metric: %+v", forbidden, got[0])
		}
	}
}

// The meter takes no ExecutionContext anywhere in its API — a structural
// guarantee that identity cannot enter a metric (compile-time property, asserted
// here as documentation of intent).
func TestMeter_APIHasNoExecutionContext(t *testing.T) {
	m, _ := recordingMeter(t)
	// If obs.Meter ever gained an ec parameter, this file would fail to compile.
	var _ obs.Meter = m
}
