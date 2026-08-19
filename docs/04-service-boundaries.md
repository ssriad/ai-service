# 04 — Service Boundaries

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W1
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [02](02-domain-model.md), [03](03-hexagonal-architecture.md)
> **Depended on by:** [05], [17], [20], [21], [22] directly; every component document for placement
> **ADRs:** [ADR-0001] topology · [ADR-0002] plugin isolation · [ADR-0004] JetStream · [ADR-0017] API surface classification
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document decides **where the system is cut**: into modules, into processes, into services — and which contracts are **public and stable** versus **internal and changeable**.

It introduces **API surface classification** as a core architectural concept ([ADR-0017]). From this document forward, every gRPC contract in the platform is explicitly public or internal, and that classification determines its stability promise, its versioning discipline, its SDK generation, and who may depend on it.

**In scope:** the boundary rule and its test · module map · extraction criteria and seams · communication rules · **API surface classification and the enumerated public surface** · execution model (sync vs async) · statelessness · SDK strategy · transactional boundaries · ownership.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Layer placement within a module | [03] |
| RPC design, error model, metadata, interceptors | [20] |
| Proto style, breaking-change rules, buf configuration | [21] |
| Kubernetes manifests, scaling parameters | [22] |
| Plugin contract semantics | [05] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Modular monolith, seams pre-cut ([ADR-0001]) | Module boundaries must be real enough to extract along, without paying distribution cost now |
| One binary, four run modes ([01 §3.11.1]) | Process boundaries and service boundaries are **different things** (§3.1) |
| Out-of-process plugins ([ADR-0002]) | The plugin contract is an external contract from day one, and therefore public |
| Runtime owns no tenant configuration ([ADR-0000 P19]) | `ConfigurationProvider` is an **outbound** public contract — one the consumer implements |
| No user authorization ([ADR-0013]) | The public API takes asserted claims; it exposes no user or permission management |
| Capabilities resolved, never named ([ADR-0000 P17]) | Inter-plugin collaboration routes through the registry, never plugin-to-plugin |
| One tenancy model ([ADR-0000 P21]) | No boundary, contract, or SDK differs by tenant cardinality |
| Stability tiers already defined ([ADR-0000 §6]) | Surface classification **maps onto** those tiers rather than inventing a parallel scheme (§3.7) |

---

## 3. Design

### 3.1 Three kinds of boundary, deliberately distinguished

Conflating these is the most common source of confused architecture discussions, so they are named separately and used precisely throughout.

| Boundary | What it separates | Cost to cross | Changed by |
|---|---|---|---|
| **Module** | Capability ownership within one codebase | A function call | Refactoring |
| **Process** | Failure and scaling domains | A network hop, or an async handoff | Deployment configuration |
| **Service** | Independently owned, versioned, contracted units | A network hop **plus** a compatibility promise | An extraction ADR |

**A run mode is a process boundary, not a service boundary.** `runtime-api` and `runtime-workflow` are not two services — they are one service packaged as two deployments, sharing one codebase, one version, and one release. They communicate through durable state and the event bus, never through a private RPC between them.

This distinction is what makes [ADR-0001]'s "modular monolith with pre-cut seams" a real position rather than a slogan: **we take the process split now, because scaling profiles genuinely differ, and defer the service split until evidence demands it.**

### 3.2 The boundary rule

> **Every service boundary MUST be drawn around a capability the platform owns. A boundary drawn around a technical concern is rejected.**

For a domain-agnostic platform, "business capability" means **platform capability** — a coherent thing the runtime does for its consumers — not a business domain, which the platform never has ([ADR-0000 P1]).

**The test, applied to any proposed boundary:**

1. Can you name what the module *does for a consumer* in one sentence, without using an implementation noun? — "Executes durable, resumable work" passes. "Caches things" fails.
2. Does it own its data, or does it operate on someone else's? A boundary around behaviour with no data ownership is a layer, not a service.
3. Would a consumer notice if it were replaced with a different implementation of the same capability? If no, it is an implementation detail.
4. Does it have a coherent failure story? "This capability is unavailable" must be a sentence a consumer can act on.

| Legitimate boundary (capability) | Rejected boundary (technical concern) |
|---|---|
| Durable execution | A caching service |
| Knowledge ingestion and retrieval | A serialization service |
| Capability registration and resolution | A validation service |
| Model access and governance | A retry service |
| Conversation and turn management | A "core utilities" service |

**Why this rule matters more than it appears:** technical-concern boundaries produce services that everything depends on and nothing owns. They become distributed bottlenecks with no clear owner, and they are the standard failure mode of platform teams who split by layer instead of by capability.

#### 3.2.1 An honest tension, and its resolution

