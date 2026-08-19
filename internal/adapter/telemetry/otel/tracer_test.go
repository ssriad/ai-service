package otel

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/airuntime/platform/internal/domain/shared"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// recordingTracer returns a tracer backed by an in-memory span recorder so tests
// assert on the actual spans emitted.
func recordingTracer(t *testing.T) (*tracer, *tracetest.SpanRecorder) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return newTracer(tp.Tracer("test")), sr
}

func testEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	ec, err := execctx.Root(execctx.Config{
		Tenant:      shared.TenantID("tnt_a"),
		Correlation: "corr-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return ec
}

func spanAttr(s sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return a.Value.AsString(), true
		}
	}
	return "", false
}

// A span is created and carries the Zone 2 correlation set from the ec.
func TestTracer_CreatesSpanWithCorrelation(t *testing.T) {
	tr, sr := recordingTracer(t)
	_, s := tr.Start(context.Background(), testEC(t), "run")
	s.End()

	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}
	if spans[0].Name() != "run" {
		t.Fatalf("span name = %q", spans[0].Name())
	}
	if v, ok := spanAttr(spans[0], "tenant_id"); !ok || v != "tnt_a" {
		t.Fatalf("tenant_id attr = %q,%v", v, ok)
	}
	if v, ok := spanAttr(spans[0], "correlation_id"); !ok || v != "corr-1" {
		t.Fatalf("correlation_id attr = %q,%v", v, ok)
	}
}

// A nil ec (edge, pre-construction) yields a span with no correlation attrs but
// still a valid span — tracing precedes ExecutionContext construction ([23 §3.2]).
func TestTracer_NilECStillTraces(t *testing.T) {
	tr, sr := recordingTracer(t)
	_, s := tr.Start(context.Background(), nil, "edge")
	s.End()

	spans := sr.Ended()
	if len(spans) != 1 || spans[0].Name() != "edge" {
		t.Fatalf("expected one 'edge' span, got %+v", spans)
	}
	if _, ok := spanAttr(spans[0], "tenant_id"); ok {
		t.Fatal("nil-ec span must not carry tenant_id")
	}
}

// Child spans nest under a parent already in context ([23 §3.5.1]).
func TestTracer_ChildSpanNestsUnderParent(t *testing.T) {
	tr, sr := recordingTracer(t)
	ctx, parent := tr.Start(context.Background(), testEC(t), "run")
	_, child := tr.Start(ctx, testEC(t), "stage.planning")
	child.End()
	parent.End()

	spans := sr.Ended()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}
	var parentSC, childParent oteltrace.SpanID
	for _, s := range spans {
		switch s.Name() {
		case "run":
			parentSC = s.SpanContext().SpanID()
		case "stage.planning":
			childParent = s.Parent().SpanID()
		}
	}
	if childParent != parentSC {
		t.Fatalf("child parent %v != parent span %v", childParent, parentSC)
	}
}

// Span status maps to Error when the reserved attribute is set, Ok otherwise.
func TestTracer_StatusMapping(t *testing.T) {
	tr, sr := recordingTracer(t)

	_, ok := tr.Start(context.Background(), testEC(t), "ok")
	ok.End()
	_, bad := tr.Start(context.Background(), testEC(t), "bad")
	bad.SetAttr(AttrStatusError, "boom")
	bad.End()

	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range sr.Ended() {
		byName[s.Name()] = s
	}
	if got := byName["ok"].Status().Code.String(); got != "Ok" {
		t.Fatalf("ok span status = %s, want Ok", got)
	}
	if got := byName["bad"].Status().Code.String(); got != "Error" {
		t.Fatalf("bad span status = %s, want Error", got)
	}
}

// A regular SetAttr sets a span attribute (not status).
func TestTracer_SetAttrRecordsAttribute(t *testing.T) {
	tr, sr := recordingTracer(t)
	_, s := tr.Start(context.Background(), testEC(t), "run")
	s.SetAttr("mode", "chat")
	s.End()
	if v, ok := spanAttr(sr.Ended()[0], "mode"); !ok || v != "chat" {
		t.Fatalf("mode attr = %q,%v", v, ok)
	}
}
