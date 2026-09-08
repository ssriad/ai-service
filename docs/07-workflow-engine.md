# 07 — Workflow Engine

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W3
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [05](05-plugin-system.md), [06](06-ai-orchestrator.md), [09](09-tool-system.md)
> **Depended on by:** [08], [10], [12], [17], [22], [24]
> **ADRs:** [ADR-0003] own runtime, no Temporal · [ADR-0021] execution graph · [ADR-0022] definitions are data, not code
> **Last reviewed:** 2026-07-23

---

> **Implementation scope (P1).** The **full `WorkflowRuntime` abstraction ships in P1** — the port, the definition model, the node contract, versioning, and the durability boundary. The **P1 implementation behind it is a suspend-and-resume executor**: durable state, leases, timers, a linear node sequence, and resume after suspension. Compensation sagas, child workflows, dynamic hybrid expansion, and forced migration are specified here and implemented in later phases **behind the same interface** ([ADR-0003], [ADR-0035]).

## 1. Purpose & scope

The Workflow Engine is the platform's **durable execution substrate**. It is not a component for AI conversations; it is a general-purpose engine for work that must survive process restarts, deployments, and arbitrarily long waits — reused by chat, agents, batch, scheduled tasks, and event-driven automation without a second orchestration implementation.

**In scope:** the definition model · static, generated, and hybrid workflows · the node contract and catalogue · control-flow constructs · determinism and the capture boundary · append-only history and its unification with the Execution Graph · scheduling, leasing, and delivery semantics · retries and timeouts · compensation · suspension · child workflows · cancellation · versioning and in-flight instances · the generic API · limits.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Which workflow to run, and why | [08] |
| Node *implementations* — what a capability does | [05], [09] |
| Pipeline stages and the synchronous path | [06] |
| Agent reasoning that happens to run durably | [10] |
| Broker mechanics, delivery guarantees of the bus itself | [17] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Own runtime, **no Temporal** ([ADR-0003]) | History, leasing, timers, and replay are ours to build on Postgres and JetStream |
| Determinism where possible ([ADR-0000 P9]) | Replay must be exact. §3.7 defines the capture boundary that makes it so |
| Everything bounded ([ADR-0000 P6]) | History size, node count, loop iterations, child depth, timer horizon, retention |
| Durability is explicit ([ADR-0000 P7]) | The commit boundary is visible; there is no ambiguous third state |
| Capability ≠ Tool ([ADR-0000 P22]) | A node references a *capability*; the implementation resolves at execution |
| Single audit trail ([ADR-0021]) | Workflow history is **part of** the Execution Graph, not a parallel record (§3.8.3) |
| No business logic in core ([ADR-0000 P1]) | Every node type is a generic control-flow or capability-invocation primitive |
| One engine for five modes ([06 §3.8]) | The workflow API is generic; modes are entry points |

---

## 3. Design

### 3.1 A workflow is a durable execution graph

> **Not a sequence of API calls.** The distinction is what everything else follows from.

| A sequence of API calls | A durable execution graph |
|---|---|
| State lives in a process | State lives in an append-only history |
| A restart loses progress | A restart resumes exactly where it stopped |
| Waiting occupies a connection | Waiting costs a database row and a timer |
| "What happened?" is a log search | "What happened?" is the history itself |
| Long waits are a timeout problem | Long waits are ordinary |
| Retry is the caller's problem | Retry is the engine's, per declared policy |

**The durability boundary is a Postgres commit** ([ADR-0000 P7]). Before it, work is lost on crash and the caller knows. After it, work resumes. There is no third state.

### 3.2 Definitions are data, not code

> **A workflow definition is a declarative graph, not a program** ([ADR-0022]).

This is the engine's most consequential decision, and it is what makes determinism tractable.

In code-based durable-execution systems, the hardest problem is that users write non-deterministic workflow code — reading the clock, iterating a map, generating a UUID — which breaks replay in ways that surface much later, in production, as a corrupted instance. Entire toolchains exist to detect this.

**That problem does not exist here.** A definition is a data structure the engine interprets. There is no user code in the replay path, so there is no user code that can be non-deterministic. Non-determinism can only enter through the four channels §3.7 defines, and every one is captured.

| Gains | Costs — stated plainly |
|---|---|
| Replay determinism by construction, not by discipline | **Less expressive than arbitrary code.** Anything not expressible as nodes and edges must become a capability |
| Definitions are inspectable, diffable, and machine-generatable — which is what makes AI-generated workflows possible at all (§3.3) | Complex conditional logic is more verbose as a graph than as an `if` |
| Version migration can reason about structure ([§3.15]) | Authors must learn a graph model rather than write in their language |
| Definitions cross the plugin boundary as data ([05 §3.2.1]) | Debugging a graph needs tooling that a stack trace gives for free |

**The escape hatch, and its boundary:** arbitrary logic goes inside a *capability*, which is invoked by a node and whose result is captured. The workflow graph stays declarative; complexity lives behind a capability contract where it is bounded, observable, and replayable via its recorded result.

### 3.3 Static, generated, and hybrid

Three definition sources, one execution model.

