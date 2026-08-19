# 09 — Tool System

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W2
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [04](04-service-boundaries.md), [05](05-plugin-system.md)
> **Depended on by:** [06], [07], [08], [10], [12], [14], [18], [24], [27]
> **ADRs:** [ADR-0011] capability registry · [ADR-0019] capability/tool separation · [ADR-0020] human-in-the-loop protocol
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The Tool System is the platform's **universal execution abstraction**. Every side-effecting or information-producing act the runtime performs — a model call, a vector search, an HTTP request, a plugin action, a workflow node, a composed chain — is a **Tool** executed through one contract, one policy gate, one observability path, and one failure model.

It is deliberately independent of plugins, providers, and business domains. Plugins are one *source* of tools, not the definition of one.

**In scope:** the Capability/Tool distinction · the Tool Registry · the tool contract and execution characteristics · tool sources · resolution and late binding · tool chains · the policy gate · human-in-the-loop · execution semantics · result handling · streaming · caching · provider-format normalization · observability.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Capability descriptors, the Capability Registry, plugin lifecycle | [05] |
| How the planner produces capability-level intent | [08] |
| Durable execution mechanics behind suspended runs | [07] |
| Threat model and policy authoring | [18] |
| Model routing and provider adapters | [14], [15] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Capability ≠ Tool ([ADR-0000 P22]) | Two registries, two binding times, and disciplined vocabulary throughout |
| Capabilities resolved by requirement ([ADR-0000 P17]) | Tool resolution starts from a **pinned capability**, never from a name typed in core |
| Everything bounded ([ADR-0000 P6]) | Every tool declares timeout, retry, concurrency, and payload bounds; the engine enforces them |
| Fail closed on safety ([ADR-0000 P8]) | The policy gate denies on failure. Result enrichment degrades |
| No user authorization ([ADR-0013]) | Approval identity comes from the consumer; the runtime records it and never resolves it |
| Determinism where possible ([ADR-0000 P9]) | Tool dispatch, argument validation, and policy evaluation are deterministic and reproducible |
| Streaming-first ([ADR-0000 P5]) | Tools may stream results; the engine must not buffer by default |
| Out-of-process plugins ([ADR-0002]) | Plugin tools carry a network hop; built-in tools do not. The contract hides the difference |

---

## 3. Design

### 3.1 Capability and Tool

```mermaid
flowchart TB
    subgraph plan["Planning — reasoning about intent"]
        REQ["Requirement<br/><i>semantic intent, constraints</i>"]
        CR["<b>Capability Registry</b><br/><i>WHAT can be achieved</i>"]
        CB["CapabilityBinding<br/><i>pinned at planning time</i>"]
    end

    subgraph exec["Execution — reasoning about mechanism"]
        TR["<b>Tool Registry</b><br/><i>HOW it can be executed</i>"]
        TB["ToolBinding<br/><i>resolved at execution time</i>"]
        INV["Invocation"]
    end

    REQ --> CR --> CB
    CB -->|"capability is pinned;<br/>implementation is not"| TR
    TR --> TB --> INV

    TR -.->|"fallback to another<br/>implementation of the<br/>SAME capability —<br/>no replanning"| TB

    style CR fill:#fff4e5,stroke:#e8710a,stroke-width:3px
    style TR fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
```

| | Capability | Tool |
|---|---|---|
| Question | *What can be achieved* | *How it is achieved* |
| Nature | Declarative intent, semantically described | Concrete, strongly-typed, executable |
| Registry | Capability Registry ([05 §3.3]) | **Tool Registry** (§3.2) |
| Consumer | Planner | Execution engine |
| Cardinality | One | **Zero, one, or many** implementations |
| Bound | Planning time, pinned | **Execution time**, recorded |
| Example | *"Retrieve a record by identifier"* | The plugin RPC; a cached read; a direct SQL tool; a fallback HTTP tool |

**Why the separation earns its cost.** A plan that pins implementations is a plan whose meaning changes when deployment changes, and which cannot recover from an unhealthy implementation without replanning — an expensive, model-invoking operation. Separating them means:

- **Fallback without replanning.** A failing tool falls back to another implementation of the same capability (§3.6.2). The plan is still correct.
- **Plans survive deployment change.** The same plan executes tomorrow against a different implementation set, with the same meaning ([ADR-0000 P22] test).
- **Reasoning stays at the right altitude.** The planner is not choosing between an HTTP call and a cached read; that is not an intent-level decision.

**Zero implementations is a meaningful state.** A capability may be declared and currently unimplementable — a plugin quarantined, a provider unavailable. The planner sees the capability as unavailable at planning time; if it becomes unimplementable *after* planning, execution fails with a typed, actionable error rather than a mystery.

### 3.2 The Tool Registry

Separate from the Capability Registry in state, lifecycle, and query shape.

