# 03 — Hexagonal Architecture

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W1
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [02](02-domain-model.md)
> **Depended on by:** [04], [05], [24], [25] directly; every component document for placement rules
> **ADRs:** [ADR-0007] explicit DI · [ADR-0012] ExecutionContext · [ADR-0016] tenancy
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document states **the layering law and how it is mechanically enforced**. It answers, for any file in the repository: which layer does it belong to, what may it import, who constructs it, and how is a violation caught by a machine rather than by a reviewer.

**In scope:** layer definitions · the dependency rule as an enforceable predicate · repository layout · `ExecutionContext` placement · the port catalogue · adapter conventions · dependency injection and composition roots · cross-cutting decoration · anti-corruption layers · CI enforcement.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| What the components do | [05]–[19], [27] |
| Which components deploy together | [04] |
| Go style, error taxonomy, naming, concurrency conventions | [25] |
| Test strategy (this document names the seams; [24] uses them) | [24] |

**Why this document exists at all:** [ADR-0000 P2] and P4 are only as real as their enforcement. A layering rule maintained by review discipline decays — it fails silently, one reasonable exception at a time, and by the time it is visibly broken it is too expensive to fix. **Every rule in this document is either machine-checked or explicitly marked as review-enforced**, and §9 lists them all.

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| No framework lock-in, including ours ([ADR-0000 P13]) | No reflection container, no code generation for wiring, no framework base types in the domain |
| Explicit over implicit ([ADR-0000 P12], [ADR-0007]) | Constructor injection at a single composition root per run mode |
| Provider agnosticism is a contract ([ADR-0000 P2]) | Vendor names confined to adapter packages, enforced by import linting |
| Mandatory `ExecutionContext` ([ADR-0000 P18]) | Needs a layer home that does not violate the dependency rule (§3.4) |
| One binary, four run modes ([01 §3.11.1]) | Four composition roots sharing one component graph |
| One tenancy model ([ADR-0000 P21]) | Tenancy model appears exactly once, as an adapter choice in the composition root |
| Generated protobuf types exist | They are adapter-layer types and must never reach the domain ([21 §7]) |

---

## 3. Design

### 3.1 Layers

Five layers. The count is deliberate: fewer collapses meaningful distinctions, more produces layers nobody can name the purpose of.

```mermaid
flowchart TB
    subgraph L5["Composition Root — knows everything, is known by nothing"]
        CR["runtime/*: builds the graph, chooses adapters, owns lifecycle"]
    end
    subgraph L4["Adapters — implement ports, speak to the outside"]
        ADP["grpc · config · llm · vector · store · cache · bus · plugin · telemetry"]
    end
    subgraph L3["Ports — interfaces, defined by their consumers"]
        PRT["declared inside the application package that uses them"]
    end
    subgraph L2["Application — use cases, orchestration of domain + ports"]
        APP["orchestrator · planner · behavior · agent · workflow · retrieval · memory · gateway"]
    end
    subgraph L1["Domain — pure, dependency-free"]
        DOM["conversation · execution · workflow · agent · capability · knowledge · memory · shared"]
    end

    CR --> ADP
    CR --> APP
    ADP -->|"implements"| PRT
    APP -->|"declares + depends on"| PRT
    APP --> DOM
    ADP -->|"maps to/from"| DOM

    style L1 fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style L5 fill:#f5f5f5,stroke:#999
```

| Layer | Contains | May import | Must never import |
|---|---|---|---|
| **L1 Domain** | Entities, value objects, aggregates from [02], domain invariants, state machines, domain errors | Standard library, and a strictly limited set of pure utility modules (§3.2.1) | Anything in L2–L5. No ports, no `ExecutionContext`, no generated code, no third-party libraries |
| **L2 Application** | Use cases, pipeline stages, orchestration logic, port declarations | L1, L3 (its own ports), `platform/` primitives | L4 adapters, generated protobuf, any vendor SDK |
| **L3 Ports** | Interfaces, declared **inside the consuming L2 package**, not centrally | L1, `platform/` | L4, vendor types in signatures |
| **L4 Adapters** | Port implementations, wire mapping, vendor SDK usage, generated code consumption | L1 (to map to/from), L3 (to implement), vendor SDKs, generated code | Other adapters (§3.6.3), L2 use cases, L5 |
| **L5 Composition Root** | Wiring, adapter selection, lifecycle, configuration binding, run-mode assembly | Everything | — (nothing imports it) |

### 3.2 The dependency rule as an enforceable predicate

Stated so it can be a lint configuration rather than a principle:

> For any Go package `P` at layer `L(P)`, and any package `Q` that `P` imports:
> **`L(Q) < L(P)`, or `Q` is a permitted-shared package, or `L(P) = 5`.**
>
> Additionally: `L(Q) = 4` implies `L(P) = 5`. **Nothing but the composition root imports an adapter.**

The second clause is the one that actually does the work. Without it, an application package can reach for a concrete adapter "just this once," and the abstraction is gone. With it, that import fails the build.

#### 3.2.1 Permitted-shared packages

A small, closed set that any layer may import. The list is closed by policy: **adding to it requires an ADR.** An open list becomes the hole through which the dependency rule leaks.

| Package | Purpose | Why it may cross layers |
|---|---|---|
| `internal/platform/ids` | ULID generation and typed IDs ([02 §3.6]) | Pure, no I/O, no dependencies. Domain needs identity |
| `internal/platform/errors` | Error taxonomy and wrapping ([25 §4]) | Errors cross every boundary by nature |
| `internal/platform/money` | Money, TokenCount, Cost value types | Pure value types the domain models |
| `internal/platform/clock` | Time abstraction | Determinism requires injectable time ([ADR-0000 P9]) |

**`internal/platform/execctx` is deliberately absent from this list** — see §3.4.

### 3.3 Repository layout

```
.
├── cmd/
│   └── airuntime/
│       └── main.go                    # single entry point; --role selects a composition root
│
├── internal/
│   ├── domain/                        # L1 — pure. No imports outside stdlib + permitted-shared.
│   │   ├── conversation/              # Conversation, Turn, Message, Summary
│   │   ├── execution/                 # Run, Plan, Step, Invocation, Budget, Outcome
│   │   ├── workflow/                  # Definition, Instance, HistoryEvent, Node
│   │   ├── agent/                     # AgentActivation, Handoff, AgentTree
│   │   ├── capability/                # Capability, Descriptor, Binding, Requirement, Plugin
│   │   ├── knowledge/                 # Document, Chunk, Embedding, Retrieval, Reference
│   │   ├── memory/                    # MemoryRecord, Scope, Tier
│   │   └── shared/                    # TenantId, Principal, ExternalRef, VersionSet
│   │
│   ├── app/                           # L2 + L3 — use cases and the ports they declare
│   │   ├── orchestrator/              # pipeline runner, stage contract, middleware
│   │   ├── planner/                   # planning use cases; declares CapabilityResolver port
│   │   ├── behavior/                  # trigger evaluation, composition [27]
│   │   ├── agentrt/                   # agent execution loop, supervision, handoff
│   │   ├── workflowrt/                # durable executor: scheduler, replay, node dispatch
│   │   ├── retrieval/                 # RAG query path; declares VectorStore, Reranker ports
│   │   ├── ingestion/                 # ingestion pipeline; declares Parser, Chunker ports
│   │   ├── memory/                    # tier management; declares MemoryStore, Summarizer ports
│   │   ├── gateway/                   # model routing, fallback, metering; declares LLMProvider
│   │   ├── registry/                  # capability registration and resolution
│   │   └── conversation/              # conversation and turn use cases
│   │
│   ├── adapter/                       # L4 — the only place vendor names may appear
│   │   ├── grpcapi/                   # inbound: gRPC service impls, interceptors, mapping
│   │   ├── sse/                       # inbound: SSE edge for browser streaming [16 §10]
│   │   ├── config/                    # ConfigurationProvider gRPC client + two-tier cache
│   │   ├── tenant/                    # ClaimTenantResolver, FixedTenantResolver [P21]
│   │   ├── llm/
│   │   │   ├── openai/ anthropic/ gemini/ azureopenai/ ollama/ openrouter/
│   │   │   └── shared/                # SSE parsing, retry classification — no vendor logic
│   │   ├── vector/
│   │   │   ├── pgvector/ pinecone/ qdrant/ weaviate/ milvus/
│   │   │   └── conformance/           # the shared suite every adapter must pass [13 §10]
│   │   ├── store/postgres/            # repositories, RLS session management, migrations
│   │   ├── cache/redis/
│   │   ├── bus/jetstream/             # publisher, outbox relay, consumers
│   │   ├── plugin/grpcplugin/         # plugin host client, proxies, breakers [ADR-0002]
│   │   ├── blob/s3/
│   │   └── telemetry/otel/
│   │
│   ├── platform/                      # cross-layer primitives — closed set, §3.2.1 + execctx
│   │   ├── ids/ errors/ money/ clock/
│   │   ├── execctx/                   # ExecutionContext — L2-and-outward only (§3.4)
│   │   ├── budget/                    # budget ledger primitives
│   │   └── obs/                       # observability facade interfaces
│   │
│   └── runtime/                       # L5 — composition roots, one per run mode
│       ├── common.go                  # shared graph construction
│       ├── api.go  workflow.go  consumer.go  ingest.go
│       └── config.go                  # deployment config binding + startup validation
│
├── api/proto/                         # .proto sources [21]
├── gen/                               # generated code — never imported by L1 or L2
├── pkg/                               # public, consumer-facing
│   ├── sdk/                           # client SDK
│   ├── configprovider/                # ConfigurationProvider reference impl + conformance [00 §7.2]
│   └── pluginsdk/                     # plugin authoring SDK [05]
└── test/
    ├── contract/                      # port conformance suites [24 §3]
    ├── integration/                   # testcontainers-based
    └── e2e/
```