```mermaid
flowchart TB
    subgraph sources["Definition sources"]
        ST["<b>Static</b><br/><i>authored ahead of time</i><br/>plugin- or consumer-contributed<br/>versioned SemVer"]
        GEN["<b>AI-generated</b><br/><i>compiled from a Plan at runtime</i><br/>identified by content hash<br/>inherently immutable"]
        HYB["<b>Hybrid</b><br/><i>versioned static skeleton<br/>+ dynamically expanded regions</i>"]
    end

    VAL["<b>Definition validation</b><br/><i>well-formed graph · reachability ·<br/>type compatibility · bounded loops ·<br/>compensation completeness</i>"]

    INST["<b>WorkflowInstance</b><br/><i>version or hash pinned at start</i>"]

    ST & GEN & HYB --> VAL --> INST

    style VAL fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Source | Identity | Versioning | Typical use |
|---|---|---|---|
| **Static** | `wfd_<name>@<version>` | SemVer; in-flight instances pin their version ([ADR-0000 V4]) | Recurring business processes, plugin-contributed procedures, scheduled jobs |
| **AI-generated** | `wfd_gen_<sha256>` | **None needed** — content-addressed and immutable by construction | A plan compiled to a durable graph ([08 §7]) |
| **Hybrid** | Skeleton version + region hashes | Skeleton versioned; expanded regions content-addressed | A known process with an AI-planned segment — the most common real shape |

**All three pass the identical validation gate.** A generated definition is not trusted more because the planner produced it; it is validated exactly as an authored one is. This matters because a model-generated graph is *more* likely to be malformed, not less.

**Hybrid expansion is bounded.** A dynamic region declares a maximum node count and depth in the skeleton; expansion exceeding it fails validation rather than producing an unbounded graph ([ADR-0000 P6]).

### 3.4 The node contract

Every node is typed and fully declared.

| Element | Purpose |
|---|---|
| `id` | Unique within the definition; stable across versions where semantics are unchanged (§3.15) |
| `type` | Built-in control-flow type, or `capability` (§3.5) |
| `inputs` | Explicit bindings: literal, from another node's output path, or from workflow input |
| `outputs` | Declared schema of what the node produces |
| `dependencies` | Edges. Absent edge ⇒ eligible for parallel execution |
| `retry_policy` | Attempts, backoff, jitter, retryable error classes. Inherited if unset (§3.10.2) |
| `timeout` | Per-attempt and total. Inherited if unset |
| `compensation` | Optional capability requirement that undoes this node (§3.11) |
| `idempotency_key` | Expression over inputs; **required** for non-idempotent capability nodes (§3.9.3) |
| `on_failure` | `fail` · `continue` · `compensate` · `route(edge)` |
| `lifecycle_state` | Per-instance, per-node (§3.4.1) |

#### 3.4.1 Node lifecycle

```mermaid
stateDiagram-v2
    [*] --> Pending: instance created
    Pending --> Ready: dependencies satisfied
    Ready --> Scheduled: task enqueued
    Scheduled --> Running: lease acquired
    Running --> Running: heartbeat
    Running --> Completed: result captured
    Running --> Failed: attempts exhausted
    Running --> Scheduled: retryable failure,<br/>attempts remain
    Running --> TimedOut: timeout
    TimedOut --> Scheduled: retryable
    TimedOut --> Failed: exhausted
    Ready --> Waiting: timer / event / approval
    Waiting --> Ready: condition met
    Waiting --> Failed: wait timeout, deny policy
    Pending --> Skipped: branch not taken
    Completed --> Compensating: saga rollback
    Compensating --> Compensated
    Compensating --> CompensationFailed
    Running --> Cancelled: instance cancelled
    Completed --> [*]
    Failed --> [*]
    Skipped --> [*]
    Compensated --> [*]
    CompensationFailed --> [*]
    Cancelled --> [*]