| Aspect | Capability Registry ([05 §3.3]) | Tool Registry |
|---|---|---|
| Indexed by | Semantics, kind, tags, scopes | Fulfilled capability, execution characteristics, health |
| Query | *"What can satisfy this intent?"* | *"Which implementation should run this now?"* |
| Query inputs | Requirement + `ExecutionContext` | CapabilityBinding + `ExecutionContext` + runtime conditions |
| Ranking signal | Semantic match | **Health, cost, latency, cache warmth, concurrency headroom** |
| Volatility | Changes on plugin lifecycle events | Changes continuously — health and load are inputs |
| Consumer | Planner ([08 §4]) | Tool Router ([01 C18]) |

**Why they are not one registry with two views:** their inputs differ in *kind*. Capability resolution is a function of intent and authorization — stable, cacheable, reproducible. Tool resolution is a function of live system state — health, load, cache warmth — which is deliberately *not* reproducible, and must not contaminate planning. Merging them would make planning depend on transient conditions, which breaks [ADR-0000 P9]'s reproducibility requirement for non-LLM decisions.

### 3.3 The tool contract

> **Every tool is strongly typed and fully self-declaring.** A tool that does not declare all of the below is not registrable.

| # | Declaration | Purpose | Enforced |
|---|---|---|---|
| 1 | `fulfils` | Capability requirements this tool implements | Registration rejected if the capability is unknown |
| 2 | `input_schema` | JSON Schema for arguments | Arguments validated before dispatch (§3.10.1) |
| 3 | `output_schema` | JSON Schema for results | Results validated on receipt; violation is a tool failure |
| 4 | `validation_rules` | Constraints beyond schema: cross-field, ranges, formats, mutual exclusion | Evaluated after schema, before policy |
| 5 | `idempotent` | Whether repeated invocation with identical arguments is safe | **Gates retry.** Non-idempotent tools are never auto-retried after dispatch (§3.10.3) |
| 6 | `side_effect_class` | `read` · `write` · `destructive` · `external_effect` | Gating, confirmation, cacheability, retryability |
| 7 | `cost_metadata` | Fixed cost, per-unit cost, cost dimension, currency or token basis | Budget pre-check; ranking; attribution |
| 8 | `timeout_policy` | Default, maximum, and whether the caller may extend | Enforced by the engine; never by the tool alone |
| 9 | `retry_policy` | Attempts, backoff, jitter, which error classes are retryable | Constrained by `idempotent` |
| 10 | `streaming` | `none` · `chunks` · `progress` · `both` | Determines the result channel (§3.12) |
| 11 | `execution_characteristics` | §3.4 | Scheduling, caching, parallelism, compensation |
| 12 | `requires_approval` | Whether human approval gates execution, and the approval policy | §3.9 |

**Schema declaration is not optional and not inferred.** A tool whose `output_schema` is `any` cannot have its results validated, cannot be safely composed into a chain, and cannot be cached. The registry rejects it.

### 3.4 Execution characteristics

Distinct from the contract because they describe *runtime behaviour* rather than *interface*, and because the execution engine reads them on every dispatch.

| Characteristic | Values | What the engine does with it |
|---|---|---|
| **Execution mode** | `sync` · `async` · `both` | `async`-only tools force the run onto the durable path ([04 §3.9]) |
| **Determinism** | `deterministic` · `non_deterministic` | Deterministic tools are replay-safe in workflows ([07 §5]) and eligible for caching |
| **Cacheability** | `never` · `by_args` · `by_args_and_window` + TTL | Enables result caching (§3.13). Only `read` + deterministic tools qualify |
| **Concurrency safety** | `parallel_safe` · `serialize_per_tenant` · `serialize_per_arg_key` · `exclusive` | Governs whether chain steps may run in parallel and how the engine locks |
| **Compensation** | Optional: a capability requirement whose tool undoes this one | Saga rollback ([07 §8]). **Required for `destructive` tools in durable workflows** |
| **Progress reporting** | Whether the tool emits progress events | Long-running tools that cannot report progress are capped at a shorter timeout |
| **Partial failure** | `atomic` · `partial_possible` | Whether a failed invocation may have had effects. Drives compensation and retry |
| **Warmup** | Whether first invocation is materially slower | Affects ranking and timeout on cold instances |

**`partial_failure: partial_possible` combined with `idempotent: false` is the most dangerous combination in the system** — a tool that may have half-executed and cannot be safely retried. The registry flags it at registration, requires a declared compensation, and the engine never auto-retries it. Failures escalate to the plan level for explicit handling ([08 §8]).

### 3.5 Tool sources — the universal abstraction

**A tool is not a plugin concept.** Plugins are one source among several, and the contract is identical across all of them.