The four run modes were split by **scaling profile** — a technical concern — which appears to contradict §3.2.

The resolution is that §3.2 governs **service** boundaries, and run modes are process boundaries (§3.1). But the deeper point is that the split is legitimate *because the two happen to align*: each run mode also owns a coherent capability.

| Run mode | Capability it owns | Scaling driver |
|---|---|---|
| `api` | Synchronous conversation and turn execution | In-flight concurrency |
| `workflow` | Durable, resumable execution | Task-queue depth |
| `consumer` | Event-driven reaction and projection | Consumer lag |
| `ingest` | Knowledge ingestion | Job queue depth, CPU |

**Had they not aligned, the split would have been wrong** and we would have taken the scaling hit instead. A proposed fifth mode justified *only* by scaling — "a serialization worker" — is rejected by §3.2's test even though its scaling argument might be sound.

### 3.3 Module map

Modules are the unit of capability ownership. Each maps to bounded contexts from [02 §3.1] and packages from [03 §3.3].

```mermaid
flowchart TB
    subgraph public["Public surface — the only thing consumers see"]
        API["<b>AI Runtime API</b><br/><i>airuntime.v1</i><br/>Conversation · Run · Knowledge<br/>Memory · Capability · Tenant"]
    end

    subgraph modules["Internal modules — never exposed directly"]
        direction TB
        ORCH["<b>Orchestration</b><br/><i>turn execution, pipeline</i>"]
        PLAN["<b>Planning</b><br/><i>plan production, validation</i>"]
        BEH["<b>Behavior</b><br/><i>trigger eval, composition</i>"]
        AGENT["<b>Agency</b><br/><i>agent execution, delegation</i>"]
        DUR["<b>Durable Execution</b><br/><i>workflow runtime</i>"]
        REG["<b>Capability Registry</b><br/><i>registration, resolution</i>"]
        KNOW["<b>Knowledge</b><br/><i>ingestion, retrieval</i>"]
        MEM["<b>Memory</b><br/><i>tiers, summarization</i>"]
        GW["<b>Model Access</b><br/><i>routing, fallback, metering</i>"]
        CONV["<b>Conversation</b><br/><i>turns, messages, history</i>"]
    end

    subgraph external["External contracts"]
        CFG["<b>ConfigurationProvider</b><br/><i>airuntime.config.v1</i><br/>consumer implements"]
        PLG["<b>Plugin contract</b><br/><i>airuntime.plugin.v1</i><br/>plugin implements"]
    end

    API --> ORCH & CONV & KNOW & MEM & REG
    ORCH --> PLAN --> BEH
    ORCH --> AGENT
    ORCH --> DUR
    ORCH --> GW
    ORCH --> MEM
    ORCH --> KNOW
    PLAN --> REG
    REG --> PLG
    ORCH -.->|"never direct —<br/>always via registry"| PLG
    modules -.-> CFG

    style public fill:#e6f4ea,stroke:#137333,stroke-width:3px
    style modules fill:#f5f5f5,stroke:#999
    style external stroke-dasharray: 6 3
```

| Module | Capability (one sentence) | Owns data | Run modes | Extraction candidate? |
|---|---|---|---|---|
| **Orchestration** | Executes a conversational turn end to end | Run, Plan, Step, Invocation | api, workflow | No — the hub |
| **Planning** | Produces a validated, version-pinned plan from intent | — (operates on Run) | api | No |
| **Behavior** | Resolves and composes tenant Behaviors for a turn | — (configuration-derived) | api | No |
| **Agency** | Executes agents, delegation, and handoff | AgentActivation | api | No |
| **Durable Execution** | Executes long-running work that survives process death | WorkflowInstance, History | workflow, api (start only) | **Yes — first candidate** |
| **Capability Registry** | Registers, scopes, authorizes, and resolves capabilities | Capability, Plugin | all | Index only ([01 §6]) |
| **Knowledge** | Ingests external content and retrieves relevant context | Document, Chunk, Embedding | ingest, api | **Yes — ingestion half** |
| **Memory** | Remembers across and within interactions | MemoryRecord | api, consumer | No |
| **Model Access** | Routes, governs, and meters all model traffic | — (cost ledger only) | api, workflow, ingest | Possible — see §3.5 |
| **Conversation** | Records what was said, by whom, in what order | Conversation, Turn, Message | api | No |

### 3.4 Extraction criteria

A module becomes a service only when it satisfies **at least two** of these, with evidence:

| # | Criterion | Evidence required |
|---|---|---|
| E1 | **Divergent scaling profile** that run-mode separation cannot address | Load data showing the module's resource curve differs from its co-residents *within the same run mode* |
| E2 | **Independent release cadence** | A record of changes blocked or delayed by shared-release coordination |
| E3 | **Isolation requirement** | A failure or security case where in-process co-residence is genuinely unacceptable |
| E4 | **Distinct team ownership** | A team that owns the module and is measurably slowed by shared-repository coordination |
| E5 | **Different technology need** | A requirement that the module cannot meet in the shared runtime |
| E6 | **Reuse beyond this platform** | A second, credible consumer outside the runtime |

**Two are required because any one alone is usually solvable more cheaply.** Scaling alone is usually a run mode. Release cadence alone is usually a feature flag. Team ownership alone is usually a code-ownership file.

**Extraction is not free and the cost is stated up front:** a new deployment, a new internal gRPC contract with its own compatibility obligation, distributed tracing across a new hop, a new failure mode, and a new page in the on-call runbook. [ADR-0001]'s position is that this cost is worth paying on evidence and not before.

### 3.5 The seams

A seam is a module boundary deliberately shaped so extraction is a packaging change rather than a rewrite. What keeps a seam honest:

| Property | How it is maintained |
|---|---|
| No shared mutable state across the seam | Modules communicate through their own ports ([03 §3.5]) |
| No shared database tables | Each module owns its tables; cross-module reads go through the owning module |
| No transaction spans the seam | Cross-module consistency is eventual, via events ([02 §3.3.3]) |
| Interface is already coarse | A seam crossed by chatty calls would become a latency problem on extraction |
| Failure across the seam is already handled | Callers already treat it as fallible |

**Ranked extraction candidates:**

1. **Durable Execution** — strongest. It already communicates only through Postgres and JetStream, never a synchronous call ([01 §3.7.2]). Extraction means changing how it is deployed, not how it is called. E1 and E3 are plausible at scale.
2. **Knowledge ingestion** — strong. Already asynchronous and job-driven, CPU-bound, and cleanly separable from the retrieval half. E1 and E5 plausible if embedding moves to specialized hardware.
3. **Model Access (gateway)** — moderate, and interesting: E6 is the driver. If other systems in the organization want governed, metered LLM access, the gateway is the reusable piece. Its seam is already clean because it is a port.
4. **Capability Registry's semantic index** — narrow. Only the index extracts, not the resolver ([01 §6]).

Everything else is not a candidate: the orchestration, planning, behavior, and agency modules are chatty with each other by nature, and separating them would convert function calls into network hops on the latency-critical path with no isolation benefit.

### 3.6 Communication rules

> **Internal modules communicate through interfaces. External services communicate only through gRPC contracts.**

| From → To | Mechanism | Rule |
|---|---|---|
| Module → Module (same process) | Go interface ([03 §3.5]) | Never a network call. Never a shared struct — ports only |
| Module → Module (different run mode) | **Durable state + event bus** | Never a private RPC. This is what keeps run modes from becoming implicit services |
| Consumer → Runtime | gRPC, `airuntime.v1` | Public, stable (§3.7) |
| Runtime → Consumer | gRPC, `airuntime.config.v1` | Public, stable. Consumer implements |
| Runtime → Plugin | gRPC, `airuntime.plugin.v1` | Public, frozen wire format |
| Plugin → Runtime | gRPC, `airuntime.plugin.v1` host services | Public. **The only path a plugin has inward** |
| Plugin → Plugin | **Forbidden directly** | Routes through the Capability Registry and runtime orchestration (§3.6.1) |
| Service → Service (extracted) | gRPC, `airuntime.internal.*` | Internal, unstable (§3.9) |

#### 3.6.1 Inter-plugin collaboration

A plugin that needs another plugin's capability does **not** call it. It requests a capability from the runtime, and the runtime resolves and invokes it.

```mermaid
sequenceDiagram
    autonumber
    participant P1 as Plugin A
    participant H as Runtime<br/>Host Service
    participant R as Capability<br/>Registry
    participant P2 as Plugin B

    P1->>H: ResolveCapability(requirement, narrowed ctx)
    Note over H,R: full authorization, budget,<br/>tracing, audit apply
    H->>R: resolve — scoped by the ORIGINAL principal
    R-->>H: authorized candidates, version-pinned
    H-->>P1: binding (opaque handle)
    P1->>H: InvokeCapability(binding, args)
    H->>P2: invoke (narrowed ctx, deadline)
    P2-->>H: result
    H-->>P1: result

    Note over P1,P2: Plugin A never learns Plugin B's<br/>address, identity, or existence
```

**Four properties this buys, none of which survive direct plugin-to-plugin calls:**