```

Every transition is a history event. **The node's state is never stored; it is derived from history** (§3.8).

### 3.5 Node catalogue

Deliberately generic. **No node type encodes a business concept** ([ADR-0000 P1]).

| Type | Purpose | Deterministic? |
|---|---|---|
| `capability` | Invoke a capability; the implementation resolves at execution ([09 §3.6]) | Result captured |
| `sequence` | Ordered execution of children | Yes |
| `parallel` | Concurrent execution; join on all, any, or N | Yes (completion order captured) |
| `condition` | Route on a pure predicate over recorded data | Yes |
| `switch` | Multi-way routing on a recorded value | Yes |
| `loop` | Bounded iteration: for-each, while-condition, until | Yes; bound mandatory |
| `fan_out` | Expand a collection into parallel branches | Yes; width bounded |
| `fan_in` | Collect and aggregate branch results | Yes |
| `wait_event` | Suspend until a correlated external event | Event captured |
| `wait_approval` | Suspend until a human decision ([09 §3.9]) | Decision captured |
| `timer` | Suspend until a duration or absolute time | Firing captured |
| `child_workflow` | Start and optionally await a child instance | Result captured |
| `signal` | Emit an event to the bus | Effect; idempotent by key |
| `set` | Bind a computed value into workflow state | Yes; pure expressions only |
| `fail` | Terminate the instance with a typed reason | Yes |
| `noop` | Structural placeholder | Yes |

**Plugins contribute node types via the `workflow_node` capability kind** ([05 §3.1]) — but a contributed node is invoked through the `capability` mechanism and its result is captured, so **a plugin cannot introduce non-determinism into the graph traversal**. It can only produce a result, which is recorded.

### 3.6 Control flow

| Construct | Semantics |
|---|---|
| **Sequential** | Dependency edges. A node runs when all dependencies are `Completed` or `Skipped` |
| **Parallel** | Independent nodes run concurrently, bounded by a per-instance concurrency limit |
| **Conditional** | `condition`/`switch` evaluate pure predicates over recorded data. Untaken branches are `Skipped`, recorded as such |
| **Loops** | Bounded by a mandatory maximum iteration count. Each iteration appends history and is individually replayable |
| **Fan-out / fan-in** | Width bounded and declared. Fan-in joins on all, any, N, or first-success; partial results available to the aggregator |
| **Wait for event** | Correlation key + timeout. The instance holds no resources while waiting |
| **Wait for approval** | Approval protocol ([09 §3.9]), including the argument digest binding |
| **Scheduled** | Cron or interval trigger creating instances; overlap policy (`skip`, `queue`, `allow`) declared |
| **Child workflows** | Sync (await) or async (fire-and-forget). Depth bounded |
| **Cancellation** | Cooperative, with an optional compensation pass (§3.14) |

**Loop bounds are mandatory and not defaultable.** An unbounded loop in a durable workflow is an unbounded bill and an unbounded history ([ADR-0000 P6]); validation rejects a definition without one.

### 3.7 Determinism and the capture boundary

> **Replay must follow the same path every time.** Non-determinism is captured at four channels — and only four, because the definition is data (§3.2).

```mermaid
flowchart LR
    subgraph det["Deterministic — replayed by re-evaluation"]
        D1["Graph traversal"]
        D2["Dependency resolution"]
        D3["Predicate evaluation<br/><i>pure, over recorded data</i>"]
        D4["Input binding"]
        D5["Retry arithmetic"]
    end

    subgraph cap["Non-deterministic — CAPTURED on first execution,<br/>read from history on replay"]
        C1["<b>Capability results</b><br/><i>incl. LLM outputs, external APIs,<br/>plugin invocations</i>"]
        C2["<b>Time</b><br/><i>timer firings, wall-clock reads</i>"]
        C3["<b>Randomness</b><br/><i>engine-provided, seeded, recorded</i>"]
        C4["<b>External events</b><br/><i>signals, approvals, completions</i>"]
    end

    det --> EXEC["Execution"]
    cap --> EXEC
    EXEC --> HIST[("Append-only history")]
    HIST -->|"replay reads captured values"| det

    style cap fill:#fff4e5,stroke:#e8710a,stroke-width:2px
    style det fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Rule | Consequence |
|---|---|
| **A node never reads the clock directly.** Time comes from the engine and is recorded | Replay sees the original time |
| **A node never generates randomness.** The engine provides a recorded value | Replay sees the same value |
| **Every capability result is captured before dependents run** | Replay never re-invokes; no duplicate side effects |
| **Predicates are pure expressions over recorded data** | Validation rejects impure predicates |
| **Completion order of parallel branches is recorded** | Replay preserves observed interleaving |

**Replay never re-executes a capability.** This is the property that makes replay safe on side-effecting workflows: re-running a payment or a record write during a debugging replay would be catastrophic. Replay reads results; it does not produce effects.

### 3.8 Persistence

#### 3.8.1 Append-only history

Instance state is **never stored imperatively.** Current state is a fold over history.

| Property | Guarantee |
|---|---|
| Append-only | Insert-only; no update path exists ([A5 §4.3]) |
| Contiguous sequence | `history_seq` is contiguous **per instance**, guaranteed by the transactional allocator on `workflow_instances.last_history_seq` ([A5 §4.3.1], [ADR-0041]) — global uniqueness by the allocator + property test; a partition-local unique index is the backstop, because time partitioning forces `occurred_at` into the index. Gaps are corruption, detected on load |
| **Dual sequencing** | Nodes also carry `graph_seq` (gapless per run) where an owning run exists ([06 §3.7.2.1]). An instance surviving continue-as-new produces `history_seq` **without** `graph_seq`, which is expected and not a gap |
| Atomic | Node result + next-task dispatch + outbox row commit together ([17 §6]) |
| Bounded | Event count and payload size capped; large payloads by reference |
| Complete | Every state transition is an event. State not derivable from history does not exist |

#### 3.8.2 Snapshots and history bounds

Replaying a long history on every task becomes expensive. **Snapshots** are periodic materializations of the fold, taken every N events or on size threshold. A snapshot is a **cache, never a source of truth** — it is always reconstructible from history, and a corrupt snapshot is discarded and rebuilt.

For instances that would exceed the history bound — long-running loops, high-volume fan-out — the engine **continues as a new instance**: the current state becomes the input to a fresh instance with a linked identity, and the old instance closes. History stays bounded; the logical workflow continues; the audit chain is preserved through the link.

#### 3.8.3 Unification with the Execution Graph

**Workflow history and the Execution Graph are one record** ([ADR-0021]), which resolves [06 Q6].

```mermaid
flowchart TB
    subgraph graph["Execution Graph — one append-only record per Run"]
        direction TB
        G1["StageTransition · CapabilityDecision ·<br/>Generation · PolicyDecision · Outcome<br/><i>replay_relevant: false</i>"]
        subgraph sub["Workflow subgraph"]
            W1["NodeScheduled · NodeStarted ·<br/>NodeCompleted · TimerFired ·<br/>EventReceived · ApprovalDecided<br/><i>replay_relevant: true</i>"]
        end
    end

    REPLAY["<b>Workflow replay</b><br/><i>folds only replay_relevant nodes,<br/>in sequence order</i>"]
    AUDIT["<b>Audit / debugging</b><br/><i>reads the whole graph</i>"]

    sub --> REPLAY
    graph --> AUDIT

    style sub fill:#fff4e5,stroke:#e8710a,stroke-width:2px
```