| Source | Examples | Transport | Notes |
|---|---|---|---|
| **Plugin tools** | Domain actions, system-of-record reads and writes | gRPC, out-of-process ([ADR-0002]) | The largest population. Network hop |
| **Model tools** | Completion, extraction, classification, summarization, embedding | AI Gateway ([14]) | Non-deterministic; cost-heavy; streaming |
| **Retrieval tools** | Vector search, hybrid retrieval, rerank | Data plane ([12], [13]) | Deterministic given an index generation |
| **Memory tools** | Read, write, or search a memory tier | Data plane ([11]) | Scope-constrained |
| **Workflow tools** | Start a subworkflow, wait for a signal, sleep until | Durable executor ([07]) | Always `async` |
| **HTTP tools** | Generic outbound request against a declared contract | Built-in adapter | Egress-policy constrained; no arbitrary URLs |
| **Composed tools** | A registered ToolChain (§3.7) | Engine | Recursive; depth-bounded |

**The uniformity has a concrete payoff:** the policy gate, budget check, timeout enforcement, retry logic, observability, caching, and result normalization are written **once** and apply to a model call exactly as they apply to a plugin action. Without this, cost tracking for LLM calls and cost tracking for plugin calls become two systems that disagree.

**A rule that keeps it honest:** if the runtime performs an act that produces information or has an effect, and it is *not* a tool, that is a design defect. There is no second execution mechanism ([ADR-0000 P22]).

### 3.6 Resolution and late binding

#### 3.6.1 The resolution path

```mermaid
sequenceDiagram
    autonumber
    participant EX as Execution engine
    participant TR as Tool Registry
    participant PG as Policy Gate
    participant T as Tool

    EX->>TR: Resolve(CapabilityBinding, ExecutionContext)
    TR->>TR: 1 · candidates fulfilling the pinned capability
    TR->>TR: 2 · drop unhealthy / breaker-open
    TR->>TR: 3 · drop those exceeding remaining budget (cost_metadata)
    TR->>TR: 4 · drop those exceeding remaining deadline (latency)
    TR->>TR: 5 · rank: cache warmth → cost → latency → version
    TR-->>EX: ordered ToolBinding candidates

    EX->>EX: validate arguments (schema → rules)
    EX->>PG: evaluate(binding, args, ExecutionContext)
    PG-->>EX: allow / deny / require_approval

    alt allowed
        EX->>T: invoke (narrowed ctx, deadline, budget slice)
        T-->>EX: result (or stream)
        EX->>EX: validate against output_schema
    else denied
        EX-->>EX: typed denial; the model is told what failed and why
    end
```

**Argument validation precedes policy evaluation** — policy decisions frequently depend on argument values (an amount, a scope, a record class), so evaluating policy against unvalidated arguments would mean deciding on data that may be malformed.

#### 3.6.2 Fallback across implementations

The primary payoff of late binding:

```mermaid
flowchart LR
    CB["CapabilityBinding<br/><i>pinned, unchanged</i>"] --> T1["Tool A<br/><i>preferred</i>"]
    T1 -->|"fails: retryable,<br/>budget remains"| T2["Tool B<br/><i>same capability</i>"]
    T2 -->|"fails"| T3["Tool C"]
    T3 -->|"all exhausted"| ESC["Escalate to plan level<br/><i>replan or fail</i>"]

    style CB fill:#fff4e5,stroke:#e8710a
    style ESC fill:#fce8e6,stroke:#c5221f
```

**Fallback is permitted only when the semantics are equivalent** — the capability is the contract, and two tools fulfilling it must be substitutable. Three constraints keep this safe:

1. **Never fall back after a non-idempotent tool has been dispatched.** The first tool may have had an effect. Escalate instead.
2. **Never fall back across side-effect classes.** A `read` tool never falls back to a `write` tool.
3. **Every fallback emits an event** (`tool.fallback`) and is recorded on the invocation. Silent substitution would make debugging dishonest.

Fallback is bounded by the same budget and deadline as the original attempt — it is not a licence to keep trying ([ADR-0000 P6]).

### 3.7 Tool chains

> **The planner composes multiple tools into one execution plan.** One capability does not map to one tool, and one intent does not map to one capability.

A **ToolChain** is a DAG of steps with declared data flow. It appears in two forms:

| Form | Authored by | Registered? | Use |
|---|---|---|---|
| **Planned chain** | Planner, per run | No | The normal case — a plan *is* a chain of capability steps ([08 §2]) |
| **Composed tool** | Plugin author or platform | **Yes, as a Tool** | A reusable, named chain exposed as a single tool |

#### 3.7.1 Chain semantics

