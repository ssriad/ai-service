# 15 — Provider Adapters

> **Status:** Draft — awaiting approval
> **Version:** 1.2
> **Wave:** W4
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [03](03-hexagonal-architecture.md), [09](09-tool-system.md), [14](14-ai-gateway.md), [16](16-streaming.md)
> **Depended on by:** [22], [23], [24]
> **ADRs:** [ADR-0002] plugin isolation · [ADR-0029] provider/model/deployment · [ADR-0030] capability declaration and demotion
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Provider adapters are the platform's **compatibility boundary**. Every difference between AI providers — request shapes, streaming protocols, tool formats, error taxonomies, auth schemes, quirks — is absorbed here and nowhere else.

Their design goal is unglamorous and specific: **when a provider changes or disappears, exactly one package changes.**

**In scope:** the adapter contract · capability declaration, startup verification, and runtime demotion · common translation concerns · error taxonomy mapping · streaming, structured-output, and tool-calling normalization · resilience under gateway policy · telemetry · per-adapter specifications · the conformance suite · change isolation and replaceability · the add-a-provider checklist.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Routing, model registry, canonical contracts | [14] |
| Prompt construction and compilation decisions | [06] stage 9, [14 §3.6] |
| Stream transport to clients, resumption | [16] |
| Tool definition schemas | [09] |
| Which providers to support | Product decision ([14 Q4]-adjacent) |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Provider agnosticism is a contract ([ADR-0000 P2]) | This is the **only** layer where a provider name may appear |
| Capability negotiation ([ADR-0000 P11]) | Adapters declare; the gateway routes on declarations, never on identity |
| Adapters must not import adapters ([03 §3.6.3]) | One documented exception: `adapter/llm/shared` for vendor-neutral mechanics |
| Vendor errors must not escape ([03 §3.6.1]) | Every provider error is translated at the boundary |
| Everything bounded ([ADR-0000 P6]) | Timeouts, retries, connection pools, payload sizes, concurrent streams |
| Deadline propagation ([ADR-0000 P18]) | Adapters never extend a caller's deadline |
| Conformance defines the port ([13 §3.13] precedent) | An adapter is supported only when it passes the shared suite |

---

## 3. Design

### 3.1 What an adapter is

| An adapter does | An adapter never does |
|---|---|
| Translate canonical requests to a provider's API | Decide which model or deployment to use |
| Translate responses and streams back | Retry according to its own judgement |
| Declare and verify its capabilities | Cache, meter, or budget |
| Map errors into the platform taxonomy | Construct prompt content |
| Manage its connections and pools | Know what a request is *for* |
| Emit provider-level telemetry | Touch memory, workflows, capabilities, or plans |

**Enforced structurally:** an adapter's package may import the port, domain types, `platform/*`, and its vendor SDK — nothing else ([03 §9.1]). It cannot reach the gateway's routing logic, and it cannot reach another adapter.

**An adapter is a translator with a connection pool.** Every impulse to put something else in it — a smarter retry, a small cache, a "this provider works better if we…" heuristic — is an impulse to put policy in infrastructure, where it becomes invisible to the layer that owns policy.

### 3.2 The adapter contract

| Element | Requirement |
|---|---|
| **Construction** | `New(cfg, deps) (*Adapter, error)` — validates configuration, fails fast, never panics ([03 §3.6.1]) |
| **Capability declaration** | Static declaration of supported operations, features, and limits (§3.3) |
| **Startup verification** | Probe the provider to confirm declarations hold for *these* credentials (§3.3.2) |
| **Operations** | Implement each declared operation from [14 §3.5] |
| **Lifecycle** | `Start` / `Stop`, with graceful drain of in-flight streams |
| **Health** | Liveness, readiness, and degradation state, aggregated into gateway routing |
| **Error mapping** | Total: every provider error maps to a platform error (§3.5) |
| **Telemetry** | Emit the §3.10 metric set |
| **Determinism** | Identical canonical input ⇒ identical provider request bytes |

**The determinism requirement exists for replay** ([06 §3.14]) and prompt hashing ([ADR-0000 V7]). An adapter that includes a timestamp, a random request ID, or map-iteration-ordered JSON in its request body breaks both, silently.

### 3.3 Capability declaration, discovery, and demotion

> **Consumers ask "does this deployment support X?" — never "is this OpenAI?"**

#### 3.3.1 The three-stage model ([ADR-0030])