| Consumer | Reads | Why |
|---|---|---|
| **Replay** | Only `replay_relevant` nodes, in sequence order | Determinism requires exactly the events that drive state |
| **Audit** | The whole graph | "Why did this happen" spans planning, behaviors, policy, and execution |
| **Observability** | A projection | Traces are derived, not parallel ([23 §2]) |

**One record, two views.** The alternative — separate workflow history and execution graph — would mean reconstructing a durable run requires joining two stores and hoping their sequences agree. A `replay_relevant` flag on a single ordered log is simpler and cannot disagree with itself.

### 3.9 Execution

#### 3.9.1 Scheduling and leasing

```mermaid
sequenceDiagram
    autonumber
    participant PG as Postgres (history)
    participant Q as JetStream (task queue)
    participant W as Worker
    participant C as Capability

    Note over PG: node becomes Ready<br/>(dependencies satisfied)
    PG->>Q: outbox relay publishes task
    Q->>W: deliver (lease acquired)
    W->>PG: load history, fold to state, verify node still Ready
    W->>W: rehydrate + re-validate ExecutionContext
    W->>C: invoke (narrowed ctx, deadline)
    W--)Q: heartbeat (extends lease)
    C-->>W: result
    W->>PG: BEGIN · append NodeCompleted · enqueue next tasks · COMMIT
    W->>Q: ack

    Note over W,PG: crash anywhere before COMMIT →<br/>lease expires → redelivered →<br/>replay is identical → node re-executed
```

#### 3.9.2 Delivery semantics

| Property | Guarantee |
|---|---|
| Task delivery | **At-least-once.** Exactly-once is not offered, because it cannot be honestly provided across a process boundary |
| Lease | Time-bounded; extended by heartbeat; expiry returns the task to the queue |
| Duplicate execution | Possible. **Nodes must be idempotent or carry an idempotency key** (§3.9.3) |
| Ordering | Per instance, by sequence. No global ordering |
| Verification on pickup | The worker re-derives state and confirms the node is still `Ready` before executing — so a duplicate delivery after completion is a no-op |

#### 3.9.3 Idempotency

At-least-once delivery makes this a correctness requirement, not a nicety.

| Node kind | Requirement |
|---|---|
| Deterministic control-flow nodes | Naturally idempotent |
| `capability` node, idempotent capability | Safe to re-execute |
| `capability` node, **non-idempotent** capability | **`idempotency_key` is mandatory.** Validation rejects the definition without one |
| `signal` | Keyed; the bus deduplicates within a window ([17 §5]) |

The key is an expression over node inputs, evaluated deterministically, and passed to the capability so the downstream system can deduplicate. **The engine cannot make a non-idempotent operation safe on its own** — it can only carry the key that lets the receiver do so, and it says so plainly rather than implying a guarantee it cannot keep.

#### 3.9.4 `ExecutionContext` on resume

Rehydrated from history and **re-validated**, never trusted ([ADR-0000 P18]). Claims are re-checked against the tenant grant ceiling at resume time, so a revoked grant does not keep executing because a run started before revocation. If re-validation fails, the instance fails with a typed authorization error rather than proceeding.

### 3.10 Retries and timeouts

#### 3.10.1 Retry

Constrained by the capability's declared idempotency ([09 §3.10.3]) — a node cannot retry more aggressively than its capability permits.

| Situation | Behaviour |
|---|---|
| Retryable error, attempts remain, idempotent or keyed | Retry with backoff and jitter |
| Non-idempotent, failure **after** dispatch | **No retry.** Fail the node; compensate or route per `on_failure` |
| Attempts exhausted | `Failed`; `on_failure` decides |
| Budget or deadline exhausted | Terminate cleanly |

#### 3.10.2 Policy inheritance

`node → definition → tenant configuration → platform default`, first match wins. Explicit is always narrower than inherited; **inheritance may not widen a node's declared bound.**

#### 3.10.3 Timeouts

| Level | Bound |
|---|---|
| Per attempt | Node-declared |
| Per node total | Across all attempts |
| Per instance | Whole-workflow deadline |
| Per wait | Timer, event, and approval waits each have their own |

Instance deadlines are bounded by policy; an instance cannot wait forever ([ADR-0000 P6]).

### 3.11 Compensation, not rollback

> **Long-running distributed workflows cannot assume transactional rollback.**

There is no distributed transaction and no two-phase commit ([04 §3.12]). Side-effecting nodes optionally declare a compensating capability; on failure the engine runs compensations for completed nodes **in reverse completion order**.

```mermaid
flowchart LR
    A["A ✓"] --> B["B ✓"] --> C["C ✗ fails"]
    C --> COMP["Compensation triggered"]
    COMP --> CB["compensate B"] --> CA["compensate A"] --> DONE["Instance: Failed<br/><i>with compensation record</i>"]

    CB -.->|"compensation fails"| CF["<b>CompensationFailed</b><br/><i>terminal · requires human</i>"]

    style CF fill:#fce8e6,stroke:#c5221f,stroke-width:2px
```