| Concern | Rule |
|---|---|
| **Data flow** | Explicit mapping from a producing step's output path to a consuming step's input path. No implicit context passing between steps |
| **Type checking** | Output schema of the producer must satisfy the input schema of the consumer, **checked at plan validation time** ([08 §5]) — not at runtime |
| **Parallelism** | Steps without a dependency edge run in parallel **only if** all are `parallel_safe` (§3.4) |
| **Partial failure** | A failed step halts dependents. Independent branches continue unless the chain declares `fail_fast` |
| **Compensation** | On failure, completed steps with declared compensation are compensated in reverse order ([07 §8]) |
| **Budget** | The chain receives a budget slice; each step narrows from the remainder ([ADR-0000 P18]) |
| **Depth** | Composed tools may nest, bounded by the same recursion limit as agent delegation |
| **Streaming** | Only the terminal step's output may stream to the caller. Intermediate streams are consumed internally |

**Type checking chains at validation time rather than runtime is a deliberate cost.** It requires full schemas on every tool (§3.3), and it rejects some plans that might have worked. In exchange, a structurally impossible plan fails in milliseconds during validation instead of after three expensive tool calls.

### 3.8 The policy gate

> **Every tool invocation passes through policy evaluation before execution.** No exceptions, no fast path, no trusted tools.

```mermaid
flowchart TD
    IN["Invocation:<br/>ToolBinding + validated args + ExecutionContext"] --> A["<b>1 · Authorization</b><br/>required scopes ⊆ granted scopes"]
    A -->|deny| D["<b>DENY</b><br/>typed, auditable,<br/>reason surfaced to the model"]
    A -->|pass| B["<b>2 · Tenant limits</b><br/>rate, concurrency, per-tool quota"]
    B -->|deny| D
    B -->|pass| C["<b>3 · Budget</b><br/>projected cost ≤ remaining"]
    C -->|deny| D
    C -->|pass| E["<b>4 · Safety</b><br/>argument inspection, injection<br/>heuristics, destructive gating"]
    E -->|deny| D
    E -->|pass| F["<b>5 · Compliance</b><br/>tenant policy capabilities,<br/>residency, PII rules"]
    F -->|deny| D
    F -->|require approval| H["<b>HUMAN-IN-THE-LOOP</b><br/>§3.9"]
    F -->|pass| ALLOW["<b>ALLOW</b>"]

    style D fill:#fce8e6,stroke:#c5221f
    style ALLOW fill:#e6f4ea,stroke:#137333
    style H fill:#fff4e5,stroke:#e8710a
```

| Stage | Source of truth | Failure behaviour |
|---|---|---|
| Authorization | Verified claims + capability `required_scopes` | **Deny.** Fail closed ([ADR-0000 P8]) |
| Tenant limits | `ConfigurationProvider`, `budgets` class | **Deny** — safety-class configuration fails closed ([01 §3.12.2]) |
| Budget | Run's budget ledger + `cost_metadata` | **Deny** with `budget_exhausted` |
| Safety | Platform rules + tenant `policy` class + plugin-contributed policy capabilities | **Deny** |
| Compliance | Tenant `policy` class; plugin `policy` capabilities ([05 §3.1 kind 7]) | **Deny** |

**Five properties this design holds to:**

1. **Ordering is by decisiveness and cost.** Authorization is cheapest and most decisive; compliance may require a plugin call. No point paying for a compliance check on a request that fails authorization.
2. **Evaluation is per invocation, not per plan.** Arguments matter — the same tool with different arguments may pass or fail. A plan-level check would be a check on hypotheticals.
3. **Denial is informative to the model, not to the attacker.** The model is told *that* an invocation was denied and its category, so it can adapt. It is never told the policy that produced the denial ([18 §3]).
4. **Every decision is audited** — allow and deny alike. A denial pattern is an attack indicator ([02 §3.5]).
5. **The gate is structural, not a decorator.** It lives inside the only dispatch path, so it cannot be omitted by wiring ([03 §3.8]).

### 3.9 Human-in-the-loop tools

> **Some tools require approval before execution. The runtime supports pause, approval, rejection, timeout, and resume** ([ADR-0020]).

#### 3.9.1 The protocol

```mermaid
stateDiagram-v2
    [*] --> PolicyEvaluated
    PolicyEvaluated --> AwaitingApproval: requires_approval
    PolicyEvaluated --> Executing: no approval needed

    AwaitingApproval --> Approved: approver decides,<br/>args digest matches
    AwaitingApproval --> Rejected: approver declines
    AwaitingApproval --> TimedOut: approval deadline
    AwaitingApproval --> Cancelled: run cancelled
    AwaitingApproval --> Invalidated: args or context<br/>changed since request

    Approved --> Executing
    Executing --> [*]
    Rejected --> [*]
    TimedOut --> [*]
    Cancelled --> [*]
    Invalidated --> [*]
```

