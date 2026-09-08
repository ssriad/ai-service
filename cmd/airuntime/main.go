// Command airuntime is the composition root (L5, [03 §3.1.5]). This is the ONE
// place concrete adapters are chosen, wired to the application services, and
// bound to the transport. Nothing below this layer names an adapter; nothing
// here contains business or orchestration logic — it only assembles.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	"github.com/airuntime/platform/internal/adapter/bus/jetstream"
	"github.com/airuntime/platform/internal/adapter/cache"
	"github.com/airuntime/platform/internal/adapter/catalog"
	"github.com/airuntime/platform/internal/adapter/config/devfs"
	"github.com/airuntime/platform/internal/adapter/grpcapi"
	"github.com/airuntime/platform/internal/adapter/llm/anthropic"
	anthropichttp "github.com/airuntime/platform/internal/adapter/llm/anthropic/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/openai"
	"github.com/airuntime/platform/internal/adapter/llm/openai/httptransport"
	"github.com/airuntime/platform/internal/adapter/llm/shared"
	pluginhostadapter "github.com/airuntime/platform/internal/adapter/pluginhost"
	"github.com/airuntime/platform/internal/adapter/registry"
	"github.com/airuntime/platform/internal/adapter/store/memory"
	"github.com/airuntime/platform/internal/adapter/store/postgres"
	adapterstream "github.com/airuntime/platform/internal/adapter/stream"
	"github.com/airuntime/platform/internal/adapter/telemetry/otel"
	toolexecadapter "github.com/airuntime/platform/internal/adapter/toolexec"
	appaudit "github.com/airuntime/platform/internal/app/audit"
	appconfig "github.com/airuntime/platform/internal/app/config"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	appeventconsumer "github.com/airuntime/platform/internal/app/eventconsumer"
	"github.com/airuntime/platform/internal/app/gateway"
	"github.com/airuntime/platform/internal/app/lifecycle"
	apporchestrator "github.com/airuntime/platform/internal/app/orchestrator"
	apppluginhost "github.com/airuntime/platform/internal/app/pluginhost"
	"github.com/airuntime/platform/internal/app/ports"
	apprun "github.com/airuntime/platform/internal/app/run"
	appstream "github.com/airuntime/platform/internal/app/stream"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/domain/toolreg"
	"github.com/airuntime/platform/internal/platform/clock"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
	"github.com/airuntime/platform/internal/runtime/relay"
)

// store is the concrete backing: a UnitOfWork, a GraphReader, and an
// AuditReader.
type store interface {
	ports.UnitOfWork
	ports.GraphReader
	ports.AuditReader
	ports.RunReader
}