```mermaid
flowchart LR
    D["<b>1 Declared</b><br/><i>static, in adapter code:<br/>what this provider's API offers</i>"]
    V["<b>2 Verified</b><br/><i>at startup, against these<br/>credentials and this account</i>"]
    O["<b>3 Observed</b><br/><i>at runtime: capabilities that<br/>fail in practice are demoted</i>"]

    D --> V --> O
    O -.->|"recovery probe"| V

    style V fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
    style O fill:#fff4e5,stroke:#e8710a,stroke-width:2px
```

**Declaration alone is insufficient, and this is the practically important part.** A provider's API may support vision while a particular account is not entitled to it; a model may be generally available but not in the configured region; a preview capability may be enabled for one tenant's key and not another's. **Capabilities are a property of the deployment-plus-credentials, not of the provider.**

#### 3.3.2 Startup verification

| Verified | How |
|---|---|
| Authentication works | A minimal authenticated call |
| Declared models are reachable | Model listing, or a minimal request per model |
| Declared operations are permitted | Cheapest possible probe per operation |
| Limits are as declared | Reported limits where the provider exposes them |

Verification is **bounded and cheap** — it runs at startup and on a schedule, never per request. A deployment failing verification for a capability is **routed as not supporting it**, rather than failing requests that need it.

#### 3.3.3 Runtime demotion

A capability that repeatedly fails in practice is **demoted**: removed from the deployment's advertised set, with an event and a recovery probe schedule. This is the same shape as plugin quarantine ([05 §3.4]) and behavior suppression ([27 §3.9.3]) — **the platform protects itself locally and reports, rather than repeatedly attempting something that does not work.**

The visible symptom of a partly-broken deployment is therefore **narrower routing**, not a stream of errors.

### 3.4 Common translation concerns

Every adapter faces these, and each is a place where a naive mapping loses meaning.

| Concern | The difficulty |
|---|---|
| **Message roles** | Providers differ in which roles exist and whether consecutive same-role messages are permitted. Adapters merge or split as required, preserving order and attribution |
| **System instructions** | A dedicated parameter in some providers, a message role in others, position-sensitive in others. **The adapter maps from structured components** ([14 §3.6]) so meaning survives the difference |
| **Multimodal content** | Inline base64, URL reference, or provider-hosted upload; different size limits and format support. The adapter chooses per capability |
| **Tool definitions** | Different schema dialects and nesting ([09 §3.14]) |
| **Tool results** | Different message shapes and correlation mechanisms |
| **Stop conditions** | Different names, semantics, and maximum counts |
| **Generation parameters** | Different names and ranges; some unsupported. Unsupported parameters are **dropped with a warning**, never silently approximated |
| **Usage reporting** | Present or absent; sometimes only at stream end; sometimes cached and reasoning tokens are distinguished, sometimes not |
| **Content parts** | Some providers return a single string, others a typed list. The canonical form is a typed list; single-string responses are wrapped |

**"Dropped with a warning, never silently approximated" is a rule worth stating.** Mapping an unsupported `top_k` onto `top_p` because they seem similar produces behaviour the caller did not ask for and cannot explain. Dropping it and reporting it is honest.

### 3.5 Error taxonomy mapping

> **Normalize into canonical errors while preserving the original.**

| Platform error class | Retryable | Fallback-eligible | Typical provider signals |
|---|---|---|---|
| `Transient` | Yes | Yes | Connection reset, 502/503, timeout with no response |
| `RateLimited` | Yes, after delay | **Yes, immediately to another deployment** | 429, quota headers |
| `Overloaded` | Yes, with backoff | Yes | Provider-signalled capacity errors |
| `InvalidRequest` | **No** | No | Malformed request, unsupported parameter, schema violation |
| `ContextLengthExceeded` | **No** | **Only to a larger-context model** | Token-limit errors |
| `AuthenticationFailed` | Once, after credential refresh | No | 401 |
| `AuthorizationFailed` | **No** | No | 403, entitlement errors |
| `ContentPolicy` | **No** | **No** — a different provider is not a policy workaround | Safety refusals, content filters |
| `ModelUnavailable` | No | Yes | Model retired, region unavailable |
| `ProviderError` | Depends | Yes | 5xx without a clear class |
| `Cancelled` | No | No | Client cancellation |

