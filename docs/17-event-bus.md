# 17 — Event Bus

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W5
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [04](04-service-boundaries.md), [06](06-ai-orchestrator.md), [07](07-workflow-engine.md), [16](16-streaming.md)
> **Depended on by:** [18], [22], [23], [24]
> **ADRs:** [ADR-0004] NATS JetStream · [ADR-0021] execution graph · [ADR-0032] bus is distribution, not an event store
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The Event Bus is how the platform **distributes** what happened — to its own components, to consuming applications, and to analytics and automation.

Its most important property is what it is **not**: the platform is not an event-sourced system, and the bus is not a state store. The Execution Graph remains the source of truth ([ADR-0021]); the bus carries a derived projection of it ([ADR-0032]).

**In scope:** the event-sourcing boundary · events as contract · taxonomy and naming · the envelope · subject grammar and tenancy · the transactional outbox · delivery semantics and consumer obligations · the consumer model · schema versioning · replay · dead-letter handling · plugin events · volume management · broker operations.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Per-run progressive delivery to a caller | [16] — a different concern (§3.1.2) |
| Workflow history and replay-for-execution | [07 §3.8] |
| What the Execution Graph records | [06 §3.7] |
| Telemetry pipelines, traces, metrics | [23] |
| Broker deployment topology | [22] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| NATS JetStream ([ADR-0004]) | Streams, durable consumers, replay, and DLQ come from one dependency |
| Graph is authoritative ([ADR-0021]) | Bus loss costs distribution, never state (§3.1) |
| No business domain in core ([ADR-0000 P1]) | **The runtime never emits a domain-specific event.** Plugins may, in their own namespace (§3.12) |
| Tenant isolation is structural ([ADR-0000 P14]) | Tenant is in the subject, and subscription is authorized |
| Everything bounded ([ADR-0000 P6]) | Retention, message size, consumer lag, redelivery, DLQ size, replay rate |
| Independent versioning ([ADR-0000 V9]) | Event schemas version per type; consumers upgrade independently |
| Communication rules ([04 §3.6]) | Events are the default when the caller does not need a result now |

---

## 3. Design

### 3.1 The event-sourcing boundary

> **The platform is not event-sourced. The bus is a distribution mechanism, not the authoritative store** ([ADR-0032]).

This needs stating precisely, because the platform *does* use event sourcing internally and the two facts are easily conflated.

