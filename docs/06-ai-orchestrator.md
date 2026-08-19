# 06 — AI Orchestrator

> **Status:** Draft — awaiting approval
> **Version:** 1.3
> **Wave:** W3
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [02](02-domain-model.md), [03](03-hexagonal-architecture.md), [05](05-plugin-system.md), [09](09-tool-system.md)
> **Depended on by:** [07], [08], [10], [11], [12], [14], [16], [23], [27]
> **ADRs:** [ADR-0009] pipeline extensibility · [ADR-0012] ExecutionContext · [ADR-0019] capability/tool separation · [ADR-0021] execution graph
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The AI Orchestrator is the platform's **universal execution engine**. Every run — a chat turn, a durable workflow, an agent activation, a batch item, an event reaction — executes through the same stage pipeline, records the same Execution Graph, and emits the same telemetry.

This document defines the engine. Every other execution-layer document ([07], [08], [10], [11], [12], [14], [27]) integrates with it by contributing or extending **stages**, never by modifying the core.

**In scope:** what the orchestrator is and refuses to be · the closed core · the stage contract · the reference pipeline and its tool-calling loop · the stage catalogue · composition and ordering constraints · the Execution Graph · execution modes · middleware · planning/execution separation · failure and degradation · replay.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| How plans are produced | [08] |
| Durable execution mechanics | [07] |
| Agent reasoning loops and delegation | [10] |
| Behavior trigger evaluation and composition | [27] |
| Memory tiers, retrieval strategies, model routing | [11], [12], [14] |
| Stream transport and resumption | [16] |

> **Naming.** The **AI Orchestrator** is one subsystem of the **AI Runtime Platform**, not the platform itself ([ADR-0000 §0.1]).

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Determinism where possible ([ADR-0000 P9]) | Everything except the model call is deterministic and reproducible. This is what makes the Execution Graph replayable |
| Capability ≠ Tool ([ADR-0000 P22]) | Capability Resolution and Tool Execution are **separate stages** with different binding times |
| Mandatory `ExecutionContext` ([ADR-0000 P18]) | Every stage receives it; narrowing happens at stage entry |
| Streaming-first ([ADR-0000 P5]) | Stages emit into a stream as they progress; buffering is opt-in per stage |
| Everything bounded ([ADR-0000 P6]) | Stage count, loop iterations, budget, deadline, graph size — all bounded |
| Fail closed on safety, open on enrichment ([ADR-0000 P8]) | Each stage declares its class; the engine applies the matching failure policy |
| Provider agnosticism ([ADR-0000 P2]) | The orchestrator imports no provider. All model access is via the AI Gateway port |
| No tenant configuration ([ADR-0000 P19]) | Pipeline composition arrives from `ConfigurationProvider`, `composition` class |
| Platform overhead p95 ≤ 100 ms ([ADR-0000 §10.2]) | Every stage has a latency budget summing within it (§3.5) |

---

## 3. Design

### 3.1 A deterministic execution engine, not an autonomous agent

> **The orchestrator executes a pipeline. It does not decide what to do.**

This is the document's foundational claim, and it is worth stating sharply because "AI orchestrator" invites the opposite reading.

| The orchestrator is | The orchestrator is **not** |
|---|---|
| A deterministic state machine over a defined sequence of stages | An agent, a decision-maker, or a reasoner |
| The thing that *runs* a plan | The thing that *makes* a plan — that is [08] |
| The thing that *dispatches* tools | The thing that *chooses* whether a tool should be used — that is the model and the planner |
| Fully observable at every transition | A black box whose behaviour must be inferred from outputs |
| Reproducible given the same inputs and recorded model outputs | Non-deterministic |

**Where the non-determinism lives, precisely:** in the model call, and nowhere else. Stage sequencing, capability resolution, argument validation, policy evaluation, tool dispatch, budget arithmetic, and graph recording are all deterministic functions of their inputs. Given a recorded set of model outputs, a run replays exactly ([ADR-0000 P9], §3.14).

**Agency is a mode, not a property of the engine.** When an agent reasons and delegates ([10]), it does so *inside* stages the engine runs deterministically. The engine does not become agentic; it runs an agent. This distinction is what lets the same engine serve a batch job and a multi-agent conversation without behaving differently.

### 3.2 The core is small and closed

> **New capabilities integrate by adding or extending stages, never by changing the orchestration core.**

The core is **five components**. Everything else in the execution path is a stage.

```mermaid
flowchart TB
    subgraph core["Orchestration core — closed for modification"]
        direction TB
        RUNNER["<b>1 · Stage Runner</b><br/><i>executes the composed sequence,<br/>enforces contracts and bounds</i>"]
        MW["<b>2 · Middleware Chain</b><br/><i>applies cross-cutting concerns<br/>uniformly to every stage</i>"]
        CTX["<b>3 · Context Manager</b><br/><i>derives and narrows ExecutionContext<br/>at every stage boundary</i>"]
        GRAPH["<b>4 · Graph Recorder</b><br/><i>appends immutable nodes;<br/>the run's complete record</i>"]
        COMP["<b>5 · Composition Resolver</b><br/><i>resolves and validates the<br/>pipeline for this run</i>"]
    end

    subgraph stages["Stages — open for extension"]
        S1["Built-in stages"]
        S2["Plugin-contributed stages"]
        S3["Replaced stages"]
    end

    core --> stages
    stages -.->|"contribute only<br/>through the stage contract"| core

    style core fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
    style stages fill:#e6f4ea,stroke:#137333,stroke-dasharray: 6 3
```

