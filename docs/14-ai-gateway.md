# 14 — AI Gateway

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W4
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [03](03-hexagonal-architecture.md), [06](06-ai-orchestrator.md), [09](09-tool-system.md), [12](12-rag.md)
> **Depended on by:** [15], [16], [18], [23], [24]
> **ADRs:** [ADR-0010] prompt logging · [ADR-0014] configuration · [ADR-0029] provider/model/deployment separation
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The AI Gateway is the **single boundary between the platform and every AI provider**. It is infrastructure: it executes AI requests, routes them, meters them, and normalizes them. It plans nothing, orchestrates nothing, and knows nothing about the work a request is part of.

**In scope:** the boundary · the provider/model/deployment separation · the Model Registry · canonical contracts · the operation set across modalities · prompt compilation · policy-driven routing · fallback and the streaming-discontinuity problem · token counting and cost · budgets and limits · caching · structured output and tool-calling normalization · stream normalization · the escape hatch · conformance · model migration · observability.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Per-provider request mapping, quirks, error taxonomies | [15] |
| What to put in a prompt | [06] stage 9, [11], [12] |
| Which capability or tool to invoke | [08], [09] |
| Stream transport and resumption | [16] |
| Vector storage | [13] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Provider agnosticism is a contract ([ADR-0000 P2]) | No provider name outside `adapter/llm/*`. The gateway port is provider-free |
| Capability negotiation ([ADR-0000 P11]) | Callers state *requirements*; the registry resolves. A documented escape hatch exists (§3.14) |
| No tenant configuration ([ADR-0000 P19]) | **Credentials, model access, and routing policy come from `ConfigurationProvider`.** The platform owns only the model *catalog* (§3.3.1) |
| Streaming-first ([ADR-0000 P5]) | Streaming is the default path; buffering is the special case — and it creates the fallback problem in §3.8.2 |
| Everything bounded ([ADR-0000 P6]) | Tokens, cost, concurrency, retries, fallback depth, cache size, request size |
| Cost overhead ≤ 5% of provider spend ([ADR-0000 §10.2]) | Retries, fallbacks, and shadow traffic are the platform's own spend and must be capped |
| Fail closed on safety ([ADR-0000 P8]) | Budget and policy denials fail closed; provider *choice* degrades through a ladder |

---

## 3. Design

### 3.1 Infrastructure, not orchestration

| The gateway does | The gateway never does |
|---|---|
| Execute an AI request against a selected deployment | Decide *whether* a request should be made |
| Route by policy and requirements | Plan, decompose, or reason about goals |
| Meter tokens and cost | Manage budgets' *allocation* — it enforces what it is given |
| Normalize requests, responses, and streams | Construct prompt content |
| Cache where policy permits | Resolve capabilities or tools |
| Fall back on failure | Retry a *workflow* or replan |

**Enforced structurally:** the gateway module has no import path to the planner, workflow executor, capability registry, or memory ([03 §9.1]). It receives a fully-formed request and returns a result.

**Why the boundary is worth defending:** a gateway that starts making orchestration decisions — "this looks like a planning request, use the cheap model" — becomes a second, hidden planner whose behaviour nobody can find. Model *policy* is legitimate and lives in configuration; model *reasoning about the work* is not.

### 3.2 Providers, Models, Deployments

> **Route to models, not providers** — and the third level is what makes that workable.

> **Locked decision (2026-07-23).** Routing **always** uses platform-owned **logical Model IDs**. A provider-specific name — an Azure deployment name, a routed alias, a self-hosted tag — **never appears in a routing decision, a tenant policy, or a caller's request**. Those names exist only inside a Deployment's adapter configuration ([15 §3.11]). A tenant expressing "prefer model X" names a logical ID; which deployment serves it is the gateway's decision.