| Rule | Rationale |
|---|---|
| Mapping is **total** — no provider error is left unclassified | An unclassified error defaults to the most conservative handling, and is reported as a mapping gap |
| The **original provider response is preserved** on the error | Debugging a provider issue without the original payload is guesswork |
| The original is subject to prompt-logging policy ([ADR-0010]) | It may contain prompt content |
| Retryability is the **adapter's declaration**, the **gateway's decision** | The adapter classifies; [14 §3.8] decides what to do |
| Content-policy refusals are **never** worked around by fallback | Routing to a laxer provider to evade a safety refusal would make the platform a policy-laundering mechanism |

**That last row is a deliberate constraint, not an oversight.** A content-policy refusal is a signal about the request, not about the provider, and treating it as a routing failure would be a meaningful ethical and compliance error.

### 3.6 Streaming normalization

Provider streaming protocols — SSE, chunked HTTP, WebSocket, gRPC — are entirely hidden. Every adapter emits the platform's canonical event model ([16 §2]).

| Canonical event | Assembled from |
|---|---|
| `content.delta` | Token, chunk, or partial-message shapes |
| `tool_call.start` / `.delta` / `.complete` | Fragmented function-call payloads, reassembled and correlated |
| `reasoning.delta` | Where a provider exposes reasoning separately |
| `usage` | Often only at stream end; **synthesized from counting when absent**, and marked estimated |
| `finish` | Mapped to the canonical finish taxonomy |
| `error` | Mid-stream errors, typed ([16 §8]) |

| Requirement | Why |
|---|---|
| **Ordering is normalized** | Some providers interleave tool-call fragments with content. Downstream stages must not need provider-specific handling |
| **Partial tool calls are buffered until complete** | A half-parsed function call is not actionable and must not reach [09] |
| **Cancellation propagates to the provider** | A cancelled stream must actually stop generation, not just stop reading — otherwise the platform pays for tokens nobody receives |
| **Stream termination is always signalled** | Success, error, or cancellation — never silent closure |
| **Backpressure is respected** | A slow consumer slows the read ([16 §5]); the adapter never buffers unboundedly |

**Cancellation is the most commonly under-implemented of these**, and it has a direct cost consequence: a user abandoning a long generation should stop the bill, not merely stop the display. The conformance suite tests that cancellation reduces provider-reported usage.

### 3.7 Structured output normalization

Mechanisms vary widely; the adapter selects the strongest the deployment supports and **reports which** ([14 §3.12]).

| Mechanism | Reliability | Declared as |
|---|---|---|
| Native schema-constrained decoding | Highest — malformed output is impossible | `structured_output_native` |
| Grammar or token-level constraints | High | `grammar_constraints` |
| Tool-call-shaped extraction | High, where tool calling is reliable | `tool_calling` |
| JSON mode without schema | Medium — valid JSON, arbitrary shape | `json_mode` |
| Prompt-instructed with validation | **Lowest** — the floor, always available | — |

**Schema translation is lossy in a specific way that must be handled at registration, not at call time:** dialects differ in supported constructs — nested objects, unions, recursive schemas, format constraints. A schema unrepresentable in a deployment's dialect is **rejected when the tool or output contract is registered** ([09 §3.14]), so tool availability never depends on which model routing happened to pick.

**Falling back to prompt-instructed JSON is a reliability degradation and is flagged**, because the caller's validation must switch from "cannot fail" to "will occasionally fail."

### 3.8 Tool calling normalization

| Concern | Normalization |
|---|---|
| Definition format | Platform schema → provider dialect |
| Call identity | **Platform-generated IDs**; provider IDs mapped internally and never surfaced |
| Parallel calls | Normalized to a list; providers without native support are driven sequentially, and the difference is reported |
| Result format | Canonical result → the provider's result message shape |
| Streaming assembly | Fragments buffered and correlated (§3.6) |
| Forced tool use | Mapped where supported; otherwise unsupported and declared as such |
| Tool-choice semantics | `auto` / `none` / `required` / specific — mapped or declared unsupported |

**Platform-generated call IDs matter more than they appear.** Provider IDs vary in format and uniqueness scope; using them directly would make the tool-call correlation in [09] provider-dependent, and would break when a fallback switched providers mid-conversation.

### 3.9 Resilience under gateway policy

> **Adapters implement resilience mechanisms; the gateway sets the policy.**