**The closure test:** adding memory tiers, a new retrieval strategy, a new agent topology, a new behavior influence, or a new workflow node type must require **zero changes** to these five components. If one does, either the stage contract is inadequate — fix the contract — or the feature belongs elsewhere.

This is the mechanism behind principle 10, and it is checkable: [24] tracks core-component churn per release. **Sustained churn in the five core files is the signal that the stage abstraction is failing.**

### 3.3 The stage contract

Every stage has a single responsibility, typed I/O, independent observability, and a replaceable implementation.

| Element | Requirement |
|---|---|
| **Identity** | Stable stage ID and version. Recorded in the Execution Graph |
| **Input type** | A typed view over run state. A stage declares what it reads; the engine provides only that |
| **Output type** | A typed contribution. A stage returns a **delta**, never a mutated whole (§3.3.1) |
| **Responsibility** | One sentence. A stage needing "and" in its description is two stages |
| **Class** | `safety` or `enrichment` — determines failure policy ([ADR-0000 P8]) |
| **Ordering constraints** | Declared `after` / `before` / `requires` relations (§3.6.2) |
| **Latency budget** | Declared; enforced by the engine |
| **Idempotency** | Whether re-running the stage on the same input is safe. Governs retry and replay |
| **Streaming** | Whether it emits stream events as it progresses |
| **Failure policy** | `abort` · `skip` · `degrade` · `retry` — constrained by class |
| **Telemetry** | Emitted by middleware, not by the stage (§3.9) |

#### 3.3.1 Stages return deltas, not mutations

A stage receives a read-only view and returns a typed delta the engine applies. It never mutates shared state.

**Three properties this buys:** every state change is attributable to a specific stage, which makes the Execution Graph honest; stages are pure enough to unit-test without an engine; and concurrent stages cannot race, because the engine applies deltas in a defined order.

**Run state is transient and derived, not a second persistence model.** The engine maintains the folded run state **in process**, and persists only *decisions* as graph nodes — never every intermediate delta. Working memory ([11 §3.2.1]) is therefore a **projection of the graph held in memory for the life of the run**, reconstructible by replaying the run's nodes, and requiring no additional store.

**This is deliberate restraint, not a deferred decision** ([ARCHITECTURE-REVIEW F3]). Introducing a second persistence model for hot scratch state would create exactly the competing-source-of-truth problem the graph exists to prevent. **The graph's write volume is instrumented** (`graph_nodes_per_run`, `graph_write_duration` — [23 §3.6.1]), and a separate store is introduced **only if measurement shows it is warranted** ([06 Q1]).

**Conflict resolution is explicit.** When two stages contribute to the same field, the engine applies a declared rule — last-writer, merge, or reject-as-conflict. An undeclared collision is a **composition validation error**, caught when the pipeline is resolved rather than at runtime.

### 3.4 The reference pipeline

Sixteen stages. This is the **default composition**, not a fixed structure — but it is the one the platform is designed around and the one every consumer gets unless they change it.

```mermaid
flowchart TB
    IN["Turn input"] --> S1["<b>1</b> Request Normalization"]
    S1 --> S2["<b>2</b> Context Loading"]
    S2 --> S3["<b>3</b> Behavior Resolution"]
    S3 --> S4["<b>4</b> Planning"]
    S4 --> S5["<b>5</b> Capability Resolution"]
    S5 --> S6["<b>6</b> Tool Planning"]

    S6 --> S7["<b>7</b> Knowledge Retrieval"]
    S7 --> S8["<b>8</b> Memory Operations"]
    S8 --> S9["<b>9</b> Prompt Construction"]
    S9 --> S10["<b>10</b> Provider Routing"]
    S10 --> S11["<b>11</b> LLM Execution"]
    S11 --> S12["<b>12</b> Response Validation"]

    S12 --> D{"tool calls<br/>requested?"}
    D -->|yes| S13["<b>13</b> Tool Execution"]
    S13 --> LOOP{"iteration<br/>budget left?"}
    LOOP -->|yes| S9
    LOOP -->|no| S14
    D -->|no| S14["<b>14</b> Post-processing"]

    S14 --> S15["<b>15</b> Response Finalization"]
    S15 --> S16["<b>16</b> Persistence"]
    S16 --> OUT["Outcome"]

    subgraph loop["The tool-calling loop — bounded"]
        S9
        S10
        S11
        S12
        S13
    end

    style loop fill:#fff4e5,stroke:#e8710a,stroke-width:2px
    style S4 fill:#e8f0fe,stroke:#1a73e8
    style S13 fill:#e8f0fe,stroke:#1a73e8
```

#### 3.4.0 Streaming is not a stage

**Stream emission is continuous and begins at stage 1.** `run.started` is emitted before planning; `plan.ready` at stage 4; `tool.completed` at stage 13. Emission is therefore a **cross-cutting concern implemented as middleware** (§3.9), exactly like tracing and metrics — not a discrete late stage.

A stage never emits a stream event. The **Graph Recorder** appends a node; **StreamMiddleware** projects eligible nodes onto the stream ([16 §3.1.2]). This is what keeps the stream and the record incapable of disagreeing, and it is why stage 15 is *finalization* — aggregating and terminating a stream that has been flowing since the run began.

**Content transforms apply at the emission gate, not as a batch step.** Post-processing (stage 14) configures the transform set; the transforms themselves run on content deltas as they pass through the emission gate ([16 §3.9.2]), which is what makes pattern-class redaction cost nothing in the common case.