func main() {
	ctx := context.Background()

	// Deployment configuration is parsed and validated ONCE, in full, before
	// anything else runs ([01 §3.12.5] "validated at startup, and fails fast").
	// Every error found is reported together — an operator with several
	// mistakes sees all of them on this boot, not one per restart.
	cfg, cfgErrs := loadConfig()
	if len(cfgErrs) > 0 {
		log.Printf("deployment configuration is invalid (%d error(s)):", len(cfgErrs))
		for _, e := range cfgErrs {
			log.Printf("  - %v", e)
		}
		log.Fatalf("startup aborted: fix the configuration above and restart")
	}

	// Observability is wired here from DEPLOYMENT-scoped config read once at boot
	// ([23 §3.4], [01 §3.12]) — never through ConfigurationProvider, which is
	// per-tenant. If the OTel adapter fails to construct, fall back to Noop:
	// observability must never block startup or the request path ([23 §5]).
	facilities, otelProviders := buildObservability(ctx, cfg.otel)
	if otelProviders != nil {
		defer otelProviders.Shutdown(ctx)
	}
	// Tenant configuration is PULLED from the consuming application through the
	// ConfigurationProvider port and held in a bounded cache — never persisted
	// ([ADR-0000 P19], [01 I17]). The resolver owns the per-class staleness and
	// fail-closed/degrade contract ([01 §3.12.2-4]), so no caller can bypass it.
	//
	// It is constructed here but not yet consumed by a request path: its
	// consumers — Behaviors ([01 §3.13], [27]), tenant budgets ([01 §3.12.2]),
	// grant resolution ([18 §3.4]), and provider routing preference ([14 §3.7.1])
	// — are later milestones. Building it in the one composition root proves the
	// wiring (provider → resolver) and keeps its construction where it belongs.
	// Resolution needs a tenant, so unlike deployment configuration it cannot be
	// validated at startup ([01 §3.12.5]).
	configResolver := buildConfigResolver(cfg, facilities)

	// The stream hub (same-pod live) and the optional Redis resume buffer
	// (cross-pod, resumable) both receive committed nodes post-commit, so live
	// streaming originates only from committed nodes ([16 §3.1.2], [ADR-0042]).
	hub := adapterstream.NewHub(0)
	redisBuf, redisClient, closeRedis := chooseResumeBuffer(cfg)
	defer closeRedis()

	observers := []ports.GraphCommitObserver{hub}
	if redisBuf != nil {
		observers = append(observers, redisBuf)
	}
	st, platformAudit, pgPool, closeStore := chooseStore(ctx, cfg, observers...)
	defer closeStore()

	convSvc := appconv.New(st, facilities)
	streamSvc := appstream.New(adapterstream.NewDegradingSource(st, hub, redisBuf), facilities)
	runSvc := apprun.New(st, facilities) // GetRun: read-only snapshot over the graph.
	auditSvc, err := appaudit.New(st, st, facilities)
	if err != nil {
		log.Fatalf("audit service: %v", err)
	}

	// The OpenAI-compatible provider adapter is constructed here from DEPLOYMENT
	// configuration ([15 §3.11], [ADR-0000 P19]) — endpoint and API key from the
	// environment, never tenant config. It is not yet consumed: the gateway/router
	// that dispatches to it is a later M3 increment. Building it here proves the
	// wiring (transport → adapter) is correct and keeps its construction in the one
	// composition root. When absent from config, no adapter is built.
	// The gateway router ([14 §3.7]) is assembled from the configured provider
	// adapters and a catalog describing the model each serves. It performs
	// deterministic model selection + single-adapter dispatch, with [14 §3.18]'s
	// per-deployment circuit breaking and bulkheads. It is not yet consumed by a
	// live request path (the gRPC surface that calls it is a later increment);
	// building it here proves the wiring and keeps construction in the one
	// composition root, and lets its health feed the readiness surface below.
	openaiAdapter := chooseOpenAIAdapter(cfg.openai)
	anthropicAdapter := chooseAnthropicAdapter(cfg.anthropic)
	router := chooseGateway(cfg, facilities, openaiAdapter, anthropicAdapter)
	if router != nil {
		log.Printf("gateway router configured")
	}

	// The M4 plugin host ([05], [09]) is built from the SAME "absence, not a
	// disabled flag" discipline as the gateway above: PublishEvent has no
	// durable backing without JetStream configured, so rather than silently
	// no-op'ing plugin events this deployment cannot actually deliver, the
	// whole plugin host is simply not constructed when NATS_URL is unset —
	// hostServer stays nil and HostService is never registered on g below.
	// No plugin dial targets exist yet either (mTLS/dial config is a
	// separate, later increment, [05 §3.5]'s enforcement layer), so
	// instanceDirectory starts and stays empty: the wiring is real and
	// live, proven the same way chooseGateway proves the model gateway's
	// wiring before any request path calls it, but no plugin instance can
	// be dispatched to yet.
	hostServer, toolExecSvc, capRegistry := buildPluginHost(cfg, facilities, configResolver, platformAudit)
	if hostServer != nil {
		log.Printf("plugin host configured (tool execution service: %v)", toolExecSvc != nil)
	}

	// EventService.Subscribe ([20 §3.2], [17 Q2]) — the only sanctioned way
	// anything outside the runtime touches the event bus. Its own JetStream
	// connection, separate from the plugin host's and the relay binary's:
	// each is an independent NATS client with its own lifecycle, matching
	// how the plugin host's publisher above is already independent of the
	// relay's. Absent, not disabled, when NATS_URL is unset — the same
	// discipline chooseOpenAIAdapter and buildPluginHost already apply.
	eventSvc := buildEventConsumerService(cfg, facilities)
	if eventSvc != nil {
		log.Printf("event consumer configured")
	}

	// The orchestrator (internal/app/orchestrator, the Stage Runner's
	// minimal real pipeline — see that package's own doc comment for
	// scope) gives toolExecSvc its first real caller. It requires the
	// SAME capability registry the plugin host resolves against, so it is
	// only constructed when the plugin host itself is — a StartRun call
	// with no plugin host configured would have nothing to resolve
	// against, the same "absence, not a disabled flag" reasoning as
	// every other optional adapter here.
	var orchestratorSvc *apporchestrator.Service
	if hostServer != nil {
		// router is a concrete *gateway.Router that may itself be nil (no
		// provider configured) — passed through an explicit typed-nil check
		// rather than directly, since assigning a nil *gateway.Router to the
		// ModelCompleter interface parameter would produce a NON-nil
		// interface value wrapping a nil pointer, defeating
		// orchestrator.Service's own `s.completer == nil` guard (the classic
		// Go "nil interface vs. nil concrete value" pitfall).
		var completer apporchestrator.ModelCompleter
		if router != nil {
			completer = router
		}
		var err error
		orchestratorSvc, err = apporchestrator.New(st, capRegistry, toolExecSvc, completer, facilities)
		if err != nil {
			log.Fatalf("orchestrator: %v", err)
		}
	}

	// The Workflow Engine's executor ([07 §3.9.1] "W->>PG: load history,
	// fold to state, verify node still Ready" through "invoke... append
	// NodeCompleted") gives toolExecSvc a SECOND real caller, alongside the
	// orchestrator above. Requires the SAME capability registry (hence
	// gated on hostServer, same reasoning as orchestratorSvc), a real
	// Postgres pool (workflowexec.DefinitionReader/WaitReader read
	// workflow_definitions/workflow_waits, absent for the memory store),
	// NATS (its own WorkflowTaskConsumer connection, separate from every
	// other JetStream client in this file, same "each adapter dials
	// independently" discipline buildEventConsumerService already
	// follows), AND relayDatabaseURL: workflowexec.InstanceReader
	// (postgres.InstanceLookup) is a CROSS-TENANT, BYPASSRLS
	// (airuntime_relay) read by necessity — every executor entry point is
	// handed only an instance id, before any tenant is known, and RLS
	// cannot scope a read to a tenant that read's own job is to discover
	// (migration 0013's own reasoning) — "absence, not a disabled flag"
	// on all four.
	stopWorkflowExecutor := func() {}
	var workflowExecSvc *workflowexec.Service
	if hostServer != nil && pgPool != nil && cfg.natsURL != "" && cfg.relayDatabaseURL != "" {
		execCtx, stop := context.WithCancel(ctx)
		stopWorkflowExecutor = stop
		workflowExecSvc = startWorkflowExecutor(execCtx, cfg, st, capRegistry, toolExecSvc, pgPool, facilities)
		log.Printf("workflow executor configured")
	}
	defer stopWorkflowExecutor()

	// The interceptor stack ([20 §10]) is assembled here, outermost-first, and
	// nowhere else — its order is load-bearing and asserted by a test ([20 I8]).
	// deadlineCap bounds every RPC ([20 §7]); idempotencyRequired names the RPCs
	// in [20 §4.1]'s required class; authConfig is the claim JWT verification
	// policy ([ADR-0045]) — zero value when AUTH_JWT_* is unset, the same
	// "absence, not a disabled flag" pattern as every other optional adapter in
	// this file. Position 7 (grant-ceiling check) remains an unbuilt extension
	// point pending ConfigurationProvider ([ADR-0045] D3).
	authConfig, err := buildAuthConfig(cfg.auth)
	if err != nil {
		log.Fatalf("auth config: %v", err)
	}
	interceptors := grpcapi.NewInterceptors(facilities, cfg.idempotencyDeadline, map[string]bool{
		airuntimev1.ConversationService_CreateConversation_FullMethodName: true,
		airuntimev1.RunService_StartRun_FullMethodName:                    true,
		// [20 §4.1] "ResolveApproval: Required — Also bound to the
		// argument digest" — CancelRun is deliberately absent from this
		// set ("Cancel*: Optional — naturally idempotent by target state").
		airuntimev1.RunService_ResolveApproval_FullMethodName: true,
	}, authConfig)

	g := grpc.NewServer(interceptors.ServerOptions()...)
	grpcapi.NewConversationServer(convSvc, platformAudit, facilities).Register(g)
	grpcapi.NewRunServer(orchestratorSvc, streamSvc, runSvc, workflowExecSvc, platformAudit, facilities).Register(g)
	grpcapi.NewAuditServer(auditSvc, platformAudit, facilities).Register(g)
	grpcapi.NewEventServer(eventSvc, platformAudit, facilities).Register(g)
	if hostServer != nil {
		hostServer.Register(g)
	}

	// Health/readiness ([01 §5], [16 §5], [23 §3.15]) via the ECOSYSTEM-STANDARD
	// grpc.health.v1.Health service — NOT a new airuntime.v1 RPC, so [20 §3]'s
	// closed public catalogue is untouched ([20 I1] would otherwise need an ADR
	// for the addition; this is the same constraint that blocked increment 12).
	hs := health.NewServer()
	healthpb.RegisterHealthServer(g, hs)
	hc := buildChecker(hs, cfg, pgPool, redisClient, openaiAdapter, anthropicAdapter)
	checkerCtx, stopChecker := context.WithCancel(ctx)
	defer stopChecker()
	go hc.runLoop(checkerCtx, 5*time.Second)

	lis, err := net.Listen("tcp", cfg.listenAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.listenAddr, err)
	}
	log.Printf("airuntime serving gRPC on %s (store=%s)", cfg.listenAddr, cfg.store)

	runAndDrain(g, lis, hs, cfg.drainTimeout)
}

