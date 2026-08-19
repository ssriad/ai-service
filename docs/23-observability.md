# 23 — Observability

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W5
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [06](06-ai-orchestrator.md), [14](14-ai-gateway.md), [16](16-streaming.md), [17](17-event-bus.md)
> **Depended on by:** [18], [19], [22], [24]
> **ADRs:** [ADR-0010] prompt logging · [ADR-0021] execution graph · [ADR-0033] telemetry privacy zones
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Observability for an AI platform is not APM with a few extra counters. The questions operators actually have — *why did it choose that model, why did it cost that much, why did it answer that way* — are not answerable by latency and error rate.

This document specifies how the platform is made explicable: correlated by construction, instrumented through OpenTelemetry, measured with AI-specific signals, explainable after the fact, diagnosable in production, and **privacy-aware by default**.

**In scope:** correlation · the identifier set · five signals · OpenTelemetry usage · span taxonomy and sampling · the metric catalogue with a computed cardinality budget · logging · audit · cost · latency decomposition · AI quality signals · explainability · production diagnostics · the telemetry privacy model · SLIs and alerts · the per-component compliance matrix.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Threat model, redaction policy authoring, PII classification | [18] |
| Tenant isolation mechanisms in stores | [19] |
| Backend deployment, retention sizing, dashboards as artifacts | [22] |
| Evaluation harness and golden sets | [24 §6] |
| What the Execution Graph records | [06 §3.7] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Observable by construction ([ADR-0000 P15]) | Telemetry is part of done, not a follow-up. Middleware emits it, not components ([06 §3.9]) |
| Mandatory `ExecutionContext` ([ADR-0000 P18]) | **Correlation is structural** — a component cannot emit an uncorrelated signal (§3.1) |
| Observability is write-only ([01 §3.1.1 invariant 3]) | **No component branches on telemetry.** It stays off the correctness path |
| Graph is authoritative ([ADR-0021]) | Traces and events are **projections**; the graph is the record |
| Prompt logging fails safe ([ADR-0010]) | Content capture is off by default, opt-in, redacted, short-retention |
| Tenant isolation is structural ([ADR-0000 P14]) | Telemetry is a **leakage surface** and is treated as one (§3.14) |
| No framework lock-in ([ADR-0000 P13]) | OTel semantic conventions on the wire; **platform-owned ports in code** (§3.4) |
| Cost overhead ≤ 5% ([ADR-0000 §10.2]) | Telemetry has a budget too — sampling and cardinality are governed |

---

## 3. Design

### 3.1 Correlation is structural

> **A single Run ID reconstructs an entire execution end-to-end.**

This is not a convention anyone must remember. `ExecutionContext` is a mandatory parameter on every runtime operation ([ADR-0000 P18]), it carries the correlation set, and the logger, tracer, and meter handed to a component are **pre-bound to it** ([06 §3.9]).

**A component therefore cannot emit an uncorrelated signal**, because it never constructs its own logger or starts an unparented span. The correlation guarantee comes from the same mechanism that makes tenancy unforgettable.

```mermaid
flowchart LR
    EC["<b>ExecutionContext</b><br/><i>constructed once at the edge</i>"]
    EC --> T["Traces<br/><i>span attributes</i>"]
    EC --> M["Metrics<br/><i>exemplars</i>"]
    EC --> L["Logs<br/><i>structured fields</i>"]
    EC --> G["Execution Graph<br/><i>node fields</i>"]
    EC --> E["Events<br/><i>envelope</i>"]
    EC --> A["Audit<br/><i>record fields</i>"]
    EC --> C["Cost ledger<br/><i>attribution</i>"]

    T & M & L & G & E & A & C -.->|"joinable on run_id"| Q["<b>One query reconstructs<br/>the whole execution</b>"]

    style EC fill:#e6f4ea,stroke:#137333,stroke-width:3px
    style Q fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
```

### 3.2 The identifier set

| Identifier | Scope | Present on |
|---|---|---|
| `tenant_id` | Always | Every signal, at any cardinality ([ADR-0000 P21]) |
| `run_id` | One execution | Everything within a run |
| `trace_id` / `span_id` | W3C trace context | Traces; referenced by logs, events, graph nodes |
| `correlation_id` | One logical operation, possibly several runs | Everything |
| `causation_id` | The immediate cause | Events, graph nodes |
| `conversation_id`, `turn_id` | Conversational context | Conversation-scoped signals |
| `graph_node_id` | One recorded decision | Graph nodes; referenced by events and spans |
| `activation_id` | One agent activation | Agent-scoped signals ([10 §3.6]) |
| `instance_id` | One workflow instance | Workflow signals |
| `invocation_id` | One tool invocation | Tool signals |
| `principal` | Who it was for | Audit; **not** metrics (§3.14) |

**`correlation_id` spans runs; `run_id` does not.** An agent tree is several runs ([10 §3.6]) sharing one correlation. Reconstructing "the whole thing the user asked for" uses correlation; reconstructing "this execution" uses run.

### 3.3 Five signals

Traces, metrics, and logs are the usual three. This platform needs **five**, because two of the questions it must answer are not observability questions in the traditional sense.