| Rule | Rationale |
|---|---|
| Compensation is **best-effort and explicitly imperfect** | The world may have moved on. A cancelled reservation may already have been acted upon |
| Compensations run in **reverse completion order** | Later effects usually depend on earlier ones |
| Compensations are themselves retryable, but **not compensatable** | Compensating a compensation is unbounded recursion |
| A failed compensation is **terminal and pages** | `CompensationFailed` ([02 §3.4.3]) — the system is in a state it could not undo, and no automated path remains |
| Compensation scope is declarable | Whole instance, or a bounded region — a saga boundary |
| Nodes without compensation are **skipped, and that is recorded** | Silence about what could not be undone would be dishonest |
| **`destructive` capabilities in a durable workflow MUST declare compensation** | [09 I12] |

**Compensation is not rollback and the document does not pretend otherwise.** It is a forward-acting correction whose success is not guaranteed, and the `CompensationFailed` state exists precisely because sometimes it does not work.

### 3.12 Suspension

Waiting is free: an instance holds no worker, no connection, and no memory while suspended — only a row and a timer.

| Wait | Mechanism | Timeout behaviour |
|---|---|---|
| `timer` | Durable timer; survives restarts; fires at least once | n/a |
| `wait_event` | Correlation key registered; matched events resume the instance | Declared; `on_failure` decides |
| `wait_approval` | Approval protocol ([09 §3.9]) with argument digest binding | **Deny by default** ([ADR-0000 P8]) |

Timers are bounded by a maximum horizon. Correlation keys are tenant-scoped, so an event from one tenant can never resume another's instance ([ADR-0000 P14]).

### 3.13 Child workflows

| Aspect | Decision |
|---|---|
| Modes | `await` (parent suspends) or `detach` (fire-and-forget) |
| Identity | Child records its parent; the audit chain is continuous |
| **Relationship to Runs** | An agent activation is **always a Run** ([10 §3.6]); a Run **acquires** a workflow instance when it needs durability. Delegation creates a child Run, which acquires its own instance if durable. **Instance parentage mirrors run parentage** ([ARCHITECTURE-REVIEW F4]) |
| Depth | Bounded, sharing the recursion budget with agent delegation ([ADR-0000 P6]) |
| Cancellation | Propagates parent → child by default; `detach` children may declare independence |
| Failure | Surfaces to the parent node's `on_failure` |
| Versioning | A child pins its **own** version at start — a parent on an old version may start a child on a new one |
| Context | Derived and narrowed from the parent ([ADR-0000 P18]) |

Child workflows are the composition mechanism, and the reason a hybrid workflow can delegate a dynamic region to a generated child while the skeleton stays versioned.

### 3.14 Cancellation and termination

| Mode | Semantics |
|---|---|
| **Cancel** | Cooperative. Running nodes are signalled and given a grace period; `Waiting` nodes resolve immediately; compensation runs if requested |
| **Terminate** | Forced. No grace, no compensation. **Operator action of last resort**, recorded with the actor |
| **Fail-fast on parent** | Parent cancellation propagates to `await` children |

Cancellation is itself a history event, so a cancelled instance's record explains who cancelled it and what compensation ran.

### 3.15 Versioning and in-flight instances

> **Running workflows continue on the version they started with. New executions use the latest compatible version. Upgrades never break in-flight work** ([ADR-0000 V4]).

```mermaid
flowchart TB
    T0["<b>t₀</b> · wfd_review@3 Active<br/>Instance A starts → pinned @3"]
    T1["<b>t₁</b> · wfd_review@4 published<br/>@4 becomes latest"]
    T2["Instance A continues on <b>@3</b><br/><i>including after resume from a 30-day wait</i>"]
    T3["Instance B starts → pinned <b>@4</b>"]
    T4["<b>t₂</b> · A completes<br/>@3 refcount → 0"]
    T5["@3 retired after retention window"]

    T0-->T1-->T2-->T4-->T5
    T1-->T3

    style T2 fill:#e8f0fe,stroke:#1a73e8
    style T3 fill:#e6f4ea,stroke:#137333
```

| Concern | Decision |
|---|---|
| Pinning | Version recorded in history event 0. Immutable for the instance's life |
| Coexistence | Unlimited versions may have live instances; **only bounded retention limits it** |
| Retention | A version is retained while any instance references it, plus a grace window |
| Compatibility | Additive changes — new optional nodes, new branches — are compatible. Changing a node's semantics or removing a reachable node is **breaking** |
| Node identity | Stable node IDs across versions where semantics are unchanged; a changed node gets a new ID so history stays interpretable |
| Migration | **Not offered by default.** In-flight instances are not migrated between versions |
| Forced migration | Available as an explicit, audited operator action with a declared state-mapping function, for cases where a version must be retired urgently — for instance a security fix. It may fail, and failure leaves the instance untouched |

**Why no automatic migration:** mapping arbitrary in-flight state between graph shapes is not solvable in general, and a wrong mapping corrupts an instance silently. Letting instances complete on their version is boring, correct, and costs only retention.

### 3.16 The generic API

The engine is a **general durable execution service**, not an AI component. Its API mentions nothing about conversations, models, or agents.

**This is the engine's own conceptual API, not a 1:1 public gRPC surface.** [20]'s actual service catalogue has no `WorkflowService`; durable-workflow operations are exposed through `RunService` instead (`CancelRun`, `ResolveApproval` — [20 §3]'s own implementation-status note), each resolving `runs.workflow_instance_id` ([§3.13] below) to reach the instance this table describes operating on. `StartInstance` (implicit in `StartRun`'s own durable-mode path), generic `SignalInstance`, `QueryInstance`, `GetHistory`, and `ScheduleWorkflow` are not yet exposed publicly at all — named here as a real gap between this section and [20], not silently assumed resolved.