| Mechanism | Adapter provides | Gateway decides |
|---|---|---|
| Retry | The ability to retry | Whether, how many, backoff shape |
| Timeout | Enforcement | The value, derived from the caller's deadline |
| Rate-limit handling | Detection and reporting | Whether to wait, reroute, or fail |
| Backoff | Implementation | Parameters |
| Circuit breaking | Failure signals | Thresholds and state |
| Cancellation | Propagation to the provider | When to cancel |
| Connection pooling | Pool management | Size limits |

#### 3.9.1 Provider SDK defaults must be disabled

**A specific and important implementation directive.** Most provider SDKs retry internally by default, with their own backoff. Left enabled, this produces:

- **Nested retries** — the SDK's attempts multiplied by the gateway's, so a configured "3 retries" becomes nine or more
- **Deadline violations** — SDK retries consume the caller's deadline invisibly
- **Distorted telemetry** — the gateway sees one slow call rather than several failed ones
- **Retry storms** against an already-struggling provider

**Every adapter MUST disable SDK-level retry, backoff, and timeout, and implement them under gateway policy instead.** This is a conformance test, not a guideline — it is exactly the kind of default that looks harmless and behaves badly under load.

### 3.10 Telemetry

Per request, in addition to [14 §3.17]'s gateway-level record:

| Metric | Why it is separate from total latency |
|---|---|
| **Queue latency** | Time waiting for a connection or concurrency slot — a *platform* problem |
| **Provider processing time** | Time the provider took — a *provider* problem |
| **Total latency** | The sum plus transport |
| Time to first token | The user-visible metric |
| Rate-limit events, with headers | Informs the local limiter ([14 §3.10]) |
| Retry count and reasons | Per attempt, not just the final outcome |
| Error category | Mapped class, plus the raw code |
| Token usage | Measured or synthesized, labelled |
| Cost | From gateway pricing |
| **Streaming interruptions** | Mid-stream failures, reconnects, cancellations |
| Connection pool state | Utilization, wait time, evictions |

**Separating queue latency from provider processing time is what makes "the AI is slow" answerable.** Without it, an under-provisioned connection pool and a slow provider look identical, and the fix for one makes the other worse.

### 3.11 Adapter specifications

Each adapter's specification documents: auth model, endpoint and region model, deployment indirection, request and response mapping, streaming protocol, tool-calling and structured-output mechanisms, error mapping, rate-limit signalling, token counting, unsupported features, and **quirks with the symptom each causes if ignored**.

| Adapter | Structurally notable characteristics |
|---|---|
| **OpenAI** | API-key auth; SSE streaming; native tool calling and schema-constrained output; usage reported at stream end. Generally the reference implementation for the canonical contract |
| **Anthropic** | API-key auth; SSE streaming; **system instructions are a separate parameter, not a message role** — the clearest example of why [14 §3.6] compiles from structured components; typed content blocks; explicit prompt-caching primitives |
| **Gemini** | API key or service-account auth; a distinct content/parts structure; configurable safety settings that can themselves cause refusals; regional endpoints |
| **Azure OpenAI** | **Deployment-name indirection** — the canonical justification for [ADR-0029]'s third level; Entra ID or key auth; per-region endpoints; model availability and versioning follow Azure's schedule rather than the upstream provider's |
| **Ollama** | Local or self-hosted; typically no auth; **zero marginal cost**, which makes cost-based routing behave differently; model availability depends on what has been pulled onto the host; capability verification (§3.3.2) is essential because the model set is operator-determined |
| **OpenRouter** | An aggregator — **a provider that is itself a gateway** (§3.11.1) |
| **Bedrock** *(planned)* | Deployment indirection and regional model availability similar to Azure; IAM-based auth |

#### 3.11.1 Aggregators are a distinct architectural case

OpenRouter, and aggregators generally, route to upstream providers themselves. This creates issues no single-provider adapter has:

| Issue | Consequence |
|---|---|
| **Double routing** | Our routing decision selects the aggregator; the aggregator then selects an upstream. **Our deployment-level choice can be silently overridden** |
| **Second-hand capabilities** | Capability reporting describes what the aggregator claims for an upstream model, not what we verified |
| **Indirect cost attribution** | Pricing is the aggregator's, not the upstream's; reconciliation is against their invoice |
| **Opaque failure attribution** | An error may originate upstream, and the distinction may not be reported |
| **Variable behaviour for one model ID** | The same model may behave differently depending on which upstream served it |

**The adapter surfaces these rather than hiding them:** where the aggregator reports the upstream actually used, it is recorded in telemetry; where it does not, the deployment declares `upstream_opaque` so operators know attribution is limited.