// runAndDrain serves until SIGTERM/SIGINT, then drains ([01 §3.11] "preStop:
// drain streams"): it flips readiness to NOT_SERVING FIRST — so a Kubernetes
// Service/Ingress stops routing NEW requests to this pod within one readiness
// probe interval — and only then calls GracefulStop, which lets in-flight RPCs
// (including live SSE/gRPC streams, [16 §5] "pod loss... clients resume from
// sequence") finish on their own. A bounded drainTimeout forces a hard Stop if
// draining runs long, so a stuck stream cannot block the pod from terminating
// past its Kubernetes terminationGracePeriod.
func runAndDrain(g *grpc.Server, lis net.Listener, hs *health.Server, drainTimeout time.Duration) {
	serveErr := make(chan error, 1)
	go func() { serveErr <- g.Serve(lis) }()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	select {
	case err := <-serveErr:
		if err != nil {
			log.Fatalf("serve: %v", err)
		}
		return
	case <-sigCtx.Done():
	}

	log.Printf("shutdown signal received: draining (timeout=%s)", drainTimeout)
	// Readiness flips BEFORE the drain starts: it is what stops new traffic from
	// arriving while GracefulStop below waits for what already has.
	hs.Shutdown()

	drained := make(chan struct{})
	go func() {
		g.GracefulStop()
		close(drained)
	}()

	select {
	case <-drained:
		log.Printf("drain complete")
	case <-time.After(drainTimeout):
		log.Printf("drain timeout exceeded; forcing stop")
		g.Stop()
		<-drained
	}
}

// chooseStore selects the store implementation, wiring the commit observers.
// Postgres in a real deployment; memory for offline boot and smoke checks.
// Returns the pgxpool.Pool too (nil for memory) so its liveness can feed the
// readiness surface without a second, divergent connection. The
// PlatformAuditWriter ([A5 §4.8b], [ADR-0043]) always matches the chosen
// backend — there is no independent "audit store" configuration knob.
func chooseStore(ctx context.Context, cfg deploymentConfig, observers ...ports.GraphCommitObserver) (store, ports.PlatformAuditWriter, *pgxpool.Pool, func()) {
	if cfg.store == "postgres" {
		pool, err := pgxpool.New(ctx, cfg.databaseURL)
		if err != nil {
			log.Fatalf("postgres pool: %v", err)
		}
		return postgres.New(pool, observers...), postgres.NewPlatformAudit(pool), pool, func() { pool.Close() }
	}
	return memory.New(observers...), memory.NewPlatformAudit(), nil, func() {}
}

