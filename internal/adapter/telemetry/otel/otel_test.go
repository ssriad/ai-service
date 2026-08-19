package otel

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Disabled mode: New returns fully-functional facilities that export nothing.
// A caller's code path is identical whether or not exporting is on ([23 §5]).
func TestNew_DisabledModeStillFunctional(t *testing.T) {
	f, providers, err := New(context.Background(), Config{
		Enabled:     false,
		ServiceName: "airuntime",
		SampleRatio: 1.0,
		LogLevel:    "info",
	})
	if err != nil {
		t.Fatalf("New(disabled): %v", err)
	}
	defer providers.Shutdown(context.Background())

	// All three facilities are present and callable — no panic, no error path.
	_, span := f.Trace.Start(context.Background(), nil, "run")
	span.End()
	f.Meter.Count("runs_total")
	f.Log.Info(context.Background(), nil, "boot")
}

// Enabled with no endpoints configured: still constructs (endpoints empty simply
// omit the exporters), proving enable/disable and endpoint config are independent.
func TestNew_EnabledNoEndpointsConstructs(t *testing.T) {
	f, providers, err := New(context.Background(), Config{
		Enabled:     true,
		ServiceName: "airuntime",
		SampleRatio: 0.5,
		LogLevel:    "debug",
	})
	if err != nil {
		t.Fatalf("New(enabled,no-endpoints): %v", err)
	}
	defer providers.Shutdown(context.Background())
	if f.Trace == nil || f.Meter == nil || f.Log == nil {
		t.Fatal("facilities incomplete")
	}
}

// Shutdown is safe to call and bounded.
func TestProviders_ShutdownIsSafe(t *testing.T) {
	_, providers, err := New(context.Background(), Config{ServiceName: "t", SampleRatio: 1})
	if err != nil {
		t.Fatal(err)
	}
	providers.Shutdown(context.Background()) // must not panic or hang
}

func TestSamplerFor(t *testing.T) {
	cases := []struct {
		ratio float64
		want  string
	}{
		{0, "AlwaysOffSampler"},
		{1, "AlwaysOnSampler"},
	}
	for _, c := range cases {
		if got := samplerFor(c.ratio).Description(); got != c.want {
			t.Fatalf("samplerFor(%v) = %s, want %s", c.ratio, got, c.want)
		}
	}
	// A fractional ratio yields a ParentBased sampler (per-run decision propagates).
	if got := samplerFor(0.5).Description(); got == "AlwaysOnSampler" || got == "AlwaysOffSampler" {
		t.Fatalf("fractional ratio should be ParentBased, got %s", got)
	}
}

// Trace propagation: a span started under a context that already carries a span
// becomes its child, so correlation crosses call boundaries ([23 §3.5.1]).
func TestNew_TracePropagationAcrossContext(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	defer func() { _ = tp.Shutdown(context.Background()) }()
	tr := newTracer(tp.Tracer("test"))

	ctx, root := tr.Start(context.Background(), testEC(t), "run")
	_, child := tr.Start(ctx, testEC(t), "stage")
	child.End()
	root.End()

	spans := sr.Ended()
	if len(spans) != 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	// Both share one trace ID — the propagation guarantee.
	if spans[0].SpanContext().TraceID() != spans[1].SpanContext().TraceID() {
		t.Fatal("child span is not in the parent's trace")
	}
}