**Aggregators are genuinely useful** — breadth of model access without N integrations — and the platform supports them. It simply does not pretend their routing is ours.

### 3.12 The capability matrix

A matrix of adapters × the capability set from [14 §3.3] and [09], with each cell **supported / emulated / degraded / unsupported**, plus limits and notes.

> **Populated at implementation time against verified provider versions, and re-verified each release.** Provider capabilities change on a monthly cadence; specific values asserted in a document written today would be confidently wrong within two quarters — and a stale matrix is worse than none, because it is trusted.
>
> **What this document fixes is the matrix's shape, the requirement that no adapter ships with an unverified cell, and the conformance category that catches lies** (§3.13). The values live with the adapters, and the suite is the only trustworthy source.

### 3.13 The conformance suite

**Mandatory. Identical for every adapter. An adapter is production-ready only when it passes.**

| Category | Tests |
|---|---|
| **Functional** | Every declared operation; parameter mapping; canonical response shape; content-part handling |
| **Capability honesty** | **Every declared capability exercised and verified.** Declared-but-absent is a conformance failure, not a runtime surprise |
| **Streaming** | Event ordering; delta assembly; tool-call fragment correlation; usage reporting or synthesis; termination signalling; backpressure |
| **Cancellation** | Cancellation propagates and **actually reduces provider-reported usage** |
| **Structured output** | Each supported mechanism; malformed-output handling; schema-dialect rejection at registration |
| **Tool calling** | Definition translation; single and parallel calls; ID mapping; result mapping; tool-choice semantics |
| **Error mapping** | **Every provider error class** maps to the correct platform class with correct retryability. Totality verified |
| **Retry and timeout** | Deadline honoured; **SDK-level retry confirmed disabled** (§3.9.1); no duplicate emitted content |
| **Failure recovery** | Connection loss, mid-stream disconnect, rate limiting, partial responses, provider restart |
| **Token counting** | Estimates within a declared tolerance of provider-reported actuals |
| **Determinism** | Identical canonical input produces identical request bytes |
| **Resource hygiene** | No connection, goroutine, or memory leak under sustained load and repeated cancellation |

**Fixtures are recorded provider interactions**, redacted at capture, refreshed on a schedule ([24 §5]). **Live-provider runs are required before an adapter is declared production-ready** — recorded fixtures verify mapping logic, but only a live run verifies that the declarations match reality.

### 3.14 Change isolation, versioning, and replaceability

#### 3.14.1 What "independently deployable" means here, honestly

Adapters are compiled into the runtime binary ([03 §3.3]), so they are **not independently deployable in the literal sense**. The principle's intent — that a provider change affects only its adapter — is achieved differently:

| Mechanism | Effect |
|---|---|
| Strict module boundary | An adapter's package is the only place its SDK and its provider's name appear ([03 I4]) |
| No adapter-to-adapter imports | One adapter's change cannot break another ([03 I8]) |
| Per-adapter conformance | An SDK upgrade is validated in isolation |
| Per-adapter versioning | Adapters carry their own version, recorded in telemetry |
| Capability demotion | A provider's breaking change degrades routing rather than breaking the runtime |

**Literal independent deployment is available, and is the escape hatch:** an adapter can be implemented as an **out-of-process plugin** ([ADR-0002], [05]) rather than compiled in. That is the right shape for experimental providers, third-party-contributed adapters, and any provider whose SDK is problematic to vendor — at the cost of the plugin hop ([05 §2]).

**First-party adapters are compiled in for latency; the interface is identical either way**, and no privilege attaches to being first-party ([ADR-0000 P3]).

> **Locked decision (2026-07-23, revised).** **P1 implements two in-process adapters — OpenAI and Anthropic.** Gemini, Azure OpenAI, OpenRouter, and Ollama remain fully specified (§3.11) and are added later as implementation tasks. The adapter contract, capability model (§3.3), and conformance suite (§3.13) are designed and tested against the **complete** provider set, so admitting a new adapter requires passing an existing suite rather than extending one ([ADR-0035]). **Third-party and community adapters ship as plugin-based adapters later**, using the identical contract and the identical conformance suite — **no runtime change is required to admit them**. That this is possible without re-architecture is the property §3.14 exists to guarantee.

#### 3.14.2 Replaceability

> **If a provider disappears tomorrow, removing its adapter requires no architectural change anywhere else.**