```mermaid
flowchart TB
    REQ["<b>Model Requirement</b><br/><i>tool calling · ≥32k context ·<br/>quality tier · cost ceiling</i>"]
    MODEL["<b>Model</b><br/><i>logical resource:<br/>capabilities, tokenizer,<br/>pricing, latency profile</i>"]
    DEP["<b>Deployment</b><br/><i>a concrete endpoint serving<br/>that model, via a provider</i>"]
    PROV["<b>Provider</b><br/><i>infrastructure: transport, auth,<br/>rate limits, error taxonomy</i>"]

    REQ -->|"registry resolution"| MODEL
    MODEL -->|"routing"| DEP
    DEP -->|"bound to"| PROV

    style MODEL fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
    style DEP fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Level | Is | Example of what varies |
|---|---|---|
| **Provider** | Infrastructure: endpoint, auth scheme, transport, rate limits, error shapes | Two providers serving the same model differ in auth, limits, and failure modes |
| **Model** | A logical resource with capabilities, tokenizer, context window, pricing, quality tier | The unit callers reason about |
| **Deployment** | One concrete way to reach one model through one provider | The same model may have several deployments — different regions, tiers, or providers |

**Why three levels rather than two.** The same model is frequently reachable through more than one provider, and a provider frequently exposes a model under an indirection of its own — a named deployment, a routed alias, a self-hosted tag. Collapsing model and deployment would mean either the caller knows about provider-specific naming (breaking P2) or the platform cannot express "this model, but via the other provider because the first is rate-limited."

**A tenant may configure several providers for the same logical model.** Deployment selection then considers **availability, health, latency, cost, region, and capability requirements** — and because all candidates serve the same logical model, choosing among them is semantically transparent.

**Deployments are what routing selects** (§3.7). A fallback from one deployment to another **of the same model** is invisible to the caller's semantics; a fallback to a *different model* is a quality change and is reported as degradation ([ADR-0000 P8]).

### 3.3 The Model Registry

Every model registered with the metadata routing needs.

| Field | Purpose |
|---|---|
| `provider`, `model_family`, `model_id`, `version` | Identity |
| `capabilities` | Streaming, vision, audio in/out, tool calling, structured output, reasoning effort, prompt caching, batch |
| `context_window` | Total, and output-token limit where separate |
| `tokenizer` | Which tokenizer, for accurate counting (§3.9) |
| `pricing` | Per input, output, cached-input, and any modality-specific rate, with currency and effective date |
| `latency_profile` | Observed TTFT and tokens-per-second distributions, updated from telemetry |
| `quality_tier` | An ordinal the platform maintains, used for quality-based routing |
| `availability_status` | Generally available, preview, deprecated, retired |
| `deployments[]` | Concrete endpoints serving this model (§3.2) |
| `limits` | Max request size, rate limits, concurrency |
| `data_handling` | Retention and training-use posture, for compliance routing |
| `region` | Where inference happens, for residency policy |

#### 3.3.1 Catalog is platform data; access is tenant configuration

A distinction that keeps [ADR-0000 P19] intact:

| Owned by the platform | Owned by the consumer |
|---|---|
| Which models exist, their capabilities, tokenizers, published pricing, quality tiers | **Which models a tenant may use**, and in what preference order |
| Deployment definitions the platform operates | **Credentials** for provider access |
| Latency profiles observed from telemetry | Routing policy, cost ceilings, residency constraints |
| Availability and deprecation status | Whether a preview model is permitted |

The catalog is **reference data**, not tenant configuration — it does not vary per tenant, and shipping it with the platform means a consumer does not have to describe what a model can do. Everything that *does* vary per tenant comes from `ConfigurationProvider` ([ADR-0014]).

**The catalog is versioned and refreshable** without a deployment, because models and prices change on a provider's schedule, not ours.

### 3.4 Canonical contracts

The platform defines request and response shapes; adapters translate. **No provider format appears above the adapter boundary** ([03 §3.9]).

| Canonical request carries | Notes |
|---|---|
| Model requirement or explicit model | Requirement is preferred; explicit is permitted and recorded |
| Structured prompt components | Not a rendered string (§3.6) |
| Tool definitions | Platform schema ([09 §3.14]) |
| Output contract | Structured-output requirements, if any |
| Generation parameters | Normalized: temperature, max output tokens, stop conditions |
| Budget slice and deadline | From `ExecutionContext` ([ADR-0000 P18]) |
| Streaming preference | Stream or buffer |
| Cache directive | Use, bypass, or forbid |
| Passthrough block | Explicitly non-portable provider parameters (§3.14) |

| Canonical response carries | Notes |
|---|---|
| Content, as typed parts | Text, tool calls, structured data, media references |
| Finish reason | Normalized taxonomy |
| Usage | Input, output, cached, and reasoning tokens where distinguished |
| Cost | Computed, with the pricing version used |
| Resolved deployment and model | Recorded, always |
| Degradation flags | Fallback used, cache hit, capability emulated |
| Provider raw reference | For debugging, behind the prompt-logging policy ([ADR-0010]) |

### 3.5 The operation set

> **One gateway, several typed operations** — not one polymorphic call.

| Operation | Modality |
|---|---|
| `Complete` | Chat/text completion, streaming or buffered |
| `Embed` | Text or multimodal embeddings |
| `GenerateImage` | Image generation |
| `Transcribe` | Audio → text |
| `Synthesize` | Text → audio |
| `Analyze` | Vision and document understanding |
| `GenerateStructured` | Constrained output against a schema |
| *(future)* | New modalities as new operations |

**Tool calling is not a separate operation.** It is a *capability* of `Complete` — the model returns tool calls as content parts, which [09] executes. Making it an operation would fragment the tool-calling loop ([06 §3.4.1]) across two gateway calls.

**Why typed operations rather than one abstraction:** a single polymorphic call would be a union of every modality's parameters, with most inapplicable to any given request — untypeable, unvalidatable, and unpleasant. What is genuinely shared is **infrastructure**: routing, policy, budget, metering, caching, resilience, observability. Every operation gets all of it, written once.

### 3.6 Prompt compilation

> **Construction and rendering are separate responsibilities.**

| Stage | Owner | Decides |
|---|---|---|
| **Prompt construction** | [06] stage 9 | *What goes in* — which memories, which retrieved chunks, which instructions, in what order, within what token budget |
| **Prompt compilation** | **Gateway** | *How it is expressed to this deployment* — message roles, system-content placement, tool schema dialect, multimodal encoding, cache markers |

The gateway receives **structured components**, never a rendered string:

| Component | Compiled into whatever the target expects |
|---|---|
| System instructions | A dedicated parameter, a first message, or a prefix — provider-dependent |
| Conversation messages | Role-mapped; consecutive same-role messages merged where required |
| Retrieved context with citations | Placed per the deployment's preferred position; citation anchors preserved |
| Tool definitions | Translated to the provider's schema dialect ([09 §3.14]) |
| Tool results | Mapped to the provider's result message shape |
| Media | Encoded inline or by reference, per capability |
| Cache markers | Mapped to provider prompt-caching primitives where available |

**Why this separation matters concretely:** system-instruction handling differs materially between providers — a dedicated parameter in one, a message role in another, ignored-if-not-first in a third. If construction produced a rendered string, changing provider would silently change how instructions are weighted. Compiling from structure means the *meaning* is preserved even when the encoding differs.

**Compilation is deterministic** — the same components and deployment always compile identically, which is what makes prompt hashing meaningful for replay and caching ([ADR-0000 §9.1 V7]).

### 3.7 Routing

#### 3.7.1 Policy inputs

Routing is policy-driven, never hardcoded. Every decision considers:

| Input | Source |
|---|---|
| Required capabilities | The request |
| Tenant model grants and preference order | `ConfigurationProvider` |
| Remaining budget and cost ceiling | `ExecutionContext` + tenant policy |
| Latency requirement and remaining deadline | `ExecutionContext` |
| Quality requirement | The request, or tenant default |
| Geographic and residency restrictions | Tenant policy |
| Compliance constraints — data handling, training-use posture | Tenant policy + registry |
| Deployment health and observed latency | Live telemetry |
| Deployment **availability** and **region** | Registry + live telemetry. Region is a deployment property, so residency constraints filter deployments, not only models |
| Behavior model-policy influence | [27 §3.5] |

#### 3.7.2 Strategies

| Strategy | Selects |
|---|---|
| **Static** | A named model or deployment. Deterministic; used for reproducibility and pinning |
| **Capability matching** | Any deployment satisfying the requirement — the baseline filter every other strategy runs after |
| **Cost optimization** | Cheapest satisfying deployment within quality floor |
| **Lowest latency** | Best observed TTFT among healthy deployments |
| **Highest quality** | Highest quality tier within budget |
| **Fallback** | An ordered ladder, applied on failure (§3.8) |
| **Load balancing** | Distributes across deployments of the same model — weighted, or by observed headroom |
| **Canary** | A declared percentage to a new deployment; deterministic assignment (§3.16) |
| **Shadow** | Duplicates traffic to a second deployment; **response discarded**; used for evaluation |

**Strategy selection is itself deterministic** — from tenant policy and request shape, never from a model call. A probabilistic router would make routing unreproducible and put a model call before the decision about which model to call.

**Shadow traffic is capped and cost-attributed.** It is the platform's own spend against [ADR-0000 §10.2]'s 5% overhead budget, and an uncapped shadow can silently double inference cost.

### 3.8 Fallback and retry

#### 3.8.1 The ladder

```mermaid
flowchart TD
    A["Request"] --> B["Primary deployment"]
    B -->|success| OK["Response"]
    B -->|failure| C{"Classify error"}
    C -->|"retryable, transient"| D["Retry same deployment<br/><i>backoff, deadline-aware</i>"]
    D -->|success| OK
    D -->|"exhausted"| E{"Another deployment<br/>of the SAME model?"}
    C -->|"deployment-level<br/>(rate limit, outage)"| E
    E -->|yes| F["Failover — <b>semantically transparent</b>"]
    F -->|success| OK
    E -->|no| G{"Fallback model<br/>permitted by policy?"}
    G -->|yes| H["Different model —<br/><b>quality change, reported<br/>as degradation</b>"]
    H -->|success| DEG["Response + degraded flag"]
    G -->|no| I["Typed terminal error"]
    C -->|"terminal (bad request,<br/>content policy, auth)"| I

    style F fill:#e6f4ea,stroke:#137333
    style H fill:#fff4e5,stroke:#e8710a
    style I fill:#fce8e6,stroke:#c5221f