```mermaid
flowchart LR
    subgraph truth["Source of truth"]
        GRAPH[("<b>Execution Graph</b><br/><i>append-only, authoritative.<br/>Run and workflow state are<br/>derived from it</i>")]
    end

    subgraph dist["Distribution"]
        OUT["Transactional outbox"]
        BUS{{"<b>Event Bus</b><br/><i>JetStream</i>"}}
        C1["Internal consumers"]
        C2["Consuming applications"]
        C3["Analytics"]
    end

    GRAPH -->|"same transaction"| OUT
    OUT -->|"relay"| BUS
    BUS --> C1 & C2 & C3

    BUS -.->|"❌ never writes back"| GRAPH

    style GRAPH fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
    style BUS fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Statement | True? |
|---|---|
| The Execution Graph is event-sourced — state is derived from an append-only log | **Yes** ([06 §3.7], [07 §3.8]) |
| The Event Bus is that log | **No** |
| Losing the bus loses runtime state | **No.** It loses distribution; the outbox retains and redrives |
| A consumer can reconstruct authoritative state from bus events | **No.** It reconstructs a *view*. The graph is authoritative |
| Bus events can mutate runtime state | **Never.** The arrow only goes one way |

**Why the distinction is load-bearing.** If the bus were the store, then bus retention would bound how long state exists, broker availability would bound runtime correctness, and a consumer's replay would be a state-recovery mechanism with all the coupling that implies. Keeping them separate means the broker is infrastructure that can be resized, migrated, or briefly lost without touching correctness.

#### 3.1.1 What derives from the graph, and what does not

| Event class | Origin |
|---|---|
| Runtime execution events — `run.*`, `stage.*`, `tool.*`, `capability.*`, `behavior.*`, `agent.*`, `workflow.*`, `approval.*` | **Derived from graph nodes.** Emitted because a node was recorded |
| Subsystem events — `memory.*`, `document.*`, `plugin.*`, `config.*` | Emitted by their owning subsystem, still via the outbox |
| Plugin events — `<namespace>.*` | Published by plugins through the host service ([05 §3.5.1]) |

#### 3.1.2 Bus versus stream

Restating [16 §3.1.1] from this side, because the confusion runs both ways:

| | **Event Bus** | **Stream** ([16]) |
|---|---|---|
| Scope | Platform-wide | One run |
| Delivery | **At-least-once, durable** | At-most-once to a live subscriber, with resume |
| Retention | Configured, hours to days | Bounded resume window |
| Consumers | Anywhere, including outside the platform | The caller and attached observers |
| Purpose | **Integration** | **Progressive delivery** |

A component needing to react to something uses the bus. A caller watching its own run uses the stream.

### 3.2 Events are the platform contract

> **Every important runtime action emits a domain-agnostic event.**

| Consequence | Detail |
|---|---|
| **Observability** | Events feed dashboards and alerting without instrumenting each component separately |
| **Automation** | Consumers react — notify on escalation, re-index on document change, alert on budget exhaustion |
| **Analytics** | The event log is the analytical substrate |
| **External integration** | Consuming applications subscribe rather than polling |
| **Internal decoupling** | Components communicate by event when a synchronous result is not required ([04 §3.6]) |

**"Important" is a real filter, not a euphemism for everything.** An event exists when something *outside the emitting component* could reasonably need to know. Internal steps are recorded in the graph and not emitted — the graph is complete; the bus is curated. Emitting everything would make the bus expensive, noisy, and a second, worse copy of the graph (§3.13).

### 3.3 Taxonomy and naming

**Convention:** `<entity>.<action>` — lowercase, dot-separated, past tense for facts, and stable once published.

| Entity | Events |
|---|---|
| `run` | `started` · `completed` · `failed` · `cancelled` · `degraded` · `budget_exhausted` |
| `stage` | `started` · `completed` · `degraded` *(volume-managed, §3.13)* |
| `tool` | `invoked` · `completed` · `failed` |
| `capability` | `resolved` · `denied` · `catalogue_changed` |
| `behavior` | `activated` · `suppressed` · `short_circuited` |
| `memory` | `created` · `updated` · `consolidated` · `expired` · `forgotten` |
| `workflow` | `started` · `completed` · `failed` · `suspended` · `resumed` · `compensation_failed` |
| `approval` | `requested` · `completed` · `timed_out` |
| `agent` | `activated` · `delegated` · `handed_off` · `escalated` · `completed` |
| `conversation` | `started` · `turn_completed` · `deleted` |
| `document` | `ingested` · `reindexed` · `deleted` |
| `plugin` | `registered` · `quarantined` · `recovered` · `unloaded` |
| `config` | `stale` · `hard_expiry` |

**Rules:**

| Rule | Rationale |
|---|---|
| **The runtime's entity set is closed.** Adding one requires an ADR | An open set becomes a naming free-for-all within two quarters |
| **No runtime event names a business concept** | [ADR-0000 P1]; enforced by the banned-noun gate ([ADR-0000 §4.1]) |
| Past tense for facts; `requested`/`stale` for states | An event is something that happened, not a command |
| Names are stable once published | Renaming is a breaking change under §3.9 |
| `tool.*` and `capability.*` are **distinct**, deliberately | `capability.resolved` is planning-time binding; `tool.invoked` is execution-time dispatch ([ADR-0019]) |

> **Amendment to [02 §3.5].** This taxonomy supersedes the event names sketched there: `workflow.instance_started` → `workflow.started`; `capability.invoked` → split into `capability.resolved` and `tool.invoked`; `memory.extracted` → `memory.created`. [02] is amended and flagged for re-approval.

### 3.4 The envelope

Every event, platform or plugin, carries the same envelope. Payload varies; the envelope never does.

| Field | Purpose |
|---|---|
| `event_id` | **Globally unique.** The idempotency key for every consumer |
| `event_type` | `<entity>.<action>` |
| `schema_version` | Per-type integer ([ADR-0000 V9]) |
| `tenant_id` | Always present, at any cardinality ([ADR-0000 P21]) |
| `run_id` | Where applicable |
| `correlation_id` | Groups everything belonging to one logical operation |
| `causation_id` | The `event_id` of the event that caused this one |
| `occurred_at` | When the fact happened, not when it was published |
| `producer` | Component and version that emitted it |
| `trace_context` | W3C trace context, so a consumer's work joins the originating trace |
| `graph_node_id` | Where derived from a node — the link back to authoritative state |
| `payload` | Typed, versioned, bounded |

**`causation_id` and `correlation_id` are not the same and both are needed.** Correlation groups a whole operation; causation forms a chain. Without causation you cannot answer "what caused this?"; without correlation you cannot answer "what else happened as part of this?"

**`occurred_at` is the fact's time, not the publish time.** Outbox relay delay, redelivery, and replay all mean publish time is not the event's time — and a consumer computing durations from publish times will get them wrong.

**`graph_node_id` makes the derivation explicit**: a consumer wanting authoritative detail follows it to the graph rather than treating the event payload as complete.

### 3.5 Subject grammar and tenancy

```
ai.v1.<tenant_id>.<namespace>.<entity>.<action>
```

| Token | Values |
|---|---|
| `ai.v1` | Bus protocol version — distinct from event schema versions |
| `<tenant_id>` | Always present. Enables tenant-scoped subscription and authorization |
| `<namespace>` | `runtime` for platform events; a plugin's namespace otherwise (§3.12) |
| `<entity>`, `<action>` | From §3.3 |

**Tenant in the subject is what makes isolation structural.** A consumer is authorized for a subject pattern; one bound to `ai.v1.T1.>` **cannot** receive tenant T2's events — enforced by the broker, not by a filter the consumer might forget ([ADR-0000 P14]).

| Concern | Approach |
|---|---|
| Streams | Per namespace, over `ai.v1.*.runtime.>` and per-plugin patterns. **Not per tenant** — thousands of streams do not scale |
| Consumer filtering | Durable consumers use filter subjects, including tenant |
| Cross-tenant consumers | Platform-internal only, explicitly authorized, and audited |
| Subject cardinality | Bounded — tenant count × a closed entity set |

### 3.6 The transactional outbox

> **A state change and its event commit together, or neither does.**

```mermaid
sequenceDiagram
    autonumber
    participant C as Component
    participant PG as Postgres
    participant R as Outbox relay
    participant J as JetStream

    C->>PG: BEGIN
    C->>PG: write state (graph node, memory, document…)
    C->>PG: insert outbox row (envelope + payload)
    C->>PG: COMMIT
    Note over PG: atomic — both or neither

    R->>PG: poll unpublished rows (ordered)
    R->>J: publish with msg-id = event_id
    J-->>R: ack
    R->>PG: mark published

    Note over R,J: crash between publish and mark →<br/>republished → JetStream dedups by msg-id<br/>within its window; consumers dedup beyond it