| Removal step | Impact |
|---|---|
| Mark its deployments unavailable in the registry | Routing stops selecting them; requests go elsewhere via the fallback ladder |
| Tenants referencing it in policy | Fail over per their configured ladder; alerted to update policy |
| Delete the adapter package | No other package imports it |
| Remove its conformance fixtures | Nothing else references them |

**Nothing above the adapter layer knows the provider existed.** That is the whole point, and it is verifiable: the banned-identifier scan ([03 §9.2]) already proves no reference exists outside the package.

### 3.15 Adding a provider

| Step | Deliverable |
|---|---|
| 1 | Capability declaration — what the provider's API offers |
| 2 | Startup verification probes (§3.3.2) |
| 3 | Request and response mapping for each declared operation |
| 4 | Streaming normalization to the canonical event model |
| 5 | Error mapping — **total**, with the original preserved |
| 6 | Tool-calling and structured-output normalization |
| 7 | Resilience wiring, with **SDK defaults disabled** (§3.9.1) |
| 8 | Telemetry emission (§3.10) |
| 9 | Model catalog entries with pricing, tokenizer, limits |
| 10 | Recorded fixtures |
| 11 | **Conformance suite passing, including a live-provider run** |
| 12 | Capability matrix cells populated and verified |
| 13 | Quirk documentation, each with the symptom it causes if ignored |
| 14 | Composition-root wiring |

**No step touches gateway core logic.** If one does, the adapter contract is inadequate and the contract is fixed — not the gateway ([14 DoD]).

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | A provider name **MUST NOT** appear outside its adapter package | Banned-identifier scan | CI, blocking |
| I2 | An adapter **MUST NOT** import another adapter, except `adapter/llm/shared` | Import lint | CI, blocking |
| I3 | A vendor error type **MUST NOT** escape an adapter | Error mapping at the boundary | Conformance: error mapping |
| I4 | Error mapping **MUST** be total | Default-to-conservative with a reported gap | Conformance: error mapping |
| I5 | The original provider response **MUST** be preserved on error, subject to logging policy | Error carries it | Conformance |
| I6 | Content-policy refusals **MUST NOT** be worked around by fallback | Error class is not fallback-eligible | Contract test |
| I7 | SDK-level retry, backoff, and timeout **MUST** be disabled | Adapter construction | **Conformance: retry and timeout** |
| I8 | An adapter **MUST NOT** extend a caller's deadline | Deadline propagation | Contract test |
| I9 | Cancellation **MUST** propagate and reduce provider-reported usage | Cancellation path | **Conformance: cancellation** |
| I10 | Declared capabilities **MUST** be verified at startup against actual credentials | Verification probes | Conformance: capability honesty |
| I11 | A repeatedly-failing capability **MUST** be demoted, not retried indefinitely | Demotion path | Contract test |
| I12 | Identical canonical input **MUST** produce identical request bytes | No timestamps, randomness, or unordered serialization | **Conformance: determinism** |
| I13 | Tool-call IDs **MUST** be platform-generated | ID mapping in the adapter | Conformance: tool calling |
| I14 | Partial tool calls **MUST NOT** be emitted before completion | Fragment buffering | Conformance: streaming |
| I15 | Stream termination **MUST** always be signalled | Termination path | Conformance: streaming |
| I16 | Unsupported parameters **MUST** be dropped with a warning, never approximated | Mapping rules | Contract test |
| I17 | Every adapter **MUST** pass the identical conformance suite, including a live run | No exemptions | CI + release gate |
| I18 | Queue latency and provider processing time **MUST** be reported separately | Telemetry | Observability completeness |
| I19 | Aggregator adapters **MUST** declare `upstream_opaque` where attribution is unavailable | Declaration | Contract test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Provider API breaking change | Conformance failure, or runtime error spike | Capability demoted; routing narrows; adapter updated | That deployment | Conformance failure; demotion event |
| Credentials lack a declared entitlement | Startup verification | Capability not advertised; **routing never selects it** | That deployment's capability set | Verification report |
| SDK retries left enabled | Retry-count anomaly; deadline overruns | **Caught by conformance before release** | Would be severe under load | Conformance failure |
| Provider changes error codes | Unmapped error | Defaults to conservative handling; **mapping gap reported** | Retry accuracy | `adapter.unmapped_error` — always a bug |
| Mid-stream provider failure | Stream error | Typed error; gateway applies §3.8.2 policy | One response | Streaming-interruption rate |
| Cancellation not honoured by provider | Usage despite cancellation | Recorded; cost incurred; flagged | Cost | Cancellation-effectiveness metric |
| Tool-call fragments never complete | Stream ends mid-call | Typed error; partial call discarded, never emitted | One response | Incomplete-tool-call rate |
| Connection pool exhausted | Queue latency spike | Bounded queue, then rejection with retry-after | That deployment | Queue latency; pool utilization |
| Token estimate drifts after a model update | Reconciliation against actuals | Tokenizer flagged for update | Budget precision | Estimate-drift metric |
| Aggregator silently changes upstream | Behaviour change with no config change | Recorded where reported; otherwise **undetectable** | Output consistency | Only visible via quality metrics |
| Provider retires a model | `ModelUnavailable` | Fallback ladder; catalog updated | Requests pinned to it | `gateway.model_retired` — **pages** |
| Resource leak under cancellation | Sustained-load test | **Caught by conformance** | Would degrade over hours | Conformance: resource hygiene |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: thin translating adapters, three-stage capability model, total error mapping, one conformance suite

