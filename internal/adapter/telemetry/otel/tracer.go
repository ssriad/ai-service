package otel

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// AttrStatusError is the reserved span attribute a caller sets to mark a span's
// outcome as an error, so the adapter maps it to OTel span status ([23 §3.5.1]).
// obs.Span deliberately exposes no OTel error type; this keeps status mapping in
// the adapter while the port stays SDK-free.
const AttrStatusError = "otel.status_error"

// tracer implements obs.Tracer over an OpenTelemetry tracer. Spans are Zone 2
// ([23 §3.14]): they carry tenant/run/correlation identifiers as metadata, never
// content. Child spans nest via the OTel context, so a parent span already in
// ctx becomes the parent automatically ([23 §3.5.1]).
type tracer struct {
	inner oteltrace.Tracer
}

func newTracer(inner oteltrace.Tracer) *tracer { return &tracer{inner: inner} }

// Start opens a span as a child of any span already in ctx, and attaches the
// correlation set from the ExecutionContext ([23 §3.2]). ec may be nil at the
// edge (before it is constructed), in which case only the span name is set —
// the correlation attributes attach once ec exists deeper in the request.
func (t *tracer) Start(ctx context.Context, ec *execctx.ExecutionContext, name string) (context.Context, obs.Span) {
	ctx, s := t.inner.Start(ctx, name)
	if ec != nil {
		// Zone 2 identifiers. tenant_id is permitted on a SPAN (metadata), and is
		// never a metric label ([23 §3.14], [ADR-0033]).
		s.SetAttributes(
			attribute.String("tenant_id", ec.Tenant().String()),
			attribute.String("run_id", ec.RunID()),
			attribute.String("correlation_id", ec.Correlation()),
		)
	}
	return ctx, &span{ctx: ctx, inner: s}
}

// span implements obs.Span. It buffers a possible error flag set via SetAttr and
// applies the span status on End, so the port needs no error-typed method.
type span struct {
	ctx     context.Context
	inner   oteltrace.Span
	errored bool
}

// traceContextPropagator formats a W3C traceparent string per spec —
// reusing the SDK's own propagator rather than hand-formatting the
// version/trace-id/span-id/flags fields.
var traceContextPropagator = propagation.TraceContext{}

// TraceContext returns the W3C traceparent header value for this span, for
// attaching to an outbound artifact — an event envelope ([17 §3.4]) or an
// audit record — without that caller importing an OTel type ([25 §4]).
func (s *span) TraceContext() string {
	carrier := propagation.MapCarrier{}
	traceContextPropagator.Inject(s.ctx, carrier)
	return carrier.Get("traceparent")
}

func (s *span) SetAttr(key, value string) {
	if key == AttrStatusError {
		s.errored = true
		s.inner.SetStatus(codes.Error, value)
		return
	}
	s.inner.SetAttributes(attribute.String(key, value))
}

func (s *span) End() {
	if !s.errored {
		s.inner.SetStatus(codes.Ok, "")
	}
	s.inner.End()
}