**Three layout decisions worth their rationale:**

1. **No `internal/port/` directory.** Ports live inside the application package that consumes them (§3.5). A central port package would make every port visible to every consumer, encouraging fat shared interfaces — the opposite of [ADR-0000 P10].
2. **`gen/` is outside `internal/`** but is import-restricted to L4 by lint. Generated code is an adapter concern; [21 §7] requires hand-written mapping to domain types.
3. **`pkg/` is genuinely public** and is the only part of the repository with an API compatibility promise ([ADR-0000 §6 T1]). Everything under `internal/` is T4 — no guarantees, changed freely.

### 3.4 `ExecutionContext` in the layer model

This is the subtlest placement decision in the document, and getting it wrong would either break the dependency rule or make [ADR-0000 P18] unenforceable.

**`ExecutionContext` lives in `internal/platform/execctx` and is used by L2, L4, and L5 — never by L1.**

The apparent conflict: P18 says *"every runtime operation carries an `ExecutionContext`."* If domain methods took one, the domain would depend on a type carrying a logger, a tracer, a memory handle, and a capability resolver — all of which are ports. The domain would then transitively depend on L3, breaking the dependency rule.

**The resolution is a definition, and it is precise: a *runtime operation* is an application-layer operation.** Domain methods are not runtime operations. They are pure functions over domain state, and they take plain values.

| Layer | Takes `ExecutionContext`? | Takes what instead |
|---|---|---|
| **L1 Domain** | **No, never** | Plain values: `TenantId`, `Principal`, `time.Time`, budgets as value objects |
| **L2 Application** | **Yes, mandatory** | Every exported use-case method: `(ctx context.Context, ec *execctx.ExecutionContext, …)` |
| **L3 Ports** | **Yes, mandatory** | Every port method, so adapters receive tenancy and correlation |
| **L4 Adapters** | Yes, as received | Never construct one; never widen one |
| **L5 Composition root** | Constructs the factory, not instances | — |

**Why the domain still gets tenancy:** the application layer extracts `TenantId` and `Principal` from the `ExecutionContext` and passes them as plain domain values. The domain enforces its tenant invariants ([02 I1]) on values it can see, without knowing where they came from.

**Why this does not weaken P18:** every operation that touches infrastructure — every port call, every repository call, every LLM call, every plugin invocation — is L2 or L4, and all of those carry it. The domain touches no infrastructure by definition. There is no path where tenancy or correlation can be lost.

#### 3.4.1 The two-parameter convention

```
func (s *Service) Execute(
    ctx context.Context,              // cancellation, deadline — Go's contract
    ec  *execctx.ExecutionContext,    // identity, correlation, budgets, facilities
    ...
) (Result, error)
```

`context.Context` carries cancellation and the deadline, as Go intends. `ExecutionContext` is an explicit parameter alongside it. **Facilities are never stashed in context values** — a logger, memory handle, or capability resolver hidden in `ctx` is untraceable action-at-a-distance and violates [ADR-0000 P12].

The verbosity is real, appears in hundreds of signatures, and is accepted. It is the visible cost of making tenancy and budget impossible to forget. [25 §5] states the exceptions — there are two: pure helpers with no I/O, and adapter internals below the port boundary.

### 3.5 Ports: consumer-defined, narrow, capability-named

**Rule:** a port is declared in the package that *calls* it, named for the capability it provides, and sized to that one caller's need ([ADR-0000 P10]).

| Rule | Rationale |
|---|---|
| Declared in the consuming L2 package | The consumer states its need; the provider satisfies it. Reverses the usual dependency direction, which is the point of hexagonal architecture |
| Named for capability, not implementation | `VectorStore`, not `PineconeClient`. A vendor name in a port name is a [ADR-0000 P2] violation and fails CI (§9) |
| Sized to one consumer | Two consumers with different needs declare two interfaces, even if one adapter satisfies both. Duplication here is cheaper than a fat shared interface |
| No vendor types in signatures | Parameters and returns are domain types or port-local types. A `*openai.ChatCompletionRequest` in a port signature is a build failure |
| Error and cancellation semantics documented | A port whose doc comment omits what errors it may return and how it responds to cancellation is incomplete ([PLAN §3.1]) |