| Signal | Answers | Retention | Sampled? |
|---|---|---|---|
| **Traces** | Where did time go? What called what? | Days | **Yes** |
| **Metrics** | What is the rate, distribution, saturation? | Months, aggregated | Aggregated |
| **Logs** | What happened at this point in this component? | Days–weeks | Level-filtered |
| **Audit** | Who did what, when, under what authority? | **Months–years** | **Never** |
| **Cost** | What did this consume, and who pays? | **Months–years** | **Never** |

**Audit and cost are separated from logs deliberately.** Both need long retention, exact completeness, and independent access control — and both would be corrupted by sampling. Treating them as "logs with a tag" means a retention policy or a sampling decision made for operational reasons silently breaks a compliance or billing guarantee.

### 3.4 OpenTelemetry: conventions on the wire, ports in code

> **OpenTelemetry from day one** — with one boundary that keeps [ADR-0000 P13] intact.

| Decision | Rationale |
|---|---|
| **Semantic conventions:** OTel, including `gen_ai.*` for model calls | Free interoperability; dashboards and tooling understand our data without translation |
| **Wire format:** OTLP | One export protocol; backends are adapters |
| **Ports in code:** platform-owned (`platform/obs`, [03 §3.5.1]) | OTel SDK types do not appear in application or domain signatures |
| **Adapter:** `adapter/telemetry/otel` | The only package importing the OTel SDK |
| **Exporters:** Prometheus, Grafana, Jaeger, Tempo, Loki, OTLP collectors | **Adapters and deployment configuration, never platform concerns** |

**Why not use OTel types directly in application code**, which would be simpler: it would make an observability library a dependency of the application layer, and swapping it — or testing without it — would touch every component. The port is narrow (start span, record metric, log with fields), so the adapter is thin. **OTel-first refers to the model and the wire, not to type coupling.**

**Exporter choice is a deployment decision.** A consumer running Grafana and one running a commercial APM both work; neither appears in the architecture.

### 3.5 Tracing

#### 3.5.1 Span taxonomy

| Span | Parent | Key attributes |
|---|---|---|
| `run` | Client request or event | tenant, run_id, mode, outcome, degraded |
| `stage.<name>` | `run` | stage id, version, class, delta summary |
| `plan` | `stage.planning` | strategy, task count, replan count |
| `capability.resolve` | `stage.capability_resolution` | requirement shape, candidate count, chosen version |
| `tool.invoke` | `stage.tool_execution` | capability, tool@version, side-effect class, cache status |
| `gen_ai.<operation>` | varies | **OTel `gen_ai.*` conventions**: system, request model, response model, token counts, finish reason |
| `retrieval` | `stage.knowledge_retrieval` | collection, strategies, candidate and result counts |
| `memory.<op>` | `stage.memory_operations` | layer, scope kind, result count |
| `workflow.node` | `instance` | node type, attempt, outcome |
| `agent.activation` | `run` or parent activation | agent@version, depth, budget slice |
| `plugin.invoke` | `tool.invoke` | plugin@version, abi |
| `provider.request` | `gen_ai.*` | deployment, attempt, queue time, provider processing time |

**Every span carries the full correlation set** (§3.2), so a trace backend and the graph can be joined on any identifier.

#### 3.5.2 Sampling

| Rule | Rationale |
|---|---|
| **Head sampling** at a configured base rate | Bounds volume |
| **Always sample on error, degradation, or budget exhaustion** | The traces you most need are the rare ones |
| **Always sample when a run exceeds a latency or cost threshold** | Expensive outliers are exactly what needs explaining |
| **Sampling decision is per run, propagated** | A partially-sampled run is worse than an unsampled one — it invites wrong conclusions |
| **Tenant-configurable rate**, bounded | A tenant debugging a problem can raise their own rate |
| The Execution Graph is **never sampled** | Traces are a convenience; **the graph is the record** (§3.12) |

**That last row is what makes aggressive sampling safe.** Losing a trace loses a visualization, not evidence — the graph has the complete decision record for every run, sampled or not.

### 3.6 Metrics

#### 3.6.1 The catalogue

**Infrastructure (RED/USE per component)**

| Metric | Type | Labels |
|---|---|---|
| `requests_total` | counter | service, method, status |
| `request_duration` | histogram | service, method |
| `inflight_requests` | gauge | service |
| `errors_total` | counter | service, error_class |
| `resource_saturation` | gauge | service, resource |

**Execution**

| Metric | Type | Labels |
|---|---|---|
| `runs_total` | counter | mode, outcome |
| `run_duration` | histogram | mode |
| `stage_duration` | histogram | **stage** |
| `stage_outcome_total` | counter | stage, outcome |
| `platform_overhead` | histogram | — (the [ADR-0000 §10.2] budget) |
| `tool_loop_iterations` | histogram | — |
| `budget_exhausted_total` | counter | dimension |

**AI-specific**

| Metric | Type | Labels |
|---|---|---|
| `model_latency` | histogram | model, deployment |
| `time_to_first_token` | histogram | model, deployment |
| `tokens_total` | counter | model, direction, kind (input/output/cached/reasoning) |
| `token_throughput` | histogram | model |
| `model_cost_total` | counter | model |
| `cache_hit_ratio` | gauge | tier |
| `routing_decisions_total` | counter | strategy, outcome |
| `provider_failover_total` | counter | from_deployment, reason |
| `model_degradation_total` | counter | reason |