| Aspect | Decision |
|---|---|
| **Where the run goes** | `Suspended` ([02 §3.4.1]). **A plan containing an approval-gated tool is compiled to a durable workflow** ([07]) — a human may take days, and the run must survive |
| **Approval request** | Emitted as an event and exposed via `RunService`. Carries: capability, tool, **argument digest**, human-readable summary, side-effect class, cost estimate, deadline |
| **Who approves** | The **consuming application** decides. It presents the request to whoever it deems appropriate and asserts the approver's identity back ([ADR-0013]) |
| **Binding** | An approval is bound to `(run, step, tool@version, SHA-256 of canonicalized arguments)`. **Arguments cannot change after approval** |
| **Timeout** | Declared per tool; default 24 h. On expiry: **deny** ([ADR-0000 P8]) |
| **Rejection** | Terminal for that step. The plan may replan around it or fail ([08 §8]) |
| **Invalidation** | If context materially changes — grants revoked, budget exhausted, tool retired — a pending approval is invalidated rather than honoured |
| **Audit** | Approver identity, decision, timestamp, argument digest, and the full request are audit records ([23 §8]) |

**The argument digest is the security-critical detail.** Without it, an approval for "transfer 100" could be replayed against "transfer 100000". The digest binds the decision to exactly what was shown, and any argument change invalidates it. This is the one part of the HITL protocol where an implementation shortcut produces a real vulnerability.

#### 3.9.2 What the runtime does not do

- **It does not decide who may approve.** It has no user model ([ADR-0013]). The consumer asserts the approver.
- **It does not notify humans.** Notification is the consumer's job; the runtime emits an event.
- **It does not implement approval hierarchies, delegation, or escalation chains.** Those are business rules ([ADR-0000 NG7]). The runtime accepts one asserted decision per request.

### 3.10 Execution semantics

#### 3.10.1 Argument validation

Three stages, in order, all before policy:

1. **Schema** — structural conformance to `input_schema`.
2. **Coercion** — a bounded, documented set: string↔number where unambiguous, ISO-8601 to timestamp, single value to single-element array where the schema permits. **Never lossy, never guessing.** Coercions are recorded on the invocation.
3. **Validation rules** — cross-field constraints, ranges, formats.

**Rejection is informative and structured.** The model is told which field failed and why, in terms it can act on, because argument errors are usually recoverable by retry with corrected arguments — the most common and most fixable tool failure.

#### 3.10.2 Timeouts

| Layer | Bound |
|---|---|
| Tool-declared default | From `timeout_policy` |
| Engine ceiling | Never exceeds the remaining `ExecutionContext` deadline |
| Effective | `min(declared, remaining deadline, policy maximum)` |

A tool cannot extend its own deadline. Long-running work declares `async` and moves to the durable path (§3.4).

#### 3.10.3 Retries

Constrained by declarations, never by optimism:

| Condition | Retry? |
|---|---|
| `idempotent: true`, retryable error class | **Yes**, per `retry_policy` |
| `idempotent: false`, failure **before** dispatch (validation, policy, connection refused) | **Yes** — no effect occurred |
| `idempotent: false`, failure **after** dispatch (timeout, connection reset mid-call) | **Never.** Escalate — the effect is unknown |
| `partial_failure: partial_possible` | **Never** auto-retry. Compensate or escalate |
| Budget or deadline exhausted | No. Terminate cleanly |

**The "unknown effect" case is the one that matters.** A timeout on a non-idempotent write is the classic distributed-systems trap; the honest answer is to stop and surface it, not to retry and hope.

#### 3.10.4 Concurrency

Governed by `concurrency_safety` (§3.4). `serialize_per_arg_key` acquires a lock keyed by tenant plus a declared subset of arguments, which lets two invocations of the same tool proceed in parallel when they touch different entities — a common and worthwhile case. Locks are leased and bounded; a lock that cannot be acquired within the deadline fails the invocation rather than queuing indefinitely.

### 3.11 Result handling

| Concern | Rule |
|---|---|
| **Validation** | Results are validated against `output_schema`. A violation is a **tool failure**, not a warning — an unvalidated result would propagate into a chain or a prompt |
| **Normalization** | Results are normalized into a common envelope: payload, provenance, timing, cost, truncation flag, warnings |
| **Size limits** | Bounded (default 4 MiB). Larger results are stored in object storage and passed by reference |
| **Truncation** | If a result exceeds the prompt budget, it is truncated with an **explicit marker** and the full result remains retrievable by reference. The model is told it was truncated |
| **Provenance** | Every result carries which tool, which version, when, at what cost — feeding citations ([12 §10]) and audit |
| **Structured vs textual** | Structured results are preferred and passed as structured data to the model where the provider supports it ([15 §9]). Text-only rendering is a fallback, not the default |
| **Errors to the model** | A failed tool yields a structured error the model can reason about: category, whether retry may help, and what to change. **Never a stack trace, never internal detail** ([18 §3]) |

### 3.12 Streaming tools

Tools declaring `streaming: chunks` or `progress` produce results incrementally ([ADR-0000 P5]).