// buildObservability constructs the OTel-backed obs.Facilities from
// deployment-scoped environment configuration ([23 §3.4], Option A ruling). On
// any construction error it degrades to Noop so startup never fails on
// observability ([23 §5]). Returns nil providers when Noop is used.
func buildObservability(ctx context.Context, cfg otelConfig) (obs.Facilities, *otel.Providers) {
	facilities, providers, err := otel.New(ctx, otel.Config{
		Enabled:            cfg.enabled,
		ServiceName:        cfg.serviceName,
		ServiceVersion:     cfg.serviceVersion,
		Environment:        cfg.environment,
		OTLPTraceEndpoint:  cfg.otlpTraceEndpoint,
		OTLPMetricEndpoint: cfg.otlpMetricEndpoint,
		Insecure:           cfg.insecure,
		SampleRatio:        cfg.sampleRatio,
		LogLevel:           cfg.logLevel,
	})
	if err != nil {
		log.Printf("observability: OTel init failed (%v); using no-op facilities", err)
		return obs.NewNoop(), nil
	}
	return facilities, providers
}

// chooseOpenAIAdapter constructs the OpenAI-compatible adapter from validated
// deployment configuration ([15 §3.11], [ADR-0000 P19]). Returns nil when
// unconfigured (BaseURL empty — loadConfig already rejected a half-configured
// pair). The concrete HTTP/SSE transport carries the wire; the adapter owns
// translation; tool-call IDs are minted via the platform ID authority.
func chooseOpenAIAdapter(cfg providerConfig) *openai.Adapter {
	if cfg.baseURL == "" {
		return nil
	}
	tx, err := httptransport.New(httptransport.Config{
		BaseURL:        cfg.baseURL,
		APIKey:         cfg.apiKey,
		RequestTimeout: 60 * time.Second,
		OrgHeader:      cfg.org,
	})
	if err != nil {
		log.Fatalf("openai transport: %v", err)
	}
	adapter, err := openai.New(openai.Config{
		WireModel:    cfg.wireModel,
		Deployment:   model.DeploymentID(cfg.deployment),
		Capabilities: shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput),
		SupportedParams: shared.SupportedParams{
			Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true, Seed: true,
		},
	}, tx, func() string { return ids.New("tc") })
	if err != nil {
		log.Fatalf("openai adapter: %v", err)
	}
	return adapter
}

// chooseAnthropicAdapter constructs the Anthropic-compatible adapter from
// validated deployment configuration ([15 §3.11], [ADR-0000 P19]). Returns nil
// when unconfigured. Anthropic has no embeddings; the adapter declares only the
// operations it serves.
func chooseAnthropicAdapter(cfg providerConfig) *anthropic.Adapter {
	if cfg.baseURL == "" {
		return nil
	}
	tx, err := anthropichttp.New(anthropichttp.Config{
		BaseURL:        cfg.baseURL,
		APIKey:         cfg.apiKey,
		Version:        cfg.version,
		RequestTimeout: 60 * time.Second,
	})
	if err != nil {
		log.Fatalf("anthropic transport: %v", err)
	}
	adapter, err := anthropic.New(anthropic.Config{
		WireModel:    cfg.wireModel,
		Deployment:   model.DeploymentID(cfg.deployment),
		Capabilities: shared.DeclareCapabilities(model.CapStreaming, model.CapToolCalling),
		SupportedParams: shared.SupportedParams{
			Temperature: true, TopP: true, MaxOutputTokens: true, StopSequences: true,
		},
		DefaultMaxTokens: 4096,
	}, tx, func() string { return ids.New("tc") })
	if err != nil {
		log.Fatalf("anthropic adapter: %v", err)
	}
	return adapter
}

// providerWiring binds one configured adapter to the deployment it serves.
//
// It carries no model identity and no capabilities: those are CATALOG facts
// ([14 §3.3.1] — platform reference data), and duplicating them here would let
// the composition root disagree with the catalog about what a model can do. The
// binding this type does own — which adapter serves a deployment — is exactly
// what the catalog cannot know, because it is credentials and endpoints
// ([15 §3.11]).
type providerWiring struct {
	provider   model.ProviderID
	deployment model.DeploymentID
	adapter    ports.LLMPort
}