| Operation | Purpose |
|---|---|
| `StartInstance(definition_ref, input, options)` | Begin execution; returns an instance handle |
| `SignalInstance(instance, signal, payload)` | Deliver a correlated external event |
| `QueryInstance(instance, query)` | Read derived state without mutating |
| `CancelInstance` / `TerminateInstance` | §3.14 |
| `GetHistory(instance, from_sequence)` | Read the history; the basis for inspection and replay |
| `ScheduleWorkflow(definition_ref, schedule, options)` | Register a recurring trigger |

| Mode ([06 §3.8]) | Uses the engine for |
|---|---|
| **Chat** | Only when a turn becomes durable — an approval gate or a long tool ([09 §3.9]) |
| **Workflow** | Directly, as the primary path |
| **Agent** | Durable agent loops; each activation is a node or a child instance ([10]) |
| **Batch** | One instance per item under a parent, or a fan-out within one instance |
| **Scheduled** | `ScheduleWorkflow` with an overlap policy |
| **Event-driven** | An event triggers `StartInstance` or `SignalInstance` |

**None of these are separate orchestration implementations.** They are different callers of one engine — which is what stops the platform from growing five schedulers.

### 3.17 Independence from the Planner

> **The Planner decides which workflow to execute. The engine executes it.**

| Planner ([08]) | Workflow Engine |
|---|---|
| Decides *what* should happen | Executes *what it is given*, durably |
| Produces or selects a definition | Interprets a definition |
| Reasons, possibly using a model | **Never invokes a model** — model calls are capability nodes |
| Runs once per planning cycle | Runs for the instance's lifetime |

**Enforced structurally:** the workflow module has no import path to the planner, and the planner has no import path to the engine's execution internals ([03 §9.1]). Replanning is initiated by the *orchestrator*, not by the engine reaching back into planning ([06 §3.11]).

**Why this separation earns its keep:** it is what lets the engine be reused by scheduled jobs and event automation that involve no AI at all. An engine coupled to the planner would be an AI component; decoupled, it is infrastructure.

### 3.18 Limits and backpressure

| Dimension | Bound | On breach |
|---|---|---|
| History events per instance | Capped | Continue-as-new (§3.8.2) |
| Event payload size | 256 KiB inline | Object-store reference |
| Nodes per definition | Capped | Validation rejects |
| Loop iterations | Mandatory declared bound | Instance fails |
| Fan-out width | Declared, policy-capped | Validation rejects |
| Child depth | Shared recursion budget | Rejected at start |
| Concurrent nodes per instance | Capped | Queued |
| Concurrent instances per tenant | Quota from configuration | `StartInstance` rejected with retry-after |
| Timer horizon | Maximum future | Validation rejects |
| Instance deadline | Policy maximum | Instance times out |

**Backpressure is by rejection at admission, never by unbounded queuing.** A tenant at its instance quota gets a clear rejection with a retry hint, rather than a queue that grows until something else breaks.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | An instance **MUST** complete on the definition version pinned at start | Version in history event 0 | Replay test across a version change |
| I2 | History **MUST** be append-only with contiguous `history_seq` per instance | Insert-only; transactional allocator (`workflow_instances.last_history_seq`) authoritative for uniqueness, partition-local unique index as backstop, cross-partition uniqueness property test ([A5 I5], [ADR-0041]) | Schema constraint; concurrent-append test; uniqueness property test |
| I2a | A node **MUST NOT** be assigned `history_seq` unless `replay_relevant`, and **MUST NOT** be assigned `graph_seq` without an owning run | Sequencer assignment rules | Property test across continue-as-new |
| I3 | Instance state **MUST** be derived from history, never stored imperatively | No state column; fold on load | Code review; snapshot-discard test |
| I4 | Replay **MUST** reproduce state exactly | Deterministic fold; captured non-determinism | **Replay-equivalence test on every CI fixture** |
| I5 | Replay **MUST NOT** re-execute a capability | Replay reads captured results | Test: replay a side-effecting workflow, assert zero invocations |
| I6 | A node **MUST NOT** read the clock, generate randomness, or perform uncaptured I/O | Engine provides recorded values; predicates validated pure | Definition validation; determinism test |
| I7 | A non-idempotent capability node **MUST** declare an idempotency key | Definition validation | Validation test |
| I8 | A `destructive` capability node **MUST** declare compensation | Definition validation | Validation test |
| I9 | Compensations **MUST** run in reverse completion order | Compensation planner | Ordering test |
| I10 | A failed compensation **MUST** be terminal and alert | `CompensationFailed` has no recovery transition | State-machine test |
| I11 | Every loop **MUST** declare a bound | Validation rejects unbounded loops | Validation test |
| I12 | `ExecutionContext` **MUST** be re-validated on resume | Rehydration re-checks claims against the ceiling | Security test: revoke a grant mid-suspension, assert failure |
| I13 | Correlation keys **MUST** be tenant-scoped | Key composition includes tenant | Cross-tenant signal test |
| I14 | Workflow history **MUST** be part of the Execution Graph, not a parallel record | One store; `replay_relevant` flag | Schema review; single-query audit test |
| I15 | Node result capture and next-task dispatch **MUST** commit atomically | Transactional outbox ([17 §6]) | Crash-injection test between commit and publish |
| I16 | The engine **MUST NOT** import the planner's decomposition/strategy logic, and **MUST NOT** invoke a model except as a capability node | Import lint (scoped; see note) | CI, blocking |
| I17 | A definition **MUST** pass validation regardless of source — authored or generated | One validation gate | Test with a malformed generated definition |
| I18 | Every bound in §3.18 **MUST** be enforced | Admission and validation checks | Load test per dimension |