**Capability and tool**

| Metric | Type | Labels |
|---|---|---|
| `capability_resolutions_total` | counter | kind, outcome |
| `capability_candidates` | histogram | kind |
| `tool_invocations_total` | counter | side_effect_class, outcome |
| `tool_duration` | histogram | side_effect_class |
| `tool_fallback_total` | counter | reason |
| `approval_requests_total` | counter | outcome |

**Quality (§3.11)**

| Metric | Type | Labels |
|---|---|---|
| `validation_failures_total` | counter | validator, reason |
| `plan_rejections_total` | counter | check |
| `unplannable_total` | counter | reason |
| `replans_total` | counter | trigger |
| `retrieval_recall` | gauge | collection (sampled, §3.11) |
| `retrieval_zero_results_total` | counter | collection |
| `citation_coverage` | histogram | — |
| `memory_retrieval_relevance` | gauge | layer (sampled) |
| `behavior_activations_total` | counter | behavior_id, outcome |
| `degradation_total` | counter | component, reason |

#### 3.6.2 The cardinality budget — computed, not asserted

**The dangerous label is `tenant_id`.** With 1,000 tenants, adding it to the 40 metrics above — several already carrying 10–20 label values — produces:

```
40 metrics × ~15 label combos × 1,000 tenants ≈ 600,000 active series
```

At 10,000 tenants that is **six million series**, which is a materially expensive metrics backend and a slow one.

**Decision: `tenant_id` is not a metric label** ([ADR-0033]).

| Need | Served by |
|---|---|
| Platform-wide rates and distributions | Metrics, **without** tenant labels |
| Per-tenant cost | **Cost ledger** (§3.9) — a queryable store, not a time series |
| Per-tenant usage and quality | **Event stream** ([17]) aggregated into an analytical store |
| Per-tenant debugging | Traces and the Execution Graph, filtered by tenant |
| Per-tenant SLO reporting | Derived from events, computed per tenant on demand |
| Linking an aggregate to examples | **Exemplars** — trace IDs attached to histogram buckets |

**Computed budget with tenant removed:**

| Group | Metrics | Max combos | Series |
|---|---|---|---|
| Infrastructure | 5 | ~60 | 300 |
| Execution | 7 | ~40 | 280 |
| AI-specific | 9 | ~60 (models × deployments) | 540 |
| Capability/tool | 6 | ~20 | 120 |
| Quality | 10 | ~30 | 300 |
| **Total** | **37** | — | **≈ 1,540 series** |

Comfortably within any backend, **independent of tenant count** — which is the property that matters, because tenant count is the dimension that grows without bound.

| Rule | Enforcement |
|---|---|
| No unbounded label — no tenant, principal, run, conversation, or free-text | Metric registration validates label sets against declared allowed values |
| New metrics declare their label cardinality | Review + registration check |
| Exemplars carry trace IDs, not identity | Standard OTel exemplars |
| A label whose values come from user input is **forbidden** | Static check |

### 3.7 Logging

| Rule | Detail |
|---|---|
| **Structured only** | No formatted strings. Fields are typed and queryable |
| **Correlation is automatic** | The logger is pre-bound; a component cannot omit it |
| Levels | `error` (action needed), `warn` (degradation), `info` (lifecycle), `debug` (opt-in, sampled) |
| Required fields | tenant, run, trace, span, component, version |
| **Prohibited** | Secrets, credentials, raw claims, unredacted PII, prompt or completion content outside the content zone (§3.14) |
| Volume | Bounded per run; a component logging per token is a defect |
| Errors | Carry the platform error class and a cause chain — never a bare string |

**Logs are the weakest of the five signals here, deliberately.** Most questions this platform must answer are better served by the graph, traces, or events. Logs cover the gap: component-internal detail that is not a decision worth recording in the graph.

### 3.8 Audit

Distinct from logs in retention, completeness, access, and immutability.

| Recorded | Always |
|---|---|
| Authentication and authorization decisions, including **denials** | Yes |
| Capability resolution and every invocation | Yes |
| Approval requests and decisions, with the **argument digest** ([09 §3.9.1]) | Yes |
| Configuration resolution, including grant-ceiling checks | Yes |
| Memory erasure and export | Yes |
| Tenant lifecycle operations | Yes |
| Plugin admission, quarantine, removal | Yes |
| Operator actions — forced migration, termination, suppression clearing | Yes |
| Access to content-zone telemetry (§3.14) | **Yes — auditing the auditors** |

| Property | Value |
|---|---|
| Immutability | Append-only; no update path |
| Retention | Long, per tenant policy; **never sampled** |
| Access | Separately authorized; **access to audit is itself audited** |
| Completeness | A gap is a defect, not a tuning parameter |

**Denials are as important as approvals.** A pattern of denials is an attack indicator ([02 §3.5]), and an audit trail recording only successes cannot show an attempted breach.

### 3.9 Cost tracking

| Dimension | Attribution |
|---|---|
| Tenant | Always |
| Product / feature | From `ExecutionContext` |
| Run, turn, conversation | Always |
| Agent activation | Per activation **and** rolled up the tree ([10 §3.13]) |
| Capability and tool | Per invocation |
| Model and deployment | Per call |
| Cost class | Inference, embedding, retrieval, plugin, storage |
| **Overhead class** | **Retries, fallbacks, shadow traffic, hedging, memory extraction** — the platform's own spend ([ADR-0000 §10.2]) |