// chooseGateway assembles the gateway router ([14 §3.7]) from whatever provider
// adapters are configured. It LOADS the model catalog from its source ([14
// §3.3.1] platform reference data), builds an immutable AdapterRegistry binding
// each catalog deployment to its provider's adapter, and constructs the Router
// with [14 §3.18]'s resilience controls. Returns nil when no provider is
// configured.
//
// The split matters: the catalog says what models exist and what they cost; the
// composition root says which endpoint and credentials serve a deployment
// ([15 §3.11]). Neither is tenant configuration ([ADR-0000 P19], [14 I19]).
func chooseGateway(cfg deploymentConfig, facilities obs.Facilities, openaiAdapter *openai.Adapter, anthropicAdapter *anthropic.Adapter) *gateway.Router {
	var wirings []providerWiring
	if openaiAdapter != nil {
		wirings = append(wirings, providerWiring{
			provider:   "openai_compatible",
			deployment: model.DeploymentID(cfg.openai.deployment),
			adapter:    openaiAdapter,
		})
	}
	if anthropicAdapter != nil {
		wirings = append(wirings, providerWiring{
			provider:   "anthropic_compatible",
			deployment: model.DeploymentID(cfg.anthropic.deployment),
			adapter:    anthropicAdapter,
		})
	}
	if len(wirings) == 0 {
		return nil
	}

	// The MODEL CATALOG is platform reference data loaded from a source ([14
	// §3.3.1]), not synthesized here: which models exist and what they cost is
	// not something the composition root knows. What the composition root does
	// own is the DEPLOYMENT→adapter binding below — which concrete endpoint
	// serves a catalog deployment, and with what credentials ([15 §3.11]).
	modelCatalog, err := chooseCatalogSource(cfg.modelCatalogPath).Load()
	if err != nil {
		log.Fatalf("gateway catalog: %v", err)
	}

	regs := make([]gateway.Registration, 0, len(wirings))
	for _, w := range wirings {
		regs = append(regs, gateway.Registration{
			Provider:    w.provider,
			Adapter:     w.adapter,
			Deployments: []model.DeploymentID{w.deployment},
		})
	}

	adapters, err := gateway.NewAdapterRegistry(regs...)
	if err != nil {
		log.Fatalf("gateway adapter registry: %v", err)
	}
	// Same-model failover enabled by default ([14 §3.8.1]); different-model
	// fallback stays disabled until a tenant policy source is wired ([ADR-0000 P8]
	// fail-closed). Resilience ([14 §3.18]) is configured from validated
	// deployment config; both breaker and bulkhead default ON (see loadConfig).
	resilience := gateway.ResiliencePolicy{
		Breaker: gateway.BreakerPolicy{
			Enabled:          cfg.resilience.breakerEnabled,
			FailureThreshold: cfg.resilience.breakerFailureThreshold,
			OpenDuration:     cfg.resilience.breakerOpenDuration,
			HalfOpenProbes:   cfg.resilience.breakerHalfOpenProbes,
		},
		Bulkhead: gateway.BulkheadPolicy{
			Enabled:        cfg.resilience.bulkheadEnabled,
			MaxConcurrent:  cfg.resilience.bulkheadMaxConcurrent,
			MaxQueueDepth:  cfg.resilience.bulkheadMaxQueueDepth,
			AcquireTimeout: cfg.resilience.bulkheadAcquireTimeout,
		},
	}
	router, err := gateway.NewRouterWithResilience(
		registry.NewFromCatalog(modelCatalog), adapters, gateway.DefaultFallbackPolicy(),
		chooseResponseCache(cfg.gatewayCache, facilities), resilience, facilities)
	if err != nil {
		log.Fatalf("gateway router: %v", err)
	}
	return router
}