```

| Property | Value |
|---|---|
| Atomicity | State and outbox row in one transaction |
| Ordering | Relay publishes in outbox order per tenant and per aggregate |
| Duplication | Possible; bounded by broker dedup within a window, then consumer idempotency |
| Backlog | Bounded; a growing backlog is an alert, and a hard bound rejects new work rather than growing without limit |
| Broker unavailable | **Outbox retains**; publishing resumes on recovery. **State is unaffected** — §3.1's payoff |

**Direct publishing from application code is a defect.** A component that publishes outside the outbox can emit an event for a transaction that later rolled back, or fail to emit one for a transaction that committed. Both are silent and very hard to trace.

### 3.7 Delivery semantics

| Property | Guarantee |
|---|---|
| Delivery | **At-least-once** |
| Exactly-once | **Not offered** — same honest position as [07 §6] |
| Ordering | **Per subject.** No global or cross-entity ordering |
| Duplication | Possible from relay retry, redelivery, or replay |
| Redelivery | On negative-ack or ack timeout, with backoff, bounded by max deliveries |

#### 3.7.1 Consumer obligations

The bus cannot make a consumer correct; it can only give it what it needs.

| Obligation | Mechanism |
|---|---|
| **Be idempotent** | Deduplicate by `event_id`, or make handlers naturally idempotent |
| **Do not assume cross-entity ordering** | Only per-subject order is guaranteed |
| **Tolerate unknown event types** | Enables additive taxonomy growth |
| **Tolerate unknown payload fields** | Enables additive schema evolution (§3.9) |
| **Ack only after durable handling** | Acking before completion turns at-least-once into at-most-once |
| **Handle redelivery of a partially-processed event** | Because a crash mid-handler is normal |
| **Declare replay safety** | §3.10 |

**A consumer that is not idempotent is not conformant.** The platform provides a globally unique `event_id` and dedup within the broker's window; beyond that window — redelivery after a long outage, or replay — dedup is the consumer's. Stated plainly rather than implied, because the failure is silent double-processing.

### 3.8 Consumer model

| Concept | Semantics |
|---|---|
| **Durable consumer** | Named, with its own position; survives restarts |
| **Consumer group** | Several workers sharing one durable consumer; each message to one worker |
| **Ephemeral consumer** | For debugging and short-lived observation; no position retained |
| **Filter subject** | Restricts what a consumer receives; the authorization boundary |
| **Concurrency** | Bounded per consumer; ordering preserved within a subject |
| **Ack policy** | Explicit ack after durable handling |
| **Max deliveries** | Bounded; exceeded → DLQ (§3.11) |

**Plugin subscriptions** ([05 §3.1 #5]) are durable consumers with filter subjects the plugin declares, validated against its permissions at registration. A plugin cannot subscribe to another tenant's events, and cannot subscribe to another plugin's namespace unless granted.

### 3.9 Schema versioning and evolution

> **Consumers upgrade independently** ([ADR-0000 V9]).

| Change | Compatible? | Handling |
|---|---|---|
| Add an optional field | **Yes** | Consumers ignore unknown fields |
| Add a new event type | **Yes** | Consumers ignore unknown types |
| Remove a field | **No** | New `schema_version`; both published during a deprecation window |
| Change a field's type or meaning | **No** | Same |
| Rename an event type | **No** | New type; both published during the window |
| Tighten a constraint | **No** | Same |

**Dual publication is the migration mechanism.** During a window, both versions are published to the same subject with different `schema_version` values; consumers filter to the version they understand and migrate on their own schedule. The old version is retired only when telemetry shows no consumer is reading it ([ADR-0000 §6.1 rule 4]).

**Schemas are registered and validated at publish.** An event failing its declared schema is **rejected at the outbox**, not published — a malformed event on a durable bus is a permanent artifact that every consumer must handle forever.

### 3.10 Replay

> **Replay is an infrastructure capability and must not affect runtime correctness.**

| Use | Description |
|---|---|
| **New consumer bootstrap** | A consumer added today processes history from a chosen position |
| **Debugging** | Re-observe a sequence to reproduce a downstream issue |
| **Analytics backfill** | Populate a new derived dataset |
| **Recovery** | A consumer that lost its own state rebuilds its view |

#### 3.10.1 Replay safety

**Replay is targeted at a named consumer, never broadcast.** Re-publishing to every subscriber would re-trigger every side effect in the platform — notifications resent, indexes rewritten, workflows restarted.

| Consumer declares | Meaning | On replay |
|---|---|---|
| `replay_safe: true` | Handling is idempotent and side-effect-free, or effects are safely repeatable | **Eligible** |
| `replay_safe: false` | Handling has external side effects — notifications, third-party writes | **Excluded.** Cannot be a replay target |

| Rule | Rationale |
|---|---|
| Replay **never writes to the Execution Graph** | The graph is authoritative; replay is a read-side activity (§3.1) |
| Replay **never re-executes a run** | Run re-execution is [06 §3.14]'s replay — a different mechanism with different guarantees |
| Replayed events are **marked** in delivery metadata | A consumer may treat replay differently from live delivery |
| Replay is **rate-limited** | An unthrottled replay of days of history is a self-inflicted load spike |
| Replay is **audited** | Who replayed what, when, to which consumer |

**Two different things are called "replay" in this architecture, and conflating them would be serious:** [06 §3.14] and [07 §3.7] replay *execution* from the graph, deterministically, to reproduce a run. This section replays *distribution* from the bus, to feed a consumer. The first reconstructs state; the second re-delivers messages.

### 3.11 Dead-letter handling

| Stage | Behaviour |
|---|---|
| Handler failure | Negative-ack; redelivered with backoff |
| Max deliveries exceeded | Moved to the DLQ subject with the failure reason and delivery count |
| DLQ | Per consumer; retained; bounded; alerted on non-empty |
| Remediation | Operator inspects, fixes the consumer, and **redrives** — republishes to the original consumer |
| Poison message | An event that fails for every consumer indicates a producer defect, not a consumer one |

**A non-empty DLQ is an alert, not a metric.** Events reaching it are events nobody processed, and left unattended it becomes a place where problems are quietly stored rather than fixed.

### 3.12 Plugin events

> **The runtime never emits a domain-specific event. Plugins may, in their own namespace.**

| Aspect | Rule |
|---|---|
| Namespace | Declared in the plugin manifest ([05 §3.2.1]); **reserved and unique**; `runtime` is reserved to the platform |
| Publishing | Through the host service ([05 §3.5.1]), never directly to the broker |
| Envelope | Identical (§3.4). The platform stamps tenant, correlation, causation, and trace context |
| Payload | **Opaque to the platform** — validated against the plugin's declared schema, never interpreted |
| Subject | `ai.v1.<tenant>.<plugin-namespace>.<entity>.<action>` |
| Rate limits | Per plugin, per tenant |
| Subscription | Other plugins may subscribe only with a granted permission |

**The platform transports domain events without becoming domain-aware** — the same pattern as `ExternalRef` ([02 §3.9]). A `crm.opportunity.won` event flows through the bus with a full envelope, correct tenancy, tracing, and delivery guarantees, and **no platform code branches on it**. The banned-noun gate applies to the platform's taxonomy, not to plugin data passing through.

### 3.13 Volume management

Emitting every graph node would make the bus a second, worse copy of the graph.

| Class | Default | Rationale |
|---|---|---|
| Lifecycle — `run.*`, `workflow.*`, `approval.*`, `plugin.*` | **Always emitted** | Low volume, high value |
| Execution — `tool.*`, `capability.*`, `agent.*` | Always emitted | Moderate volume, high value for automation and analytics |
| Stage — `stage.*` | **Opt-in or sampled** | ~32 events per turn; the graph already has them in full |
| Memory, document | Emitted | Moderate volume; drives downstream indexing |
| Degradation, error, security-relevant | **Always emitted, never sampled** | Correctness- and safety-bearing |

| Control | Behaviour |
|---|---|
| Per-tenant subscription filtering | Consumers receive only what they subscribe to; production is still platform-wide |
| Sampling | Applies only to `stage.*`; **deterministic by run**, so a sampled run has all its stage events or none |
| Payload bounds | Large payloads by reference ([09 §3.11]) |
| Backpressure | Outbox backlog bounded; sustained pressure rejects new work rather than growing |

**Deterministic sampling by run is what makes sampled stage events useful.** Random per-event sampling would produce runs with holes, which is worse than no stage events at all — a partial trace invites wrong conclusions.

### 3.14 Broker: NATS JetStream

[ADR-0004], with the evaluation recorded here for the record. **The choice is settled; this documents why.**

| Criterion | JetStream | RabbitMQ |
|---|---|---|
| Operational footprint | Single lightweight binary; clustering built in | Heavier; Erlang runtime; more moving parts |
| Kubernetes fit | Native, straightforward | Workable, more configuration |
| Durable streams with replay | **First-class** — replay from position is core | Requires additional patterns or plugins |
| Consumer groups, filtering | Native filter subjects | Exchange and binding topology |
| Additional primitives | **KV and object store included** — collapses would-be dependencies | Separate systems needed |
| Complex routing topologies | Simpler model | **Stronger** — the main advantage |
| Per-message operational tooling | Adequate | **Stronger** |
| Go ecosystem fit | Native | Good |
| **Fit to this workload** | **Strong** — durable streams, replay, subject filtering, tenant subjects | Adequate; strengths lie elsewhere |

**RabbitMQ's genuine advantages — rich routing topologies and per-message operational tooling — are not what this workload needs.** The bus carries a closed taxonomy on a regular subject grammar, with replay as a first-class requirement. That is precisely JetStream's shape.

**The abstraction that keeps it replaceable:** components publish through the outbox and consume through a `EventConsumer` port ([03 §3.5.1]). No component imports a broker client, and no subject grammar detail leaks above the adapter ([ADR-0000 P2]).

### 3.15 Operations

| Concern | Approach |
|---|---|
| Retention | Per stream, by age and size; bounded |
| Replication | Clustered; replication factor per stream |
| Consumer lag | Monitored per consumer; alerting thresholds |
| Backlog | Outbox and broker backlog both monitored |
| Capacity | Sized from event rate × payload size × retention |
| Migration | Streams can be re-created and re-fed from the outbox where retention permits — **a further benefit of the graph being authoritative** |
| Disaster recovery | Broker loss is recoverable: the graph is intact and the outbox redrives what it retains |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Bus events **MUST NOT** mutate runtime state | No consumer writes to the graph | Import lint; contract test |
| I2 | Every event **MUST** be published through the transactional outbox | No direct broker publish from application code | Import lint; **crash-injection test between commit and publish** |
| I3 | State change and outbox row **MUST** commit atomically | One transaction | Crash-injection test |
| I4 | Every event **MUST** carry the full envelope (§3.4) | Schema validation at publish | Publish-path test |
| I5 | `event_id` **MUST** be globally unique | Generation scheme | Property test |
| I6 | Every event **MUST** carry a tenant, at any cardinality | Envelope requirement | Schema validation |
| I7 | Subject **MUST** include tenant; subscription **MUST** be authorized against it | Subject grammar + broker authorization | **Cross-tenant subscription test** |
| I8 | No runtime event type **MAY** name a business concept | Banned-noun gate | CI, blocking |
| I9 | The runtime entity set **MUST** be closed; additions require an ADR | Review | Taxonomy test |
| I10 | Events failing their declared schema **MUST** be rejected at the outbox, not published | Publish-time validation | Publish-path test |
| I11 | Consumers **MUST** be idempotent | Declared and tested per consumer | **Duplicate-delivery test per consumer** |
| I12 | Replay **MUST** target a named consumer, never broadcast | Replay API takes a consumer | API shape; contract test |
| I13 | `replay_safe: false` consumers **MUST NOT** be replay targets | Replay validates the declaration | Contract test |
| I14 | Replay **MUST NOT** write to the Execution Graph | No write path from consumers | Import lint |
| I15 | Replayed deliveries **MUST** be marked | Delivery metadata | Contract test |
| I16 | Plugin events **MUST** use the plugin's declared namespace | Host service stamps and validates | Contract test with a namespace violation |
| I17 | Plugin payloads **MUST NOT** be interpreted by the platform | No branching on plugin payload | Review; banned-branch check |
| I18 | Correctness- and safety-bearing events **MUST NOT** be sampled | Sampling policy excludes them | Sampling test |
| I19 | Stage-event sampling **MUST** be deterministic per run | Hash-based selection | Property test |
| I20 | No component **MAY** import a broker client | Adapter boundary | Import lint, blocking |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Broker unavailable | Publish failure | **Outbox retains**; state unaffected; publishing resumes on recovery | Distribution delayed | Outbox backlog depth |
| Broker unavailable, prolonged | Backlog bound | New work rejected rather than unbounded growth | Ingress throttled | Backlog alert — **pages** |
| Relay crashes between publish and mark | Restart | Republished; broker dedups within window; consumers dedup beyond | Duplicate delivery | Duplicate rate |
| Consumer slow | Lag monitor | Lag grows; alert; retention bounds how long recovery is possible | That consumer's view | Consumer lag |
| Consumer lag exceeds retention | Position unavailable | **Consumer must be replayed or reset** — data loss for that consumer's view only | That consumer | **Pages** — retention breach |
| Consumer fails an event repeatedly | Max deliveries | DLQ with reason | That event | DLQ non-empty — **alert** |
| Poison message failing all consumers | DLQ pattern across consumers | Indicates a **producer** defect | All consumers of that type | Cross-consumer DLQ correlation |
| Non-idempotent consumer receives a duplicate | **Not detectable by the platform** | Silent double-processing | Consumer-dependent | Only via that consumer's own checks — **the reason I11 is a conformance requirement** |
| Malformed event | Publish-time schema validation | **Rejected before publish** | None | `event.schema_invalid` — always a producer bug |
| Replay overwhelms consumers | Rate limiter | Throttled | Replay duration | Replay-rate metric |
| Plugin floods its namespace | Per-plugin rate limit | Throttled; sustained abuse quarantines the plugin ([05 §3.4]) | That plugin | Plugin publish rate |
| Subject cardinality explosion | Cardinality monitor | Bounded by the closed entity set; plugin namespaces capped | Broker memory | Subject count |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a derived distribution bus over an authoritative graph, outbox publication, at-least-once with consumer idempotency, targeted replay

**Gains:** broker loss never costs state; events and state cannot disagree; tenant isolation is enforced by the broker rather than by consumer discipline; replay serves consumers without touching runtime correctness; JetStream provides streams, replay, and DLQ from one dependency.

**Costs:** the outbox adds a write and a relay to every event-producing transaction; at-least-once pushes idempotency onto every consumer; dual publication during schema migrations; two things called "replay" that must be kept distinct in everyone's head.

**Accepted risks:** consumer idempotency is a contract the platform cannot enforce, and a non-idempotent consumer fails silently. Per-consumer duplicate-delivery testing (I11) is the mitigation, and it only covers consumers we control — a consuming application's own subscriber is beyond it.

### Rejected: making the bus the event store

**What it offered:** one log instead of two — no outbox, no derivation, and consumers reconstructing authoritative state directly. It is a coherent architecture and many systems use it.

**Why rejected:** it would couple runtime correctness to broker retention and availability. Bus retention would bound how long state exists; a broker outage would be a correctness incident rather than a distribution delay; and resizing or migrating the broker would become a state-migration project. The Execution Graph already exists as the authoritative record ([ADR-0021]), and having two candidates for "the truth" is worse than having one plus a derivation.

**What would change our mind:** nothing at this scale. The separation costs an outbox and buys operational freedom over the broker.

### Rejected: exactly-once delivery

**What it offered:** consumers would not need idempotency — removing the largest burden this design places on them.

**Why rejected:** exactly-once across a process boundary is approximated, never achieved. Claiming it would cause consumers to skip idempotency, and the first duplicate would be a silent correctness bug. Same position as [07 §6], for the same reason.

**What would change our mind:** nothing. The alternative is a guarantee we could not keep.

### Rejected: emitting an event for every graph node

**What it offered:** perfect symmetry — the bus mirrors the graph, no curation decisions, and any consumer can observe anything.

**Why rejected:** ~32 stage events per turn multiplied across tenants makes the bus expensive and noisy, and it would be a second, worse copy of a record that is already complete and authoritative. Consumers needing full detail follow `graph_node_id` to the graph.

**What would change our mind:** if consumers routinely need stage-level events, promoting them from opt-in to default is a configuration change, not an architectural one.

### Rejected: per-tenant streams

**What it offered:** clean isolation at the stream level, per-tenant retention, and simple per-tenant capacity reasoning.

**Why rejected:** thousands of streams do not scale operationally — each carries its own resources and management overhead. Tenant-in-subject with authorized filter subjects gives equivalent isolation at a fraction of the cost.

**What would change our mind:** a tenant with genuinely distinct retention or residency requirements is a candidate for a dedicated stream — an exception, not the model ([ADR-0005]'s siloed escape hatch applied to the bus).

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New runtime event type** | Extend the taxonomy | **ADR required** — the entity set is closed |
| **New event schema version** | New `schema_version`; dual-publish during migration | Old version retired only when unused |
| **New plugin namespace** | Declared in the manifest | Reserved, unique, rate-limited |
| **New consumer** | Durable consumer with a filter subject | Must declare idempotency and replay safety |
| **New DLQ remediation** | Redrive tooling | Must not bypass the consumer's idempotency |
| **Alternative broker** | Implement the publisher and consumer ports | Must provide at-least-once, per-subject ordering, durable positions, and replay |

**Deliberately not extensible:** outbox-only publication, the closed runtime entity set, tenant-in-subject, replay's read-side status, and the prohibition on consumers writing to the graph.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What retention is right per stream? Too short strands slow consumers; too long costs storage and lengthens replay | Determines how long a consumer can be down and still recover without replay | Platform | Measured in P2; needs [00 Q5] |
| ~~Q2~~ | ~~Direct bus subscription, or through the public API?~~ | — | ✅ **Resolved in [20 §3.2]: the bus stays internal.** Consumers subscribe via `EventService.Subscribe`, which hides the subject grammar, stream names, and broker identity — keeping [ADR-0000 P2] intact for the broker at the cost of one hop |
| Q3 | Is `stage.*` opt-in the right default, or should it be sampled-on by default so the data exists when needed? | Opt-in means the data is absent exactly when someone first wants it | Platform + [23] | Before P2 |
| Q4 | How is consumer idempotency verified for consumers outside our control? | I11 covers ours; a consuming application's subscriber is untested by us | Platform | [24], and consumer documentation |
| Q5 | Should plugin events be visible to other tenants' plugins ever, or is cross-tenant subscription categorically forbidden? | A categorical ban is simpler and safer; some integration patterns want it | Platform + [18] | [18], before P2 |

**Q2 is resolved in [20 §3.2].** Its reasoning is retained: Direct bus subscription would make the subject grammar and every event schema a **public, permanently-versioned contract** — a much larger commitment than the gRPC surface [04 §3.7.3] deliberately keeps small. My recommendation is that consuming applications subscribe through a public API surface that the platform controls, keeping the bus internal; but it is a product decision with real efficiency implications.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.12), P2 (§3.14), P6, P14 (§3.5), P21, V9 (§3.9), §6.1 deprecation
- [ADR-0004] JetStream · [ADR-0005] tenancy · [ADR-0017] API surface classification · [ADR-0021] execution graph · [ADR-0032] bus is distribution
- [02 §3.5] domain events (**amended by §3.3**) · [04 §3.6] communication rules · [05 §3.5.1] plugin host services · [06 §3.7] execution graph · [07 §3.8] workflow history · [16 §3.1.1] stream versus bus
- Forward: [18] subscription authorization · [22] broker topology and DR · [23] events as a telemetry source · [24] consumer conformance
- External: transactional outbox pattern · NATS JetStream semantics · CloudEvents envelope conventions

---

## Definition of done

**§3.14's broker choice is defensible against a reviewer who prefers RabbitMQ**, and §3.7.1 states consumer obligations concretely enough to review a consumer implementation against.

Secondary bars:
1. §3.1 makes the event-sourcing boundary unambiguous — no reader should conclude the bus is the state store.
2. §3.10's two meanings of "replay" are distinguished clearly enough that they are never conflated in later documents.
3. §3.6's outbox guarantees are testable by crash injection between commit and publish.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Establishes the bus as derived distribution over an authoritative graph ([ADR-0032]), the closed runtime taxonomy, the full envelope with causation and correlation, tenant-in-subject isolation, outbox-only publication, at-least-once with stated consumer obligations, targeted replay-safe replay, and the recorded JetStream evaluation | Pending |