| Mode | Semantics | Consumer |
|---|---|---|
| `none` | One result at completion | Buffered by the engine |
| `chunks` | Result arrives in ordered fragments | May forward to the client stream ([16 §2]) |
| `progress` | Non-result progress events only; one final result | Progress surfaced as stream events; not part of the result |
| `both` | Progress plus chunked result | Both |

**Only the terminal step of a chain may stream to the client.** Intermediate streams are consumed internally, because a chain's intermediate output is not an answer. Backpressure follows the stream model ([16 §5]); a slow consumer slows the producer and never causes unbounded buffering.

### 3.13 Caching

Eligible only when **all** hold: `side_effect_class: read`, `determinism: deterministic`, `cacheability ≠ never`.

| Aspect | Rule |
|---|---|
| Key | `tenant : tool@version : canonical-args-hash : index-generation` — tenant-composed ([ADR-0000 P14]) |
| Scope | Never crosses tenants. Never crosses principals when the tool's result depends on scope |
| TTL | Declared per tool; capped by policy |
| Invalidation | `by_args_and_window` respects a freshness window; `ExternalRef.digest` changes invalidate dependent entries ([02 §3.9.2]) |
| Bypass | Any invocation may request a bypass; policy may forbid caching entirely for a tenant |
| Observability | Hits and misses are counted per tool; a cached invocation is **still recorded** as an invocation, marked `cached` |

**A cached result is still an invocation record.** Omitting it would make cost and behaviour analysis lie about what the run actually did.

### 3.14 Provider function-calling normalization

Model tools and tool-calling models create a normalization problem: six providers express tool definitions and tool calls differently ([15 §9]).

| Concern | Approach |
|---|---|
| Tool definition | Platform schema → provider format at the adapter boundary ([03 §3.9]) |
| Schema dialect differences | Normalized to the intersection the platform guarantees; unsupported constructs are rejected **at registration**, not at call time |
| Parallel tool calls | Normalized to a list; providers without native support are driven sequentially |
| Tool-call IDs | Platform-generated; provider IDs mapped, never surfaced |
| Result format | Normalized envelope → provider-specific result message |
| Streaming tool calls | Normalized to the platform's stream events ([16 §2]) |

**Rejecting unsupported schema constructs at registration is the important choice.** Discovering at call time that a tool's schema cannot be expressed to the selected provider would make tool availability depend on model routing — a coupling that would surface as baffling intermittent failures.

### 3.15 Observability

Every invocation produces a structured record ([ADR-0000 P15], [23]).

| Captured | Always | Notes |
|---|---|---|
| Capability + version, tool + version | Yes | Both, always — the binding chain must be reconstructable |
| Trace and span IDs, parent invocation | Yes | Chains and nested composed tools form a span tree |
| Timing: queued, dispatched, first byte, completed | Yes | Queue time separated from execution time — usually the first question in a latency investigation |
| Outcome, error class, retry count, fallback chain | Yes | Including which implementations were tried and why each failed |
| Cost: projected and actual | Yes | Attributed to tenant, product, feature, request ([14 §6]) |
| Policy decisions | Yes | Each stage's outcome; denial reason |
| Approval record | When applicable | Approver, decision, argument digest |
| Cache outcome | Yes | Hit, miss, bypass |
| **Arguments and results** | **Subject to policy** | Off by default; opt-in per tenant; redacted at capture; short retention — same posture as prompt logging ([ADR-0010], [23 §5]) |