// buildPluginHost assembles the M4 plugin host end to end: the Capability
// and Tool Registry holders (empty until a Lifecycle Manager populates
// them — [05 §3.4.1], not yet built), the binding store ([04 I8]
// confused-deputy protection), the session store and instance directory
// PluginDispatcher needs ([05 §3.5]'s "Plugin Host Client"), the event
// publisher, and finally the app service and its gRPC HostServiceServer.
//
// Returns nil when JetStream is not configured — PublishEvent has no
// durable backing without it, so the whole plugin host is absent rather
// than silently accepting events it cannot deliver ([ADR-0000 P19]-style
// "absence, not a disabled flag," the same rule chooseOpenAIAdapter and
// chooseAnthropicAdapter already apply to their own credentials).
func buildPluginHost(cfg deploymentConfig, facilities obs.Facilities, configResolver *appconfig.Resolver, platformAudit ports.PlatformAuditWriter) (*pluginhostadapter.HostServer, *apptoolexec.Service, *pluginhostadapter.CapabilityRegistryHolder) {
	if cfg.natsURL == "" {
		return nil, nil, nil
	}
	pub, _, err := jetstream.Connect(context.Background(), cfg.natsURL)
	if err != nil {
		log.Fatalf("plugin host jetstream: %v", err)
	}

	emptyCapRegistry, err := capreg.NewRegistry(nil)
	if err != nil {
		log.Fatalf("plugin host capability registry: %v", err)
	}
	emptyToolRegistry, err := toolreg.NewRegistry(nil)
	if err != nil {
		log.Fatalf("plugin host tool registry: %v", err)
	}
	capRegistry := pluginhostadapter.NewCapabilityRegistryHolder(emptyCapRegistry)
	toolRegistry := toolexecadapter.NewToolRegistryHolder(emptyToolRegistry)

	bindings, err := pluginhostadapter.NewBindingStore(pluginhostadapter.BindingStoreConfig{TTL: 5 * time.Minute}, clock.System{})
	if err != nil {
		log.Fatalf("plugin host binding store: %v", err)
	}

	sessions := pluginhostadapter.NewInMemorySessions()
	directory := pluginhostadapter.NewInstanceDirectory()
	dispatcher, err := pluginhostadapter.NewPluginDispatcher(
		pluginhostadapter.DispatcherConfig{RequestTimeout: 60 * time.Second}, directory, capRegistry, sessions)
	if err != nil {
		log.Fatalf("plugin dispatcher: %v", err)
	}

	// The Lifecycle Manager ([05 §3.4.1]) runs ONE admission pass at
	// startup against LocalSource when PLUGIN_SOURCE_ROOT is configured —
	// dev-only (see LocalSource's own doc comment: insecure dial, paired
	// with PermissiveVerifier). No admission pass runs, and the catalogue
	// simply stays empty, when it is unset — the plugin host is still
	// live (HostService is registered, InvokeCapability etc. all work),
	// exactly like a real deployment before its first plugin is
	// installed. A production PluginSource (OCI, marketplace) and its
	// paired real SignatureVerifier are later increments; the Lifecycle
	// Manager itself does not change when they arrive ([05 §3.12.1]).
	lcm, err := lifecycle.New(
		lifecycle.Config{HostABI: cfg.hostABI}, capRegistry, directory, toolRegistry, dispatcher, lifecycle.PermissiveVerifier{},
		func() capreg.InstanceID { return capreg.InstanceID(ids.New("inst")) }, platformAudit, facilities)
	if err != nil {
		log.Fatalf("lifecycle manager: %v", err)
	}
	if cfg.pluginSourceRoot != "" {
		srcCfg := pluginhostadapter.LocalSourceConfig{Root: cfg.pluginSourceRoot, RequestTimeout: 10 * time.Second}
		// A real mTLS Dialer replaces LocalSource's default insecure dev
		// dial when PLUGIN_TLS_* is fully configured ([05 §3.5] "mTLS with
		// plugin identity") — LocalSource's discovery logic (filesystem
		// layout, per-artifact fault isolation) is identical either way;
		// only the transport underneath changes.
		if cfg.pluginTLS.configured() {
			dialer, err := pluginhostadapter.NewDialer(pluginhostadapter.TLSConfig{
				CAFile: cfg.pluginTLS.caFile, CertFile: cfg.pluginTLS.certFile, KeyFile: cfg.pluginTLS.keyFile,
			}, 10*time.Second)
			if err != nil {
				log.Fatalf("plugin mTLS dialer: %v", err)
			}
			srcCfg.Dialer = dialer
			log.Printf("plugin host dialing instances over mTLS")
		}
		src, err := pluginhostadapter.NewLocalSource(srcCfg)
		if err != nil {
			log.Fatalf("plugin local source: %v", err)
		}
		outcomes, err := lcm.AdmitAll(context.Background(), execctx.System(execctx.Config{}), src)
		if err != nil {
			log.Fatalf("plugin admission: %v", err)
		}
		for _, o := range outcomes {
			if o.Admitted {
				log.Printf("plugin admitted: %s@%s", o.Name, o.Version)
			} else {
				log.Printf("plugin rejected: %s@%s (%s)", o.Name, o.Version, o.RejectionReason)
			}
		}
	}

	toolSvc, err := apptoolexec.New(toolRegistry, toolexecadapter.NewAdapter(), dispatcher, facilities)
	if err != nil {
		log.Fatalf("toolexec service: %v", err)
	}
	events := pluginhostadapter.NewEventPublisherAdapter(pub)
	hostSvc, err := apppluginhost.New(
		capRegistry, bindings, dispatcher, events, configResolver,
		func() apppluginhost.BindingToken { return apppluginhost.BindingToken(randomToken()) }, facilities)
	if err != nil {
		log.Fatalf("plugin host service: %v", err)
	}

	server, err := pluginhostadapter.NewHostServer(hostSvc, sessions, facilities)
	if err != nil {
		log.Fatalf("plugin host server: %v", err)
	}
	// toolSvc has no caller yet — the Stage Runner's Tool Execution stage
	// ([06] stage 13) that would call Invoke is a later increment. Returned
	// here rather than discarded, same as chooseGateway's router above,
	// proving the wiring compiles end to end before any request path exists
	// to exercise it.
	return server, toolSvc, capRegistry
}

// buildAuthConfig resolves the deployment's raw JWT verification settings
// into grpcapi.AuthConfig ([ADR-0045] D2). Returns the zero AuthConfig
// (unconfigured) when auth.configured() is false — "absence, not a disabled
// flag," the same discipline every other optional adapter in this file
// follows.
func buildAuthConfig(auth authConfig) (grpcapi.AuthConfig, error) {
	if !auth.configured() {
		return grpcapi.AuthConfig{}, nil
	}
	return grpcapi.NewAuthConfig(auth.signingMethod, []byte(auth.verificationKey), auth.issuer, auth.audience)
}

// buildEventConsumerService wires EventService.Subscribe's application
// service over its own JetStream connection ([20 §3.2], [17 Q2]) — absent,
// not disabled, when NATS_URL is unset, the same "absence, not a disabled
// flag" discipline buildPluginHost applies to its own connection above.
func buildEventConsumerService(cfg deploymentConfig, facilities obs.Facilities) *appeventconsumer.Service {
	if cfg.natsURL == "" {
		return nil
	}
	pub, _, err := jetstream.Connect(context.Background(), cfg.natsURL)
	if err != nil {
		log.Fatalf("event consumer jetstream: %v", err)
	}
	consumer := jetstream.NewConsumer(pub.JetStream())
	svc, err := appeventconsumer.New(consumer, facilities)
	if err != nil {
		log.Fatalf("event consumer service: %v", err)
	}
	return svc
}

