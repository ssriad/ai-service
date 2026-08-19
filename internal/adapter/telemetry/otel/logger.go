package otel

import (
	"context"
	"log/slog"
	"os"

	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// logger implements obs.Logger with structured, level-filtered slog output
// ([23 §3.7]). It is Zone 2 ([23 §3.14]): records carry correlation identifiers
// and the tenant, never content. The obs port accepts only obs.Field (typed
// key/value identifiers) and an event name — there is no code path here that
// accepts a payload, prompt, secret, or free-text application error, so leakage
// is structurally impossible ([23 I12], [ADR-0033]).
type logger struct {
	inner *slog.Logger
}

func newLogger(level string) *logger {
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parseLevel(level)})
	return &logger{inner: slog.New(h)}
}

func parseLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func (l *logger) Info(ctx context.Context, ec *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.inner.LogAttrs(ctx, slog.LevelInfo, event, l.attrs(ctx, ec, fields)...)
}

func (l *logger) Error(ctx context.Context, ec *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.inner.LogAttrs(ctx, slog.LevelError, event, l.attrs(ctx, ec, fields)...)
}

// attrs assembles the required correlation fields ([23 §3.7 "Required fields"])
// plus the caller's typed fields. The correlation set comes from ec (tenant,
// run, correlation) and the trace context (trace_id, span_id), so a log line is
// joinable to traces and the graph on any identifier ([23 §3.2]). ec may be nil
// at the edge before it is constructed.
func (l *logger) attrs(ctx context.Context, ec *execctx.ExecutionContext, fields []obs.Field) []slog.Attr {
	out := make([]slog.Attr, 0, len(fields)+5)
	if ec != nil {
		out = append(out,
			slog.String("tenant_id", ec.Tenant().String()),
			slog.String("run_id", ec.RunID()),
			slog.String("correlation_id", ec.Correlation()),
		)
	}
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		out = append(out,
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
	}
	for _, f := range fields {
		out = append(out, slog.String(f.Key, f.Value))
	}
	return out
}