**Arguments and results are the highest-value debugging artifact and the highest-severity data-breach surface simultaneously**, so they follow the prompt-logging posture rather than ordinary logging: fail safe by default, opt in explicitly.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | The planner **MUST NOT** select a tool; the execution engine **MUST NOT** decide intent | Planner has no Tool Registry access; engine takes a pinned capability | Import boundary ([03 §9.1]); contract test |
| I2 | Every tool **MUST** declare all twelve contract elements (§3.3) | Registration validation | Registry admission test |
| I3 | Every tool invocation **MUST** pass the policy gate | The gate is inside the only dispatch path | Contract test: no dispatch path bypasses it |
| I4 | Arguments **MUST** be validated before policy evaluation | Fixed pipeline order | Ordering test |
| I5 | Results **MUST** be validated against `output_schema`; a violation **MUST** fail the invocation | Engine validates on receipt | Contract test |
| I6 | A non-idempotent tool **MUST NOT** be auto-retried after dispatch | Retry policy consults `idempotent` and dispatch state | Property test over the failure matrix |
| I7 | Fallback **MUST NOT** occur after a non-idempotent dispatch, or across side-effect classes | Fallback guard | Contract test |
| I8 | Every fallback **MUST** emit an event and be recorded | Fallback path emits before proceeding | Test asserting the record |
| I9 | An approval **MUST** be bound to the argument digest and **MUST** be invalidated if arguments change | Approval stores and re-checks the digest | **Security test: replay an approval against altered arguments** |
| I10 | An expired approval **MUST** deny | Timeout handler | Contract test |
| I11 | A plan containing an approval-gated tool **MUST** compile to a durable workflow | Plan compiler checks `requires_approval` | Compilation test |
| I12 | A `destructive` tool in a durable workflow **MUST** declare compensation | Registration validation | Admission test |
| I13 | Chain step types **MUST** be checked at plan validation, not at runtime | Validator performs schema compatibility checks | Validation test with an incompatible chain |
| I14 | Cache keys **MUST** be tenant-composed; results **MUST NOT** cross tenants | Key composition | Cross-tenant leakage suite ([24 §8]) |
| I15 | A cached invocation **MUST** still be recorded | Recording precedes cache short-circuit | Observability completeness test |
| I16 | Tool schemas unrepresentable in a target provider **MUST** be rejected at registration | Registration validates against the normalized dialect | Admission test per provider |
| I17 | Arguments and results **MUST NOT** be logged unless the tenant opted in | Capture gated by configuration | Log-scanning test in integration runs |
| I18 | Every invocation **MUST** record both capability and tool identity and version | Required fields on the invocation record | `VersionSet` completeness check |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| No tool fulfils a pinned capability | Resolution returns empty | Typed error naming the capability; plan may replan or fail | One step | `tool.no_implementation` |
| All implementations unhealthy | All candidates breaker-open | Same as above; **the planner is not asked to fix an infrastructure problem** | One step | Breaker-open count per capability |
| Argument validation fails | Schema or rules | Structured, field-level error to the model; usually recoverable by retry | One invocation | `tool.invalid_arguments` rate |
| Policy denies | Gate | Typed denial; category surfaced to the model, policy never revealed | One invocation | `tool.denied` — **a denial pattern is a security signal** |
| Tool times out (idempotent) | Deadline | Retry per policy, then fall back, then escalate | One step | Timeout rate per tool |
| Tool times out (non-idempotent) | Deadline | **Stop.** Escalate with unknown-effect status; compensate if declared | One step, possibly with a side effect | `tool.unknown_effect` — **pages** |
| Output schema violation | Result validation | Invocation fails; counted toward the tool's breaker | One invocation | `tool.invalid_output` |
| Result exceeds size limit | Size check | Stored by reference; truncated view with explicit marker | Quality of one step | Truncation rate |
| Approval times out | Deadline | **Deny**; step fails; plan replans or fails | One run | Approval timeout rate |
| Approval replay against altered arguments | Digest mismatch | **Reject**; security event | One invocation | **Pages** |
| Chain step type mismatch | Plan validation | Plan rejected before execution — no tool called | One plan | `plan.invalid_chain` |
| Deadlock on `exclusive` concurrency | Lock acquisition deadline | Invocation fails rather than queuing indefinitely | One invocation | Lock contention per tool |
| Cache serves a stale result | `ExternalRef.digest` change | Invalidated on next resolution; window bounded by TTL | Quality | Stale-hit estimate |
| Provider cannot express a tool schema | Registration | Rejected at registration, never at call time | None | `tool.schema_unsupported` |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: separate Capability and Tool registries, late tool binding, universal tool abstraction

**Gains:** fallback across implementations without replanning; plans that survive deployment change; one policy gate, one budget path, one observability path for every kind of execution; strong typing enabling validation-time chain checking.

**Costs:** two registries and two resolution paths; a conceptual burden that will be conflated in conversation for the life of the project; full schemas required on every tool, which is real authoring work; execution-time resolution adds a step to the dispatch path.

**Accepted risks:** the vocabulary distinction is enforced by anti-definitions and review, not by a compiler. It will erode in casual usage, and documents will need correcting. That is the weakest part of this design, and it is the price of a separation whose benefits are structural.

### Rejected: one registry, tools as capabilities

**What it offered:** exactly what [05 §3.1] originally had — one abstraction, one lifecycle, one resolution path. Simpler to explain, simpler to build, and no vocabulary confusion.

**Why rejected:** it forces the planner to select implementations, which means a plan encodes deployment state. A failing tool then requires replanning — an expensive model call — rather than a fallback. And plans become non-reproducible across deployments, because the same intent binds to whatever was installed that day.

**What would change our mind:** if in practice capabilities almost always have exactly one implementation, the separation is ceremony without benefit. **This is genuinely possible** and worth measuring: if after P3 the mean implementations-per-capability is ~1.0, the two registries should collapse into one with a view.

### Rejected: tools as a plugin-only concept

**What it offered:** a narrower, simpler system. Model calls, retrieval, and memory access stay internal APIs rather than being dressed as tools.