// startWorkflowExecutor wires and starts the Workflow Engine's executor
// ([07 §3.9.1]): a WorkflowReader (over pgPool, the airuntime_app pool
// the main store already uses — DefinitionReader/WaitReader are
// tenant-scoped reads, called only once the tenant is already known)
// plus an InstanceLookup (over a SEPARATE relay-role pool, BYPASSRLS —
// see its own doc comment for why the very first lookup, by instance id
// alone, cannot be RLS-scoped) feed workflowexec.Service, which
// ExecuteTask dispatches into from a WorkflowTaskConsumer over its OWN
// JetStream connection (independent lifecycle from every other adapter
// in this file, matching buildEventConsumerService's own reasoning). The
// timer poller ([07 §3.12]) shares the same relay pool. Runs both loops
// in their own goroutines until ctx is cancelled; a per-task or
// per-timer error is logged, not fatal — one bad task must not take down
// the whole executor. Returns the constructed Service so RunServer's own
// CancelRun/ResolveApproval RPCs ([20 §3]) can call into the SAME
// instance the task consumer and timer poller already use.
func startWorkflowExecutor(ctx context.Context, cfg deploymentConfig, st store, capRegistry apporchestrator.CapabilityRegistrySource,
	toolExecSvc *apptoolexec.Service, pgPool *pgxpool.Pool, facilities obs.Facilities) *workflowexec.Service {
	pub, _, err := jetstream.Connect(ctx, cfg.natsURL)
	if err != nil {
		log.Fatalf("workflow executor jetstream: %v", err)
	}
	wfPub, err := jetstream.NewWorkflowTaskPublisherWithJetStream(ctx, pub.JetStream())
	if err != nil {
		log.Fatalf("workflow executor task stream: %v", err)
	}
	relayPool, err := pgxpool.New(ctx, cfg.relayDatabaseURL)
	if err != nil {
		log.Fatalf("workflow executor relay pool: %v", err)
	}

	reader := postgres.NewWorkflowReader(pgPool)
	instances := postgres.NewInstanceLookup(relayPool)
	svc, err := workflowexec.New(st, instances, reader, reader, st, st, capRegistry, toolExecSvc, facilities)
	if err != nil {
		log.Fatalf("workflow executor service: %v", err)
	}

	consumer := jetstream.NewWorkflowTaskConsumer(wfPub.JetStream())
	go func() {
		bootstrapEC := execctx.System(execctx.Config{})
		err := consumer.Consume(ctx, func(taskCtx context.Context, task relay.TaskPayload, deliveryCount int) error {
			return svc.ExecuteTask(taskCtx, bootstrapEC, workflowexec.InstanceTask{
				InstanceID: task.InstanceID, NodeID: task.NodeID, Attempt: task.Attempt,
			})
		})
		if err != nil && ctx.Err() == nil {
			log.Printf("workflow executor consume loop exited: %v", err)
		}
	}()

	go pollTimers(ctx, postgres.NewFiredTimerReader(relayPool), svc)
	return svc
}