| Property | Value |
|---|---|
| Store | A ledger, not a time series — exact, queryable by any dimension |
| Precision | Measured where the provider reports usage; **estimates labelled as estimates** ([14 §3.9]) |
| Retention | Long; never sampled |
| Reconciliation | Against provider invoices; the delta is a monitored metric |
| Budget enforcement | Reads the ledger; enforcement is [14 §3.10]'s, not observability's |

**Separating overhead cost from productive cost is what makes the 5% budget enforceable.** Without the distinction, "spend went up" cannot be attributed to more work versus more retrying.

### 3.10 Latency decomposition

> **"The request was slow" must resolve to a stage without adding instrumentation.**

| Layer | Attributed |
|---|---|
| Total | Client-observed |
| Platform overhead | Total minus provider and plugin time — the [ADR-0000 §10.2] budget |
| Per stage | All sixteen ([06 §3.5]) |
| Provider | Split into **queue time** and **processing time** ([15 §3.10]) |
| Plugin | Per invocation, split into transport and execution |
| Store | Per store, per operation |
| **Waiting** | Approval, timer, event, human — **excluded from active-time SLOs** |

**Excluding waiting time from latency SLOs is essential for durable runs.** A workflow suspended three days for an approval is not slow; it is waiting. Conflating them makes every human-in-the-loop workflow appear as an SLO breach and trains operators to ignore the alert.

**TTFT is tracked separately from total** ([ADR-0000 §10.2]) because it is the user-visible metric, and a fast total with a slow first token feels broken.

### 3.11 AI quality observability

Traditional APM cannot answer whether the system was *right*. These signals approximate it — and where they cannot, this document says so.

| Signal | Measured how | Honest limitation |
|---|---|---|
| **Validation failure rate** | Directly, from the validator chain | Measures *detectable* failures only |
| **Capability hallucination** | Plan-validation check 3 ([08 §3.9]) — the planner naming a capability that does not exist | Directly measurable, because the closed set makes it detectable |
| **Retrieval quality** | Recall/precision against golden sets ([12 §3.13]), sampled | Only as good as the golden set, which the consumer maintains |
| **Citation coverage** | Fraction of claims traceable to retrieved content | A proxy for groundedness, not a measure of truth |
| **Memory retrieval relevance** | Sampled evaluation ([11 Q1]) | The weakest signal here; [11 §6] flags it as the subsystem's central risk |
| **Planner quality** | Composite: unplannable rate, replan rate, validation-rejection rate, plan-success rate, eval scores | No single number; a composite is honest, a single score would not be |
| **Tool success rate** | Directly, per capability and tool | Measures execution success, not whether the *right* tool was chosen |
| **Provider failover rate** | Directly | — |
| **Degradation rate** | Directly, per component | — |
| **Cache hit quality** | Sampled comparison of cached versus fresh responses | Required before semantic caching may be enabled ([14 §3.11]) |

#### 3.11.1 Hallucination is not directly measurable

> Stated plainly, because a metric named `hallucination_rate` would be trusted and would be wrong.

Detecting that a model asserted something false requires knowing what is true — which the platform cannot know for arbitrary domains ([ADR-0000 P1]). What it can measure:

| Proxy | What it actually tells you |
|---|---|
| Citation coverage | How much of the answer is traceable to retrieved content |
| Structured-output validation failures | How often output violated a declared schema |
| Capability hallucination | How often the planner invented a capability — **fully measurable**, because the set is closed |
| Tool argument rejection | How often the model produced invalid arguments |
| Eval-harness scores against golden sets | Quality on a curated, consumer-maintained set |

**The platform exposes these individually and never combines them into a "hallucination rate."** A composite would imply a measurement the platform is not making, and operators would set thresholds on a number that does not mean what its name says.

### 3.12 Explainability

> **Every run is explainable after completion**, and the Execution Graph ([ADR-0021]) already contains the answers. This section makes them a queryable surface.

| Question | Answered from |
|---|---|
| **Why was this model selected?** | `routing decision` node — strategy, requirements, candidates considered, why each was rejected, the winner ([14 §3.17]) |
| **Why was this capability chosen?** | `CapabilityDecision` node — requirement, candidates, scoping, ranking rationale, pinned version ([05 §3.3.2]) |
| **Why was this tool executed?** | `ToolSelection` node — capability binding, candidates, health/cost/latency at selection ([09 §3.6]) |
| **Why was a behavior activated?** | `BehaviorActivation` node — trigger that fired, conditions passed, influences applied, **and behaviors ignored with reasons** ([27 §3.10]) |
| **Why did fallback occur?** | `Fallback` node — the full ladder walked, error class at each step ([14 §3.8.1]) |
| **Why did planning fail?** | `Plan` node — which of the six validation checks rejected it, with the structured reason ([08 §3.9]) |
| **Why was approval required?** | `Approval` node — side-effect class, policy that required it, argument digest ([09 §3.9]) |

#### 3.12.1 Deterministic reasoning is separated from model-generated reasoning

Carried forward from [08 §3.12] and enforced here:

| Class | Nature | Presented as |
|---|---|---|
| **Deterministic rationale** | Which rule fired, which filter applied, which candidate ranked highest and by what score | **Verifiable fact.** Recomputable from recorded inputs |
| **Model-stated rationale** | What the model said it was doing | **A recorded claim.** Useful, not authoritative |

**They are never merged in a UI or an API response.** Presenting a model's stated reasoning alongside deterministic decisions without distinction would make the audit trail *confidently wrong* — an operator would take "the model chose X because Y" as an explanation of the system's behaviour, when the system's behaviour was determined by a ranking function the model never saw.

### 3.13 Production diagnostics

**Operational capabilities available in production**, authorization-scoped — not developer tools.

| Capability | What it does | Scoping |
|---|---|---|
| **Live execution inspection** | Attach to a running run's stream ([16 §3.4.2]) and watch it progress | Tenant + principal; content per §3.14 |
| **Timeline visualization** | Stage-by-stage timeline with durations, waits, and retries | Tenant-scoped |
| **Execution graph visualization** | The causal DAG — decisions, retries, fallbacks, delegations ([06 §3.7.1]) | Tenant-scoped |
| **Distributed trace visualization** | Standard trace view via the exporter backend | Backend's own controls, **plus** tenant scoping (§3.14) |
| **Execution replay** | Deterministic re-execution from the graph with recorded model outputs ([06 §3.14]) | Tenant-scoped; **no side effects** |
| **Event replay** | Re-deliver events to a named replay-safe consumer ([17 §3.10]) | Operator; audited |
| **Cost breakdown per run** | Every cost dimension for one run, including overhead class | Tenant-scoped |
| **Latency breakdown per stage** | §3.10's decomposition for one run | Tenant-scoped |

**These are product surfaces with SLOs, not scripts.** An operator diagnosing a production issue at 3am should not be running ad-hoc queries against a trace backend to answer "why did this run cost forty dollars" — that is a supported view, backed by the graph.

**Execution replay in production is safe because replay never re-executes side effects** ([06 §3.14], [07 §3.7]) — it reads recorded results. This is what makes it an operational capability rather than a staging-only one.

### 3.14 Telemetry privacy — three zones

> **Observability is a leakage surface.** Telemetry naturally crosses tenant boundaries — one trace backend, one metrics store — and treating it as neutral infrastructure is how tenant data escapes ([ADR-0033]).

```mermaid
flowchart TB
    subgraph z1["<b>Zone 1 — Operator</b>"]
        A1["Aggregate metrics · platform SLOs<br/>service health · capacity"]
        A2["<i>No tenant identity. No content.</i>"]
    end
    subgraph z2["<b>Zone 2 — Tenant-scoped</b>"]
        B1["Traces · logs · graph · events · cost<br/>for one tenant"]
        B2["<i>Tenant identity present.<br/>Metadata, not content.</i>"]
    end
    subgraph z3["<b>Zone 3 — Content</b>"]
        C1["Prompts · completions · tool arguments<br/>and results · memory content · retrieved chunks"]
        C2["<i>Off by default. Opt-in. Redacted at capture.<br/>Short retention. Separately authorized.</i>"]
    end

    z1 -.->|"drill down: authorized"| z2
    z2 -.->|"drill down: separately authorized + audited"| z3

    style z1 fill:#e6f4ea,stroke:#137333
    style z2 fill:#fff4e5,stroke:#e8710a
    style z3 fill:#fce8e6,stroke:#c5221f,stroke-width:2px
```

| | Zone 1 | Zone 2 | Zone 3 |
|---|---|---|---|
| Contains | Aggregates only | Tenant-identifying metadata | **Content** |
| Tenant identity | **Absent** | Present | Present |
| Access | Platform operators | Tenant principals; operators with authorization | **Separately authorized, always audited** |
| Retention | Long | Medium | **Short** ([ADR-0010]) |
| Redaction | N/A | Identifiers only, no content | **At capture, before storage** |
| Default | On | On | **Off** |
| Export | Any backend | Tenant-aware backends only | **Never exported to a shared backend** |

#### 3.14.1 What "redacted before export, preserving debuggability" means concretely

The hard requirement: strip content, keep enough to debug.

| Kept | Removed |
|---|---|
| Token counts, message counts, role sequence | Message text |
| Content **hashes** — so identical prompts are recognizable | The content itself |
| Schema names, field names, value **types** | Field values |
| Retrieved chunk **IDs**, scores, source IDs | Chunk text |
| Tool name, argument **shape**, result size | Argument and result values |
| Error class and code | Error messages that may embed content |
| PII **classification and count** | The PII |

**Content hashing is disproportionately useful.** "These 400 failing requests share a prompt hash" localizes a problem without exposing a single character of it — and it is what makes Zone 2 genuinely diagnostic rather than merely reassuring.

#### 3.14.2 Rules

| Rule | Rationale |
|---|---|
| Zone 3 is **off by default**, opt-in per tenant | [ADR-0010]. Prompt logs are the highest-value debugging artifact and the highest-severity breach surface simultaneously |
| Redaction happens **at capture**, never at query | Unredacted content must not exist at rest |
| Zone 3 access is **audited** (§3.8) | Auditing the auditors |
| Metrics carry **no tenant identity** (§3.6.2) | Cardinality *and* leakage, solved together |
| Trace backends receive **Zone 2 at most** | Shared trace backends are a cross-tenant surface |
| Tenant-scoped telemetry queries are **authorized like data** | Telemetry about a tenant is that tenant's data |
| Errors **never** carry content | Error messages are the most common accidental leak ([25 §4]) |