**Gains:** provider changes are contained to one package; capability differences are visible and routable rather than surprising; a provider can be removed by deleting a directory; conformance makes "supported" mean something specific.

**Costs:** substantial per-adapter work before a provider is usable — mapping, verification, fixtures, conformance, catalog entries; the capability matrix needs re-verification each release; live-provider conformance runs cost money and require credentials in CI.

**Accepted risks:** the canonical contract lags provider innovation, and passthrough ([14 §3.14]) is the interim answer. Aggregator adapters (§3.11.1) surface attribution limits but cannot eliminate them — a request routed through an aggregator has a layer of behaviour the platform genuinely does not control.

### Rejected: a single generic HTTP adapter driven by per-provider configuration

**What it offered:** genuinely appealing — add a provider by writing a mapping file rather than code. No new package, no compilation, fast onboarding.

**Why rejected:** the differences are not declarative. Streaming fragment assembly, tool-call correlation, error classification, and cancellation semantics are logic, not configuration. A configuration language expressive enough to encode them would be a programming language ([ADR-0024]'s reasoning, applied here), and one without the tooling real code gets.

**What would change our mind:** for *simple* providers exposing an OpenAI-compatible API, a shared parameterized adapter is reasonable and is how `adapter/llm/shared` should grow. That is a shared implementation, not a configuration-driven engine.

### Rejected: exposing provider-native features through provider checks

**What it offered:** direct access to each provider's best features with no abstraction cost, and no capability model to maintain.

**Why rejected:** it puts provider identity into calling code, which is [ADR-0000 P2] violated at the first `if provider == …`. It also spreads provider knowledge across the codebase, making removal an archaeology exercise.

**What would change our mind:** nothing. Capability extensions plus the documented passthrough ([14 §3.14]) cover the legitimate need.

### Rejected: letting provider SDKs handle resilience

**What it offered:** less code — SDKs already implement retry, backoff, and timeout, often well.

**Why rejected:** §3.9.1. Nested retries, invisible deadline consumption, and distorted telemetry. Resilience policy belongs to the gateway, which knows the caller's budget and deadline; the SDK knows neither.

**What would change our mind:** nothing. This is a conformance test precisely because it looks harmless.

### Rejected: hiding aggregator double-routing

**What it offered:** a uniform model — every provider looks the same, aggregators included, with no special case to explain.

**Why rejected:** it would misrepresent what the platform controls. An operator debugging inconsistent output for one model ID needs to know an aggregator may have served it from different upstreams. Presenting that as a normal deployment would make the inconsistency inexplicable.

**What would change our mind:** nothing. Where an aggregator reports its upstream, we record it; where it does not, we declare the limit.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New adapter** | New package implementing the contract | **Full conformance, including a live run** |
| **Out-of-process adapter** | Plugin implementing the same contract ([05]) | Same conformance; accepts the plugin hop |
| **New shared mechanic** | Add to `adapter/llm/shared` | **Must be vendor-neutral** — no provider-specific logic |
| **New capability declaration** | Extend the capability set ([14 §3.3]) | Every adapter must declare it |
| **New conformance test** | Add to §3.13 | Breaking for existing adapters — deprecation window required |
| **OpenAI-compatible provider** | Parameterize the shared compatible adapter | Still requires verification and conformance |

**Deliberately not extensible:** the prohibition on provider names outside adapters, error-mapping totality, disabled SDK resilience, platform-generated tool-call IDs, and the single conformance suite.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | How do live-provider conformance runs work in CI, given they need real credentials and cost money? | Without live runs, "verified capability" is only verified against recordings, which cannot catch a provider drifting from its documentation | Platform | ⚠️ **Partially resolved (M3 increment 15): the RUNNER exists, CI wiring does not.** `test/liveprovider` runs the identical `conformance.Run` suite against real HTTP/SSE, gated skip-by-default on `LIVE_`-namespaced env vars so `go test ./...` never spends money unless a credential is deliberately supplied. A JSON verification artifact (`LIVE_VERIFICATION_REPORT`) distinguishes `skipped` from `passed` so a skip can never silently satisfy a release gate. What remains open — provisioning real credentials into an actual CI pipeline, on what cadence, and at what cost — is [24]'s content (CI/CD architecture), which has no file in this repository ([ARCHITECTURE-REVIEW] §3 already flags this as unwritten, W6) |
| ~~Q2~~ | ~~Which adapters ship at P1?~~ | — | — | ✅ **Revised 2026-07-23: two adapters implemented at P1** — **OpenAI and Anthropic**. Gemini, Azure OpenAI, OpenRouter, and Ollama are **architecturally supported and specified**; adding each is a small implementation task, not an architectural one ([ADR-0035]). The adapter framework, capability model, and conformance suite are built against the **full** contract |
| Q3 | Should an OpenAI-compatible shared adapter exist at P1? Many providers expose that shape, and it would cut per-adapter cost substantially | Building it early risks over-generalizing from one API shape | Platform | Before P1 |
| Q4 | How often must the capability matrix be re-verified, and is it automatable? | Manual re-verification will not happen reliably; an automated capability probe suite would be far better | Platform | Before P2 |
| ~~Q5~~ | ~~Should aggregator adapters be supported at P1?~~ | — | — | ✅ **Resolved 2026-07-23: yes — OpenRouter ships at P1.** §3.11.1's attribution limits are **knowingly accepted**; the adapter must declare `upstream_opaque` where attribution is unavailable, so the limit is visible rather than silent |
| Q6 | How are provider-side model updates detected when the model ID does not change? Some providers update models in place | Silent behaviour change with no version signal — a genuine reproducibility gap | Platform + [23] | [23], continuous |

**Q6 is the one with no clean answer.** When a provider updates a model behind a stable ID, our `VersionSet` ([ADR-0000 §9.2 rule 4]) records an identifier that no longer means what it did. Quality-metric drift is the only detector, and it is indirect and slow. Worth stating as a genuine limit on the reproducibility the platform otherwise claims.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.1), P3 (§3.14.1), P6, P9 (§3.2), P11 (§3.3), P18 (§3.9)
- [ADR-0002] plugin isolation (the out-of-process option) · [ADR-0029] provider/model/deployment · [ADR-0030] capability declaration and demotion
- [03 §3.6] adapter conventions · [03 §9] enforcement · [09 §3.14] tool schema normalization · [14] the gateway contract · [16 §2] canonical stream events
- Forward: [22] deployment and credentials · [23] telemetry and reconciliation · [24 §5] fixture strategy
- External: provider API documentation (verified per release) · HTTP/2 and SSE semantics · connection pooling practice

---

## Definition of done

**Every quirk is documented with the concrete symptom it causes if ignored, and all adapters pass one identical conformance suite** — including a live-provider run before production-ready status.

Secondary bars:
1. §3.5's error mapping is total, and an unmapped error is a reported gap rather than silent conservative handling.
2. §3.14.2's removal procedure is executable — deleting an adapter package breaks no other package, and the banned-identifier scan proves it.
3. §3.9.1's SDK-defaults directive is a conformance test, not a guideline.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.2 | 2026-07-23 | **P1 adapter set revised to OpenAI + Anthropic** ([ADR-0035]). The framework, capability model, and conformance suite remain designed against the full six-provider set | Pending |
| 1.1 | 2026-07-23 | Records locked decisions: six in-process adapters at P1 (Q2 resolved); OpenRouter included with attribution limits knowingly accepted (Q5 resolved); third-party adapters deferred to the plugin path | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the three-stage capability model ([ADR-0030]: declared → verified → observed with demotion), total error mapping with preserved originals, streaming and tool-calling normalization, the SDK-defaults directive, the aggregator special case, honest treatment of "independently deployable", and the mandatory conformance suite | Pending |