#### 3.5.1 Port catalogue index

Every port in the system, its declaring package, and its owning document. **This index is normative**: a port that exists but is not listed here is undocumented, and a listed port that no document specifies is an orphan.

| Port | Declared in | Implemented by | Owner |
|---|---|---|---|
| `ConfigurationProvider` | `app/registry` | `adapter/config` | [19 §5], [ADR-0014] |
| `TenantResolver` | `adapter/grpcapi` | `adapter/tenant` | [19 §2], [ADR-0016] |
| `CapabilityResolver` | `app/planner` | `app/registry` | [05 §3] |
| `CapabilityInvoker` | `app/orchestrator` | `adapter/plugin/grpcplugin` | [05 §6] |
| `PluginHost` | `app/registry` | `adapter/plugin/grpcplugin` | [05 §5] |
| `BehaviorSource` | `app/behavior` | `adapter/config` | [27 §9] |
| `LLMProvider` | `app/gateway` | `adapter/llm/*` | [15] |
| `TokenCounter` | `app/gateway` | `adapter/llm/*` | [14 §6] |
| `ResponseCache` | `app/gateway` | `adapter/cache/redis` | [14 §7] |
| `KnowledgeVectorIndex` | `app/retrieval` | `adapter/vector/*` | [12 §3.12], [13] |
| `MemoryVectorIndex` | `app/memory` | `adapter/vector/*` | [11 §3.10], [13] |
| `Embedder` | `app/ingestion` | `adapter/llm/*` | [12 §6] |
| `Reranker` | `app/retrieval` | `adapter/llm/*`, plugins | [12 §9] |
| `DocumentParser`, `Chunker` | `app/ingestion` | `adapter/*`, plugins | [12 §3], [12 §5] |
| `KnowledgeSource` | `app/ingestion` | plugins | [12 §2] |
| `MemoryStore` | `app/memory` | `adapter/store/postgres`, plugins | [11 §2] |
| `Summarizer` | `app/memory` | `app/gateway` | [11 §5] |
| `ConversationRepository` | `app/conversation` | `adapter/store/postgres` | [11 §4] |
| `RunRepository` | `app/orchestrator` | `adapter/store/postgres` | [02 A3] |
| `WorkflowHistoryStore` | `app/workflowrt` | `adapter/store/postgres` | [07 §5] |
| `TaskQueue` | `app/workflowrt` | `adapter/bus/jetstream` | [07 §6] |
| `EventPublisher` | multiple L2 packages | `adapter/bus/jetstream` | [17 §6] |
| `EventConsumer` | `app/eventconsumer` | `adapter/bus/jetstream` | [17 §3.8, §3.10, §3.11] |
| `StreamSink` | `app/orchestrator` | `adapter/grpcapi`, `adapter/sse` | [16 §10] |
| `BlobStore` | `app/ingestion` | `adapter/blob/s3` | [22 §11] |
| `Clock` | `platform/clock` | `platform/clock`, test fakes | [ADR-0000 P9] |
| `Tracer`, `Meter`, `Logger`, `AuditWriter`, `CostLedger` | `platform/obs` | `adapter/telemetry/otel` | [23] |

**Every port in this table has a contract test suite in [24 §3].** A port with no suite is not admissible, because a port whose behaviour is not pinned is a shape, not a contract.

### 3.6 Adapters

#### 3.6.1 Conventions

| Convention | Rule |
|---|---|
| Package name | Names the technology: `pgvector`, `jetstream`, `anthropic`. This is the **only** place a vendor name may appear |
| Constructor | `New(cfg Config, deps…) (*Adapter, error)` — validates at construction, fails fast, never panics |
| Configuration | A struct owned by the adapter; the composition root fills it from deployment configuration |
| Lifecycle | Adapters needing it implement `Start(ctx) error` / `Stop(ctx) error`, invoked by the composition root in dependency order and reversed on shutdown |
| Health | Adapters with a remote dependency implement `Health(ctx) HealthStatus`, aggregated into readiness ([22 §5]) |
| Errors | Vendor errors are **always** translated into the platform taxonomy at the adapter boundary. A vendor error type must never escape ([25 §4], [15 §10]) |
| Mapping | Wire and vendor types are mapped to domain types by hand, in the adapter. No shared struct tags, no domain types with vendor annotations |