**Metrics carrying no tenant identity solves two problems with one decision** — the cardinality explosion in §3.6.2 and the leakage risk of a shared metrics backend. Per-tenant analytics come from the event stream and the cost ledger, both of which are already authorization-scoped stores.

### 3.15 SLIs, SLOs, and alerts

| SLI | SLO | Source |
|---|---|---|
| Platform overhead | p95 ≤ 100 ms, p99 ≤ 250 ms | `platform_overhead` |
| Time to first token | p95 ≤ provider + 150 ms | `time_to_first_token` |
| Retrieval latency | p95 ≤ 300 ms | `stage_duration{stage=knowledge_retrieval}` |
| Tool dispatch overhead | p95 ≤ 20 ms | `tool_duration` minus execution |
| Stream event delivery | p95 ≤ 50 ms | Stream telemetry |
| Configuration resolution | p95 ≤ 5 ms, hit rate ≥ 99% | Config cache metrics |
| Behavior resolution | p95 ≤ 15 ms | `stage_duration{stage=behavior_resolution}` |
| Run success rate | Per tenant, from events | Event aggregation |
| Cost overhead | ≤ 5% of provider spend | Cost ledger, overhead class |
| Availability | 99.9% control path | Health and error rate |

**Alerts are symptom-based, not cause-based.** "TTFT p95 breached" pages; "connection pool at 80%" does not. Cause-based alerting produces noise proportional to component count and trains people to ignore it.

| Alert | Severity |
|---|---|
| Cross-tenant leakage detected | **Page — highest.** No acceptable non-zero value |
| Audit gap detected | **Page** |
| Configuration hard-expiry for a tenant | **Page** — names the consumer ([01 §3.12.4]) |
| Retention job behind (compliance exposure) | **Page** |
| Workflow `CompensationFailed` | **Page** |
| Graph write failure | **Page** |
| SLO burn rate exceeding budget | Page or ticket by burn rate |
| Degradation rate elevated | Ticket |
| DLQ non-empty | Ticket |
| Plugin quarantined / capability demoted / behavior suppressed | Ticket |
| Cost anomaly per tenant | Ticket |
| Short-circuit rate > 10% ([ADR-0000 §14.14]) | **Design review**, not an operational alert |

### 3.16 Per-component compliance matrix

Every component in [01 §3.5] carries obligations. Grouped, with the specific requirement each must meet.

| Component group | Obligations |
|---|---|
| **Edge** (C1–C5, C3a) | Construct correlation; start the root span; enforce Zone 2 scoping on any telemetry query; never log raw claims |
| **Control** (C6–C12, C9a–c) | Emit `CapabilityDecision` and `PolicyDecision` nodes; audit every authorization decision including denials; **never log secrets**; report config staleness |
| **Execution** (C13–C24, C15a–c, C18a–c) | Stage spans and graph nodes via middleware; degradation events; budget consumption; **deterministic rationale recorded separately from model rationale** |
| **Data** (C25–C32) | Retrieval and memory quality signals; sampled recall; scope every query; never log content |
| **Model** (C33–C38) | `gen_ai.*` spans; token and cost attribution with estimate labelling; routing decisions **with rejected candidates**; queue vs processing latency split — **status (M3, increments 1–16):** ✅ token/cost attribution with estimate labelling; ✅ routing decisions with rejected candidates (`gateway.routed` log, increment 16); ✅ queue vs processing latency split (`gateway_queue_latency_ms` / `gateway_processing_latency_ms`, increment 16); ⬜ **`gen_ai.*` span naming is DELIBERATELY NOT applied yet.** The router's spans are `gateway.Complete`/`gateway.CompleteStream` — flat, with no parent — because [§3.5.1]'s `gen_ai.<operation>` is specified as a CHILD of `stage.*`, which is a span the orchestrator ([06]) creates per model-invocation turn. The orchestrator does not exist yet (M4/M5/M6, per the M3-increment-12 ruling that the router itself is not consumed by a live request path). Renaming the gateway's own spans to `gen_ai.*` now, with no `stage.*` parent and no `provider.request` sub-span, would look convention-compliant while missing the structure the convention exists for — worse than the honestly-named placeholder. Correct sequencing: apply the `gen_ai.*`/`provider.request` taxonomy when the orchestrator wires a live call into the router, not before |
| **Plugin** (C39–C40) | Plugin spans joined to the runtime trace; per-plugin health, latency, and error rates; **plugin telemetry is Zone 2 at most** |
| **Bus** (C41–C42) | Outbox backlog; consumer lag; DLQ depth; replay audit |
| **Observability** (C43–C45) | Enforce zones; audit Zone 3 access; validate metric label cardinality at registration |