#### 3.4.1 The loop is the important part

A linear list of sixteen stages hides the most consequential control-flow feature of an agentic turn: **stages 9–13 form a bounded cycle.** The model produces tool calls, tools execute, results re-enter prompt construction, and the model runs again.

Modelling this explicitly rather than as a stage's internal behaviour matters:

- **Every iteration is a recorded generation in the Execution Graph** ([ADR-0021]), so "the model called the same tool four times" is visible rather than buried.
- **Budgets decrement per iteration**, not per turn — so a runaway loop hits a bound rather than a wall clock.
- **The loop is bounded by three independent limits**: iteration count, remaining token/cost budget, and remaining deadline. Whichever binds first terminates the loop with `BudgetExhausted` ([02 §3.4.1]).
- **Streaming continues across iterations.** The client sees tool calls and results as they happen ([16 §2]).

**Why LLM Execution precedes Tool Execution** — which reads as inverted until the loop is visible: the model decides which tools to call. Placing Tool Execution before the model would mean the *planner* chose the tool calls, which is a different and less capable architecture (and one [08] supports for plan-then-execute mode, where the loop simply does not iterate).

#### 3.4.2 Why Capability Resolution and Tool Planning are separate stages

They implement [ADR-0000 P22]'s split, and conflating them is the most likely misreading of this pipeline:

| Stage | Does | Produces | Binding time |
|---|---|---|---|
| **5 · Capability Resolution** | Resolves the plan's requirements against the Capability Registry, scoped and authorized | `CapabilityBinding`s — **pinned** | Planning time |
| **6 · Tool Planning** | Determines the *shape* of execution: chain structure, parallelism, ordering, approval points | An execution shape referencing capabilities | Planning time |
| **13 · Tool Execution** | Resolves each capability to a concrete implementation, applies the policy gate, dispatches | `ToolBinding`s + invocations | **Execution time** |

Neither stage 5 nor 6 selects an implementation. That happens in 13, late, which is what enables fallback without replanning ([09 §3.6.2]).

### 3.5 Stage catalogue

| # | Stage | Responsibility (one sentence) | Class | Failure policy | Budget (p95) | Owner |
|---|---|---|---|---|---|---|
| 1 | **Request Normalization** | Validate and canonicalize the request into a Run with a budget | safety | abort | 2 ms | This doc |
| 2 | **Context Loading** | Load conversation history and pin the resolved configuration snapshot | safety | abort | 10 ms | [11 §4], [01 §3.12] |
| 3 | **Behavior Resolution** | Evaluate triggers and compose the `ResolvedBehaviorSet` | enrichment | degrade to empty set | 15 ms | [27] |
| 4 | **Planning** | Produce a validated, budget-bounded plan from intent | safety | abort | 5 ms + model time | [08] |
| 5 | **Capability Resolution** | Resolve and pin capability requirements, scoped and authorized | safety | abort | 8 ms | [05 §3.3] |
| 6 | **Tool Planning** | Determine execution shape: chains, parallelism, approval points | safety | abort | 3 ms | [09 §3.7] |
| 7 | **Knowledge Retrieval** | Retrieve and rank relevant context with citations | enrichment | degrade to empty | 300 ms† | [12] |
| 8 | **Memory Operations** | Read applicable memory tiers; schedule writes | enrichment | degrade to empty | 15 ms | [11] |
| 9 | **Prompt Construction** | Assemble the prompt within the token budget | safety | abort | 10 ms | This doc, [11 §10] |
| 10 | **Provider Routing** | Select a model satisfying requirements, policy, and budget | safety | abort | 3 ms | [14 §3] |
| 11 | **LLM Execution** | Execute the model call through the gateway | safety | fallback ladder, then abort | provider time | [14] |
| 12 | **Response Validation** | Validate output structurally, semantically, and for safety | safety | abort or retry | 5 ms | This doc, [09] |
| 13 | **Tool Execution** | Resolve implementations, gate by policy, dispatch, collect results | safety | per-tool policy ([09 §3.10]) | tool time | [09] |
| 14 | **Post-processing** | Apply output transforms, redaction, citation binding | enrichment | degrade | 10 ms | This doc, [18 §6] |
| 15 | **Response Finalization** | Aggregate output, attach usage and the complete `VersionSet`, emit terminal events | safety | abort | 2 ms | This doc, [16] |
| 16 | **Persistence** | Durably record the turn, graph, and usage | safety | abort | 15 ms | [02], [23] |

† Retrieval's 300 ms is its own budget ([ADR-0000 §10.2]) and sits outside the 100 ms platform-overhead envelope, which excludes I/O-bound enrichment. Stages 1–6 and 8–10 and 12 and 14–16 sum to ~78 ms p95, leaving headroom within the envelope.

**A stage's absence must be safe.** Every `enrichment` stage can be removed from the composition and the pipeline still produces a correct, lower-quality result. Every `safety` stage is mandatory and cannot be disabled (§3.6.3).

### 3.6 Composition

> **Consumers enable, disable, replace, or insert stages through configuration, without modifying the core.**

#### 3.6.1 Where composition comes from

Pipeline composition is tenant configuration, resolved from `ConfigurationProvider`'s `composition` class ([01 §3.12.2]) and **pinned for the run** at stage 2. A configuration refresh never changes a pipeline mid-run.

| Operation | Meaning | Constraint |
|---|---|---|
| `enable` / `disable` | Include or omit a stage | **`safety`-class stages cannot be disabled** |
| `replace` | Substitute an implementation for a stage ID | Replacement must satisfy the same I/O contract and class |
| `insert` | Add a stage at a position | Must satisfy declared ordering constraints |
| `configure` | Pass stage-specific settings | Validated against the stage's declared schema |