1. **Authorization is never bypassed.** The resolution is scoped by the original principal, so Plugin A cannot reach a capability the caller lacks — no confused-deputy escalation.
2. **Budgets, deadlines, and depth limits apply** to the inner call ([ADR-0000 P6]).
3. **The whole chain is traced, audited, and cost-attributed** as one operation.
4. **Plugins stay mutually anonymous**, so a plugin cannot develop a hard dependency on another plugin's presence — which would make the catalogue's composition load-bearing.

Recursion is bounded by the same depth limit as agent delegation ([01 §3.10]), and [01 §3.6.1 Rule 1] still holds: the chain returns through the runtime rather than extending the synchronous hop count.

---

### 3.7 API surface classification

**A core architectural concept from this document forward** ([ADR-0017]). Every gRPC contract is classified, and the classification is visible in the proto package path itself.

The classification **maps onto the existing stability tiers** ([ADR-0000 §6]) rather than introducing a parallel scheme — a second stability vocabulary would guarantee the two drift apart.

| Class | Proto package shape | Tier | Who depends on it | Compatibility promise | SDK generated |
|---|---|---|---|---|---|
| **Public — inbound** | `airuntime.v1` | T1 | Consuming applications | Backward compatible for the life of `v1`; 12-month deprecation window | **Yes** |
| **Public — outbound** | `airuntime.config.v1` | T1 | Consumers *implement* this | **Additive only.** Existing implementations keep working across every minor version | Yes — server stubs |
| **Public — plugin** | `airuntime.plugin.v1` | T0 wire / T1 surface | Plugin authors | Wire format frozen within a major; ABI range `[N-1, N]` ([ADR-0000 V2]) | Yes — plugin SDK |
| **Internal** | `airuntime.internal.<module>.v1` | T2 | Runtime services only | **None.** May change in any minor version | **Never** |

#### 3.7.1 The rules

1. **Package path is the classification.** Anything under `airuntime.internal.` is internal; everything else is public. There is no metadata to consult and no annotation to forget — the import path tells you.
2. **Internal contracts are never code-generated into any SDK.** This is the enforcement that makes classification real rather than advisory: an internal service that no SDK exposes cannot accidentally acquire external consumers.
3. **Internal services are not served on the public listener.** Separate listener, separate port, network-policy restricted, mTLS with runtime service identity only ([22 §3]).
4. **Breaking-change detection runs on public packages, blocking; on internal packages, advisory** ([21 §6]).
5. **A public contract may not expose an internal type.** Not in a field, not in a nested message, not transitively. Mechanically checked by import analysis on the proto graph.
6. **Promotion is one-way and deliberate.** Internal → public requires an ADR and evidence: two independent consumers and one release cycle without a break ([ADR-0000 §6.1 rule 2]). **Demotion is a breaking change** and follows the full deprecation policy.

#### 3.7.2 What the public API deliberately does not expose

> **Only a small, stable public API is exposed. Internal components are never exposed directly.**

```mermaid
flowchart TB
    CONSUMER["Consuming Application"]

    subgraph pub["Public API — airuntime.v1"]
        SVC["Conversation · Run · Knowledge<br/>Memory · Capability · Tenant"]
    end

    subgraph hidden["Never exposed — no RPC, no SDK, no port"]
        direction LR
        H1["Planner"]
        H2["Workflow Engine"]
        H3["Capability Registry<br/><i>internals</i>"]
        H4["AI Gateway"]
        H5["Memory tiers"]
        H6["Behavior Resolver"]
        H7["Orchestrator<br/>pipeline"]
    end

    CONSUMER --> SVC
    SVC --> hidden
    CONSUMER -.->|"❌ no path exists"| hidden

    style pub fill:#e6f4ea,stroke:#137333,stroke-width:3px
    style hidden fill:#fce8e6,stroke:#c5221f,stroke-dasharray: 6 3
```

**Why this is a hard rule rather than a preference:** every exposed internal becomes a compatibility obligation forever. Exposing the planner means the plan IR becomes a public schema and can never be refactored. Exposing the gateway means our routing policy becomes an API. Exposing workflow internals means history format becomes a contract.

**The specific temptation and its answer:** a consumer wanting to "just call the planner directly" or "just query the gateway for a model list" is asking us to trade our ability to evolve for their convenience. The answer is a purpose-built public operation that expresses the *need* — not a hole through to the internal. If the need is real and recurring, it earns a public RPC designed for the purpose, which we can then implement however we like.

#### 3.7.3 The public API surface

Deliberately small. Six services; every RPC is here because a consumer genuinely needs it, not because a component exists.