**A component shipping without its obligations is not done** ([ADR-0000 P15]). [24] verifies this as a release gate, not as a review checklist item.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every signal **MUST** carry the applicable correlation identifiers | Pre-bound facilities from `ExecutionContext` | Contract test: no uncorrelated signal is constructible |
| I2 | A component **MUST NOT** construct its own logger, tracer, or meter | Facilities come from context; no global instances | Import lint; `gochecknoglobals` |
| I3 | No component **MAY** read or branch on telemetry | Observability ports are write-only | Interface shape; import lint |
| I4 | `tenant_id` **MUST NOT** be a metric label | Metric registration validates label sets | **Registration-time check, blocking** |
| I5 | No metric label **MAY** take unbounded or user-supplied values | Declared allowed values | Registration-time check |
| I6 | Audit records **MUST NOT** be sampled or dropped | Separate path from logs | Completeness test |
| I7 | Cost records **MUST NOT** be sampled | Separate ledger | Completeness test; invoice reconciliation |
| I8 | Zone 3 capture **MUST** be off by default | Default configuration | Configuration test |
| I9 | Redaction **MUST** occur at capture, never at query | Capture-path redaction | **Storage scan for unredacted content** |
| I10 | Zone 3 access **MUST** be audited | Access path emits an audit record | Audit-completeness test |
| I11 | Telemetry queries **MUST** be authorized and tenant-scoped | Query path enforces scope | **Cross-tenant telemetry access test** |
| I12 | Errors **MUST NOT** carry content or secrets | Error construction rules ([25 §4]) | Secret- and content-scanning on error paths |
| I13 | Sampling decisions **MUST** be per run and propagated | Decision at run start | Property test: no partially-sampled run |
| I14 | The Execution Graph **MUST NOT** be sampled | Graph writes are unconditional | Completeness test |
| I15 | Deterministic and model-stated rationale **MUST** be separately represented | Distinct fields ([08 §3.12]) | Schema validation; API-shape review |
| I16 | Waiting time **MUST** be excluded from active-latency SLOs | Decomposition separates them | SLO calculation test |
| I17 | No composite "hallucination rate" **MAY** be published | Metric catalogue excludes it | Catalogue review |
| I18 | OTel SDK types **MUST NOT** appear outside `adapter/telemetry/otel` | Import lint | CI, blocking |
| I19 | Every component in [01 §3.5] **MUST** meet its §3.16 obligations | Release gate | [24] verification |
| I20 | Estimated costs and token counts **MUST** be labelled as estimates | Usage carries a source field | Schema validation |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Telemetry backend unavailable | Export failure | **Degrade** — buffer bounded, then drop with a counter. **Never block the request path** | Observability only | Export-failure rate |
| Telemetry buffer full | Bound reached | Drop oldest non-audit signals; **audit and cost never dropped** | Observability fidelity | Drop counter |
| Audit write fails | Write error | **Fail the operation.** An unauditable action must not proceed | One operation | `audit.write_failed` — **pages** |
| Cost write fails | Write error | Retry; queue durably; **never silently drop** | Billing accuracy | Cost-ledger backlog |
| Cardinality explosion | Registration check, or backend pressure | New metric rejected at registration; runtime label validation drops the series | Metrics backend | Series-count alert |
| Unredacted content reaches storage | Storage scan | **Security incident.** Purge and investigate | **Confidentiality** | **Pages** |
| Cross-tenant telemetry access | Authorization check | Denied and audited | One query | **Security event** |
| Trace sampling loses the needed trace | Absence | Fall back to the graph — **complete for every run** | Convenience only | — |
| Graph write fails | Persistence error | **Run aborts** ([06 §5]) — a run whose record cannot be written is not complete | One run | **Pages** |
| Clock skew across pods | Timestamp anomaly | Spans use monotonic durations; wall-clock only for ordering hints | Trace readability | Skew metric |
| Quality metric degrades silently | Sampled evaluation | Detected only by sampling — **the reason §3.11's sampled signals exist** | Answer quality | Quality-trend alert |
| Alert fatigue from cause-based alerts | Operator behaviour | Symptom-based alerting policy (§3.15) | Incident response | Alert volume review |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: five signals, structural correlation, tenant-free metrics, three privacy zones, graph-backed explainability

**Gains:** one Run ID reconstructs everything; metric cost is independent of tenant count; per-tenant analytics come from authorization-scoped stores rather than a shared metrics backend; every "why" question is answerable from an unsampled record; content exposure is off by default and audited when on.

**Costs:** five signals to operate rather than three; per-tenant analytics require querying events or the ledger rather than a metrics dashboard; the graph is a real write on every run; content hashing adds capture-path work.

**Accepted risks:** quality signals (§3.11) are proxies, and a system that looks healthy on all of them can still be answering badly. The eval harness ([24 §6]) is the real check, and it depends on consumer-maintained golden sets ([12 Q2]) — a dependency outside our control.

### Rejected: `tenant_id` as a metric label

**What it offered:** per-tenant dashboards in the metrics backend directly — the obvious, familiar approach, and what most operators will expect.

**Why rejected:** §3.6.2's arithmetic. At 10,000 tenants it is millions of active series, which is expensive and slow, and it puts tenant-identifying data into a backend that is typically shared and weakly access-controlled. **The cardinality problem and the leakage problem have the same fix.**

**What would change our mind:** for a small, bounded set of high-value tenants, a tenant label on a handful of metrics is defensible. As a general pattern it is not.

### Rejected: folding audit and cost into logs

**What it offered:** three signals instead of five; one pipeline, one retention policy, one backend.