**Why rejected:** every cross-cutting concern would then need two implementations — budget checking for tools and for model calls, cost tracking for both, observability for both, policy for both. They would drift, and the drift would surface as "why does the cost dashboard disagree with the bill."

**What would change our mind:** if the tool abstraction proves a poor fit for model calls specifically — where streaming, token accounting, and provider routing are unusually rich — a specialized path behind the same contract would be a reasonable compromise.

### Rejected: approval as a plugin responsibility

**What it offered:** the runtime stays out of human workflow entirely, consistent with [ADR-0013]'s posture on users. Plugins implement whatever approval process their domain needs.

**Why rejected:** approval must **suspend the run**, which only the runtime can do — a plugin blocking on a human would hold an invocation open for days, consuming a connection and a deadline. And the argument digest binding (§3.9.1) is a security property that must be enforced uniformly, not re-implemented per plugin with varying rigour.

**What would change our mind:** nothing about suspension or digest binding. *Who* may approve and *how they are notified* remain firmly the consumer's, which is the correct half of this alternative and is already the design.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New tool** | Register in the Tool Registry, declaring a fulfilled capability | Full contract required (§3.3) |
| **New tool source** | New adapter implementing the invocation port | Must present the identical contract; no privileged path |
| **New composed tool** | Register a ToolChain as a Tool | Depth-bounded; steps type-checked at registration |
| **New policy stage** | Add to the gate pipeline | ADR required. Must be deny-capable and bounded in latency |
| **New execution characteristic** | Extend §3.4 | ADR required. Must have a defined engine behaviour, not merely be advisory |
| **New streaming mode** | Extend §3.12 | Must map onto the stream event model ([16 §2]) |
| **Plugin-contributed policy** | `policy` capability kind ([05 §3.1]) | Evaluated within the compliance stage; bounded latency |

**Deliberately not extensible:** the policy gate's mandatory position, argument-then-policy ordering, the retry matrix, approval digest binding, and the rule that every execution is a tool. These are the safety properties.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What is the real mean implementations-per-capability? If it is ~1.0, the two-registry separation is ceremony | Determines whether [ADR-0019] holds or should be collapsed. **The most consequential question in this document** | Platform + consumers | Measure through P3 |
| Q2 | Should the planner see *any* execution characteristics — cost and latency hints — or is that leaking execution into planning? It must budget, which requires cost knowledge | Too much leaks execution concerns into plans; too little makes budgeting guesswork | Platform | [08 §4] |
| Q3 | Is a 24-hour default approval timeout right? Business processes routinely exceed it | Too short abandons legitimate work; too long holds workflow state and budget indefinitely | Platform + TNT AI CRM | [ADR-0020], validated in P2 |
| Q4 | Should composed tools be first-class registered artifacts at P1, or deferred until planned chains prove insufficient? | Building them early risks an unused abstraction; late risks retrofitting into the registry | Platform | Settle before P2 |
| Q5 | Does the normalized schema dialect (§3.14) restrict tools enough to matter in practice? The intersection of six providers may be small | An over-narrow dialect makes rich tools unregistrable | Platform | [15 §9], before P1 |
| Q6 | Should `serialize_per_arg_key` locks be advisory or enforced, given a non-cooperating tool can bypass them anyway? | Enforced adds latency for a guarantee that is not airtight | Platform | [07 §6] |

**Q1 is the question that decides whether this document's central structure was right.** It is answerable only with real plugins across real domains, and it should be measured rather than argued.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P5 (§3.12), P6 (§3.4), P8 (§3.8), P9 (§3.2), P14 (§3.13), P15 (§3.15), P17 (§3.6), P22 (§3.1)
- [ADR-0011] registry · [ADR-0013] authorization · [ADR-0019] capability/tool separation · [ADR-0020] human-in-the-loop
- [02 §3.2.2] Execution vocabulary · [02 §3.4.1] Run states · [05 §3.3] Capability Registry · [05 §3.9] resource governance
- Forward: [06 §2] pipeline placement · [07 §8] compensation · [08 §5] plan validation · [14 §6] cost · [16 §2] stream events · [18 §3] policy · [23 §8] audit
- External: OpenAI/Anthropic/Gemini function-calling formats · saga pattern · JSON Schema

---

## Definition of done

**A tool defined per §3.3 is invocable identically across all six providers, and every difference is enumerated in §3.14.**

Secondary bars:
1. The policy gate (§3.8) is specified precisely enough that no dispatch path can bypass it, and each stage's failure behaviour is unambiguous.
2. §3.10.3's retry matrix covers every combination of idempotency, dispatch state, and partial-failure possibility with no undefined cell.
3. §3.9's approval protocol is implementable with the digest binding as a genuine security control, not a convention.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Establishes the Capability/Tool separation ([ADR-0019]), the Tool Registry, the universal tool abstraction, the policy gate, and the human-in-the-loop protocol ([ADR-0020]) | Pending |