| Service | RPCs | Notes |
|---|---|---|
| **ConversationService** | `CreateConversation`, `GetConversation`, `ListTurns`, `DeleteConversation` | Conversation lifecycle and history. Deletion satisfies erasure obligations ([11 §11]) |
| **RunService** | `StartRun`, `StreamRun` (server-streaming, **resumable from sequence**), `GetRun`, `CancelRun` | The primary execution surface. `StartRun` serves both sync and async ([§3.10]) |
| **KnowledgeService** | `RegisterSource`, `IngestDocuments`, `GetIngestionJob`, `DeleteDocuments`, `ReindexSource` | All ingestion operations are asynchronous and return a job handle |
| **MemoryService** | `QueryMemory`, `DeleteMemoryScope`, `ExportMemory` | Read, erase, export. **No write RPC** — memory is produced by the runtime, not supplied ([02 §1.1]) |
| **CapabilityService** | `ListCapabilities`, `DescribeCapability` | **Read-only**, tenant- and principal-scoped. Lets a consumer render what is available without exposing the registry |
| **TenantService** | `GetTenantStatus`, `SuspendTenant`, `ExportTenantData`, `DeleteTenant` | **No `CreateTenant`.** A tenant exists when `ConfigurationProvider` answers for it — creation is the consumer's act, not ours ([ADR-0000 P19]) |

Two absences are deliberate and worth stating:

- **No user, role, or permission RPCs** ([ADR-0013]).
- **No configuration RPCs.** Configuration flows *inward* from the consumer; there is nothing for them to set here ([ADR-0000 P19]).

### 3.8 Internal contracts

**The internal gRPC surface is currently empty, and that is a design statement, not an omission.**

At P1 no runtime module calls another over the network. Run modes communicate through Postgres and JetStream ([§3.6]). Therefore `airuntime.internal.*` contains nothing.

**Consequently: the appearance of the first internal contract is evidence that an extraction has occurred**, and it requires the extraction ADR that §3.4 demands. This makes an otherwise-invisible architectural drift visible in the proto tree — someone adding an internal service is making a service-boundary decision, and the package path forces them to say so.

When internal contracts do appear, they carry no compatibility promise (T2), are never in an SDK, and are served on a separate, network-restricted listener.

---

### 3.9 Execution model

> **Both synchronous request/response and asynchronous workflow execution are supported. Long-running operations always execute asynchronously.**

```mermaid
flowchart TD
    START["Consumer initiates work"] --> Q1{"Can it complete within<br/>a request deadline<br/>(≤60s)?"}
    Q1 -->|No| ASYNC["<b>Asynchronous</b><br/>durable workflow"]
    Q1 -->|Yes| Q2{"Must it survive<br/>client disconnect?"}
    Q2 -->|Yes| ASYNC
    Q2 -->|No| Q3{"Does the consumer need<br/>incremental output?"}
    Q3 -->|Yes| STREAM["<b>Synchronous streaming</b><br/>server-streaming RPC"]
    Q3 -->|No| SYNC["<b>Synchronous unary</b>"]

    ASYNC --> AR["Returns a handle immediately.<br/>Progress via StreamRun or events.<br/>Survives process death."]
    STREAM --> SR["Token and stage events.<br/>Resumable from sequence.<br/>Detaches if durable."]

    style ASYNC fill:#fff4e5,stroke:#e8710a
    style STREAM fill:#e8f0fe,stroke:#1a73e8
```

**Always asynchronous, without exception:**

| Operation | Why |
|---|---|
| Knowledge ingestion and indexing | Unbounded in document count and time |
| Embedding generation (batch) | CPU-bound, batched, minutes to hours |
| Reindexing on embedding-model change | Potentially hours; must survive restarts ([12 §6]) |
| Multi-step agentic workflows with human-in-the-loop | Waits on humans, who take arbitrarily long |
| Scheduled and recurring jobs | No caller is waiting by definition |
| Batch runs over many inputs | Unbounded in input count |
| Tenant data export and deletion | Unbounded in data volume |

**The rule behind the list:** *if its duration is bounded by anything other than the platform's own budget — document count, human response time, a schedule — it is asynchronous.* A synchronous operation whose duration a caller cannot predict is a timeout waiting to happen.

**Both models share one execution path.** An async run is a synchronous run that outlived its request ([02 §3.4.2] `Detached`). The consumer calls `StartRun` either way; the difference is whether they hold the stream. This is why there is no separate "batch API" — a separate path would be a second, less-tested implementation of the same thing.

### 3.10 Statelessness

> **Runtime instances are stateless and horizontally scalable. Durable state belongs only to dedicated persistence components.**

**The precise definition** — because "stateless" is often asserted loosely: *a runtime process holds no state whose loss changes the correctness of any operation.* Losing a pod may cost latency, an in-flight stream's continuity, or cache warmth. It may never cost committed work, correctness, or data.