**Why rejected:** logs are sampled, level-filtered, and short-retention — all of which silently break audit completeness and billing accuracy. A retention change made for operational reasons would quietly destroy a compliance guarantee, and nobody would notice until it was needed.

**What would change our mind:** nothing. The requirements genuinely differ.

### Rejected: a composite hallucination metric

**What it offered:** a single number for answer quality — enormously appealing for dashboards, SLOs, and executive reporting.

**Why rejected:** it would imply a measurement the platform is not making (§3.11.1). Operators would set thresholds on it, and the number would not mean what its name says. Publishing several honest proxies is less satisfying and not misleading.

**What would change our mind:** a domain-specific ground-truth source could make it measurable *for that domain* — which is a consumer-side eval concern, not a platform metric.

### Rejected: making the Execution Graph sampled

**What it offered:** materially lower write cost per run — the graph is the heaviest observability write.

**Why rejected:** it would make explainability probabilistic. "Why did this run do that?" would be answerable only for sampled runs, and the runs people ask about are disproportionately the unusual ones. Traces are sampled precisely so the graph does not have to be.

**What would change our mind:** if graph write cost becomes material ([06 Q1]), the answer is tiering — full graph with short retention, reduced audit projection retained long — not sampling.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New exporter** | Adapter behind the observability ports | Deployment configuration; no platform change |
| **New metric** | Register with a declared label set | **Cardinality validated at registration**; no unbounded labels |
| **New span type** | Add to the taxonomy | Must carry the correlation set; follow OTel conventions |
| **New quality signal** | Add to §3.11 | Must state its honest limitation |
| **New diagnostic view** | Build over the graph | Tenant-scoped; Zone-aware |
| **New audit event class** | Add to §3.8 | Never sampled; long retention |
| **New privacy zone** | Extend §3.14 | **ADR required** |

**Deliberately not extensible:** the write-only observability boundary, tenant-free metrics, unsampled audit/cost/graph, capture-time redaction, and the deterministic/model rationale separation.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What base trace sampling rate, and is tenant-configurable sampling worth the complexity? | Too low loses diagnostic value; too high is expensive at scale | Platform | Measured in P2 |
| Q2 | Where do per-tenant analytics live — an OLAP store fed from events, or on-demand aggregation? On-demand is simpler; OLAP scales better | Determines whether per-tenant reporting is a feature or a query someone runs | Platform | Before P2; relates to [17 Q2] |
| ~~Q3~~ | ~~How is the diagnostic surface exposed?~~ | — | ✅ **Resolved in [20 §3.1]: a public `DiagnosticsService` in `airuntime.v1`, T1.** An operator console consumes the same API, so [04 §3.8]'s empty internal surface stays true |
| Q4 | What retention applies to Zone 3 when a tenant opts in? Short is safer; too short defeats the purpose | Balance between debuggability and breach exposure | Platform + [18] | [18], before P2 |
| Q5 | Should content hashes (§3.14.1) use a tenant-specific salt? Unsalted hashes allow cross-tenant correlation of identical prompts | An unsalted hash is a weak cross-tenant identifier | Platform + [18] | **[18], before P1** |
| Q6 | Is sampled recall evaluation (§3.11) affordable at production volume? It requires exact search per sample ([13 §3.14]) | Too expensive means the metric is not collected, and ANN degradation stays invisible | Platform | Measured in P2 |

**Q5 has a real, if narrow, privacy consequence** and is cheap to get right at the start: an unsalted content hash lets someone with Zone 2 access across tenants determine that two tenants sent identical prompts. Salting per tenant removes that at the cost of losing cross-tenant deduplication analysis, which is not a use case we need.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P13 (§3.4), P14 (§3.14), P15, P18 (§3.1), P21, §10.2 budgets, §14.14
- [ADR-0010] prompt logging · [ADR-0021] execution graph · [ADR-0033] telemetry privacy zones
- [01 §3.5] component catalogue (§3.16) · [06 §3.7] execution graph · [06 §3.9] middleware · [08 §3.12] rationale separation · [09 §3.15] tool telemetry · [11 §3.11] memory provenance · [12 §3.13] retrieval quality · [14 §3.17] gateway telemetry · [15 §3.10] provider telemetry · [16] streaming · [17] events as a signal source · [27 §3.10] behavior telemetry
- Forward: [18] redaction policy, Zone 3 retention, hash salting · [19] tenant-scoped telemetry access · [22] backend deployment · [24] obligation verification
- External: OpenTelemetry semantic conventions, including `gen_ai.*` · RED/USE methodologies · SLO burn-rate alerting

---

## Definition of done

**§3.16 assigns concrete obligations to every component in [01 §3.5]**, and §3.6.2's cardinality budget is computed rather than asserted.

Secondary bars:
1. §3.12 answers all seven "why" questions from the Execution Graph alone, without traces or logs.
2. §3.11.1 is explicit that hallucination is not directly measurable, and no metric implies otherwise.
3. §3.14's zones are specified so that a security reviewer can assess exposure per zone, and I9's storage scan can verify capture-time redaction.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Establishes structural correlation, five signals, OTel conventions with platform-owned ports, a computed cardinality budget with **tenant excluded as a metric label**, AI quality signals with honest limitations, graph-backed explainability, production diagnostics as product surfaces, and the three-zone telemetry privacy model ([ADR-0033]) | Pending |