// pollTimers finds every tenant's fired-but-unresolved timers on a fixed
// interval and resumes each — ResumeTimer's own claim-once Resolve makes
// a duplicate poll (or a timer picked up twice before its resolution
// commits) safe: the second caller simply gets
// WORKFLOWEXEC_WAIT_ALREADY_RESOLVED, logged and skipped, not double-
// processed. One timer's error does not stop the cycle from resuming the
// rest.
func pollTimers(ctx context.Context, reader *postgres.FiredTimerReader, svc *workflowexec.Service) {
	const interval = 5 * time.Second
	bootstrapEC := execctx.System(execctx.Config{})
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		fired, err := reader.Fired(ctx, 100)
		if err != nil {
			log.Printf("timer poll cycle error: %v", err)
		}
		for _, ft := range fired {
			if err := svc.ResumeTimer(ctx, bootstrapEC, ft.InstanceID, ft.NodeID); err != nil {
				log.Printf("resume timer %s/%s: %v", ft.InstanceID, ft.NodeID, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

// randomToken mints a binding token's raw bytes — crypto/rand, deliberately
// invoked ONLY here at the composition root: internal/app is
// determinism-enforced and bans crypto/rand by the same analyzer rule that
// bans it in internal/domain ([25 §9]), which is exactly why
// apppluginhost.TokenGenerator is an injected function rather than
// something that package could compute itself ([[m4 increment 6 part 3]]'s
// own reasoning for BindingToken: "a high-entropy, unforgeable,
// server-side-validated-only token").
func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("plugin host token generator: %v", err)
	}
	return hex.EncodeToString(b)
}

// buildConfigResolver wires the tenant-configuration resolver ([01 §3.12]).
//
// The PROVIDER is the consuming application's: in production it implements the
// port over gRPC; the filesystem-backed devfs provider stands in for it offline
// ([A8]) so the platform is runnable without a consumer to talk to. Which one is
// wired is a deployment decision, never a tenant one.
//
// The cache bounds below are DEPLOYMENT configuration ([01 §3.12.5]) — operator
// owned. A tenant must not be able to influence how its own configuration is
// cached, which is why none of these read anything tenant-scoped. The per-class
// TTLs and stale windows are NOT operator-configurable here: they are the
// specification's ([01 §3.12.2]), and an operator lowering a safety class's
// stale window would be changing a safety contract.
func buildConfigResolver(cfg deploymentConfig, facilities obs.Facilities) *appconfig.Resolver {
	provider := devfs.New(cfg.devConfigRoot)
	resolver, err := appconfig.NewResolver(provider, appconfig.Config{
		MaxEntries: cfg.configCacheMaxEntries,
		// An entry count alone is not a memory bound: one tenant with a large
		// Behaviors payload can outweigh thousands of small ones.
		MaxBytes: cfg.configCacheMaxBytes,
		// [01 §3.12.3]: L1 TTL is the class TTL capped at 30 s, bounding the window
		// in which two pods disagree.
		L1TTLCap: 30 * time.Second,
		// [01 §3.12.3]: errors cached briefly so a consumer outage does not become a
		// request-rate amplifier against them.
		NegativeTTL: 5 * time.Second,
		// Jitter spreads expiry so a popular tenant does not stampede the consumer.
		JitterFraction: 0.1,
	}, facilities)
	if err != nil {
		log.Fatalf("configuration resolver: %v", err)
	}
	return resolver
}

// chooseCatalogSource selects where model reference data comes from ([14
// §3.3.1]).
//
// The EMBEDDED catalog is the default, so the platform always boots with valid
// reference data and no external dependency — "shipping it with the platform
// means a consumer does not have to describe what a model can do". A non-empty
// path substitutes a file, which is what makes the catalog correctable "without
// a deployment" when a provider changes prices or availability on its own
// schedule.
//
// Either way this is DEPLOYMENT configuration ([ADR-0000 P19]); the catalog does
// not vary by tenant ([14 I19]).
func chooseCatalogSource(path string) ports.CatalogSource {
	if path == "" {
		log.Printf("model catalog: embedded")
		return catalog.NewEmbedded()
	}
	src, err := catalog.NewFile(path)
	if err != nil {
		log.Fatalf("MODEL_CATALOG_PATH: %v", err)
	}
	log.Printf("model catalog: file %s", path)
	return src
}

// chooseResponseCache wires the gateway's exact-tier response cache ([14
// §3.11]) when it is explicitly configured. A disabled config — the default —
// disables caching entirely: a cache is never enabled by the ABSENCE of
// configuration ([ADR-0000 P8] fail-closed), because a cache turned on by
// accident silently changes what callers are served.
//
// Every bound is deployment reference data, not tenant configuration
// ([ADR-0000 P19]), and all of it is injected here rather than defaulted inside
// the adapter. Tenant isolation does not depend on any value here: the key
// composed by the gateway is tenant-scoped regardless ([14 I9]).
//
// This is also the one place that legitimately knows both the key format
// (gateway.CacheKeyVersion) and the store, so it binds them — the adapter never
// imports the application layer ([03 §9.1]).
func chooseResponseCache(cfg gatewayCacheConfig, facilities obs.Facilities) ports.ResponseCache {
	if !cfg.enabled {
		return nil
	}
	c, err := cache.New(cache.Config{
		TTL:               cfg.ttl,
		MaxEntries:        cfg.maxEntries,
		MaxEntrySizeBytes: cfg.maxEntryBytes,
		KeyVersion:        gateway.CacheKeyVersion,
		Metrics:           cache.NewObsMetrics(facilities.Meter, "exact"),
	})
	if err != nil {
		log.Fatalf("gateway response cache: %v", err)
	}
	log.Printf("gateway response cache enabled (ttl=%s max_entries=%d max_entry_bytes=%d key_version=%s)",
		cfg.ttl, cfg.maxEntries, cfg.maxEntryBytes, gateway.CacheKeyVersion)
	return c
}

// chooseResumeBuffer wires the Redis resume buffer when REDIS_URL is set;
// otherwise streaming runs same-pod only (degraded), which is correct — Redis is
// an accelerator, not a requirement ([01 §3.8], [ADR-0042]). Returns the
// underlying client too (nil when unconfigured) so its liveness can feed the
// readiness surface.
func chooseResumeBuffer(cfg deploymentConfig) (*adapterstream.RedisBuffer, *redis.Client, func()) {
	if cfg.redisURL == "" {
		return nil, nil, func() {}
	}
	opt, err := redis.ParseURL(cfg.redisURL)
	if err != nil {
		log.Fatalf("REDIS_URL: %v", err)
	}
	rdb := redis.NewClient(opt)
	return adapterstream.NewRedisBuffer(rdb, 4096, 15*time.Minute), rdb, func() { _ = rdb.Close() }
}

// buildChecker assembles the readiness aggregation ([01 §5], [16 §5], [23
// §3.15]) from whatever this deployment actually has configured. Postgres is
// REQUIRED when configured — [01 §5] "fail closed... safety-critical" — every
// other dependency is optional: its absence or failure degrades rather than
// withdraws the deployment ([01 §5] Redis, provider deployments via [14 §3.18]).
func buildChecker(hs *health.Server, cfg deploymentConfig, pgPool *pgxpool.Pool, redisClient *redis.Client, openaiAdapter *openai.Adapter, anthropicAdapter *anthropic.Adapter) *checker {
	var deps []dependency
	if pgPool != nil {
		deps = append(deps, pingStore(func(ctx context.Context) error { return pgPool.Ping(ctx) }))
	}
	if redisClient != nil {
		deps = append(deps, pingRedis(func(ctx context.Context) error { return redisClient.Ping(ctx).Err() }))
	}
	if openaiAdapter != nil {
		deps = append(deps, providerDeploymentHealth("provider_openai", openaiAdapter, model.DeploymentID(cfg.openai.deployment)))
	}
	if anthropicAdapter != nil {
		deps = append(deps, providerDeploymentHealth("provider_anthropic", anthropicAdapter, model.DeploymentID(cfg.anthropic.deployment)))
	}
	return newChecker(hs, 2*time.Second, deps...)
}