| In-process, permitted | Why it is not state |
|---|---|
| Configuration cache L1 ([01 §3.12.3]) | Derived, reconstructible from `ConfigurationProvider` |
| Behavior trigger embeddings | Derived from configuration |
| Connection pools, prepared statements | Infrastructure handles |
| In-flight request context | Scoped to a request that dies with the process, and the client retries |
| Capability descriptor cache | Derived from the registry in Postgres |

| Forbidden in-process | Where it lives instead |
|---|---|
| Conversation or turn state between requests | Postgres |
| Workflow instance state | Postgres, event-sourced |
| Stream resume buffers | Redis ([16 §6]) |
| Task leases | JetStream + Postgres |
| Experiment or A/B bucket assignment | **Nowhere** — computed deterministically ([01 §3.13.3]) |
| Rate-limit counters | Redis |
| Session affinity of any kind | **Nowhere** — no request may require a specific pod |

**No sticky sessions, anywhere.** A consumer reconnecting to a stream may land on any pod and resume from sequence ([16 §6]). This is what makes rolling deploys, autoscaling, and spot-instance eviction ordinary rather than disruptive.

**The test:** kill any pod at any moment. Committed work completes; in-flight streams resume elsewhere; no consumer sees a correctness error. [24 §12] runs this as chaos testing rather than asserting it.

### 3.11 SDK strategy

> **Every public gRPC service has generated SDKs. Public APIs are designed for external consumers, not just internal callers.**

| Language | Priority | Scope |
|---|---|---|
| **Go** | P1 — first, and the reference | Client SDK, `ConfigurationProvider` server stubs + reference implementation, plugin SDK |
| **TypeScript** | P2 | Client SDK, `ConfigurationProvider` stubs |
| **Python** | P3 | Client SDK, plugin SDK |
| **Java** | P4 | Client SDK, `ConfigurationProvider` stubs |
| **.NET** | P4 | Client SDK |

**Rules:**

1. **SDKs are generated from public proto packages only.** An internal package in an SDK is a build failure — this is what makes §3.7.1 rule 2 enforceable rather than aspirational.
2. **SDK version tracks API version**; it is not an independent versioning surface. An SDK's major version equals its API package version. This deliberately keeps [ADR-0000 §9.1] at eleven surfaces rather than adding five more.
3. **Hand-written ergonomics over generated stubs.** Generated clients are correct but unpleasant; each SDK adds a thin idiomatic layer — streaming iterators, retry defaults, typed errors from the platform taxonomy, resumable-stream helpers.
4. **Every SDK ships the resume helper.** Stream resumption ([16 §6]) is correct-but-fiddly; if every consumer implements it by hand, most will implement it wrong.
5. **Every SDK runs the same conformance suite** against a reference server, so behaviour does not diverge by language ([24 §3]).

**"Designed for external consumers" in practice** — the API is reviewed against criteria that internal-only APIs routinely fail:

- Can a consumer use it without reading platform source?
- Are errors actionable without knowing our internals? ([20 §4])
- Are the defaults right for someone who has not read the documentation?
- Does one operation require a specific sequence of other calls? If so, that sequence should be one operation.
- Does any field name leak an internal concept a consumer should not need to learn?

### 3.12 Transactional boundaries

| Boundary | Consistency | Mechanism |
|---|---|---|
| Within an aggregate ([02 §3.3]) | Strong, transactional | One Postgres transaction |
| Across aggregates in one module | **Eventual** | Transactional outbox → event ([17 §6]) |
| Across modules | **Eventual** | Events. No distributed transaction, ever |
| Across run modes | **Eventual** | Durable state + JetStream |
| Runtime ↔ Plugin | **No shared transaction** | Compensation where needed ([07 §8]) |
| Runtime ↔ Consumer | **No shared transaction** | Idempotency keys ([20 §2]) |

**No two-phase commit anywhere.** Where atomicity across a boundary is genuinely required, the answer is a saga with explicit compensation ([07 §8]), which is visible and debuggable, rather than a distributed transaction, which is neither.

### 3.13 Ownership and change management