#### 3.6.2 Ordering constraints

**Arbitrary reordering is not permitted**, because some orderings are semantically required and a configuration change must not be able to create an unsafe pipeline.

Each stage declares constraints; the Composition Resolver validates and **rejects invalid compositions at resolution time**, before the run starts.

| Constraint | Example | Why |
|---|---|---|
| `after` | Response Validation after LLM Execution | Cannot validate output that does not exist |
| `before` | Capability Resolution before Tool Execution | Cannot dispatch an unresolved capability |
| `requires` | Prompt Construction requires Context Loading | Needs its output to function |
| `terminal` | Persistence is last | The graph must record everything |
| `pinned` | Request Normalization is first | Nothing precedes Run creation |

**Rejection is loud and early.** An invalid composition fails at configuration resolution with a message naming the violated constraint — not at runtime, three stages in, with a partial run to clean up.

#### 3.6.3 What cannot be composed away

| Immovable | Why |
|---|---|
| Request Normalization, Persistence | The run's boundaries |
| Capability Resolution | Authorization happens here ([05 §3.3.2]) |
| The policy gate inside Tool Execution | Structural, not a stage ([09 §3.8]) |
| Graph recording | The audit record ([ADR-0021]) |
| Budget enforcement middleware | [ADR-0000 P6] |
| `ExecutionContext` narrowing | [ADR-0000 P18] |

**Safety is never composable.** A consumer can shape *what their pipeline does*; they cannot remove the properties the platform guarantees.

### 3.7 The Execution Graph

> **Every execution produces an immutable Execution Graph** ([ADR-0021]).

#### 3.7.1 Structure

An append-only DAG of typed nodes, recorded as the run progresses. It is not a log and not a projection — it is **the run's authoritative record**, and current run state is derived from it.

```mermaid
flowchart TB
    ROOT["<b>Run</b><br/>run_01J8...<br/><i>mode, tenant, principal, budget</i>"]

    ROOT --> N1["StageTransition<br/>1 · Request Normalization<br/><i>entered, exited, 1.8ms</i>"]
    ROOT --> N2["StageTransition<br/>3 · Behavior Resolution"]
    N2 --> B1["<b>BehaviorActivation</b><br/><i>id, version, hash, arm,<br/>influences contributed</i>"]
    ROOT --> N3["StageTransition<br/>5 · Capability Resolution"]
    N3 --> C1["<b>CapabilityDecision</b><br/><i>requirement → candidates →<br/>chosen, why, pinned version</i>"]
    ROOT --> N4["StageTransition<br/>11 · LLM Execution — iteration 1"]
    N4 --> G1["<b>Generation</b><br/><i>model, prompt hash, tokens,<br/>cost, output digest</i>"]
    ROOT --> N5["StageTransition<br/>13 · Tool Execution"]
    N5 --> T1["<b>ToolSelection</b><br/><i>capability → tool@version, why</i>"]
    T1 --> R1["Retry #1<br/><i>timeout</i>"]
    T1 --> F1["<b>Fallback</b><br/><i>→ tool B, reason</i>"]
    T1 --> A1["<b>Approval</b><br/><i>approver, decision,<br/>args digest</i>"]
    T1 --> I1["<b>Invocation</b><br/><i>args, outcome, cost, timing</i>"]
    ROOT --> N6["StageTransition<br/>11 · LLM Execution — iteration 2"]
    ROOT --> OUT["<b>Outcome</b><br/><i>terminal state, reason,<br/>complete VersionSet</i>"]

    style ROOT fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
    style OUT fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Node type | Records |
|---|---|
| `StageTransition` | Stage ID, version, entered/exited, duration, outcome, delta summary |
| `BehaviorActivation` | Behavior ID, version, content hash, experiment arm, influences contributed |
| `CapabilityDecision` | Requirement, candidates considered, chosen, ranking rationale, pinned version |
| `ToolSelection` | Capability → tool@version, why this implementation, candidates rejected |
| `Invocation` | Arguments reference, outcome, timing, cost, cache status |
| `Retry` | Attempt number, error class, backoff applied |
| `Fallback` | From, to, reason |
| `Substitution` | Original pinned version, substituted version, reason ([05 §3.7.4]) |
| `Approval` | Request, approver, decision, argument digest, timing |
| `Generation` | Model, prompt hash, token counts, cost, finish reason, output digest |
| `PolicyDecision` | Stage, outcome, denial category |
| `Outcome` | Terminal state, reason, complete `VersionSet` |

#### 3.7.2 Properties

| Property | Guarantee |
|---|---|
| **Immutable** | Append-only. Nodes are never updated or deleted |
| **Complete** | Every decision the runtime made is a node. A decision absent from the graph did not happen |
| **Causal** | Every node records its parent, so the graph is a tree of causation, not a flat log |
| **Self-describing** | Every node carries the versions active when it was created ([ADR-0000 §9.2 rule 4]) |
| **Dual-sequenced** | Every node carries `graph_seq` — gapless **per run**, used for streaming order and audit. Replay-relevant nodes additionally carry `history_seq` — contiguous **per workflow instance** ([07 §3.8.1]). See §3.7.2.1 |
| **Bounded** | Node count and payload size are capped; large payloads are stored by reference ([ADR-0000 P6]) |
| **Queryable** | Indexed by run, stage, node type, and outcome |
| **The source of truth** | Run state is derived from the graph, not stored separately and reconciled |

##### 3.7.2.1 Two sequences, one record

A single sequence cannot serve both consumers, because a workflow instance may **outlive its run** (continue-as-new, [07 §3.8.2]) and an agent tree spans several runs under one correlation ([10 §3.6]).

| Sequence | Scope | Assigned to | Consumer | Guarantee |
|---|---|---|---|---|
| `graph_seq` | **Per run** | Every node | Streaming ([16 §3.3]), audit ordering | Monotonic and **gapless per run** |
| `history_seq` | **Per workflow instance** | Only `replay_relevant` nodes | Deterministic replay ([07 §3.7]) | **Contiguous per instance** |

A node may carry both, only `graph_seq` (a non-durable run's decisions), or only `history_seq` (instance events after the originating run has completed). **Neither guarantee is weakened by the other**, and the physical record stays single ([07 §3.8.3]).

#### 3.7.3 Relationship to existing records

The graph **unifies** records that would otherwise be scattered. `CapabilityInvocation` ([02 A4]) and `BehaviorActivation` ([02 A4a]) become **node types within the graph** rather than independent aggregates — they keep their identities and remain queryable, but they belong to one record with one query path and one retention policy.

*This is an amendment to [02 §3.3] and is flagged for re-approval.* The alternative — separate aggregates joined at query time — would mean reconstructing what happened requires assembling four stores and hoping they agree.

For durable runs, the workflow history ([07 §5]) and the Execution Graph are the **same event-sourced record viewed at different granularities**; the workflow history is the subset needed for deterministic replay.

#### 3.7.4 What it is for

| Use | How the graph serves it |
|---|---|
| **Audit** | Every decision, with actor, reason, and version. Regulated domains need "why did the AI do that" answered from a record, not inferred ([00 §4]) |
| **Replay** | Deterministic re-execution with recorded model outputs (§3.14) |
| **Debugging** | "Why was this slow / expensive / wrong" answered by reading one structure |
| **Observability** | Traces are a projection of the graph, not a parallel record ([23 §2]) |
| **Evaluation** | Graphs are the fixtures for planner and retrieval evaluation ([24 §6]) |

### 3.8 Execution modes

> **Five modes, one engine.** They are entry points, not implementations.

```mermaid
flowchart LR
    subgraph entry["Entry points"]
        M1["<b>Chat</b><br/>synchronous, streamed"]
        M2["<b>Workflow</b><br/>durable, resumable"]
        M3["<b>Agent</b><br/>autonomous, delegating"]
        M4["<b>Batch</b><br/>many inputs, no waiter"]
        M5["<b>Event</b><br/>bus-triggered"]
    end

    ADAPT["<b>Mode adapter</b><br/><i>constructs ExecutionContext,<br/>Run, and pipeline composition</i>"]
    ENG["<b>One orchestration engine</b><br/><i>same core, same stages,<br/>same graph, same telemetry</i>"]

    M1 & M2 & M3 & M4 & M5 --> ADAPT --> ENG

    style ENG fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
