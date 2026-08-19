// Package otel is the OpenTelemetry adapter (L4, [23 §3.4], [03 §3.5.1]). It is
// the ONLY package that imports the OpenTelemetry SDK ([23 I18]): everything
// above it depends solely on obs.Facilities ([internal/platform/obs]), so the
// runtime stays swappable and the domain/application layers never see OTel.
//
// Scope boundary ([23 §3.4], [01 §3.12], increment ruling Option A): the
// deployment-scoped settings here (endpoints, enable/disable, base sampling,
// service identity, resource attributes) are owned EXCLUSIVELY by the
// composition root and loaded once at startup — never through
// ConfigurationProvider, which is per-tenant. Tenant-scoped sampling ([23
// §3.5.2]) is a deferred extension point (see samplerFor) pending ADR-0014.
//
// Privacy ([23 §3.14], [ADR-0033]): traces and logs are Zone 2 (tenant identity
// as metadata is permitted); metrics are Zone 1 (NO tenant identity, no
// high-cardinality labels — enforced structurally by the meter never reading the
// ExecutionContext). No signal here carries content: obs.Field/obs is
// structurally content-free, and this adapter adds only identifiers.
package otel

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/airuntime/platform/internal/platform/obs"
)

// Config is the deployment-scoped observability configuration ([23 §3.4]). The
// composition root populates it from the environment once at boot; nothing here
// is tenant-scoped, so no field is ever read from ConfigurationProvider.
type Config struct {
	// Enabled turns exporting on. When false, New returns Facilities that trace
	// and log locally but export nothing — a valid, safe default ([23 §5]:
	// telemetry failure never blocks the request path).
	Enabled bool
	// ServiceName / ServiceVersion / Environment identify the emitting service
	// in every signal (OTel resource attributes).
	ServiceName    string
	ServiceVersion string
	Environment    string
	// OTLPTraceEndpoint / OTLPMetricEndpoint are the collector endpoints. Empty
	// disables that exporter even when Enabled.
	OTLPTraceEndpoint  string
	OTLPMetricEndpoint string
	// Insecure uses a plaintext OTLP connection (dev collectors); production
	// deployments set this false and terminate TLS at the collector.
	Insecure bool
	// SampleRatio is the base (deployment-default) head-sampling ratio ([23
	// §3.5.2]). Tenant-configurable sampling is a deferred extension point.
	SampleRatio float64
	// LogLevel is the minimum level the structured logger emits ([23 §3.7]).
	LogLevel string
	// ResourceAttributes are extra deployment attributes attached to every signal.
	ResourceAttributes map[string]string
}

// Providers holds the constructed SDK providers so the composition root can
// shut them down cleanly (flush buffered spans/metrics on exit).
type Providers struct {
	tracer *sdktrace.TracerProvider
	meter  *sdkmetric.MeterProvider
}

// Shutdown flushes and stops the providers. Bounded so a hung collector cannot
// wedge process exit ([23 §5]).
func (p *Providers) Shutdown(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if p.tracer != nil {
		_ = p.tracer.Shutdown(ctx)
	}
	if p.meter != nil {
		_ = p.meter.Shutdown(ctx)
	}
}

// New builds the OTel-backed obs.Facilities from deployment config, plus the
// Providers for shutdown. When cfg.Enabled is false (or an endpoint is empty),
// the corresponding exporter is omitted; the facilities remain fully functional
// and simply export nothing, so a caller's code path is identical either way
// ([23 §5]: observability degradation never affects correctness).
func New(ctx context.Context, cfg Config) (obs.Facilities, *Providers, error) {
	res, err := buildResource(ctx, cfg)
	if err != nil {
		return obs.Facilities{}, nil, err
	}

	// Traces (Zone 2). W3C trace-context propagation so correlation crosses
	// process hops without carrying tenant data in the propagated header.
	otel.SetTextMapPropagator(propagation.TraceContext{})
	tp, err := buildTracerProvider(ctx, cfg, res)
	if err != nil {
		return obs.Facilities{}, nil, err
	}
	otel.SetTracerProvider(tp)

	// Metrics (Zone 1). The meter provider drives the OTLP metric exporter when
	// configured; otherwise it records to a no-op reader.
	mp, err := buildMeterProvider(ctx, cfg, res)
	if err != nil {
		return obs.Facilities{}, nil, err
	}
	otel.SetMeterProvider(mp)

	tracer := newTracer(tp.Tracer(cfg.ServiceName))
	meter, err := newMeter(mp.Meter(cfg.ServiceName))
	if err != nil {
		return obs.Facilities{}, nil, err
	}
	logger := newLogger(cfg.LogLevel)

	return obs.Facilities{Log: logger, Trace: tracer, Meter: meter},
		&Providers{tracer: tp, meter: mp}, nil
}

func buildResource(ctx context.Context, cfg Config) (*resource.Resource, error) {
	attrs := make([]attribute.KeyValue, 0, 3+len(cfg.ResourceAttributes))
	if cfg.ServiceName != "" {
		attrs = append(attrs, semconv.ServiceName(cfg.ServiceName))
	}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(cfg.ServiceVersion))
	}
	if cfg.Environment != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentKey.String(cfg.Environment))
	}
	// Deployment resource attributes only — never per-tenant/per-request data.
	for k, v := range cfg.ResourceAttributes {
		attrs = append(attrs, attribute.String(k, v))
	}
	return resource.New(ctx, resource.WithAttributes(attrs...))
}

// samplerFor returns the base head sampler ([23 §3.5.2]). Tenant-configurable
// sampling is a DEFERRED extension point: when ADR-0014 is accepted and a
// bounded per-tenant ratio can be resolved, a ParentBased sampler wrapping a
// per-tenant decision replaces this — behind this same function, with no change
// above the adapter.
func samplerFor(ratio float64) sdktrace.Sampler {
	if ratio <= 0 {
		return sdktrace.NeverSample()
	}
	if ratio >= 1 {
		return sdktrace.AlwaysSample()
	}
	// ParentBased so a sampling decision made at the run root propagates and a
	// run is never partially sampled ([23 §3.5.2]).
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
}

func buildTracerProvider(ctx context.Context, cfg Config, res *resource.Resource) (*sdktrace.TracerProvider, error) {
	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(samplerFor(cfg.SampleRatio)),
	}
	if cfg.Enabled && cfg.OTLPTraceEndpoint != "" {
		exp, err := otlptracegrpc.New(ctx, traceExporterOpts(cfg)...)
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exp))
	}
	return sdktrace.NewTracerProvider(opts...), nil
}

func buildMeterProvider(ctx context.Context, cfg Config, res *resource.Resource) (*sdkmetric.MeterProvider, error) {
	opts := []sdkmetric.Option{sdkmetric.WithResource(res)}
	if cfg.Enabled && cfg.OTLPMetricEndpoint != "" {
		exp, err := otlpmetricgrpc.New(ctx, metricExporterOpts(cfg)...)
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)))
	}
	return sdkmetric.NewMeterProvider(opts...), nil
}

func traceExporterOpts(cfg Config) []otlptracegrpc.Option {
	o := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(cfg.OTLPTraceEndpoint)}
	if cfg.Insecure {
		o = append(o, otlptracegrpc.WithInsecure())
	}
	return o
}

func metricExporterOpts(cfg Config) []otlpmetricgrpc.Option {
	o := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(cfg.OTLPMetricEndpoint)}
	if cfg.Insecure {
		o = append(o, otlpmetricgrpc.WithInsecure())
	}
	return o
}