| Unit | Owner | Change requires |
|---|---|---|
| Public API (`airuntime.v1`) | Platform, with consumer review | Additive-only; deprecation policy for anything else |
| `ConfigurationProvider` contract | Platform, with **mandatory** consumer review | Additive only — consumers implement it ([ADR-0000 §6.1 rule 6]) |
| Plugin contract | Platform, with plugin-author review | ABI version bump; range compatibility |
| Internal contracts | Platform alone | Nothing beyond normal review |
| Module internals | Platform alone | Nothing beyond normal review |
| A new module | Platform | Architecture review against §3.2 |
| A new service (extraction) | Platform | **ADR** with §3.4 evidence |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every service boundary **MUST** pass §3.2's four-part test | Architecture review | Review, ADR requirement |
| I2 | Modules in the same process **MUST NOT** communicate over the network | No internal listener in `api` mode at P1 | Import lint ([03 I3]); absence of internal protos |
| I3 | Run modes **MUST NOT** communicate via private RPC | Durable state + bus only | Absence of `airuntime.internal.*`; trace-topology assertion |
| I4 | No internal component **MAY** be reachable from the public API | Public protos reference no internal type | Proto import analysis, blocking ([21 §6]) |
| I5 | Internal protos **MUST NOT** appear in any generated SDK | SDK generation targets public packages only | SDK build gate |
| I6 | Internal services **MUST NOT** be served on the public listener | Separate listener + NetworkPolicy | Deployment test; port scan in CI |
| I7 | Plugins **MUST NOT** call other plugins directly | No plugin receives another's address; host mediates | Network policy; plugin conformance suite ([05 §12]) |
| I8 | A plugin-initiated capability request **MUST** be authorized against the **original** principal | Host resolves with the inherited, narrowed context | Security test: plugin cannot reach a capability the caller lacks |
| I9 | Operations without a bounded duration **MUST** be asynchronous | Sync RPCs carry a hard deadline; §3.9's list is normative | Review; latency SLO breach detection |
| I10 | No runtime process **MAY** hold state whose loss changes correctness | Design review + chaos testing | [24 §12] pod-kill test |
| I11 | No request **MAY** require a specific pod | No affinity, no sticky sessions | Chaos test: route every request to a random pod |
| I12 | Cross-module writes **MUST NOT** share a transaction | Repositories are per-module | Repository contract tests |
| I13 | Promotion of an internal contract to public **MUST** require an ADR | Review checklist; package move is visible in diff | Review |
| I14 | Every public RPC **MUST** have an SDK method in every shipped SDK | SDK conformance suite | [24 §3] |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| An internal contract is added without an extraction ADR | Proto tree review; new `airuntime.internal.*` package | **Blocked in review.** The package path makes it visible | — | PR review |
| A public API leaks an internal type | Proto import analysis | Build fails | — | CI |
| A consumer depends on undocumented behaviour of a public RPC | Support escalation after a change | Compatibility incident despite technical conformance | One consumer | Post-hoc; mitigated by conformance suites defining behaviour ([24 §3]) |
| A plugin attempts a direct call to another plugin | NetworkPolicy denial | Connection refused; recorded as a policy violation | That plugin | `plugin.policy_violation` — **investigated as a security event** |
| A long-running operation is implemented synchronously | Deadline exceeded under real load | Client timeouts; work lost | Every caller of that operation | p99 latency breach; §3.9 review |
| A runtime process accumulates state | Correctness errors after pod loss | Lost work or inconsistent results | Requests on that pod | Chaos test catches pre-production ([24 §12]) |
| A module boundary erodes — direct table access across modules | Schema-ownership review | Extraction becomes a rewrite; seam is lost | Architectural, slow-acting | Schema ownership check in CI |
| An extraction is done on one criterion | Review | Distribution cost with no benefit; likely reverted | Operational complexity | §3.4 requires two, with evidence |
| SDK drift between languages | Cross-language conformance suite | Consumers in different languages see different behaviour | Consumers in the lagging language | [24 §3] conformance failure |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: one service, four processes, ten modules, an empty internal API surface

**Gains:** compile-time coupling between modules with runtime isolation between scaling profiles; a public surface small enough to keep stable; extraction seams that are real because nothing crosses them synchronously; the appearance of the first internal contract is a visible, reviewable event.

**Costs:** modules cannot be released independently; a single repository and a single release train; the module boundary is maintained by lint and review rather than by the network's brute enforcement.

**Accepted risks:** module boundaries erode more easily than service boundaries because violating one is a legal function call, not a network hop someone must build. §3.5's properties and I12's per-module repositories are the defence, and they are weaker than a network partition would be. This is the honest cost of [ADR-0001].

### Rejected: a service per module

**What it offered:** boundaries enforced by the network rather than by discipline; independent scaling, release, and ownership per capability; the textbook microservices posture.

**Why rejected:** ten services before one production consumer means paying distribution cost — partial failure between every module pair, distributed tracing across ten hops, ten pipelines, version skew across ten contracts — in exchange for flexibility we have no evidence of needing. Worse, the modules that would be split (orchestration, planning, behavior, agency) are chatty by nature and on the latency-critical path; separating them converts function calls into network hops for no isolation gain.

**What would change our mind:** §3.4's criteria, met with evidence, per module. Durable Execution first.

