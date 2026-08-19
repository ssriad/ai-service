package gateway

import (
	"context"
	"time"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ModelCatalog is the read-only view of the model registry the router needs. It
// is an interface so the gateway depends on a PORT, not on the concrete
// adapter/registry package ([03 §9.1]: the app layer must not import an adapter).
// The composition root passes the concrete Registry, which satisfies this.
type ModelCatalog interface {
	// Get resolves a logical model id to its catalog entry, or NotFound.
	Get(id model.ModelID) (model.ModelInfo, error)
	// Match returns the models satisfying a requirement, in stable order.
	Match(req model.Requirement) ([]model.ModelInfo, error)
}

// Router is the gateway's deterministic model-selection and dispatch service ([14
// §3.7]). It resolves a canonical request to exactly one deployment and invokes
// exactly one adapter, returning the canonical response. It holds no mutable
// state and is safe for concurrent use.
type Router struct {
	catalog  ModelCatalog
	adapters *AdapterRegistry
	policy   FallbackPolicy
	// cache is the exact-tier response cache ([14 §3.11]). Optional: a nil cache
	// means caching is not configured, and every request dispatches. It is a PORT,
	// so the app layer never depends on a store implementation ([03 §9.1]).
	cache ports.ResponseCache
	// breakers and pools implement [14 §3.18]'s resilience controls. Both are
	// per-deployment and both are inert when their policy is disabled, so a router
	// constructed without a ResiliencePolicy behaves exactly as in increment 11.
	breakers *breakerRegistry
	pools    *bulkheadRegistry
	obs      obs.Facilities
}

// NewRouter constructs the router with fallback DISABLED (the zero policy) —
// preserving increment 7's exact behavior for existing callers. catalog and
// adapters are required. Constructors are exempt from the ec-signature rule
// ([ADR-0012 §6]).
func NewRouter(catalog ModelCatalog, adapters *AdapterRegistry, o obs.Facilities) (*Router, error) {
	return NewRouterWithPolicy(catalog, adapters, FallbackPolicy{}, o)
}

// NewRouterWithPolicy constructs the router with an explicit fallback policy ([14
// §3.8.1]). The composition root passes DefaultFallbackPolicy() to enable
// deterministic same-model failover; the zero policy keeps failover off.
func NewRouterWithPolicy(catalog ModelCatalog, adapters *AdapterRegistry, policy FallbackPolicy, o obs.Facilities) (*Router, error) {
	return NewRouterWithCache(catalog, adapters, policy, nil, o)
}

// NewRouterWithCache constructs the router with an exact-tier response cache
// ([14 §3.11]). A nil cache disables caching entirely — the request path is then
// identical to NewRouterWithPolicy's. Caching is never enabled by the absence of
// configuration: a cache must be supplied deliberately ([ADR-0000 P8]).
func NewRouterWithCache(catalog ModelCatalog, adapters *AdapterRegistry, policy FallbackPolicy, cache ports.ResponseCache, o obs.Facilities) (*Router, error) {
	return NewRouterWithResilience(catalog, adapters, policy, cache, ResiliencePolicy{}, o)
}

// NewRouterWithResilience constructs the router with [14 §3.18]'s per-deployment
// resilience controls: circuit breaking and bulkheads. The zero ResiliencePolicy
// leaves both OFF, in which case the request path is identical to
// NewRouterWithCache's — the controls are opt-in deployment configuration, never
// enabled by the absence of config ([ADR-0000 P8]).
func NewRouterWithResilience(
	catalog ModelCatalog, adapters *AdapterRegistry, policy FallbackPolicy,
	cache ports.ResponseCache, resilience ResiliencePolicy, o obs.Facilities,
) (*Router, error) {
	if catalog == nil {
		return nil, perr.New(perr.Invalid, "ROUTER_CATALOG_REQUIRED")
	}
	if adapters == nil {
		return nil, perr.New(perr.Invalid, "ROUTER_ADAPTERS_REQUIRED")
	}
	// Invalid bounds are a configuration error surfaced at CONSTRUCTION — which
	// in production is startup ([01 §3.12.5] fail fast), not at the first request
	// that happens to contend for a slot.
	if err := resilience.Breaker.validate(); err != nil {
		return nil, err
	}
	if err := resilience.Bulkhead.validate(); err != nil {
		return nil, err
	}
	return &Router{
		catalog:  catalog,
		adapters: adapters,
		policy:   policy,
		cache:    cache,
		breakers: newBreakerRegistry(resilience.Breaker),
		pools:    newBulkheadRegistry(resilience.Bulkhead),
		obs:      o,
	}, nil
}

// selection is the resolved routing decision: the model and the single deployment
// chosen, plus its adapter. Internal — the candidate set is preserved here so a
// later routing increment can layer policy without changing the Complete contract.
type selection struct {
	model      model.ModelInfo
	deployment model.DeploymentID
	adapter    ports.LLMPort
	// candidates is the full stable-ordered candidate deployment set, retained for
	// future policy layering ([increment ruling]); this increment selects the first.
	candidates []model.DeploymentID
}

// routableDeployment is one deployment of a model with a registered adapter, in
// the model's declared (stable) order. The failover ladder walks these.
type routableDeployment struct {
	deployment model.DeploymentID
	adapter    ports.LLMPort
}

// plan is a resolved failover plan for one request: the selected model and its
// routable deployments in deterministic stable order. The first is the primary
// (identical to increment 7's single selection); the rest are same-model failover
// candidates ([14 §3.8.1]), walked only under an enabling policy and only for a
// fallback-eligible error.
//
// rejected carries every candidate route() considered and passed over, with a
// content-free reason — [14 §3.17] "Routing decision and strategy: which
// deployments were considered and why this one won" / [23 §3.16] Model group
// "routing decisions with rejected candidates". Recording the winner alone
// answers "what happened"; recording the rejects is what answers "why didn't
// it go to X", which is the actual debugging question an operator asks.
type plan struct {
	model       model.ModelInfo
	deployments []routableDeployment
	rejected    []rejectedCandidate
}

// rejectedCandidate is one deployment (or whole model) route() passed over.
// reason is a stable, content-free code — never a formatted message — so it is
// safe at Public/Tenant disclosure and bounded for logging ([A7 §3.1]).
type rejectedCandidate struct {
	model      model.ModelID
	deployment model.DeploymentID // empty when the whole model was rejected
	reason     string
}

// primary returns the plan's first deployment as a selection — the deterministic
// primary choice, unchanged from increment 7.
func (p plan) primary() selection {
	deps := make([]model.DeploymentID, len(p.model.Deployments))
	copy(deps, p.model.Deployments)
	return selection{
		model:      p.model,
		deployment: p.deployments[0].deployment,
		adapter:    p.deployments[0].adapter,
		candidates: deps,
	}
}

// Complete routes and dispatches a buffered completion ([14 §3.5]). It resolves
// the deterministic plan, dispatches the primary deployment, and — under an
// enabling fallback policy — fails over to the next routable deployment of the
// SAME model on a fallback-eligible error ([14 §3.8.1]). Same-model failover is
// semantically transparent ([14 I6]); no degradation flag is set. It uses no
// excluded routing signal, and terminates on deadline exhaustion or the attempt
// bound ([14 §3.8.1], [ADR-0000 P6]).
func (r *Router) Complete(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error) {
	ctx, span := r.obs.Trace.Start(ctx, ec, "gateway.Complete")
	defer span.End()

	pl, err := r.route(ctx, ec, req.Common.Target, requiredCapabilities(req))
	if err != nil {
		r.observeRouteFailure(ctx, ec, err)
		return model.CompleteResponse{}, err
	}
	// Admission control: validate the request against the resolved model BEFORE any
	// dispatch, so an invalid request never reaches a provider ([14 §3.4]).
	if err := validateComplete(req, pl.model); err != nil {
		r.observeValidationFailure(ctx, ec, err)
		return model.CompleteResponse{}, err
	}
	primary := pl.primary()
	r.observeRouted(ctx, ec, span, primary, pl.rejected)

	// Exact-tier cache ([14 §3.11]). The lookup sits AFTER routing and validation
	// and BEFORE dispatch: the key needs the resolved deployment, an invalid
	// request must be rejected whether or not an entry exists, and a hit must skip
	// the provider. The routing decision above is recorded either way — a cached
	// response is still a recorded invocation ([14 I10]).
	decision := cacheable(req, ec)
	var key string
	if decision.read || decision.write {
		key = cacheKey(ec, pl.model, primary.deployment, "complete", req)
	}
	if decision.read {
		if hit, found := r.lookupCache(ctx, ec, key); found {
			r.observeCacheOutcome(ctx, ec, "hit")
			// The response is reported against the deployment that would have served
			// it, with CacheHit set so cost analysis can tell memoized spend from new
			// spend ([14 §3.4] degradation flags, [14 I10]).
			hit.Resolution.CacheHit = true
			return hit, nil
		}
		r.observeCacheOutcome(ctx, ec, "miss")
	} else {
		r.observeCacheOutcome(ctx, ec, decision.reason)
	}

	tracker := newBudgetTracker(ec, req.Common.CostCeiling)
	var resp model.CompleteResponse
	release, dispatchErr := r.withFailover(ctx, ec, span, pl, "complete", tracker, func(rd routableDeployment) (model.Usage, model.Cost, error) {
		var e error
		resp, e = rd.adapter.Complete(ctx, ec, req)
		if e != nil {
			return model.Usage{}, model.Cost{}, e
		}
		return resp.Usage, resp.Cost, nil
	})
	// A buffered completion holds no provider resources once it has returned, so
	// its bulkhead slot is released as soon as the call completes.
	if release != nil {
		release()
	}
	if dispatchErr != nil {
		return model.CompleteResponse{}, dispatchErr
	}
	// Store only a SUCCESSFUL response, and only under an admitting directive. A
	// failed dispatch is never memoized: caching an error would turn a transient
	// provider fault into a persistent one for every later identical request.
	if decision.write {
		r.storeCache(ctx, ec, key, resp)
	}
	return resp, nil
}

// CompleteStream routes and dispatches a streaming completion. Failover happens
// only on stream ESTABLISHMENT failure — i.e. before any token is emitted — which
// [14 §3.8.2] states is the only point at which fallback is fully transparent.
// Once a reader is returned the stream has begun; this method never retries a
// started stream.
func (r *Router) CompleteStream(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.StreamReader, error) {
	ctx, span := r.obs.Trace.Start(ctx, ec, "gateway.CompleteStream")
	defer span.End()

	pl, err := r.route(ctx, ec, req.Common.Target, requiredCapabilities(req))
	if err != nil {
		r.observeRouteFailure(ctx, ec, err)
		return nil, err
	}
	// Streaming needs the capability declared; the requirement already filtered on
	// it when present, but an explicit-model request may not have. Enforce it.
	if err := r.requireCapability(pl.model, model.CapStreaming); err != nil {
		r.observeRouteFailure(ctx, ec, err)
		return nil, err
	}
	// Admission control: validate BEFORE any dispatch ([14 §3.4]).
	if err := validateComplete(req, pl.model); err != nil {
		r.observeValidationFailure(ctx, ec, err)
		return nil, err
	}
	r.observeRouted(ctx, ec, span, pl.primary(), pl.rejected)

	// Streaming is NOT served from the exact cache. [14 §3.11] specifies the tier
	// over a completed response; replaying a stored completion as a synthetic
	// token stream would fabricate a timing profile the model never produced, and
	// the TTFT it reported would be an artifact of the cache ([14 §3.17] makes
	// TTFT a first-class user-visible metric). Buffering a live stream in order to
	// store it would defeat streaming-first ([ADR-0000 P5]). Recorded as an
	// outcome rather than left silent.
	r.observeCacheOutcome(ctx, ec, "not_applicable")

	// Streaming establishment reports no measured usage (tokens arrive after the
	// reader is returned); the tracker still enforces the pre-attempt budget guard
	// and the wall-clock bound. Per-token stream accounting is a later increment
	// ([14 §3.9], deferred with the tokenizer) and is not implemented here.
	tracker := newBudgetTracker(ec, req.Common.CostCeiling)
	var reader model.StreamReader
	release, dispatchErr := r.withFailover(ctx, ec, span, pl, "complete_stream", tracker, func(rd routableDeployment) (model.Usage, model.Cost, error) {
		var e error
		reader, e = rd.adapter.CompleteStream(ctx, ec, req)
		return model.Usage{}, model.Cost{}, e
	})
	if dispatchErr != nil {
		if release != nil {
			release()
		}
		return nil, dispatchErr
	}
	// The stream holds the provider connection until Close ([15 §3.6]), so the
	// bulkhead slot is bound to the reader's lifetime rather than to this call.
	// This is what makes the bulkhead bound concurrent LIVE streams and not merely
	// stream establishment.
	return newPooledReader(reader, release), nil
}

// withFailover dispatches the plan's primary deployment and, under an enabling
// policy, fails over to subsequent same-model deployments on a fallback-eligible
// error. dispatch performs one adapter call, returning its MEASURED usage and
// cost (zero on failure) plus the error. Failover stops at the first success, the
// attempt bound, deadline OR budget exhaustion, a NON-fallback-eligible error, or
// when no eligible deployment remains — returning the LAST error in every failing
// case ([14 §3.8.1]).
//
// Budget enforcement ([14 §3.9, §3.10], measured only): before EACH attempt the
// tracker's pre-attempt guard refuses to start when the token/cost budget is
// already spent, and the wall-clock budget / context deadline are checked — so a
// fallback never begins once the remaining budget is insufficient. After a
// SUCCESSFUL attempt the measured usage/cost is accrued and the run limits +
// request cost ceiling are enforced; a breach terminates as BudgetExhausted even
// though the adapter succeeded ([14 §3.10]).
//
// Resilience ([14 §3.18]): each attempt takes a per-deployment bulkhead slot and
// reports its outcome to that deployment's circuit breaker. On SUCCESS the slot's
// release is returned to the caller rather than released here, because a
// streaming dispatch's provider resources outlive this function; the caller binds
// it to the reader's Close. A nil returned release means nothing is held.
func (r *Router) withFailover(
	ctx context.Context, ec *execctx.ExecutionContext, span obs.Span,
	pl plan, operation string, tracker *budgetTracker,
	dispatch func(routableDeployment) (model.Usage, model.Cost, error),
) (func(), error) {
	budget := r.policy.attemptBudget()
	modelCtx := pl.model.ContextWindow
	start := ec.Clock().Now()

	var lastErr error
	attempts := 0
	for i, rd := range pl.deployments {
		if attempts >= budget {
			r.observeFailoverTerminal(ctx, ec, rd.deployment, "attempt_bound")
			break
		}
		// Budget/deadline are hard bounds on the ladder ([14 §3.8.1]): never START
		// an attempt with insufficient budget or an exhausted deadline.
		if ctxExpired(ctx) {
			lastErr = perr.New(perr.DeadlineExceeded, "FALLBACK_DEADLINE_EXHAUSTED")
			r.observeFailoverTerminal(ctx, ec, rd.deployment, "deadline_exhausted")
			break
		}
		elapsed := ec.Clock().Now().Sub(start).Milliseconds()
		if tracker.wallClockExceedsBudget(elapsed) {
			lastErr = budgetExhausted("wall_clock", "WALLCLOCK_BUDGET_EXHAUSTED")
			r.observeBudgetExhausted(ctx, ec, "wall_clock")
			break
		}
		if err := tracker.preAttempt(); err != nil {
			lastErr = err
			r.observeBudgetExhausted(ctx, ec, budgetDimension(err))
			break
		}
		attempts++

		// Bulkhead: bound in-flight concurrency PER DEPLOYMENT ([14 §3.18]) so one
		// slow provider cannot exhaust the capacity available to another. A
		// rejection here is backpressure, NOT a provider failure — it must not
		// count toward the breaker, which exists to detect an unhealthy provider.
		// Conflating the two would open a breaker on a deployment that is merely
		// popular, withdrawing a healthy deployment precisely when it is busiest.
		//
		// The wait for a slot is QUEUE latency and the dispatch call below is
		// PROCESSING latency — recorded SEPARATELY ([14 §3.17]/[15 §3.10]: "queue
		// vs processing latency split... without it, an under-provisioned
		// connection pool and a slow provider look identical, and the fix for one
		// makes the other worse"). Both measured via the injected clock, never
		// time.Now ([ADR-0000 P9]) — this package is determinism-enforced.
		acquireStart := ec.Clock().Now()
		release, acqErr := r.pools.acquire(ctx, rd.deployment)
		r.observeQueueLatency(ctx, ec, rd.deployment, ec.Clock().Now().Sub(acquireStart).Milliseconds())
		if acqErr != nil {
			r.observeBackpressure(ctx, ec, rd.deployment, perr.AsError(acqErr).Code())
			// The attempt never reached the provider, so any half-open probe this
			// deployment reserved during routing must be handed back — otherwise a
			// shed request would consume the recovery probe and the breaker could
			// never re-close.
			r.breakers.releaseProbe(rd.deployment)
			lastErr = acqErr
			if i+1 >= len(pl.deployments) {
				return nil, acqErr
			}
			// A saturated pool is exactly the case where another deployment of the
			// same model should be tried.
			continue
		}

		dispatchStart := ec.Clock().Now()
		usage, cost, err := dispatch(rd)
		r.observeProcessingLatency(ctx, ec, rd.deployment, operation, ec.Clock().Now().Sub(dispatchStart).Milliseconds())
		if err != nil {
			// Nothing was returned to the caller, so the slot is released here.
			release()
		}
		if err == nil {
			r.breakers.recordSuccess(rd.deployment)
			// Accrue MEASURED consumption and enforce the run budget + cost ceiling.
			if bErr := tracker.accrue(usage, cost); bErr != nil {
				release()
				r.observeBudgetExhausted(ctx, ec, budgetDimension(bErr))
				return nil, bErr
			}
			if i > 0 {
				r.observeFailoverSucceeded(ctx, ec, span, rd.deployment, attempts, operation)
			} else {
				r.obs.Meter.Count("gateway_dispatch_total", obs.F("operation", operation), obs.F("outcome", "primary"))
			}
			// The slot is handed to the caller: a streaming dispatch's provider
			// resources outlive this function ([15 §3.6]), so releasing here would
			// leave concurrent LIVE streams — the case where provider slowness
			// actually consumes capacity — entirely unbounded.
			return release, nil
		}
		lastErr = err
		r.obs.Log.Error(ctx, ec, "gateway.dispatch_failed",
			obs.F("deployment", rd.deployment.String()),
			obs.F("attempt", itoa(attempts)),
			obs.F("err", perr.AsError(err).Code()))

		pe, eligible := fallbackEligible(err)
		// The breaker counts only FALLBACK-ELIGIBLE failures ([15 §3.5]). A content
		// policy refusal, an invalid request, or an auth failure says nothing about
		// the deployment's health — it is the request that is unacceptable, and a
		// tenant sending malformed requests must not be able to withdraw a
		// deployment from routing for every other tenant.
		if eligible {
			if _, opened := r.breakers.recordFailure(rd.deployment, ec.Clock().Now()); opened {
				r.observeBreakerOpened(ctx, ec, rd.deployment)
			}
		} else {
			r.breakers.releaseProbe(rd.deployment)
			r.observeFailoverTerminal(ctx, ec, rd.deployment, "not_eligible")
			return nil, err
		}
		if i+1 >= len(pl.deployments) || !deploymentEligible(pe.Class, modelCtx, modelCtx) {
			r.observeFailoverTerminal(ctx, ec, rd.deployment, "no_eligible_deployment")
			return nil, err
		}
		// Otherwise the loop advances to the next same-model deployment.
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, perr.New(perr.FailedPrecondition, "NO_ROUTABLE_DEPLOYMENT")
}

// budgetDimension extracts the dimension attribute from a budget-exhaustion error
// for observability, defaulting to "unknown" for a non-budget error.
func budgetDimension(err error) string {
	e := perr.AsError(err)
	for _, a := range e.Attrs(perr.Tenant) {
		if a.Key == "dimension" {
			return a.Value
		}
	}
	return "unknown"
}

// ctxExpired reports whether the context's deadline has already passed.
func ctxExpired(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// route performs deterministic model selection ([14 §3.7.2] baseline) and builds
// the same-model failover plan ([14 §3.8.1]). It:
//  1. resolves the target to candidate models (explicit id, or requirement match);
//  2. selects the first model in stable order that has ≥1 routable deployment;
//  3. collects THAT model's routable deployments in declared (stable) order — the
//     first is the primary, the rest are same-model failover candidates.
//
// It uses NO latency, health, cost, historical, load-balancing, randomness,
// region, tenant preference, or adaptive signal. Selecting and ordering the plan
// is identical whether or not failover is enabled; the policy only governs how
// many of the plan's deployments a request may attempt.
func (r *Router) route(ctx context.Context, ec *execctx.ExecutionContext, target model.Target, extra []model.Capability) (plan, error) {
	models, err := r.resolveModels(target, extra)
	if err != nil {
		return plan{}, err
	}
	if len(models) == 0 {
		return plan{}, perr.New(perr.FailedPrecondition, "NO_MODEL_SATISFIES_REQUIREMENT")
	}

	// The clock is read ONCE for the whole routing pass, not once per candidate:
	// every breaker in a pass is then evaluated against the same instant, so
	// candidate filtering cannot depend on how many deployments precede a given one
	// ([14 §3.7] determinism, [ADR-0000 P9]).
	//
	// It is not read at all when breaking is disabled. Routing is otherwise a pure
	// function of the catalog and the request; making it consume a clock reading it
	// has no use for would put a time dependency into a decision that has none.
	var now time.Time
	if r.breakers.enabled() {
		now = ec.Clock().Now()
	}

	var lastErr error
	var rejected []rejectedCandidate
	for _, mi := range models {
		if len(mi.Deployments) == 0 {
			lastErr = perr.New(perr.FailedPrecondition, "MODEL_HAS_NO_DEPLOYMENT",
				perr.I("model_id", mi.ID.String()))
			rejected = append(rejected, rejectedCandidate{model: mi.ID, reason: "no_deployment"})
			continue
		}
		var routable []routableDeployment
		for _, dep := range mi.Deployments { // declared order = stable, deterministic
			adapter, aerr := r.adapters.AdapterForDeployment(dep)
			if aerr != nil {
				lastErr = aerr
				rejected = append(rejected, rejectedCandidate{model: mi.ID, deployment: dep, reason: "no_adapter_registered"})
				continue // this deployment has no registered adapter; skip it
			}
			// [14 §3.18]/[14 §5]: "an open breaker removes it from routing
			// candidates". The removal happens HERE, during candidate
			// construction, rather than as a check before dispatch — so an open
			// deployment is never selected as primary and never counted as a
			// failover candidate. A model all of whose deployments are broken is
			// therefore unroutable, which is the correct signal, instead of
			// appearing routable and failing on every attempt.
			if !r.breakers.allow(dep, now) {
				lastErr = perr.New(perr.Unavailable, "DEPLOYMENT_BREAKER_OPEN",
					perr.I("deployment", dep.String()))
				r.observeBreakerRejected(ctx, ec, dep)
				rejected = append(rejected, rejectedCandidate{model: mi.ID, deployment: dep, reason: "breaker_open"})
				continue
			}
			routable = append(routable, routableDeployment{deployment: dep, adapter: adapter})
		}
		if len(routable) > 0 {
			// Every deployment of THIS model that was passed over as primary
			// (the ladder still may use them for failover) is recorded too — a
			// deployment behind the chosen one in declared order "lost" to it,
			// which is exactly the routing-strategy question [14 §3.17] wants
			// answerable.
			for _, rd := range routable[1:] {
				rejected = append(rejected, rejectedCandidate{model: mi.ID, deployment: rd.deployment, reason: "not_primary_in_declared_order"})
			}
			return plan{model: mi, deployments: routable, rejected: rejected}, nil
		}
	}
	if lastErr != nil {
		return plan{}, lastErr
	}
	return plan{}, perr.New(perr.FailedPrecondition, "NO_ROUTABLE_DEPLOYMENT")
}

// resolveModels turns a Target into candidate models in stable order. An explicit
// model id resolves to exactly that model (validated to exist and to satisfy any
// accompanying requirement); a requirement resolves via the registry's
// deterministic match. Neither path uses any excluded signal.
func (r *Router) resolveModels(target model.Target, extra []model.Capability) ([]model.ModelInfo, error) {
	if !target.Model.Empty() {
		mi, err := r.catalog.Get(target.Model)
		if err != nil {
			return nil, err // NotFound for an unknown logical model
		}
		// An explicit model must still satisfy an accompanying requirement and the
		// operation's required capabilities.
		req := effectiveRequirement(target.Requirement, extra)
		if !mi.Satisfies(req) {
			return nil, perr.New(perr.FailedPrecondition, "MODEL_DOES_NOT_SATISFY_REQUIREMENT",
				perr.I("model_id", mi.ID.String()))
		}
		return []model.ModelInfo{mi}, nil
	}

	req := effectiveRequirement(target.Requirement, extra)
	return r.catalog.Match(req)
}

// requireCapability enforces that a model declares a capability the operation
// needs (e.g. streaming), returning a typed capability-mismatch error otherwise.
func (r *Router) requireCapability(mi model.ModelInfo, cap model.Capability) error {
	if !mi.Capabilities.Has(cap) {
		return perr.New(perr.FailedPrecondition, "CAPABILITY_NOT_SUPPORTED",
			perr.I("model_id", mi.ID.String()), perr.I("capability", string(cap)))
	}
	return nil
}

// maxLoggedRejects bounds the per-candidate detail in a routing-decision log
// line ([14 §3.17]). A count above this is still reported via rejected_count;
// only the itemized reject_N fields are capped, so a large catalog cannot turn
// one request's log line into unbounded width.
const maxLoggedRejects = 20

// observeRouted records the routing decision ([14 §3.17] "routing decision and
// strategy... which deployments were considered and why this one won" / [23
// §3.16] Model group "routing decisions with rejected candidates"). rejected is
// EVERY candidate route() passed over for this request, each with a stable,
// content-free reason — the field that makes "why didn't it go to X" answerable
// from a log rather than requiring a code read.
func (r *Router) observeRouted(ctx context.Context, ec *execctx.ExecutionContext, span obs.Span, sel selection, rejected []rejectedCandidate) {
	span.SetAttr("model_id", sel.model.ID.String())
	span.SetAttr("deployment", sel.deployment.String())
	span.SetAttr("rejected_count", itoa(len(rejected)))
	fields := []obs.Field{
		obs.F("model_id", sel.model.ID.String()),
		obs.F("deployment", sel.deployment.String()),
		obs.F("candidate_count", itoa(len(sel.candidates))),
		obs.F("rejected_count", itoa(len(rejected))),
	}
	// Each reject is its own field (reject_0, reject_1, ...) rather than one
	// joined string: obs.Field values are logged verbatim, and joining would
	// make a single field's content structured text a reader has to parse —
	// exactly what [20 §7]'s zone rules ask log fields NOT to be. Bounded at
	// maxLoggedRejects so a catalog with many deployments cannot turn one route
	// into an unbounded-width log line; rejected_count above still reports the
	// true total even when the per-candidate detail is truncated.
	for i, rc := range rejected {
		if i >= maxLoggedRejects {
			break
		}
		val := rc.model.String() + ":" + rc.reason
		if rc.deployment != "" {
			val = rc.model.String() + "/" + rc.deployment.String() + ":" + rc.reason
		}
		fields = append(fields, obs.F("reject_"+itoa(i), val))
	}
	r.obs.Log.Info(ctx, ec, "gateway.routed", fields...)
	// No tenant/deployment identity in metric labels ([ADR-0033]); count by outcome.
	r.obs.Meter.Count("gateway_route_total", obs.F("outcome", "routed"))
}

func (r *Router) observeRouteFailure(ctx context.Context, ec *execctx.ExecutionContext, err error) {
	r.obs.Log.Error(ctx, ec, "gateway.route_failed", obs.F("err", perr.AsError(err).Code()))
	r.obs.Meter.Count("gateway_route_total", obs.F("outcome", "unroutable"))
}

// observeFailoverSucceeded records a successful same-model failover ([14 §3.8.1]).
// It is transparent (no degradation flag on the response), but every fallback
// outcome is observable ([increment requirement]). No tenant/deployment identity
// reaches a metric label ([ADR-0033]).
func (r *Router) observeFailoverSucceeded(ctx context.Context, ec *execctx.ExecutionContext, span obs.Span, dep model.DeploymentID, attempts int, operation string) {
	span.SetAttr("failover_deployment", dep.String())
	span.SetAttr("failover_attempts", itoa(attempts))
	r.obs.Log.Info(ctx, ec, "gateway.failover_succeeded",
		obs.F("deployment", dep.String()), obs.F("attempts", itoa(attempts)))
	r.obs.Meter.Count("gateway_failover_total", obs.F("outcome", "succeeded"))
	r.obs.Meter.Count("gateway_dispatch_total", obs.F("operation", operation), obs.F("outcome", "failover"))
}

// observeFailoverTerminal records that the ladder stopped without a further
// attempt, with a content-free reason (not_eligible, no_eligible_deployment,
// attempt_bound, deadline_exhausted).
func (r *Router) observeFailoverTerminal(ctx context.Context, ec *execctx.ExecutionContext, dep model.DeploymentID, reason string) {
	r.obs.Log.Info(ctx, ec, "gateway.failover_terminal",
		obs.F("deployment", dep.String()), obs.F("reason", reason))
	r.obs.Meter.Count("gateway_failover_total", obs.F("outcome", "terminal"), obs.F("reason", reason))
}

// observeValidationFailure records a pre-dispatch admission rejection ([14 §3.4]).
// The stable error CODE is a bounded label; no request content or tenant identity
// reaches a metric label ([ADR-0033]).
func (r *Router) observeValidationFailure(ctx context.Context, ec *execctx.ExecutionContext, err error) {
	code := perr.AsError(err).Code()
	r.obs.Log.Info(ctx, ec, "gateway.validation_failed", obs.F("code", code))
	r.obs.Meter.Count("gateway_validation_failed_total", obs.F("code", code))
}

// observeBreakerOpened records a deployment being withdrawn from routing
// ([14 §5] "Breaker opens; deployment removed from candidates" — an operator
// signal, listed as "Breaker state, provider availability").
//
// The deployment id is a LOG field, never a metric label ([ADR-0033]): the log
// says which deployment, the metric says how often, and only one of those is a
// bounded label set.
func (r *Router) observeBreakerOpened(ctx context.Context, ec *execctx.ExecutionContext, dep model.DeploymentID) {
	r.obs.Log.Error(ctx, ec, "gateway.breaker_open", obs.F("deployment", dep.String()))
	r.obs.Meter.Count("gateway_breaker_transitions_total", obs.F("to", string(BreakerOpen)))
}

// observeBreakerRejected records a routing candidate skipped because its breaker
// is open. This is deliberately separate from a dispatch failure: no provider was
// contacted, so counting it as one would inflate the provider's error rate with
// requests it never saw.
//
// The context is route's caller context, so the record stays correlated ([23 I1]).
func (r *Router) observeBreakerRejected(ctx context.Context, ec *execctx.ExecutionContext, dep model.DeploymentID) {
	r.obs.Log.Info(ctx, ec, "gateway.breaker_rejected", obs.F("deployment", dep.String()))
	r.obs.Meter.Count("gateway_breaker_rejected_total")
}

// observeQueueLatency records time spent waiting for a bulkhead slot ([14 §3.17]
// "Latency: queue", [15 §3.10] "Queue latency: time waiting for a connection or
// concurrency slot — a platform problem"). Recorded even when the bulkhead is
// disabled (acquire then returns immediately, so the value is ~0) and even on a
// shed — a request that waited AcquireTimeout before being rejected still spent
// that time queued, and that is exactly the signal an operator needs to size the
// pool.
func (r *Router) observeQueueLatency(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID, millis int64) {
	r.obs.Meter.Observe("gateway_queue_latency_ms", float64(millis))
}

// observeProcessingLatency records time the dispatch call itself took ([14
// §3.17] "Latency:... total", [15 §3.10] "Provider processing time: time the
// provider took — a provider problem"). For CompleteStream this measures
// ESTABLISHMENT only (the call returns once the reader is handed back, before
// generation) — the full-stream duration is a client-observed metric, not a
// router-observed one, and TTFT (also client-observed) is the separate
// user-visible figure [14 §3.17] names.
func (r *Router) observeProcessingLatency(_ context.Context, _ *execctx.ExecutionContext, _ model.DeploymentID, operation string, millis int64) {
	r.obs.Meter.Observe("gateway_processing_latency_ms", float64(millis), obs.F("operation", operation))
}

// observeBackpressure records a request shed because a deployment's bounded queue
// was full or the wait for a slot expired ([14 §3.18]).
//
// Shedding is a CAPACITY decision, not a provider failure, and it is counted
// separately for that reason: an operator seeing provider errors climb should be
// able to tell "the provider is failing" from "we are refusing to send".
func (r *Router) observeBackpressure(ctx context.Context, ec *execctx.ExecutionContext, dep model.DeploymentID, code string) {
	r.obs.Log.Info(ctx, ec, "gateway.backpressure",
		obs.F("deployment", dep.String()), obs.F("code", code))
	r.obs.Meter.Count("gateway_backpressure_total", obs.F("code", code))
}

// observeBudgetExhausted records a budget-enforcement decision ([14 §3.10]). The
// dimension (tokens, cost, cost_ceiling, wall_clock) is a bounded label; no
// tenant identity or budget value reaches a metric label ([ADR-0033]).
func (r *Router) observeBudgetExhausted(ctx context.Context, ec *execctx.ExecutionContext, dimension string) {
	r.obs.Log.Info(ctx, ec, "gateway.budget_exhausted", obs.F("dimension", dimension))
	r.obs.Meter.Count("gateway_budget_exhausted_total", obs.F("dimension", dimension))
}