**I16 clarification (added during Increment 8 implementation):** `capreg.Registry.Resolve` — the ONLY capability-resolution entry point ([05 §3.3.2], used identically by the orchestrator, [08]/[09]) — is typed to accept `plan.Requirement` as its resolution key. `plan.Requirement` here is an opaque matching key (capability kind, tags, required side effect, required scopes); it carries no decomposition, strategy, or multi-step planning logic. The engine's executor MAY import `internal/domain/plan` for the sole purpose of constructing a `plan.Requirement` to pass to `capreg.Registry.Resolve`/`capreg.Pin` when dispatching a `capability` node. It MUST NOT call any other `plan` package function, and MUST NOT perform requirement decomposition — that remains exclusively the orchestrator's (doc 08's) responsibility. The prohibition this invariant protects is the engine acquiring planning behavior, not the engine touching the `plan` package's data type.

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Worker crashes mid-node | Lease expiry | Task redelivered; replay identical; node re-executed (idempotency required) | None — no work lost | Lease-expiry rate |
| Duplicate task delivery | State check on pickup | No-op if the node already completed | None | Duplicate rate |
| History sequence gap | Load-time check | **Halt the instance**; mark for inspection. Never guess | One instance | `workflow.history_corrupt` — **pages** |
| Replay divergence | Replay-equivalence check | Halt; treat as a correctness bug | One instance; confidence platform-wide | **CI failure or production alert** |
| Node exhausts retries | Attempt counter | `on_failure`: fail, continue, compensate, or route | One instance | Node failure rate |
| Non-idempotent node times out after dispatch | Timeout | **No retry.** Fail; compensate; unknown-effect status | One instance, possibly a side effect | `workflow.unknown_effect` — **pages** |
| Compensation fails | Compensation error | `CompensationFailed`, terminal | One instance, in an un-undone state | **Pages** |
| Instance exceeds history bound | Event counter | Continue-as-new, linked | None | Continue-as-new rate |
| Approval times out | Deadline | Deny; `on_failure` decides | One instance | Approval timeout rate |
| Awaited event never arrives | Wait timeout | Per `on_failure` | One instance | Wait-timeout rate |
| Pinned version retired while suspended | Resume-time check | Retention should prevent it; if it occurs, instance fails with a typed, actionable error | One instance | `workflow.version_missing` — **pages**; indicates a retention bug |
| Postgres unavailable | Connection failure | **Fail closed.** No progress; leases expire; work resumes on recovery | Global stall, no loss | Availability alert |
| JetStream unavailable | Publish/consume failure | Outbox retains; dispatch stalls; drains on recovery | Delayed progress | Outbox backlog |
| Tenant hits instance quota | Admission | `StartInstance` rejected with retry-after | That tenant | Quota rejection rate |
| Generated definition malformed | Validation | Rejected before instantiation; planner is told why | One run | `workflow.definition_invalid` — often a planner-quality signal |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: declarative data definitions, event-sourced history unified with the Execution Graph, at-least-once with mandatory idempotency, compensation over rollback

**Gains:** replay determinism by construction rather than by discipline; one audit record spanning planning through execution; definitions that are machine-generatable, which is what makes AI-planned workflows possible; an engine reusable by non-AI workloads.

**Costs:** less expressive than code-based definitions — complex logic must become a capability; snapshot machinery to keep replay affordable; continue-as-new complexity for long-running instances; idempotency pushed onto node authors, which is a real burden honestly placed.

**Accepted risks:** the declarative model may prove too limiting, and the pressure will be to add expression-language features until the "data not code" boundary erodes into an interpreter with all of code's non-determinism problems and none of its tooling. §3.5's fixed node catalogue and pure-predicate validation are the defence, and they will be tested.

### Rejected: adopting Temporal

**What it offered:** a mature, battle-tested engine solving exactly this problem, with excellent tooling, a large community, and years of production hardening we cannot match quickly.

**Why rejected:** [ADR-0003], as directed. Beyond that decision, two properties would still have been awkward: its programming model would push into every consumer, and unifying its history with our Execution Graph ([ADR-0021]) would mean either two audit records or a translation layer. **This remains the strongest rejected alternative in the document** — we are rebuilding something good, and the cost is real.

**What would change our mind:** the decision is settled. If durable execution proves substantially harder than estimated — replay correctness bugs, scaling problems in history storage — the `WorkflowRuntime` port ([ADR-0003]) exists so this can be revisited without rewriting consumers.

### Rejected: code-based workflow definitions

**What it offered:** full expressiveness, familiar authoring, no graph model to learn, and arbitrary logic without a capability round-trip.

**Why rejected:** it reintroduces the exact problem §3.2 avoids — user code in the replay path that can be non-deterministic in ways that surface much later as corrupted instances. It also makes definitions non-generatable, which would eliminate AI-planned workflows entirely, and non-inspectable, which would weaken version migration reasoning.

**What would change our mind:** if the declarative model proves genuinely insufficient, a *sandboxed, deterministic-by-construction* expression language for predicates and transforms is the incremental step — never arbitrary code.

### Rejected: exactly-once execution

**What it offered:** node authors would not need idempotency, removing the largest burden this design places on them.

**Why rejected:** exactly-once across a process boundary is not achievable, only approximated. Claiming it would cause authors to skip idempotency, and the first duplicate would be a silent correctness bug. At-least-once with mandatory keys is less pleasant and honest.

**What would change our mind:** nothing. The alternative is a guarantee we could not keep.

### Rejected: automatic in-flight version migration

**What it offered:** urgent fixes applying to running instances; no version retention; a single active version.

**Why rejected:** mapping arbitrary in-flight state between graph shapes is not solvable in general. A wrong mapping corrupts an instance silently, which is worse than the problem it solves. §3.15's forced migration exists as an audited, explicit, failable operator action for genuine emergencies.

**What would change our mind:** nothing for the default. If forced migration proves frequently necessary, that indicates a versioning-discipline problem upstream rather than an engine gap.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New workflow definition** | Author statically, generate from a plan, or compose a hybrid | Passes validation regardless of source |
| **New node type from a plugin** | `workflow_node` capability kind ([05 §3.1]) | Invoked as a capability; result captured. **Cannot introduce traversal non-determinism** |
| **New built-in control-flow node** | Extend §3.5 | **ADR required.** Must be deterministic and bounded |
| **New wait type** | Extend §3.12 | Must be resumable from history and have a mandatory timeout |
| **New compensation strategy** | Extend §3.11 | Must terminate; compensations are never compensatable |
| **Alternative runtime** | Implement `WorkflowRuntime` ([ADR-0003]) | Must satisfy the invariants in §4 |

**Deliberately not extensible:** append-only history, the capture boundary, replay's prohibition on re-execution, version pinning, mandatory loop bounds, and tenant-scoped correlation. These are the durability and safety properties.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Is the declarative node catalogue (§3.5) expressive enough for real workflows, or will consumers immediately need an expression language? | Under-expressive forces everything into capabilities, making graphs unreadable; over-expressive erodes [ADR-0022] | Platform + TNT AI CRM | Validated in P2 |
| Q2 | What is the right history-event bound before continue-as-new? Too low fragments the audit chain; too high makes replay slow | Directly affects replay latency and audit usability | Platform | Measured in P2; needs [00 Q5] |
| Q3 | Should snapshots be per-instance or per-N-events globally? Per-instance is simpler; global amortizes better across many short instances | Wrong choice shows up as replay latency at scale | Platform | [A5] |
| Q4 | Do AI-generated definitions need a distinct validation tier — stricter bounds, mandatory review for `destructive` nodes? | A model-generated graph containing destructive nodes is a genuinely higher risk than an authored one | Platform + [18] | [08 §5], before P2 |
| Q5 | Should `wait_event` correlation support content-based matching, or only exact keys? Content matching is far more useful and much harder to make deterministic | Exact keys may force awkward workflow shapes | Platform | [17 §7] |
| Q6 | ~~Is one Postgres history table sufficient, or is partitioning by tenant or time needed from the start?~~ **Resolved ([ADR-0041]):** history is `execution_graph_nodes`, range-partitioned by `occurred_at` from the start; sequence uniqueness is guaranteed by the transactional allocator, not the (partition-local) index | Retrofitting partitioning onto a hot append-only table is painful | Platform | Resolved by [ADR-0041] |

**Q4 is the one I would prioritize.** Every other question is about ergonomics or scale; Q4 is about whether a model-generated graph containing `destructive` nodes should be executable without human review — and the answer affects the safety posture, not just the design.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.5), P6 (§3.18), P7 (§3.1), P8 (§3.12), P9 (§3.7), P14 (§3.12), P18 (§3.9.4), P22 (§3.5), V4 (§3.15)
- [ADR-0003] own runtime · [ADR-0021] execution graph · [ADR-0022] definitions are data
- [02 §3.2.3] workflow vocabulary · [02 §3.4.3] instance states · [06 §3.7] execution graph · [09 §3.9] approvals · [09 §3.10.3] retry matrix · [17 §6] outbox
- Forward: [08 §7] plan compilation · [10] durable agents · [22 §11] backup and DR
- External: Temporal's history and replay model · saga pattern (Garcia-Molina & Salem) · event sourcing