### Rejected: exposing internal components as internal-but-documented APIs

**What it offered:** consumers who want deeper integration get it; support burden drops because they self-serve; some genuinely reasonable requests get satisfied immediately.

**Why rejected:** "internal but documented" becomes public within two quarters. Someone depends on it, an incident traces to a change in it, and the compatibility promise arrives retroactively without ever being decided. The stability tiers ([ADR-0000 §6]) exist to make that decision explicit and up-front rather than emergent.

**What would change our mind:** a recurring, well-specified consumer need. The answer is then a purpose-built **public** RPC expressing the need — designed, versioned, and SDK'd — never a hole through to the internal.

### Rejected: separate batch and streaming APIs

**What it offered:** each optimized for its access pattern; a simpler synchronous API unburdened by durability concerns.

**Why rejected:** two paths through the same logic, one of which is always less tested. The async case is not a different operation — it is the same run that outlived its request ([02 §3.4.2]). One `StartRun` with an optional held stream keeps a single implementation on a single path.

**What would change our mind:** if batch semantics genuinely diverge — different budgeting, different failure aggregation, different result delivery — a distinct API would be honest rather than duplicative.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New module** | New package under `internal/app/` | Must pass §3.2's test; owns its data; no shared transactions |
| **New run mode** | New composition root ([03 §3.7]) | Must own a coherent capability, not merely a scaling profile (§3.2.1) |
| **New public RPC** | New method in an `airuntime.v1` service | Must serve a consumer need expressible without internal concepts; additive only; SDK method in every language |
| **New public service** | New service in `airuntime.v1` | ADR required. Justify why an existing service is the wrong home |
| **Extracted service** | New `airuntime.internal.<module>.v1` package + deployment | **ADR with §3.4 evidence, two criteria minimum** |
| **New SDK language** | New generation target from public packages | Must pass the cross-language conformance suite |

**Deliberately not extensible:** the public/internal classification scheme, the rule that internals are never exposed, the prohibition on direct plugin-to-plugin calls, and statelessness. These are the boundaries; changing them is an ADR.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Should `CapabilityService` expose descriptors in full, or a reduced projection? Full descriptors let consumers build rich UIs but make the descriptor schema a public contract | Making it public constrains [05]'s ability to evolve the descriptor — the platform's highest-churn schema early on | Platform | [05 §3.1], [20] |
| Q2 | Is `TenantService.ExportTenantData` synchronous-with-handle or a knowledge-style job? Volume is unbounded | Getting it wrong means a timeout on the operation most likely to be needed under legal pressure | Platform | [19 §8] |
| Q3 | Do `runtime-consumer` and `runtime-workflow` remain separate run modes? Both are queue-driven; §3.2.1's capability test passes for each, but only barely (inherited [01 Q4]) | Merging simplifies operations; keeping them separate is already done and cheap to retain | Platform | Settle during P1 |
| Q4 | Should the plugin SDK be generated from the same protos as the client SDK, or is the plugin surface different enough to warrant its own generation pipeline? | Shared generation risks plugin authors reaching client-only APIs | Platform | [05 §12] |
| Q5 | What is the scale envelope at 12 months? (inherited [00 Q5], [01 Q5]) | Directly determines whether Durable Execution or Knowledge extracts first, and when | Product owner | Still open — needed for §3.5 sequencing |

**Q5 remains the most consequential open item across W1.** §3.4's criteria are evidence-based by design, and without a scale envelope the extraction sequencing in §3.5 is reasoned rather than measured.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — §6 stability tiers (mapped in §3.7), P1 (§3.2), P6 (§3.6.1), P13 (§3.11), P17 (§3.6.1), P19 (§3.7.3), P21
- [ADR-0001] topology · [ADR-0002] plugin isolation · [ADR-0004] JetStream · [ADR-0017] API surface classification
- [01 §3.3] containers · [01 §3.6] communication · [01 §3.11.1] run modes
- [02 §3.1] bounded contexts → modules · [02 §3.3.3] cross-aggregate consistency
- [03 §3.3] package layout · [03 §3.5] ports
- External: *Building Microservices* (Newman) on extraction criteria · Google API Design Guide · Kubernetes API stability levels

---

## Definition of done

**For any proposed new component, §3.2 and §3.4 yield a defensible in-process-or-service answer without further debate** — and for any gRPC contract, §3.7 yields an unambiguous public-or-internal classification visible in its package path.

Secondary bar: §3.7.3's public surface is small enough that a consumer can read it in one sitting, and no RPC in it exposes a concept a consumer would have to learn our internals to understand.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Introduces API surface classification ([ADR-0017]); records the boundary rule, execution model, statelessness definition, and SDK strategy | Pending |