#### 3.6.2 Inbound versus outbound

Both are adapters, and conflating them is a common source of confusion:

- **Inbound (driving)** — `grpcapi`, `sse`, bus consumers. They *call* application use cases. They own the interceptor stack, `ExecutionContext` construction, and wire mapping.
- **Outbound (driven)** — everything else. They *implement* ports the application calls.

The dependency rule treats them identically: neither may be imported by L2.

#### 3.6.3 Adapters must not import adapters

An adapter needing another adapter's capability declares its own narrow port, and the composition root wires it. Otherwise an adapter dependency graph forms behind the abstraction layer, and swapping one adapter silently breaks another.

**One documented exception:** `adapter/llm/shared` holds vendor-neutral mechanics (SSE frame parsing, retry classification, exponential backoff) shared by the six provider adapters. It contains no vendor-specific logic, and lint permits exactly this import edge. Every other adapter-to-adapter import is a build failure.

### 3.7 Dependency injection and composition roots

**Explicit constructor wiring. No container, no reflection, no code generation** ([ADR-0000 P12], [ADR-0007]).

```mermaid
flowchart TB
    MAIN["cmd/airuntime/main.go<br/><i>parses --role, loads deployment config</i>"]
    CFG["runtime/config.go<br/><i>validates config, fails fast</i>"]
    COMMON["runtime/common.go<br/><i>builds the shared graph:<br/>stores, cache, bus, telemetry,<br/>config provider, registry</i>"]

    subgraph roots["One composition root per run mode"]
        API["runtime/api.go<br/><i>+ gRPC server, SSE, orchestrator,<br/>planner, behavior, agents, gateway</i>"]
        WF["runtime/workflow.go<br/><i>+ scheduler, executor, node dispatch</i>"]
        CONS["runtime/consumer.go<br/><i>+ subscriptions, outbox relay</i>"]
        ING["runtime/ingest.go<br/><i>+ ingestion pipeline, embedder</i>"]
    end

    TEN{{"TenantResolver selection<br/><b>the only place tenancy<br/>model is expressed</b><br/>[ADR-0000 P21]"}}

    MAIN --> CFG --> COMMON
    COMMON --> API & WF & CONS & ING
    COMMON --> TEN
    TEN -.->|"claims"| API
    TEN -.->|"fixed"| API

    style TEN fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Rule | Rationale |
|---|---|
| **One composition root per run mode**, sharing `common.go` | Each role wires only what it runs; shared graph construction is written once |
| Constructors take **interfaces in, return concrete structs out** | Callers depend on abstractions; constructors return usable types ([25 §3]) |
| **No global state, no `init()` side effects, no singletons** | The dependency graph is readable by reading one file |
| Adapter selection lives here and nowhere else | Vector backend, LLM providers, **tenancy model** — all one-line choices in the root |
| Configuration is validated here, before any component is built | Startup fails fast on invalid deployment config ([22 §2]) |
| Startup order is explicit; shutdown is exact reverse | Deterministic lifecycle; no dependency ordering surprises |

**The composition root will be long and boring, and that is the point.** It is the one file where the system's whole shape is visible, in dependency order, in plain code — no annotations to interpret, no runtime graph to visualize, no reflection to debug. A reader can determine what is wired, in which order, and against which adapter, by reading top to bottom.

#### 3.7.1 Why not a DI container

| Alternative | Why rejected |
|---|---|
| `wire` (compile-time codegen) | Genuinely good and compile-time safe. Rejected for tool dependency and generated wiring code that is harder to read than the thing it replaces. This is the closest call in the document |
| `fx` / `dig` (reflection) | Runtime wiring failures instead of compile-time ones, and a framework the application is shaped by — [ADR-0000 P13] |
| Service locator | Hides dependencies, defeats the whole exercise |

**What would change our mind:** if the composition roots exceed roughly 1,500 lines or wiring bugs become a recurring source of incidents, `wire` becomes the right trade — it preserves compile-time safety while removing the manual assembly.

### 3.8 Cross-cutting concerns via decoration

Cross-cutting concerns are applied by **decorating ports and stages**, never by inheritance, globals, or aspect weaving.

```
Stage(business logic)
  └─ wrapped by TracingMiddleware
      └─ wrapped by MetricsMiddleware
          └─ wrapped by CostMiddleware
              └─ wrapped by BudgetCheckMiddleware
                  └─ wrapped by RetryMiddleware
                      └─ wrapped by CircuitBreakerMiddleware