```

**The distinction that matters:** failover between deployments of the *same* model preserves semantics and is not degradation. Falling back to a *different* model changes output quality and **must** be reported ([ADR-0000 P8]) — the caller and the operator both need to know the answer came from the second-choice model.

**Every fallback consumes budget and deadline.** The ladder is not a licence to keep trying; it terminates when either is exhausted ([ADR-0000 P6]).

#### 3.8.2 The streaming discontinuity problem

Streaming-first ([ADR-0000 P5]) creates a problem most gateway designs skip: **once tokens have been emitted to the client, a fallback cannot be transparent.**

| When failure occurs | Behaviour |
|---|---|
| **Before first token** | Fallback is fully transparent. The client never knew |
| **After first token** | The already-emitted content came from a different model than the continuation will |

Three options, and the choice is explicit rather than accidental:

| Option | Cost | When |
|---|---|---|
| **Buffer first N tokens before emitting** | Adds to TTFT — the platform's most visible metric | Rejected as a default |
| **Restart the stream** | Client must discard what it has; a `stream.restarted` event is emitted with the reason | **Default.** Correct output, visible discontinuity |
| **Continue from a different model** | Cheapest, but produces text with a seam mid-response and inconsistent voice | Only when policy explicitly permits it |

**The default is restart-with-signal**, because a visibly restarted response is better than a silently incoherent one, and the client can decide how to present it ([16 §8]). Consumers preferring continuation opt in per tenant.

This is stated because it is a real, unavoidable tradeoff between two principles the platform holds — streaming-first and graceful degradation — and pretending it does not exist would leave every consumer to discover it independently.

#### 3.8.3 Retry safety

| Situation | Retry? |
|---|---|
| Connection failure before request sent | Yes — no effect |
| Timeout with no response started | Yes — but the provider may have executed it; **cost may be incurred twice** |
| Failure mid-stream | Yes, per §3.8.2 |
| Terminal error — malformed request, content policy, auth | **No.** Retrying will fail identically |
| Budget or deadline exhausted | No |

**Generation has no side effects, so retry is safe for correctness — but not for cost.** A timed-out request the provider actually completed is billed. Retry budgets are capped, and duplicate-spend risk is counted in telemetry rather than assumed to be zero.

### 3.9 Token counting and cost

| Concern | Approach |
|---|---|
| **Pre-flight estimation** | Per-model tokenizer from the registry. Used for budget pre-checks and context-window fitting |
| **Actual usage** | From the provider's reported usage where available — **always preferred over estimates** |
| **Missing usage** | Where a provider does not report it, estimated with the model's tokenizer and **marked as estimated** |
| **Cost** | Usage × pricing at the version recorded on the response |
| **Attribution** | Tenant, product, feature, request, run, agent activation ([10 §3.13]) |
| **Cached tokens** | Priced separately where a provider distinguishes them |

**Estimates are labelled as estimates, everywhere.** A cost dashboard mixing measured and estimated figures without distinguishing them will be trusted and will be wrong. Reconciliation against provider invoices ([23 §6]) is only possible if the estimated portion is identifiable.

**Pre-flight estimation is a budget guard, not an accounting record.** It prevents a request that obviously cannot fit or afford; the ledger uses actuals.

### 3.10 Budgets, quotas, and limits

Multi-dimensional, enforced before dispatch:

| Dimension | Scope | On breach |
|---|---|---|
| Tokens per request | Request | Reject before dispatch |
| Cost per run | `ExecutionContext` | Reject; run terminates as `BudgetExhausted` |
| Requests per minute | Tenant, deployment | Rate-limit with retry-after |
| Tokens per minute | Tenant, deployment | Rate-limit |
| Concurrent requests | Tenant, deployment | Queue with a bound, then reject |
| Cost per period | Tenant | Reject; alert |
| Shadow and retry overhead | Platform-wide | Capped against the 5% budget |

**Provider rate limits are respected proactively**, not discovered through 429s: observed limits inform a local limiter, so the platform slows itself before the provider does. A gateway that learns its limits only from rejections wastes latency and can trip provider-side penalties.

### 3.11 Caching

| Tier | Key | Applies when |
|---|---|---|
| **Exact** | Tenant + deployment + compiled-prompt hash + parameters | Deterministic requests — temperature 0, no tools |
| **Prompt prefix** | Provider-native prompt caching, via cache markers (§3.6) | Provider supports it; large shared prefixes |
| **Semantic** | Tenant + embedding of the request, above a similarity threshold | **Opt-in only** — see below |

| Rule | Rationale |
|---|---|
| Keys are **always tenant-composed** | [ADR-0000 P14] |
| Never cached when the request carries a passthrough block | Non-portable parameters may change semantics unpredictably |
| Tenant policy may forbid caching entirely | Some data must not be reused across requests |
| A cached response is **still a recorded invocation** | Marked `cached`; omitting it would make cost analysis lie |
| Semantic caching is **off by default** | Similar prompts can require different answers; a false hit returns a confidently wrong response, and the failure is invisible |

**Semantic caching is the highest-risk feature here.** It saves real money and can silently return an answer to a question that was not asked. Off by default, opt-in per tenant, with the similarity threshold and a hit-quality metric both required before enabling.

### 3.12 Structured output and tool calling

Both vary widely across providers ([15 §9]) and both are normalized through capability negotiation.

| Mechanism | Capability |
|---|---|
| Native schema-constrained output | `structured_output_native` |
| JSON mode without schema enforcement | `json_mode` |
| Tool-call-based structured extraction | `tool_calling` |
| Grammar or token-level constraints | `grammar_constraints` |
| Prompt-instructed JSON with validation | Always available — the floor |

**The gateway selects the strongest mechanism the deployment supports** and reports which was used. Falling from native constraints to prompt-instructed JSON is a **reliability degradation** and is flagged, because the failure mode changes from "impossible" to "occasionally malformed" — and the caller's validation ([06] stage 12) needs to expect it.

**Schemas unrepresentable in a deployment's dialect are rejected at tool registration, not at call time** ([09 §3.14]) — otherwise tool availability would depend on model routing, producing baffling intermittent failures.

### 3.13 Stream normalization

Providers emit different event shapes, orderings, and granularities. The gateway normalizes to the platform's stream events ([16 §2]).

| Normalized event | From provider variants |
|---|---|
| Content delta | Token, chunk, or partial-message shapes |
| Tool call start / delta / complete | Assembled from partial function-call fragments |
| Reasoning delta | Where a provider exposes it separately |
| Usage | Often only at stream end; sometimes absent |
| Finish | Mapped to the canonical finish taxonomy |
| Error | Mid-stream errors mapped to typed errors ([16 §8]) |

**Ordering guarantees are normalized, not assumed.** Some providers interleave tool-call fragments with content; the gateway emits a consistent order so downstream stages ([06] stage 12, [09]) need no provider-specific handling.

### 3.14 The escape hatch

[ADR-0000 P11] requires capability negotiation *and* a documented escape hatch. This is it.

A request may carry a **passthrough block**: provider-specific parameters passed through unchanged.

| Property | Value |
|---|---|
| Portability | **None.** Explicitly non-portable |
| Fallback | **Disabled** for that request — a fallback deployment may not understand the parameters |
| Caching | Disabled |
| Telemetry | Marked; passthrough usage rate is a tracked metric |
| Validation | The gateway does not validate the block's contents |

**Passthrough usage is a signal, not a sin.** A parameter many tenants pass through is a candidate for promotion into the canonical contract; a high overall rate means the abstraction is too narrow ([ADR-0000 §14.6]). The metric exists to inform that, not to shame the caller.

### 3.15 Conformance

Same discipline as [13 §3.13]: **a provider adapter is supported only if it passes the identical suite.**

| Category | Tests |
|---|---|
| **Functional** | Every operation the adapter declares; parameter mapping; canonical response shape |
| **Capability honesty** | Every declared capability exercised and verified. Declared-but-absent is a conformance failure |
| **Streaming** | Event ordering, deltas, mid-stream errors, cancellation propagation, usage reporting |
| **Structured output** | Each supported mechanism, including malformed-output handling |
| **Tool calling** | Definition translation, single and parallel calls, result mapping, ID mapping |
| **Error taxonomy** | Every provider error class maps to the correct platform class with correct retryability |
| **Retry and timeout** | Deadline honouring; cancellation actually stops work; retry does not duplicate emitted content |
| **Failure recovery** | Connection loss, mid-stream disconnect, rate limiting, partial responses |
| **Token counting** | Estimates within a declared tolerance of provider-reported actuals |
| **Cost** | Computed cost matches the pricing model for known usage |

Fixtures are recorded provider interactions, refreshed on a schedule, with credentials and content redacted at capture ([24 §5]).

### 3.16 Model and provider migration

Zero-downtime, using the same shape as [13 §3.11]:

| Step | Property |
|---|---|
| **1 Register** | New deployment in the registry; capabilities verified by conformance |
| **2 Shadow** | Duplicate traffic; responses discarded; quality and latency compared. **Cost-capped** |
| **3 Evaluate** | Against golden sets ([24 §6]) — quality, latency, cost, failure rate |
| **4 Canary** | Deterministic percentage, stateless assignment as in [27 §3.9.1] |
| **5 Ramp** | Increase percentage against monitored thresholds |
| **6 Cutover** | Configuration change; **no deployment required** |
| **7 Rollback window** | Old deployment stays warm and configured |
| **8 Decommission** | After the window passes cleanly |

**Every step is a configuration change** ([ADR-0000 P19]) — the runtime is never modified to change a model. **Rollback is a percentage flip**, available until decommission.

**Automatic rollback on threshold breach follows the [27 §3.9.3] pattern:** the gateway can *shift traffic away* locally and alert; changing the tenant's configured policy remains the consumer's act.

### 3.17 Observability

| Recorded per invocation | Notes | Status |
|---|---|---|
| Provider, model, **deployment** | All three — a model-level view hides deployment-specific problems | ✅ Built |
| Prompt version and compiled-prompt hash | [ADR-0000 V7] | ⬜ Not yet a gateway telemetry field (the cache key composes a request hash for a different purpose — deduplication, not attribution) |
| Tokens: input, output, cached, reasoning | Measured or estimated, **labelled** | ✅ Built ([15] adapters' `NormalizeUsage`, M3 increment 3) |
| Cost, with pricing version | §3.9 | ✅ Built (M3 increment 9) |
| Latency: queue, TTFT, total, tokens-per-second | TTFT separated — it is the user-visible metric | ⚠️ **Queue latency built (M3 increment 16)**, recorded separately from processing/provider time ([15 §3.10]). TTFT, total, and tokens-per-second are NOT yet gateway-recorded metrics |
| Retries and fallbacks, with reasons and the full ladder walked | Not just the final outcome | ✅ Built (M3 increments 7–8) |
| Cache outcome | Hit, miss, bypass, tier | ✅ Built (M3 increment 11) |
| Routing decision and strategy | **Which deployments were considered and why this one won** | ✅ Built (M3 increment 16): the `gateway.routed` log records every rejected candidate deployment with a stable reason code (`no_adapter_registered`, `breaker_open`, `not_primary_in_declared_order`, `no_deployment`), bounded at 20 itemized entries with a total count beyond that |
| Structured-output mechanism used | Reliability degradation is visible | ✅ Built (`Resolution.CapabilityEmulated`, M3 increment 1) |
| Passthrough usage | §3.14 | ✅ Built (M3 increment 3, `DropUnsupportedParams`) |
| Safety events | Content filtering, refusals, policy blocks | ✅ Built (`ProviderErrorClass.ErrContentPolicy` propagation) |
| Finish reason | Canonical taxonomy | ✅ Built (M3 increment 1) |

**Recording the routing decision, not just the outcome, is what makes routing debuggable.** "Why did this tenant's request go to the expensive model?" is unanswerable from the outcome alone.

### 3.18 Resilience

| Concern | Approach | Status |
|---|---|---|
| Circuit breaking | Per deployment. An open breaker removes it from routing candidates | ✅ Built (M3 increment 16): Closed→Open→HalfOpen, consecutive-failure threshold, bounded HalfOpen probes; only fallback-eligible error classes count so a malformed-request tenant cannot withdraw a deployment for others |
| Bulkheads | Separate pools per deployment; one provider's slowness cannot exhaust another's capacity | ✅ Built (M3 increment 16): per-deployment counting semaphore + bounded queue; a live stream holds its slot until Close, not merely until establishment |
| Timeouts | Derived from the caller's remaining deadline; never extended | ✅ Built: the bulkhead's acquire wait is bounded by the SOONER of its configured timeout and the caller's context deadline |
| Hedging | Optional, policy-gated: a second request after a delay if the first has not produced a first token. **Doubles cost for those requests** and is capped | **Deliberately NOT built** — see [§8 Q4](#8-open-questions), resolved 2026-07-23 as absent rather than disabled |
| Backpressure | Bounded queues; rejection with retry-after | ✅ Built: a shed request returns a typed `Overloaded` error with a Public `retry_after_ms` attribute |
| Graceful degradation | The ladder in §3.8.1 | ✅ Built (M3 increments 7–9): same-model failover, deterministic fallback plan |

**Hedging is off by default** — in this implementation, absent entirely (§8 Q4). It measurably improves tail latency and measurably increases cost; the tradeoff belongs to the tenant, not to a platform default.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | No component outside `adapter/llm/*` **MAY** reference a provider | Import lint + banned-identifier scan | CI, blocking ([03 §9.2]) |
| I2 | The gateway **MUST NOT** import the planner, workflow executor, registry, or memory | Import lint | CI, blocking |
| I3 | Callers **MUST** be able to express model needs as requirements, without naming a model | Registry resolution | API shape test |
| I4 | Every response **MUST** record provider, model, and deployment | Required fields | Telemetry completeness |
| I5 | Fallback to a **different model MUST** be reported as degradation | Ladder sets the flag | Contract test |
| I6 | Failover between deployments of the same model **MUST NOT** be reported as degradation | Ladder distinguishes them | Contract test |
| I7 | A mid-stream fallback **MUST** emit a restart signal, or be explicitly policy-permitted to continue | §3.8.2 | Streaming conformance |
| I8 | Estimated token counts **MUST** be labelled as estimates | Usage carries a source field | Schema validation |
| I9 | Cache keys **MUST** be tenant-composed; responses **MUST NOT** cross tenants | Key composition | **Cross-tenant leakage suite** |
| I10 | A cached response **MUST** still be recorded as an invocation | Recording precedes cache short-circuit | Observability completeness |
| I11 | Semantic caching **MUST** be off by default | Default configuration | Configuration test |
| I12 | A passthrough request **MUST NOT** fall back or be cached | Passthrough disables both | Contract test |
| I13 | Prompt compilation **MUST** be deterministic | Same components + deployment ⇒ identical output | Property test |
| I14 | Budget and rate limits **MUST** be enforced before dispatch | Pre-dispatch checks | Contract test |
| I15 | Every adapter **MUST** pass the identical conformance suite | No provider exemption | CI runs it against every adapter |
| I16 | Terminal errors **MUST NOT** be retried | Error classification | Contract test per error class |
| I17 | Timeouts **MUST** derive from the caller's deadline and never exceed it | Deadline propagation | Contract test |
| I18 | The routing decision **MUST** be recorded, including rejected candidates | Routing emits its rationale | Telemetry completeness |
| I19 | Model catalog data **MUST NOT** be tenant-specific | Catalog is platform reference data | Schema review |
| I20 | Shadow and hedged traffic **MUST** be capped and cost-attributed | Platform-wide caps | Cost-overhead test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Deployment rate-limited | 429, or local limiter | Failover to another deployment of the same model; else fallback model; else typed error | One request, then rerouted | Rate-limit rate per deployment |
| Provider outage | Error rate, breaker | Breaker opens; deployment removed from candidates | Requests routed elsewhere | Breaker state, provider availability |
| Provider slow | TTFT budget | Hedge if enabled; else fail at deadline | One request | TTFT p95 per deployment |
| Mid-stream disconnect | Stream error | §3.8.2 — restart with signal, or continue if permitted | One response, visibly | Mid-stream failure rate |
| Terminal error — content policy | Error classification | **No retry.** Typed error surfaced with the category | One request | Safety-event rate |
| Auth failure | 401/403 | No retry; **credential refresh attempted once** ([01 §3.12.2]); then fail | That tenant's requests | `gateway.auth_failed` — **pages** |
| All deployments unavailable for a required capability | Routing returns empty | Typed error naming the unmet requirement | Requests needing it | `gateway.no_deployment` — **pages** |
| Budget exhausted | Pre-dispatch check | Reject; run terminates cleanly | One run | Budget-exhaustion rate per tenant |
| Token estimate materially wrong | Reconciliation against actuals | Estimate corrected; tokenizer flagged | Budget precision | Estimate-drift metric |
| Provider changes pricing | Reconciliation against invoices | Cost figures diverge until the catalog is updated | Cost accuracy | Invoice-reconciliation delta |
| Structured output falls back to prompt-instructed | Capability check | Flagged as reliability degradation; validation expects malformed output | Output reliability | Mechanism-downgrade rate |
| Semantic cache false hit | **Not detectable at runtime** | Wrong answer returned confidently | **Answer correctness** | Only via hit-quality sampling — the reason it is off by default |
| Shadow traffic uncapped | Cost monitor | Capped automatically; alert | Cost | Shadow spend versus cap |
| Duplicate spend from retry after timeout | Usage without a delivered response | Counted; not preventable | Cost | Duplicate-spend estimate |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: provider/model/deployment separation, requirement-based routing, typed operations, explicit stream-discontinuity handling

**Gains:** the same model reachable through several providers with transparent failover; capability negotiation without lowest-common-denominator loss; routing that is debuggable because decisions are recorded; migration by configuration alone.

**Costs:** three levels of indirection where two would seem sufficient; a model catalog requiring maintenance as providers change; a conformance suite that must exist before the first adapter; per-model tokenizers to keep current.

**Accepted risks:** the canonical contract will lag provider innovation — a new capability appears in a provider before the platform models it, and passthrough is the interim answer. The passthrough metric (§3.14) is the signal for when the abstraction needs to grow, and it is a *lagging* one.

### Rejected: routing to providers rather than models

**What it offered:** simpler — two levels, and it matches how most gateways are built.

**Why rejected:** it makes "use this model, but via a different provider because the first is rate-limited" inexpressible without the caller knowing provider-specific naming, which breaks [ADR-0000 P2]. The deployment level is what makes failover semantically transparent (§3.8.1).

**What would change our mind:** if in practice every model has exactly one deployment, the level is ceremony. Worth measuring — the same shape as [09 Q1].

### Rejected: buffering the stream to make fallback transparent

**What it offered:** clean semantics — the client never sees a discontinuity, and fallback is invisible at any point.

**Why rejected:** it adds buffering delay to **every** request to protect against a rare failure, and TTFT is the platform's most visible quality metric ([ADR-0000 §10.2]). Paying a certain cost on every request for an uncertain benefit on a few is the wrong trade.

**What would change our mind:** if mid-stream failures prove common with a particular provider, buffering could be enabled per deployment — a targeted response rather than a global default.

### Rejected: a single polymorphic AI call

**What it offered:** one operation, one contract, one code path; adding a modality would need no new operation.

**Why rejected:** the request type would be a union of every modality's parameters, most inapplicable to any given call — untypeable, unvalidatable, and hostile to callers. What is genuinely shared is infrastructure, and typed operations get all of it without the union.

**What would change our mind:** nothing. Shared infrastructure with distinct signatures is strictly better than a union type.

### Rejected: semantic caching on by default

**What it offered:** substantial, immediate cost savings — often the largest single lever on inference spend.

**Why rejected:** similar prompts can require different answers, and a false hit returns a **confidently wrong response with no runtime signal**. Enabling by default would trade correctness for cost without the consumer choosing that trade.

**What would change our mind:** nothing about the default. Tenants may enable it with a configured threshold and a required hit-quality sampling metric.

### Rejected: normalizing every provider capability

**What it offered:** complete portability — any request works identically on any provider, no capability negotiation.

**Why rejected:** it is the lowest-common-denominator trap [ADR-0000 P11] rejects. Provider strengths — extended reasoning, prompt caching, native structured output — would be unreachable because one provider lacks them.

**What would change our mind:** nothing. Negotiation plus a documented escape hatch is the working version.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New provider adapter** | Implement the adapter contract ([15 §1]) | **Must pass the full conformance suite** |
| **New model** | Register in the catalog | Capabilities verified by conformance |
| **New deployment** | Add to a model's deployments | Same model semantics; verified |
| **New modality** | New typed operation | ADR required. Inherits routing, policy, metering, caching |
| **New routing strategy** | Implement the strategy interface | **Must be deterministic** |
| **New capability flag** | Extend the registry schema | Every adapter must declare it |
| **New cache tier** | Extend §3.11 | Must state key composition and correctness constraints |

**Deliberately not extensible:** the provider boundary, requirement-based routing, tenant-composed cache keys, degradation reporting, and the rule that every adapter passes one suite.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Who maintains the model catalog and on what cadence? Pricing and availability change frequently and silently | A stale catalog produces wrong cost figures and wrong routing decisions | Platform | ⚠️ **Partially resolved (M3 increment 13): the MECHANISM exists, the operational cadence does not.** `CatalogSource` has two implementations — `EmbeddedSource` (go:embed, ships with the platform, always-valid boot) and `FileSource` (`MODEL_CATALOG_PATH`, re-read on every `Registry.Refresh`, so pricing/availability edits land without a redeploy). What remains open is the human/process side: WHO edits the file and on what cadence, and whether a stale-catalog DETECTOR exists (there is none — a stale file is silently served as valid, same risk the question names). No scheduler/polling was added deliberately ([14 §3.16] treats catalog change as a configuration act, not a runtime one) |
| Q2 | Should quality tiers be platform-assigned or tenant-defined? Platform-assigned is consistent but is our opinion about models; tenant-defined is more honest but harder to route on | Wrong quality ordering makes quality-based routing actively misleading | Platform + consumers | Before P2 |
| ~~Q3~~ | ~~Is restart-with-signal the right mid-stream default?~~ | — | — | ✅ **Resolved 2026-07-23: restart-with-signal is the default.** Buffering strategies may be revisited from production telemetry, not from prediction |
| ~~Q4~~ | ~~Should hedging be available at all at P1, given it doubles cost for hedged requests?~~ | — | — | ✅ **Resolved (M3 increment 16): hedging is NOT built, and deliberately absent rather than present-and-disabled.** [14 §3.18] ties it to a tenant policy source ([14 §3.7.1]) that does not exist yet ([ADR-0000 P8] fail-closed) — the same reasoning applied to the semantic cache tier (increment 11) and different-model fallback (increment 8): an absent mechanism cannot be switched on by a configuration mistake, where a disabled flag can |
| Q5 | How is token-estimate accuracy validated per model, given tokenizers change with model versions? | Silent estimate drift makes budget enforcement unreliable | Platform | [24], continuous |
| Q6 | Should the gateway expose a batch API for providers that offer discounted asynchronous batch inference? | Meaningful cost savings for non-interactive work; a distinct execution path to maintain | Platform | After P2 |

**Q1 is the unglamorous one that matters most.** Every cost figure, budget check, and routing decision depends on catalog accuracy, and nothing in the architecture detects a stale catalog — it just produces confidently wrong numbers.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.1), P5 (§3.8.2), P6 (§3.10), P8 (§3.8.1), P11 (§3.14), P14 (§3.11), P18 (§3.18), P19 (§3.3.1), §10.2 cost budget
- [ADR-0010] prompt logging · [ADR-0014] configuration · [ADR-0029] provider/model/deployment separation
- [01 §3.12] configuration and secrets · [06] stages 9–11 · [09 §3.14] tool schema normalization · [12 §3.7] embedding generations · [13] vector layer (parallel abstraction discipline) · [27 §3.5] model policy influence
- Forward: [15] per-provider adapters · [16 §2] stream events · [18] safety events · [23 §6] cost tracking and invoice reconciliation
- External: provider API documentation (verified per release) · tokenizer implementations · hedged-request literature

---

## Definition of done

**Adding a new provider requires no change to gateway core logic**, and §3.4 states exactly which provider features are intentionally unreachable through the canonical surface, plus how the escape hatch works.

Secondary bars:
1. §3.15's conformance suite is specified precisely enough to be written before any adapter exists.
2. §3.8.2's streaming-discontinuity behaviour is explicit, so no consumer discovers it independently in production.
3. Every cost figure is traceable to measured or clearly-labelled estimated usage, and reconcilable against a provider invoice.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.1 | 2026-07-23 | Records locked decisions: routing always uses logical Model IDs, never provider-specific names; multiple providers per logical model with availability/health/latency/cost/region/capability selection; restart-with-signal confirmed as the streaming default (Q3 resolved) | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes provider/model/deployment separation ([ADR-0029]), the Model Registry with the catalog/configuration split, canonical contracts, typed per-modality operations, prompt compilation as distinct from construction, nine routing strategies, the fallback ladder with explicit streaming-discontinuity handling, the passthrough escape hatch, and the conformance suite | Pending |
