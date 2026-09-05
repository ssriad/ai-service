package obs

import (
	"context"

	"github.com/airuntime/platform/internal/platform/execctx"
)

// NewNoop returns Facilities that discard everything. Used where wiring is
// required but signal export is not (tests, the vertical slice before a real
// exporter is attached).
func NewNoop() Facilities {
	return Facilities{Log: noopLogger{}, Trace: noopTracer{}, Meter: noopMeter{}}
}

type noopLogger struct{}

func (noopLogger) Info(context.Context, *execctx.ExecutionContext, string, ...Field)  {}
func (noopLogger) Error(context.Context, *execctx.ExecutionContext, string, ...Field) {}

type noopTracer struct{}

func (noopTracer) Start(ctx context.Context, _ *execctx.ExecutionContext, _ string) (context.Context, Span) {
	return ctx, noopSpan{}
}

type noopSpan struct{}

func (noopSpan) End()                 {}
func (noopSpan) SetAttr(_, _ string)  {}
func (noopSpan) TraceContext() string { return "" }

type noopMeter struct{}

func (noopMeter) Count(string, ...Field)            {}
func (noopMeter) Observe(string, float64, ...Field) {}