---

## Definition of done

**Crash-and-resume semantics are specified precisely enough to write a deterministic conformance test suite from §3.7 and §3.8 alone.**

Secondary bars:
1. §3.7's capture boundary is complete — no fifth channel of non-determinism exists.
2. §3.8.3's unification means a single query reconstructs a durable run's full story across planning, behaviors, policy, and execution.
3. §3.15 guarantees an in-flight instance is never broken by a deployment, and the document is honest that automatic migration is not offered.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.2 | 2026-07-24 | **[ADR-0041] applied.** §3.8.1 and I2 restated: `history_seq` uniqueness/contiguity is guaranteed by the transactional allocator (`workflow_instances.last_history_seq`) with a partition-local index backstop, not a live global `unique (instance, history_seq)` constraint (impossible under `occurred_at` range partitioning). Q6 resolved | Accepted 2026-07-24 |
| 1.1 | 2026-07-23 | **F2 fixed** — `history_seq` per instance, dual-sequenced with `graph_seq` (§3.8.1). **F4 fixed** — activation is a Run; a Run acquires an instance when durable (§3.13). P1 implementation scope recorded | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes declarative definitions as data ([ADR-0022]), the four-channel capture boundary, history unified with the Execution Graph (resolving [06 Q6]), compensation over rollback, version pinning without automatic migration, and the generic reusable API | Pending |