```

| Concern | Applied as | Where wired |
|---|---|---|
| Tracing, metrics, logging | Port and stage decorators | Composition root |
| Cost metering | Gateway decorator | Composition root |
| Budget enforcement | Stage decorator, checked pre-call | Composition root |
| Retry, circuit breaking | Adapter decorator | Composition root |
| Tenancy | **Not a decorator** — carried in `ExecutionContext`, enforced at the store adapter's RLS session | Structural |
| Authorization | **Not a decorator** — enforced inside registry resolution, before selection ([01 §3.4.2]) | Structural |

**The last two rows matter.** Tenancy and authorization are deliberately *not* decorators, because a decorator can be omitted when wiring. Making them structural — one carried in a mandatory parameter, the other inside the only path to a capability — means they cannot be forgotten. **Decorate what is observational; make structural what is safety-critical.**

Decorator order is fixed and specified in [01 §3.4] for stages and [20 §12] for interceptors. Order is not incidental: metrics must be inside retry to count attempts rather than calls, and tracing must be outermost to span the whole operation including retries.

### 3.9 Anti-corruption layers

Two boundaries where external models would otherwise leak into ours.

| Seam | Foreign model | ACL location | What it prevents |
|---|---|---|---|
| **Plugin** | Plugin-defined schemas, business entities | `adapter/plugin/grpcplugin` + `ExternalRef` ([02 §3.9]) | Business concepts entering core types. The runtime handles opaque references, never domain objects |
| **Provider** | Six incompatible LLM APIs | `adapter/llm/*` mapping to gateway types ([14 §1]) | Any provider's request shape, tool-calling format, or error taxonomy becoming the platform's |
| **Configuration** | Consumer-shaped configuration | `adapter/config` mapping to `ResolvedConfiguration` ([01 §3.12]) | Consumer schema changes propagating into the application layer |
| **Wire** | Protobuf generated types | `adapter/grpcapi` mapping to domain | Generated code in the domain, and proto evolution driving domain change ([21 §7]) |

**The mapping is hand-written in every case.** Sharing a struct between wire and domain — via struct tags or generated types used directly — couples the domain's evolution to the wire format's, which is precisely what the ACL exists to prevent. The tedium is the mechanism.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | `internal/domain/**` **MUST NOT** import anything outside stdlib and §3.2.1's permitted set | Import-boundary lint | CI, blocking |
| I2 | `internal/app/**` **MUST NOT** import `internal/adapter/**` or `gen/**` | Import-boundary lint | CI, blocking |
| I3 | Only `internal/runtime/**` **MAY** import `internal/adapter/**` | Import-boundary lint | CI, blocking |
| I4 | No vendor name **MAY** appear in a package outside `internal/adapter/**` — in identifiers, types, or string constants | Banned-identifier lint (§9.2) | CI, blocking |
| I5 | No port interface **MAY** name a vendor, or use a vendor type in a signature | Interface-name lint + type check | CI, blocking |
| I6 | `internal/domain/**` **MUST NOT** reference `ExecutionContext` | Import-boundary lint (`execctx` excluded from L1's allowlist) | CI, blocking |
| I7 | Every exported L2 use-case method and every port method **MUST** accept `(context.Context, *ExecutionContext)`, except the two exceptions in [25 §5] | Signature lint | CI, blocking |
| I8 | Adapters **MUST NOT** import other adapters, except `adapter/llm/shared` | Import-boundary lint with one allowlisted edge | CI, blocking |
| I9 | No package outside `internal/runtime/**` **MAY** contain package-level mutable state or `init()` with side effects | `gochecknoglobals`, `gochecknoinits` | CI, blocking |
| I10 | Vendor error types **MUST NOT** escape an adapter | Review + error-taxonomy contract test per adapter | [24 §3], review |
| I11 | Tenancy model **MUST** be expressed only as `TenantResolver` adapter selection in the composition root | Tenancy-conditional lint ([01 I30]) | CI, blocking |
| I12 | Every port in §3.5.1 **MUST** have a contract suite | Suite inventory check | [24 §3], CI |
| I13 | Generated code **MUST NOT** be imported by L1 or L2 | Import-boundary lint on `gen/**` | CI, blocking |
| I14 | `pkg/**` **MUST NOT** import `internal/**` | Go's own `internal` rule | Compiler |
| I15 | Adding to §3.2.1's permitted-shared list **MUST** require an ADR | Lint config is version-controlled; changes require ADR reference in the PR | Review, checklist |

---

## 5. Failure modes

Architectural failure modes — how the structure decays, and how decay is detected.

| Failure | Detection | Behaviour | Mitigation |
|---|---|---|---|
| **Layering violation introduced** | Import lint | Build fails | Blocking CI. No merge, no override without an ADR |
| **A port grows to serve many consumers** | Review; interface method count | Gradual coupling; changing it churns many callers | [25 §14] review checklist flags interfaces above ~7 methods; split by consumer |
| **Permitted-shared list creeps** | ADR requirement on lint config change | The dependency rule leaks | I15. The list is closed by policy, not convention |
| **Composition root becomes unreadable** | Line count, wiring bugs | Wiring errors reach runtime | §3.7.1's ~1,500-line threshold triggers reconsidering `wire` |
| **A decorator is omitted when wiring** | Missing telemetry for a component | Silent observability gap | Composition-root test asserting every port is decorated with the standard stack |
| **Domain accretes infrastructure concerns** | Domain package importing more over time | Domain becomes untestable in isolation | I1; domain tests run with no testcontainers and no network by construction |
| **ACL bypassed** — vendor or generated type reaching L2 | Type check via I2/I13 | Coupling to a foreign model | Blocking CI |
| **Two adapters diverge in port semantics** | Contract suite | One backend behaves differently | I12: shared conformance suite is the definition ([24 §3]) |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: five layers, consumer-defined ports, explicit wiring, machine-enforced boundaries

**Gains:** the dependency rule is a build failure rather than a review opinion; domain logic is testable with no infrastructure; any adapter is swappable without touching application code; a new engineer can place a file correctly from §3.3 alone.

**Costs, quantified where possible:** hand-written mapping at four ACL seams; two context parameters on hundreds of signatures; some interface duplication where two consumers need overlapping capabilities; composition roots that are long by design.

**Accepted risks:** the ceremony can encourage engineers to route around it — putting logic in adapters where the rules are looser, or fattening a port to avoid declaring a new one. Neither is machine-detectable; both are review-checklist items ([25 §14]), which makes them the weakest part of this document's enforcement.

### Rejected: a central `ports` package

**What it offered:** every interface discoverable in one place; no duplication when two consumers need similar capabilities; easier to see the system's full abstraction surface.

**Why rejected:** it inverts port ownership. A central package makes ports *provider*-shaped rather than *consumer*-shaped, and shared interfaces grow to the union of all consumers' needs. Within a year `VectorStore` has nineteen methods because five callers each needed something. Consumer-defined ports stay narrow because nobody else is using them.

**What would change our mind:** if duplication genuinely becomes a maintenance problem — the same five-method interface declared in four packages — a shared *definition* with consumer-specific narrowings would be worth revisiting. Duplication has not yet cost anything at this stage.

### Rejected: `wire` for compile-time DI

**What it offered:** compile-time safety identical to hand-wiring, with far less manual assembly, and it is a well-regarded tool.

**Why rejected:** generated wiring code is harder to read than the hand-written equivalent, and the composition root's readability is its primary purpose. It also adds a build-step dependency and a failure mode that engineers must learn to debug.

**What would change our mind:** composition roots past ~1,500 lines, or wiring bugs becoming a recurring incident source. This is the closest call in this document and it should be revisited at that threshold rather than defended.

### Rejected: `ExecutionContext` inside `context.Context`

**What it offered:** one parameter instead of two, matching Go's idiom for request-scoped data, and no signature churn.

**Why rejected:** it makes every dependency invisible. A component's true requirements — a logger, a memory handle, a capability resolver — would not appear in its signature, and a missing value would surface as a nil panic at runtime rather than a compile error. It is exactly the implicit-dependency pattern [ADR-0000 P12] rejects, and it would make P18's guarantees unverifiable: you cannot lint for a value you cannot see.

**What would change our mind:** nothing. The two-parameter cost is visible and permanent; the alternative's cost is invisible and paid at 3am.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New adapter for an existing port** | Implement the port in `internal/adapter/<tech>/`; wire in the composition root | Must pass the port's contract suite ([24 §3]) |
| **New port** | Declare in the consuming L2 package; add to §3.5.1; create a contract suite | Consumer-defined, capability-named, no vendor types |
| **New run mode** | New composition root in `internal/runtime/` | Reuses `common.go`; no new component types |
| **New application use case** | New package under `internal/app/` | May declare its own ports; may not import adapters |
| **New domain context** | New package under `internal/domain/` | Must be pure. Must correspond to a bounded context in [02 §3.1] |
| **New permitted-shared package** | Add to §3.2.1 and the lint config | **ADR required** (I15) |

**Deliberately not extensible:** the layer count and their dependency order, the two-parameter convention, and the rule that only the composition root imports adapters. These are the architecture; changing them is an ADR.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Should `internal/app` be split into `app/` (use cases) and a separate ports location per package, or is one package per use case with ports inline correct? | Affects package granularity across ~11 packages; painful to change after code exists | Platform | Settle before P1 |
| Q2 | Is `go-arch-lint` sufficient for the import matrix, or is a custom analyzer needed? The **signature rule is resolved** — `execctxsig` is built ([25] Q1); banned-identifier and import-boundary analyzers remain to build in M0 | Determines whether §9's rules are machine-enforced or become review items | Platform | M0 |
| Q3 | Should `pkg/configprovider` (the reference implementation) live in this repository or its own, given it is consumer-facing and versions on a different cadence? | Co-location risks consumers importing `internal/` transitively; separation adds a repository to maintain | Platform | [04], [ADR-0014] |
| Q4 | Do the four composition roots share enough that `common.go` is the right factoring, or will they diverge enough to warrant per-role construction? | Wrong factoring produces either duplication or a `common.go` full of conditionals — the latter being a P21-shaped smell | Platform | Settle during P1 |

**Q2 is the one that matters most.** If the signature and banned-identifier rules cannot be machine-enforced, this document's central claim — that the layering law is a build failure rather than a review opinion — is weaker than stated, and §9 should be honest about which rules are review-enforced.

---

## 9. Mechanical enforcement

The table this document exists to produce. **Every rule is either machine-checked or explicitly marked review-enforced.**

### 9.1 Import boundaries

Expressed as an allowlist per layer, checked by `go-arch-lint` (or equivalent, pending Q2) in blocking CI:

| Package glob | May import | Enforcement |
|---|---|---|
| `internal/domain/**` | stdlib, `internal/platform/{ids,errors,money,clock}` | Machine |
| `internal/app/**` | above + `internal/domain/**`, `internal/platform/**` | Machine |
| `internal/adapter/**` | above + vendor SDKs, `gen/**`; **not** `internal/app/**` (except inbound adapters calling use cases), **not** other adapters except `adapter/llm/shared` | Machine |
| `internal/runtime/**` | everything | Machine |
| `pkg/**` | stdlib, `gen/**`, public deps; **never** `internal/**` | Compiler |
| `gen/**` | may be imported only by `internal/adapter/**` and `pkg/**` | Machine |

### 9.2 Identifier and signature rules

| Rule | Check | Status |
|---|---|---|
| No vendor name outside `adapter/**` | Banned-identifier scan over identifiers and string literals, with a maintained vendor list | Machine |
| No business-domain noun anywhere in core ([ADR-0000 §4.1]) | Banned-noun scan | Machine |
| No capability-name literal in core ([ADR-0000 P17]) | Pattern scan for capability-ID shapes | Machine |
| L2/L3 methods take `(context.Context, *ExecutionContext)` | Custom analyzer (Q2) | Machine, pending Q2 |
| No tenancy-model conditional outside the composition root ([01 I30]) | Identifier scan for `singleTenant`/`multiTenant` shapes | Machine |
| No globals, no `init()` side effects | `gochecknoglobals`, `gochecknoinits` | Machine |
| Port size and cohesion | — | **Review** ([25 §14]) |
| Vendor errors do not escape adapters | Contract test per adapter, plus review | **Mixed** |
| Logic placed in an adapter to avoid layering rules | — | **Review** — the weakest rule here, named as such |

### 9.3 CI gates

| Stage | Gate | Blocking |
|---|---|---|
| Lint | `golangci-lint` with the configuration in §9.2 | Yes |
| Architecture | Import-boundary check | Yes |
| Build | Compile all roles | Yes |
| Unit | Domain tests with **no network and no containers** — a domain test needing either is an I1 violation | Yes |
| Contract | Every port's suite against every adapter ([24 §3]) | Yes |
| Integration | Testcontainers, **run at both tenant cardinalities** ([ADR-0000 P21]) | Yes |

---

## 10. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§9.2), P4 (§3.2), P10 (§3.5), P12/P13 (§3.7), P17 (§9.2), P18 (§3.4), P21 (§3.7)
- [ADR-0007] explicit DI · [ADR-0012] ExecutionContext · [ADR-0016] tenancy
- [01 §3.1] planes → layers · [01 §3.5] components → packages · [01 §3.11.1] run modes → composition roots
- [02] — the domain types populating L1
- External: *Hexagonal Architecture* (Cockburn) · *Clean Architecture* (Martin) · Go project layout conventions · `go-arch-lint`

---

## Definition of done

**§9.1's import matrix is directly translatable into a lint configuration**, and a new engineer can place any new file correctly using §3.3 alone.

Secondary bar: **every rule in this document appears in §9 marked either machine-checked or review-enforced** — no rule is left in an ambiguous middle where everyone assumes someone else is checking it.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft | Pending |
