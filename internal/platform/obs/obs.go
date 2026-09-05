// Package obs is the observability foundation ([20], [ADR-0000 P16]).
//
// Everything correlated: a span, a log, and an event from one request share a
// correlation ID drawn from the ExecutionContext. Privacy zones ([20 §7]) are
// honoured structurally — this package exposes no API that accepts raw payload
// content, so a caller cannot log request bodies through it.
package obs

import (
	"context"

	"github.com/airuntime/platform/internal/platform/execctx"
)

// Field is a typed, zone-safe log attribute. Values are identifiers, counts,
// and enums — never free-form content ([20 §7 Zone rules]).
type Field struct {
	Key   string
	Value string
}

// F builds a field.
func F(k, v string) Field { return Field{k, v} }

// Logger emits structured, correlated records. Implementations attach the
// correlation and tenant from ec automatically; callers never pass them.
type Logger interface {
	Info(ctx context.Context, ec *execctx.ExecutionContext, event string, fields ...Field)
	Error(ctx context.Context, ec *execctx.ExecutionContext, event string, fields ...Field)
}

// Span is one unit of traced work ([20 §4]). Closed via End.
type Span interface {
	End()
	SetAttr(key, value string)
	// TraceContext returns the W3C traceparent string for this span, so a
	// caller can attach it to an outbound artifact — an event envelope
	// ([17 §3.4]), an audit record — without importing an OTel type
	// ([25 §4] no vendor identifiers outside the adapter). Empty when
	// tracing is not configured (obs.NewNoop).
	TraceContext() string
}

// Tracer starts spans correlated to the execution context.
type Tracer interface {
	Start(ctx context.Context, ec *execctx.ExecutionContext, name string) (context.Context, Span)
}

// Meter records counters and durations ([20 §5]). Metric names and label sets
// are bounded; no unbounded-cardinality labels (e.g. tenant IDs go to logs,
// not metric labels).
type Meter interface {
	Count(name string, labels ...Field)
	Observe(name string, millis float64, labels ...Field)
}

// Facilities bundles the three signals so a single value threads through the
// composition root.
type Facilities struct {
	Log   Logger
	Trace Tracer
	Meter Meter
}