```

| Mode | Entry | Differs in | Identical in |
|---|---|---|---|
| **Chat** | `RunService.StartRun` with a held stream | Client holds the stream; sync path | Pipeline, graph, telemetry, policy |
| **Workflow** | `StartRun` with durability, or a plan requiring it | Compiled to a workflow; stages execute across processes; survives restarts | Same |
| **Agent** | An `agent` capability resolved as the plan's root | Agent Runtime drives iterations; delegation creates child Runs | Same |
| **Batch** | `StartRun` per item, under one parent | No waiter; results delivered by event; scheduling is queue-driven | Same |
| **Event** | Bus subscription triggers a run | Trigger is an event envelope; principal from the event's originating context | Same |

**What a mode actually is:** a small adapter that constructs the initial `ExecutionContext`, the Run, and the pipeline composition. It contributes **no execution logic**.

**Why this matters more than it sounds:** the alternative — separate implementations per mode — means five code paths that drift, five telemetry shapes, and five places to fix a bug. The most common real failure is that batch and event modes get less attention than chat and quietly become second-class. One engine makes that impossible.

**Durability is orthogonal to mode.** A chat run containing an approval-gated tool becomes durable mid-flight ([09 §3.9]) without changing mode. The Turn detaches ([02 §3.4.2]); the run continues.

### 3.9 Middleware

Cross-cutting concerns wrap every stage uniformly ([03 §3.8]). Stages emit no telemetry themselves.

```
Stage
 └─ TracingMiddleware        span per stage, attributes from ExecutionContext
     └─ MetricsMiddleware    latency, outcome, per-stage counters
         └─ GraphMiddleware  StageTransition node, entered/exited
             └─ StreamMiddleware  projects eligible nodes onto the stream [16 §3.1.2]
             └─ CostMiddleware      token and cost accumulation
                 └─ BudgetMiddleware  pre-check; abort at bound
                     └─ TimeoutMiddleware  per-stage deadline
                         └─ RetryMiddleware  policy-constrained
                             └─ RecoverMiddleware  panic → typed error
