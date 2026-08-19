// Health/readiness aggregation and its gRPC surface.
//
// [01 §5] and [16 §5] both make "readiness failure" the detection signal for pod
// loss, and [23 §3.15] sources the availability SLI from "Health and error
// rate" — but no numbered document specifies an exposure mechanism, and [20 §3]
// closes the public airuntime.v1 catalogue at 7 services + EventService ([20
// I1]: an addition needs an ADR). Exposing health as a NEW airuntime.v1 service
// would repeat exactly the violation that blocked increment 12.
//
// This uses the ECOSYSTEM-STANDARD grpc.health.v1.Health service instead
// (google.golang.org/grpc/health): it is not an airuntime.v1 addition, adds no
// proto to this platform's contract, and is what grpc-health-probe / Kubernetes
// gRPC startup/liveness/readiness probes already expect without configuration.
package main

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// platformTenant marks an ExecutionContext used for a platform-level operation
// (a health probe) rather than a tenant request. It is not a sentinel any
// business code checks for — CLAUDE.md forbids that — it exists solely because
// LLMPort.Health's signature carries an ExecutionContext ([14 §3.4]) and a
// probe has no tenant to supply. Mirrors the existing pattern in
// adapter/llm/conformance (a synthetic tenant for non-request-path use).
const platformTenant = "tnt_platform_health"

// dependency is one thing this deployment's readiness depends on. Liveness
// (the process is up and not deadlocked) is answered by the gRPC server
// responding at all; readiness (this deployment can serve real traffic) is the
// aggregate of these.
type dependency struct {
	name string
	// check reports the dependency's live state. It must be fast and must not
	// itself make the platform less available — no dependency's check can be
	// allowed to hang the health surface, so every check is called under its own
	// bounded timeout by the checker, not by the dependency itself.
	check func(ctx context.Context) error
	// required determines whether a failure makes the WHOLE deployment
	// not-ready (Postgres — [01 §5] "fail closed", safety-critical) or only
	// degrades it (Redis, a provider deployment — [01 §5] "degrade": resumption
	// or one provider is lost, the deployment still serves).
	required bool
}

// checker aggregates dependency health into the standard readiness surface and
// keeps the grpc.health.v1 Server's serving status current.
//
// It is intentionally NOT a generic plugin registry: [14 §3.18]'s per-deployment
// breaker state is exactly what governs whether a provider deployment is
// routable, so a provider's readiness contribution reads the SAME breaker the
// router already maintains — this is the seam [15 §3.2]'s domain/model/health.go
// doc comment names ("aggregated into gateway routing").
type checker struct {
	deps    []dependency
	timeout time.Duration
	hs      *health.Server

	mu   sync.Mutex
	last map[string]error // nil = healthy; last observed state per dependency
}

// newChecker builds the aggregator. perCheckTimeout bounds each dependency
// probe so a single hung dependency cannot hang the whole readiness surface —
// the readiness answer for every OTHER dependency must still return promptly.
func newChecker(hs *health.Server, perCheckTimeout time.Duration, deps ...dependency) *checker {
	return &checker{deps: deps, timeout: perCheckTimeout, hs: hs, last: map[string]error{}}
}

// runOnce probes every dependency and republishes the aggregate to the
// grpc.health.v1 server: SERVING when every REQUIRED dependency is healthy,
// NOT_SERVING otherwise. A required-dependency failure fails the whole service
// closed ([01 §5] Postgres); an optional one is recorded but does not flip
// serving status ([01 §5] Redis "degrade... no correctness loss").
func (c *checker) runOnce(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()

	ready := true
	for _, d := range c.deps {
		checkCtx, cancel := context.WithTimeout(ctx, c.timeout)
		err := d.check(checkCtx)
		cancel()
		c.last[d.name] = err
		if err != nil && d.required {
			ready = false
		}
	}
	status := healthpb.HealthCheckResponse_SERVING
	if !ready {
		status = healthpb.HealthCheckResponse_NOT_SERVING
	}
	// The empty service name ("") is the OVERALL server status per the
	// grpc.health.v1 convention: a probe with no `service` field in the request
	// reads this entry. Kubernetes gRPC probes default to that empty name.
	c.hs.SetServingStatus("", status)
}

// runLoop probes on an interval until ctx is cancelled. Called once from
// main's background lifecycle; a fixed interval (not event-driven) matches how
// Kubernetes itself polls readiness, so a probe answer is never staler than one
// interval.
func (c *checker) runLoop(ctx context.Context, interval time.Duration) {
	c.runOnce(ctx) // an immediate first probe, so readiness is not artificially
	// NOT_SERVING for a full interval right after boot.
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.runOnce(ctx)
		}
	}
}

// pingStore adapts a store's liveness (via *pgxpool.Pool.Ping or the memory
// store's trivial always-nil) into a dependency check.
func pingStore(ping func(context.Context) error) dependency {
	return dependency{name: "store", required: true, check: ping}
}

// pingRedis adapts the resume buffer's Redis client. Optional: [01 §5] "Redis
// unavailable → Degrade... no correctness loss".
func pingRedis(ping func(context.Context) error) dependency {
	return dependency{name: "redis", required: false, check: ping}
}

// providerDeploymentHealth reads a provider adapter's OWN Health method ([15
// §3.2]) rather than duplicating a probe — the adapter is what actually knows
// whether it can reach the provider. Optional: one provider deployment being
// down does not make the platform not-ready when a fallback path may still
// route around it via the gateway's breaker/failover.
func providerDeploymentHealth(name string, adapter ports.LLMPort, deployment model.DeploymentID) dependency {
	return dependency{
		name:     name,
		required: false,
		check: func(ctx context.Context) error {
			ec, err := execctx.Root(execctx.Config{Tenant: platformTenant, Correlation: "health_probe"})
			if err != nil {
				return err
			}
			h, err := adapter.Health(ctx, ec, deployment)
			if err != nil {
				return err
			}
			if !h.Routable() {
				return healthUnroutableErr{detail: h.Detail}
			}
			return nil
		},
	}
}

type healthUnroutableErr struct{ detail string }

func (e healthUnroutableErr) Error() string {
	if e.detail == "" {
		return "deployment not routable"
	}
	return "deployment not routable: " + e.detail
}