```

| Concern | Emitted | Why middleware rather than the stage |
|---|---|---|
| Latency | Always | A stage that forgets to time itself is invisible |
| Token usage, cost | Always | Uniform attribution; a stage cannot under-report |
| Retries, failures | Always | Counted consistently across all stages |
| Events, trace IDs | Always | Correlation cannot be optional |
| Graph node | Always | The record cannot depend on stage cooperation |
| **Stream events** | Always | **A stage never emits** (§3.4.0). Emission derives from the recorded node, so stream and record cannot diverge |

**Order is not incidental.** Metrics sit inside retry so attempts are counted rather than calls; tracing is outermost so a span covers the whole stage including retries; recover is innermost so a panic becomes a typed error before any other middleware observes it.

**Telemetry is not a stage responsibility, by design.** A stage author cannot forget it, cannot get the field names wrong, and cannot report inconsistently — which is what makes cross-stage comparison meaningful ([ADR-0000 P15]).

### 3.10 `ExecutionContext` at stage boundaries

Constructed once at the edge ([01 §3.4.1]); the Context Manager **derives** a narrowed context at each stage entry ([ADR-0000 P18]).

| Narrowing at stage entry | Effect |
|---|---|
| Deadline | `min(remaining, stage budget)` |
| Budget | The stage's slice of the remainder |
| Facilities | Logger and tracer pre-bound to the stage ID |
| Scopes | Unchanged — stages do not narrow authorization; capability resolution does |

**Narrowing is one-directional.** No stage may extend a deadline, raise a budget, or widen a scope. A stage needing more than it was given fails rather than helping itself.

### 3.11 Planning and execution are separate

> **The planner determines what should happen. Execution determines how. The planner never executes a tool.**

| Planner ([08]) | Orchestrator + Tool Execution ([09]) |
|---|---|
| Produces an immutable Plan | Consumes a Plan |
| Reasons over capabilities | Resolves tools |
| May invoke the model to reason | Invokes tools and the model to execute |
| Output is data | Output is effects |
| Runs once per planning cycle | Runs per step, per iteration |

**Enforced structurally, not by convention:** the planner module has no import path to the Tool Registry or the invocation port ([03 §9.1]). A planner that wanted to execute a tool could not compile.

**The one apparent exception, resolved:** replanning ([08 §8]) happens after execution results arrive — which looks like the planner reacting to execution. It is not: the orchestrator *re-invokes* the planner with new information. The planner still only produces a plan.

### 3.12 Failure and degradation

Each stage's class determines its failure policy ([ADR-0000 P8]).

| Class | On failure | Example |
|---|---|---|
| `safety` | **Abort** the run with a typed outcome | Capability Resolution, Persistence |
| `safety` with a ladder | Try the declared fallback path, then abort | LLM Execution ([14 §4]) |
| `enrichment` | **Degrade** — proceed without the contribution, mark the run degraded | Retrieval, Memory, Behavior Resolution |
| Any | **Retry** where the stage is idempotent and budget remains | — |

**Degradation is never silent.** A degraded stage emits a graph node, a trace attribute, a metric, and a client-visible stream event; the run terminates as `DegradedComplete` rather than `Completed` ([02 §3.4.1]). This is what makes [ADR-0000 P8]'s "visible degradation" enforceable rather than aspirational.

**Partial output is retained.** When a run aborts mid-stream, output already emitted is not retracted; the client receives a terminal error event and keeps what it has ([16 §8]).

### 3.13 Provider agnosticism

The orchestrator's only route to a model is the `LLMProvider` port via the AI Gateway ([14]). It contains no provider name, no provider-shaped type, and no provider-conditional logic — enforced by import lint and the banned-identifier scan ([03 §9.2]).

**Provider Routing (stage 10) selects by *requirements*, not by name.** A pipeline says "a model supporting tool calling, ≥32k context, within this cost ceiling"; the gateway resolves that against tenant configuration ([ADR-0000 P19]). Provider identity appears in the Execution Graph as a recorded fact, never as an input to orchestration logic.

### 3.14 Replay

The Execution Graph makes runs replayable, with one honest boundary.

| Replayable deterministically | Not deterministic |
|---|---|
| Stage sequencing and composition | Model outputs |
| Capability resolution and ranking | — |
| Argument validation, coercion | — |
| Policy decisions | — |
| Budget arithmetic | — |
| Tool dispatch ordering | — |

**Replay uses recorded model outputs** rather than re-invoking the provider — the same approach Temporal takes to non-determinism, applied at the LLM boundary. This makes three things possible: deterministic debugging of a production run; regression testing against real traffic ([24 §6]); and verifying that a code change does not alter behaviour on historical runs.

| Mode | Behaviour |
|---|---|
| **Strict replay** | All model outputs from the graph. Any divergence in a deterministic decision is a **replay failure** — a bug |
| **Fork replay** | Replay to a point, then execute live. For debugging "what if the model had said X" |
| **Shadow replay** | Replay against a new pipeline composition and diff the graphs. For validating a stage change |

**Strict replay divergence is a first-class test failure**, not a warning. It means something the platform claims is deterministic is not — and that claim underpins the audit story ([00 §4]).

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every non-model decision **MUST** be deterministic given the same inputs | No wall-clock reads, map iteration, or unseeded randomness in decision paths | **Strict replay test** over recorded graphs ([24 §10]) |
| I2 | Adding a capability **MUST NOT** require changing the five core components | Stage contract adequacy | Core-file churn tracked per release ([24 §14]) |
| I3 | A stage **MUST** return a delta; it **MUST NOT** mutate shared state | Read-only input views | Compile-time; contract test |
| I4 | Undeclared delta collisions **MUST** be composition validation errors | Resolver checks contributions | Composition test with colliding stages |
| I5 | `safety`-class stages **MUST NOT** be disabled by configuration | Resolver rejects | Configuration test |
| I6 | Compositions violating ordering constraints **MUST** be rejected at resolution, not runtime | Resolver validates the constraint graph | Test with an invalid ordering |
| I7 | The pipeline composition **MUST** be pinned for the life of a run | Snapshot at stage 2 | Test: change config mid-run, assert no effect |
| I8 | The tool-calling loop **MUST** be bounded by iteration count, budget, and deadline | Loop guard checks all three | Property test: runaway loop terminates |
| I9 | Every runtime decision **MUST** appear as a node in the Execution Graph | Recording is middleware, not stage-optional | **Completeness test: no decision without a node** |
| I10 | The Execution Graph **MUST** be append-only | Insert-only storage; no update path | Schema constraint; integration test |
| I11 | Every terminal run **MUST** record a complete `VersionSet` | Terminal transition guard | Telemetry completeness check |
| I12 | The planner **MUST NOT** be able to invoke a tool | No import path from planner to Tool Registry or invocation port | Import-boundary lint ([03 §9.1]) |
| I13 | The orchestrator **MUST NOT** reference any provider | Import lint + banned-identifier scan | CI, blocking |
| I14 | Degradation **MUST** produce a graph node, a metric, and a client-visible event | Degradation path emits all three | Contract test per enrichment stage |
| I15 | No stage **MAY** widen a deadline, budget, or scope | Derivation narrows only ([ADR-0000 P18]) | Property test over derivation |
| I16 | All five execution modes **MUST** use the same engine and produce the same graph shape | One engine; modes are adapters | Cross-mode conformance test |
| I17 | Strict replay divergence in a deterministic decision **MUST** fail the test suite | Replay harness compares graphs | [24 §10] |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Stage exceeds its latency budget | Timeout middleware | `safety` → abort; `enrichment` → degrade | One run | Per-stage p95 breach |
| Stage panics | Recover middleware | Typed internal error; run aborts; graph records it | One run | `stage.panic` — **always a bug, pages** |
| Invalid composition | Resolution | **Rejected before the run starts**, naming the violated constraint | None | `composition.invalid` |
| Tool-calling loop hits iteration bound | Loop guard | `BudgetExhausted`; partial output retained | One run | Loop-exhaustion rate — often a prompt or planning problem |
| Enrichment stage fails | Stage error | Degrade; run continues; `DegradedComplete` | Quality of one run | `run.degraded` rate per stage |
| Safety stage fails | Stage error | Abort with a typed outcome | One run | Per-stage failure rate |
| Graph write fails | Persistence error | **Abort.** A run whose record cannot be written must not be reported as complete | One run | `graph.write_failed` — pages |
| Graph exceeds size bound | Node/payload cap | Large payloads moved to object storage by reference; node count triggers abort | One run | Graph-size distribution |
| Replay divergence | Strict replay | Test failure, or a flagged discrepancy in production replay | Confidence in determinism | **CI failure** |
| Configuration refresh mid-run | Pinned snapshot | **No effect** — pinning makes this a non-event | None | — |
| Mode adapter produces an invalid context | Normalization | Run rejected before any stage executes | One request | `run.invalid_entry` |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a small closed core, typed delta-returning stages, an explicit bounded loop, one engine for five modes

**Gains:** new capabilities integrate as stages with zero core change; every decision is recorded and replayable; one telemetry and policy path across all execution modes; a configuration change cannot produce an unsafe pipeline.

**Costs:** the delta model requires declaring contributions and collision rules, which is more ceremony than mutating shared state; sixteen stages is more indirection than a monolithic handler; the Execution Graph is a genuine write cost on every run — an extra persistence path with its own size bounds and retention policy.

**Accepted risks:** the stage contract may prove too rigid for some future capability, and the pressure will be to add a special case to the core rather than fix the contract. I2's core-churn tracking is the detector, and it is a *trailing* indicator — by the time churn is visible, some damage is done.

### Rejected: a fully dynamic stage graph

**What it offered:** maximum flexibility — arbitrary DAGs, conditional stages, dynamic branching, everything expressible as composition.

**Why rejected:** it collapses the distinction between the orchestrator and the workflow engine. We already have a durable, dynamic graph executor for exactly that shape ([07]); duplicating it in the synchronous path means two engines with different guarantees. A fixed pipeline with a bounded loop is also far easier to reason about, budget, and validate — and validating a dynamic graph's ordering constraints is a substantially harder problem.

**What would change our mind:** if consumers routinely need conditional stage execution that the workflow engine cannot serve, conditional stages within a still-validated ordering graph would be the incremental step — not arbitrary DAGs.

### Rejected: stages mutating a shared context object

**What it offered:** dramatically less ceremony. No delta types, no collision rules, no declared contributions — just a mutable struct every stage writes into. This is what most pipeline frameworks do.

**Why rejected:** state changes become unattributable. "Which stage set this field?" would require reading every stage, and the Execution Graph could not honestly record contributions. It also makes any future parallel stage execution unsafe.

**What would change our mind:** nothing. The attribution property is what makes the graph trustworthy, and the graph is the audit story.

### Rejected: separate engines per execution mode

**What it offered:** each mode optimized for its access pattern — a lean synchronous chat path without durability machinery, a batch path without streaming.

**Why rejected:** five implementations of the same logic, of which the less-used ones inevitably lag. Batch and event modes would get less attention and quietly become second-class, with different telemetry, different policy application, and different bugs. Mode-specific optimization is available *within* one engine via composition.

**What would change our mind:** if one mode's requirements genuinely diverge — a batch mode needing fundamentally different budgeting and result aggregation — a distinct pipeline composition, still on one engine, is the honest answer before a separate engine.

### Rejected: recording only what observability needs

**What it offered:** a much cheaper write path. Traces and metrics for operations, without a durable per-run graph.

**Why rejected:** traces are sampled, retained briefly, and shaped for humans reading dashboards. Audit needs completeness, long retention, and query by run — and regulated domains need "why did the AI do that" answered from a record ([00 §4]). Replay needs the same. Building observability first and audit later would mean discovering the graph is needed after the schema is set.

**What would change our mind:** if graph write cost becomes material at scale, the answer is tiering — full graph with short retention, a reduced audit projection retained long — not dropping the record.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New stage** | Implement the stage contract; register as a capability; insert via composition | Must declare class, ordering constraints, budget, and contributions |
| **Replace a stage** | Register an implementation for an existing stage ID | Same I/O contract and class |
| **New middleware** | Add to the chain at the composition root | ADR required — it applies to every stage and every run |
| **New execution mode** | New mode adapter | **Must contribute no execution logic.** Context, Run, and composition only |
| **New graph node type** | Extend the node taxonomy | Additive; consumers tolerate unknown types |
| **New replay mode** | Extend the replay harness | Must not weaken strict replay's guarantees |

**Deliberately not extensible:** the five core components, delta-returning semantics, mandatory graph recording, the immovable stages in §3.6.3, and middleware order. These are the engine.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Is the Execution Graph's write cost acceptable at scale? Every run writes many nodes, and the graph is on the persistence path | If too expensive, either the graph is trimmed — weakening audit and replay — or persistence becomes a bottleneck | Platform | [A5], measured in P2; needs [00 Q5] |
| Q2 | Should Knowledge Retrieval and Memory Operations run in **parallel**? Both are I/O-bound, independent, and together dominate the pre-model path | Sequential is simpler and currently specified; parallel would cut ~15 ms but requires the delta model to handle concurrent contributions | Platform | Settle before P1 |
| Q3 | Is a fixed iteration bound on the tool-calling loop right, or should it be dynamic on budget consumption? A fixed count treats a cheap and an expensive iteration identically | Too low truncates legitimate agentic work; too high permits expensive runaway within budget | Platform + [10] | [10 §11] |
| Q4 | Should stage-level replay be supported — re-running one stage against recorded inputs — or only whole-run replay? | Stage replay is far better for debugging but requires every stage's inputs to be recorded, increasing graph size materially | Platform | [24 §10] |
| ~~Q5~~ | ~~Does Post-processing belong before or after Streaming?~~ | — | — | ✅ **Resolved in [16 §3.9] / [ADR-0031].** Pattern-class transforms are streaming-compatible via speculative emission with zero added latency, so Post-processing stays where it is. Whole-output semantic transforms are not, and force a per-tenant declared choice: buffer, retract, or refuse |
| ~~Q6~~ | ~~Should the graph be the workflow history for durable runs, or a separate record derived from it?~~ | — | — | ✅ **Resolved in [07 §3.8.3]:** one append-only record. Workflow history is the `replay_relevant` subset of Execution Graph nodes; replay folds those, audit reads the whole graph |

**Q5 is resolved** — [16 §3.9] demonstrates that pattern-class redaction is streaming-compatible at near-zero cost, and is honest that whole-output semantic transforms are not.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.13), P5 (§3.12), P6 (§3.4.1), P8 (§3.12), P9 (§3.1, §3.14), P15 (§3.9), P18 (§3.10), P19 (§3.6.1), P22 (§3.4.2)
- [ADR-0009] pipeline extensibility · [ADR-0012] ExecutionContext · [ADR-0019] capability/tool separation · [ADR-0021] execution graph
- [01 §3.4.1] component placement · [02 §3.4.1] Run states · [03 §3.8] middleware · [05 §3.3] capability resolution · [09 §3.8] policy gate
- Forward: [07] durable execution · [08] planning · [10] agents · [16] streaming · [23] telemetry · [27] behaviors
- External: Temporal's replay model · middleware/decorator composition · event sourcing

---

## Definition of done

**A new capability — a memory tier, a retrieval strategy, an agent topology, a behavior influence, a workflow node type — can be added by contributing or extending a stage, with zero changes to the five core components in §3.2.** The document proves it by walking one example through.

Secondary bars:
1. §3.7's Execution Graph is complete enough that "why did the AI do that" is answerable from it alone, without traces or logs.
2. §3.14's strict replay is implementable as a blocking CI check, and divergence is a test failure rather than a warning.
3. §3.5's budgets sum within [ADR-0000 §10.2]'s platform-overhead envelope.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.3 | 2026-07-23 | **F1 fixed** — streaming is middleware, not a stage; stage 15 becomes Response Finalization (§3.4.0). **F2 fixed** — dual `graph_seq`/`history_seq` (§3.7.2.1). **F3 addressed** — run state is transient and derived, with graph write volume instrumented rather than pre-emptively split (§3.3.1) | Pending |
| 1.2 | 2026-07-23 | Q5 resolved by [16 §3.9] / [ADR-0031] — pattern-class redaction is streaming-compatible; whole-output transforms force a declared choice | Pending |
| 1.1 | 2026-07-23 | Q6 resolved by [07 §3.8.3] — workflow history and Execution Graph unified as one record | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the closed core, the stage contract, the 16-stage reference pipeline with an explicit bounded tool-calling loop, the Execution Graph ([ADR-0021]), five execution modes on one engine, and replay | Pending |
