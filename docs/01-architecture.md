# 01 — Architecture

> **Status:** Draft — awaiting approval
> **Version:** 1.7
> **Wave:** W0
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [00 Vision](00-vision.md)
> **Depended on by:** [02], [03], [04], [22], [23] directly; all others by inheritance
> **ADRs:** [ADR-0001] topology · [ADR-0002] plugin isolation · [ADR-0003] own workflow runtime · [ADR-0004] NATS JetStream · [ADR-0006] pgvector default · [ADR-0011] capability registry · [ADR-0012] ExecutionContext · [ADR-0013] authorization boundary · [ADR-0014] configuration · [ADR-0015] behaviors · [ADR-0016] tenancy
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This is the **architectural blueprint** of the AI Runtime Platform: its planes, its components, how they are deployed, how they communicate, how a request flows through them, where state lives, and where trust boundaries fall.

Every subsequent document specifies one region of this map. This document owns the map itself, and the rule that **every component named here is owned by exactly one later document** (§3.5).

**In scope:** plane model · C4 Levels 1–3 · component catalogue with ownership · communication model · deployment topology · request lifecycles · state topology · trust boundaries and the authorization split · cross-cutting propagation.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Principles, non-goals, guarantees, budgets | [ADR-0000] |
| The case for the platform, consumers, success criteria | [00] |
| Ubiquitous language, aggregates, invariants of the domain | [02] |
| Layering law, package layout, DI mechanics | [03] |
| Extraction criteria and the service-split decision procedure | [04] |
| Internal design of any single component | its owning document (§3.5) |

> **Naming.** The platform is the **AI Runtime Platform**. The **AI Orchestrator** is one component within the Execution Plane ([ADR-0000 §0.1]).

**Diagram note.** All diagrams are Mermaid. C4 levels follow [diagrams/README.md](diagrams/README.md). Mermaid's experimental `C4Context` syntax is deliberately avoided in favour of `flowchart`, which renders reliably everywhere.

---

## 2. Context & constraints

Inherited and binding:

| Constraint | Source | Architectural consequence |
|---|---|---|
| Go 1.24+, gRPC, Kubernetes-ready | [00 §8] | Single-binary deployment; typed streaming contracts; horizontal scaling as the default answer |
| Modular monolith, seams pre-cut | [ADR-0001] | One binary, **multiple run modes** (§3.11.1) — not one process doing everything |
| Out-of-process gRPC plugins | [ADR-0002] | A network hop and a serialization boundary on every capability invocation. Blast radius is bounded by construction |
| Own durable runtime, no Temporal | [ADR-0003] | Workflow history, leasing, and timers are ours to build and operate, on Postgres |
| NATS JetStream | [ADR-0004] | Streams, durable consumers, KV, and object store from one dependency |
| pgvector default | [ADR-0006] | Postgres serves double duty at P1; other backends are configuration |
| Capabilities resolved by requirement, never by name | [ADR-0000 P17] | The Capability Registry is a **first-class runtime component**, on the critical path of planning |
| Mandatory `ExecutionContext` | [ADR-0000 P18] | Every hop, in-process or remote, carries and narrows it |
| Runtime does not own user authorization | [ADR-0013] | No user table, no role model. Trust flows from verified application-asserted claims (§3.9) |
| Runtime owns no tenant configuration | [ADR-0000 P19], [ADR-0014] | No tenant config store, no secret store. All per-tenant configuration arrives over gRPC from the consumer through `ConfigurationProvider`, cached under a staleness contract (§3.12). **The runtime connects to no consumer-owned database** |
| One tenancy model, any cardinality | [ADR-0000 P21], [ADR-0016] | No component branches on tenancy model. Single-tenant is expressed **only** as the `TenantResolver` adapter chosen at the composition root; every isolation mechanism stays engaged at cardinality one (§3.10.1) |
| Everything bounded | [ADR-0000 P6] | Every queue, buffer, loop, and budget in this document has a stated bound |
| Fail closed on safety, open on enrichment | [ADR-0000 P8] | Determines the failure path of every component in §5 |

---

## 3. Design

### 3.1 The plane model

The runtime is organized into **seven planes**. A plane is a grouping by *responsibility and dependency direction*, not by deployment — several planes may share a process.

| Plane | Owns | Answers |
|---|---|---|
| **Edge** | Ingress, egress, authentication, `ExecutionContext` construction, transport | *Who is calling, and how do bytes get in and out?* |
| **Control** | Capability Registry, plugin lifecycle, **configuration resolution and caching**, policy | *What is allowed to run, for this tenant, for this principal?* |
| **Execution** | Orchestrator, planner, agent runtime, workflow engine, tool router | *What runs, in what order, under what budget?* |
| **Data** | Memory, retrieval, ingestion, vector abstraction, persistence | *What does the system know?* |
| **Model** | AI gateway, provider routing, adapters, cost metering | *Which model, at what cost, with what fallback?* |
| **Plugin** | Isolated domain code contributed by consumers | *What does this domain actually do?* |
| **Observability** | Traces, metrics, logs, audit, cost ledger | *What happened, why, and what did it cost?* |

#### 3.1.1 The dependency law between planes

This is the structural core of the architecture, and every later document inherits it:

```mermaid
flowchart TB
    subgraph OBS["Observability Plane — written to by all, calls into none"]
        direction LR
        OBS1["Traces · Metrics · Logs · Audit · Cost Ledger"]
    end

    EDGE["Edge Plane<br/><i>authenticates, constructs ExecutionContext</i>"]
    EXEC["Execution Plane<br/><i>orchestrator · planner · agents · workflow</i>"]
    CTRL["Control Plane<br/><i>capability registry · plugin lifecycle<br/>ConfigurationProvider + cache · policy</i>"]
    DATA["Data Plane<br/><i>memory · retrieval · vector · persistence</i>"]
    MODEL["Model Plane<br/><i>gateway · routing · adapters · cost</i>"]
    PLUG["Plugin Plane<br/><i>isolated domain code</i>"]
    CFGSVC["<b>Consumer's ConfigurationProvider</b><br/><i>outside our failure domain</i>"]

    EDGE --> EXEC
    EXEC --> CTRL
    EXEC --> DATA
    EXEC --> MODEL
    EXEC -->|"only via Plugin Host"| PLUG
    CTRL -.->|"governs, never calls"| PLUG
    CTRL -->|"gRPC — the only<br/>outbound call Control makes"| CFGSVC
    DATA --> PLUG

    style CFGSVC fill:#fce8e6,stroke:#c5221f,stroke-dasharray: 6 3

    EDGE -.-> OBS
    EXEC -.-> OBS
    CTRL -.-> OBS
    DATA -.-> OBS
    MODEL -.-> OBS
    PLUG -.-> OBS

    style OBS fill:#f5f5f5,stroke:#999,stroke-dasharray: 4 4
    style PLUG stroke-dasharray: 6 3
    style CTRL stroke-width:3px
```

Five invariants govern this graph. They are restated formally in §4 and are enforced by the import linter in [03 §9]:

1. **The Control Plane never initiates a call into the Execution Plane.** It is queried and it emits events; it does not drive. This is what stops configuration and registry logic from accreting orchestration behaviour.
2. **The Execution Plane never calls the Plugin Plane directly.** All invocation passes through the Plugin Host, which is where isolation, budgets, `ExecutionContext` narrowing, and failure containment live.
3. **The Observability Plane is written to, never read from, by other planes.** No component branches on telemetry. This keeps observability removable without behavioural change, and keeps it off the correctness path.
4. **No plane calls the Edge Plane.** Egress to the caller happens by returning through the call stack or by writing to a stream the Edge Plane owns — never by a component reaching for a connection.
5. **`ConfigurationProvider` is the Control Plane's only outbound call, and no plane bypasses it for configuration.** No component reads a config file, an environment variable, or a database for anything that varies per tenant. Deployment configuration of the runtime itself (ports, pool sizes, cluster addresses) is separate, operator-owned, and never tenant-scoped ([ADR-0000 P19]).

---

### 3.2 C4 Level 1 — System context

```mermaid
flowchart TB
    subgraph consumers["Consuming Applications — system of record for users AND configuration"]
        direction TB
        CRM["<b>TNT AI CRM</b><br/>first consumer<br/><i>owns users, roles, permissions,<br/>providers, prompts, policies,<br/>secrets, capability grants</i>"]
        CFG1["<b>ConfigurationProvider</b><br/><i>gRPC service the consumer<br/>implements and operates</i>"]
        APP2["<b>Second consumer</b><br/>HR / Healthcare — TBD<br/><i>deliberately distant domain</i>"]
        CFG2["<b>ConfigurationProvider</b>"]
        APPN["<b>Future products</b>"]
        CRMDB[("Consumer's own database<br/><i>the runtime NEVER connects here</i>")]

        CRM --- CFG1
        APP2 --- CFG2
        CRM --- CRMDB
    end

    RT(["<b>AI Runtime Platform</b><br/><br/>Conversation · Planning · Memory · Retrieval<br/>Tool calling · Workflow · Agents<br/>Model routing · Streaming<br/><br/><i>Owns no business domain</i>"])

    subgraph plugins["Domain Plugins — authored by consuming teams"]
        PCRM["CRM Plugin<br/><i>capabilities over CRM systems</i>"]
        PHR["HR / Healthcare Plugin"]
    end

    subgraph external["External Systems"]
        LLM["<b>LLM Providers</b><br/>OpenAI · Anthropic · Gemini<br/>Azure · Ollama · OpenRouter"]
        IDP["<b>Identity Provider</b><br/><i>owned by consumers, not us</i>"]
        DOMAIN["<b>Domain systems of record</b><br/>CRM · HRIS · EHR · ERP<br/><i>reached only through plugins</i>"]
        OTEL["<b>Telemetry backend</b><br/>traces · metrics · logs"]
    end

    CRM -->|"① gRPC + SSE<br/>signed user claims"| RT
    APP2 --> RT
    APPN --> RT

    RT -->|"② gRPC: GetTenantConfiguration<br/><i>providers · prompts · policies<br/>secrets · grants · budgets</i>"| CFG1
    RT --> CFG2
    CFG1 -.->|"invalidation events"| RT

    RT -.->|"❌ <b>FORBIDDEN</b><br/>the runtime never connects<br/>to a consumer datastore"| CRMDB

    RT -->|"③ capability invocation<br/>gRPC, out-of-process"| PCRM
    RT --> PHR
    PCRM --> DOMAIN
    PHR --> DOMAIN

    RT -->|"④ HTTPS, normalized<br/><i>credentials from ②</i>"| LLM
    RT -->|"verifies claim signature<br/><i>never resolves users</i>"| IDP
    RT --> OTEL

    CRM -.->|"authenticates its own users"| IDP

    style RT fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
    style plugins stroke-dasharray: 6 3
    style CFG1 fill:#fce8e6,stroke:#c5221f,stroke-width:2px
    style CFG2 fill:#fce8e6,stroke:#c5221f,stroke-width:2px
    style CRMDB fill:#f5f5f5,stroke:#999,stroke-dasharray: 4 4
```

**What this diagram asserts:**

- Consuming applications are the runtime's only human-facing entry point. The runtime ships no UI ([ADR-0000 NG6]).
- **The identity relationship is deliberately asymmetric.** Consumers authenticate their users against the IdP. The runtime verifies the *signature* on claims it is handed; it never queries the IdP for a user, and never resolves roles ([ADR-0013], §3.9).
- **The configuration relationship is a pull over gRPC, arrow ②.** The consumer implements and operates a `ConfigurationProvider` service. The runtime asks; the consumer answers. The runtime holds the answer in a bounded cache and persists none of it ([ADR-0000 P19], §3.12).
- **The runtime never connects to a consumer-owned database** — shown explicitly as a forbidden edge, because this is the constraint most likely to be violated "temporarily" for a good-sounding reason. Only two paths reach consumer-owned data: `ConfigurationProvider` and plugins. Both are contracts the consumer implements and controls.
- **Provider credentials arrive at ② and are used at ④.** They exist only in memory, for the shortest TTL of any configuration class ([18], §3.12.4).
- **Domain systems of record are unreachable from the runtime.** Every path to them goes through a plugin authored by the team that owns that system. This is [ADR-0000 P1] drawn as a picture.

---

### 3.3 C4 Level 2 — Containers

```mermaid
flowchart TB
    subgraph consumer["Consuming Application — outside our failure domain"]
        CLIENT["Application API"]
        CFGP["<b>ConfigurationProvider</b><br/><i>gRPC service</i>"]
    end

    subgraph k8s["AI Runtime Platform — Kubernetes namespace"]
        direction TB

        subgraph binaries["One binary, four run modes — §3.11.1"]
            API["<b>runtime-api</b><br/>role=api<br/><br/>Edge · Orchestrator · Planner<br/>Agent Runtime · Gateway<br/>Capability Registry (reader)<br/><i>stateless, HPA on concurrency</i>"]
            WF["<b>runtime-workflow</b><br/>role=workflow<br/><br/>Durable executor · leases<br/>timers · history replay<br/><i>HPA on task-queue depth</i>"]
            CONS["<b>runtime-consumer</b><br/>role=consumer<br/><br/>Event subscribers · outbox relay<br/>projections · DLQ handling<br/><i>HPA on consumer lag</i>"]
            ING["<b>runtime-ingest</b><br/>role=ingest<br/><br/>RAG ingestion · chunking<br/>embedding · indexing<br/><i>HPA on queue depth, CPU-bound</i>"]
        end

        subgraph ph["Plugin Plane — isolated processes, ADR-0002"]
            PH1["<b>plugin-host</b><br/>CRM plugin<br/><i>own pod, own limits</i>"]
            PH2["<b>plugin-host</b><br/>HR plugin"]
        end

        subgraph stores["State"]
            PG[("<b>PostgreSQL</b><br/>conversations · workflow history<br/>registry · audit · outbox<br/>pgvector")]
            REDIS[("<b>Redis</b><br/>config cache (L2, TTL'd)<br/>response cache · rate limits<br/>stream resume buffer · locks")]
            OBJ[("<b>Object Storage</b><br/>documents · large payloads<br/>prompt logs")]
            NATS{{"<b>NATS JetStream</b><br/>events · task queues<br/>KV · DLQ"}}
        end
    end

    subgraph ext["External"]
        PROV["LLM Providers"]
        VEC[("Alternate Vector Store<br/><i>Pinecone · Qdrant<br/>Weaviate · Milvus</i><br/>optional, ADR-0006")]
        TEL["Telemetry backend"]
        SOR["Domain systems of record"]
    end

    CLIENT -->|"gRPC / SSE"| API

    API -->|"gRPC: config pull"| CFGP
    WF -->|"gRPC: config pull"| CFGP
    CFGP -.->|"invalidation event"| API

    API --> PG
    API --> REDIS
    API --> NATS
    API --> OBJ
    API -->|"gRPC"| PH1
    API -->|"gRPC"| PH2
    API -->|"HTTPS"| PROV
    API -.->|"optional"| VEC

    WF --> PG
    WF --> NATS
    WF -->|"gRPC"| PH1
    WF -->|"HTTPS"| PROV

    CONS --> NATS
    CONS --> PG
    CONS -->|"gRPC"| PH1

    ING --> PG
    ING --> OBJ
    ING --> NATS
    ING -->|"HTTPS embeddings"| PROV
    ING -.-> VEC

    PH1 --> SOR
    PH2 --> SOR

    API -.-> TEL
    WF -.-> TEL
    CONS -.-> TEL
    ING -.-> TEL

    style binaries fill:#e8f0fe,stroke:#1a73e8
    style ph stroke-dasharray: 6 3
    style CFGP fill:#fce8e6,stroke:#c5221f,stroke-width:2px
    style consumer stroke-dasharray: 6 3
```

**Note the absent edge.** No runtime container connects to any consumer datastore. The only consumer-facing dependencies are `ConfigurationProvider` (pull, plus an optional invalidation push) and the plugin hosts. Both `runtime-api` and `runtime-workflow` resolve configuration — the workflow worker needs it because a durable run may execute hours after it was started, and its configuration must be re-resolved and re-validated rather than carried in history (§3.7.2).

#### 3.3.1 Container responsibilities

| Container | Run mode | Responsibility | State | Scaling signal | Failure domain |
|---|---|---|---|---|---|
| **runtime-api** | `api` | Synchronous turns: ingress, auth, orchestration, planning, agent execution, gateway calls, streaming | Stateless (stream buffers in Redis) | In-flight request concurrency | One pod loses its in-flight streams; clients resume ([16 §6]) |
| **runtime-workflow** | `workflow` | Durable execution: lease task queues, execute nodes, persist history, fire timers | Stateless; all state in Postgres | Task-queue depth | Leases expire and work is redelivered elsewhere. No loss |
| **runtime-consumer** | `consumer` | Event subscribers, outbox relay, projections, DLQ management | Stateless; offsets in JetStream | Consumer lag | Redelivery. At-least-once, so consumers are idempotent ([17 §5]) |
| **runtime-ingest** | `ingest` | RAG ingestion: fetch, parse, chunk, embed, index | Stateless; job state in Postgres | Queue depth (CPU-bound) | Job retried. Ingestion is idempotent per document version |
| **plugin-host** | — | One isolated process per plugin: capability execution, sandbox, resource limits | Plugin's own, opaque to us | Per-plugin invocation rate | **Bounded to that plugin.** Circuit-broken; its capabilities leave the registry ([05 §9]) |

**Why one binary in four modes rather than four binaries** ([ADR-0001]): the modules are compiled together, so an internal contract change is caught at compile time rather than at runtime in staging. But the *processes* are separate, so their genuinely different scaling profiles — LLM-latency-bound, queue-depth-bound, lag-bound, CPU-bound — each get their own deployment, HPA, and resource envelope. This is the modular monolith's benefit without its usual cost, and it is why "modular monolith" here does not mean "one pod does everything."

---

### 3.4 C4 Level 3 — Components

#### 3.4.1 `runtime-api` internals

```mermaid
flowchart TB
    subgraph api["runtime-api"]
        direction TB

        subgraph edge["Edge Plane"]
            GRPC["gRPC Server<br/><i>unary + server-streaming</i>"]
            IC["Interceptor Stack<br/><i>recover → trace → metric → log →<br/>authn → claims → tenant →<br/>ratelimit → validate</i>"]
            ECF["<b>ExecutionContext Factory</b><br/><i>constructs once, at the boundary</i>"]
            STREAM["Stream Transport<br/><i>gRPC stream · SSE bridge</i>"]
        end

        subgraph ctrl["Control Plane"]
            REG["<b>Capability Registry</b><br/><i>descriptors · semantic index<br/>scoped resolution · pinning</i>"]
            PLC["Policy Engine<br/><i>capability-level authz</i>"]
            CFGP["<b>ConfigurationProvider</b><br/><i>port — the only source of<br/>per-tenant configuration</i>"]
            CFGC["Configuration Cache<br/><i>L1 in-process + L2 Redis<br/>TTL · invalidation · staleness</i>"]
            CFGA["ConfigurationProvider<br/>gRPC Adapter<br/><i>calls the consumer</i>"]
            PHC["Plugin Host Client<br/><i>proxies · circuit breakers</i>"]
        end

        subgraph exec["Execution Plane"]
            ORCH["<b>AI Orchestrator</b><br/><i>pipeline runner + middleware</i>"]
            ANA["Conversation Analyzer"]
            BEH["<b>Behavior Resolver</b><br/><i>triggers · conditions · composition<br/>bounded, yields baseline on budget</i>"]
            PLAN["<b>Planner</b><br/><i>queries registry, never names<br/>consumes behaviors as input</i>"]
            WFB["Workflow Builder"]
            TR["Tool Router"]
            AGENT["Agent Runtime<br/><i>supervisor · delegation · handoff</i>"]
            VAL["Validator Chain"]
        end

        subgraph data["Data Plane"]
            MEM["Memory Manager<br/><i>working · conversation · episodic<br/>semantic · procedural · reference</i>"]
            RET["Retrieval Service<br/><i>hybrid · rerank · cite</i>"]
            VS["VectorStore Port"]
            CS["Conversation Store"]
        end

        subgraph model["Model Plane"]
            GW["<b>AI Gateway</b><br/><i>normalize · route · fallback</i>"]
            METER["Cost & Token Meter"]
            CACHE["Response Cache"]
            ADPT["Provider Adapters<br/><i>6 implementations</i>"]
        end

        OBSC["Observability Facade<br/><i>tracer · metrics · logger<br/>audit · cost ledger</i>"]
    end

    CONSUMER["<b>Consumer's<br/>ConfigurationProvider</b><br/><i>gRPC, external</i>"]

    GRPC --> IC --> ECF --> ORCH
    ORCH --> STREAM

    ECF -->|"resolve tenant config<br/>at context construction"| CFGP
    CFGP --> CFGC
    CFGC -->|"miss / stale"| CFGA
    CFGA -->|"gRPC"| CONSUMER
    CONSUMER -.->|"invalidation event"| CFGC

    ORCH --> ANA --> BEH --> PLAN
    BEH -->|"behavior definitions"| CFGP
    PLAN -->|"resolve by requirement<br/>+ behavior filters"| REG
    REG --> PLC
    PLC -->|"grants · ceiling"| CFGP
    REG --> PHC
    PLAN -->|"prompt templates"| CFGP
    PLAN --> WFB
    ORCH --> TR --> PHC
    ORCH --> AGENT
    AGENT --> PLAN
    AGENT --> TR
    ORCH --> MEM
    ORCH --> RET --> VS
    MEM --> CS
    ORCH --> GW
    GW -->|"provider policy<br/>+ credentials"| CFGP
    GW --> CACHE
    GW --> ADPT
    GW --> METER
    METER -->|"budgets"| CFGP
    ORCH --> VAL

    ANA -.-> OBSC
    PLAN -.-> OBSC
    TR -.-> OBSC
    GW -.-> OBSC
    METER -.-> OBSC

    style REG fill:#fff4e5,stroke:#e8710a,stroke-width:3px
    style ORCH fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
    style PLAN fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
    style ECF fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style CFGP fill:#fce8e6,stroke:#c5221f,stroke-width:3px
    style CFGC fill:#fce8e6,stroke:#c5221f,stroke-width:2px
    style CONSUMER fill:#fce8e6,stroke:#c5221f,stroke-dasharray: 6 3
    style BEH fill:#f3e8fd,stroke:#7627bb,stroke-width:2px
```

Three components are highlighted because they are the architecture's load-bearing novelties:

- **Capability Registry** (orange) sits between the planner and everything a plugin contributes. The planner has no other route to a capability, which is what makes [ADR-0000 P17] structural.
- **ExecutionContext Factory** (green) is the *only* place an `ExecutionContext` is constructed. Everything downstream derives ([ADR-0000 P18]).
- **`ConfigurationProvider`** (red) is the *only* source of per-tenant configuration, and the only path by which consumer-owned data reaches the runtime outside a plugin. Note how many components depend on it — the policy engine for grants and the tenant ceiling, the planner for prompt templates, the gateway for provider policy and credentials, the meter for budgets. **No component reads configuration from anywhere else** ([ADR-0000 P19]).

Note also that `ConfigurationProvider` is a **port**, with the gRPC adapter behind it ([03 §5]). That matters for two reasons: the cache sits behind the port rather than in front of every caller, and tests substitute a fake without a network.

The **Behavior Resolver** (purple) sits between analysis and planning. Its position is the architecture's statement of [ADR-0000 P20]: Behaviors are resolved *before* planning and handed to the planner as input, so they shape what the planner considers. They are not consulted *during* generation, and they cannot intercept a response after the fact. If the resolver produces nothing — no matches, a stale configuration, or a blown latency budget — the planner receives an empty Behavior set and proceeds normally. **The path with zero Behaviors is the primary path, not a fallback.**

#### 3.4.2 Control Plane and Plugin Plane detail

The registry and plugin host warrant their own L3, because their interaction is where domain-agnosticism is either achieved or lost.

```mermaid
flowchart LR
    subgraph cp["Control Plane"]
        direction TB
        MAN["Manifest Validator<br/><i>schema · permissions ·<br/>ABI compatibility</i>"]
        DESC[("Capability<br/>Descriptor Store<br/><i>Postgres</i>")]
        IDX["Semantic Index<br/><i>embedding of descriptions<br/>for discovery at scale</i>"]
        RESOLVE["<b>Resolver</b><br/>requirements → ranked candidates<br/><i>scoped · authorized · pinned</i>"]
        LIFE["Lifecycle Manager<br/><i>load → validate → register →<br/>activate → drain → unload</i>"]
        BREAK["Circuit Breaker<br/><i>per plugin</i>"]
    end

    subgraph pp["Plugin Plane — separate processes"]
        direction TB
        PROXY["Plugin Proxy<br/><i>gRPC client · deadline ·<br/>narrowed ExecutionContext</i>"]
        HOST1["plugin-host: CRM<br/><i>own pod · own limits</i>"]
        HOST2["plugin-host: HR"]
    end

    PLANNER["Planner / Tool Router<br/><i>Execution Plane</i>"]

    LIFE --> MAN --> DESC
    DESC --> IDX
    PLANNER -->|"1 · requirements +<br/>ExecutionContext"| RESOLVE
    RESOLVE --> IDX
    RESOLVE --> DESC
    RESOLVE -->|"2 · ranked, authorized,<br/>version-pinned candidates"| PLANNER
    PLANNER -->|"3 · invoke pinned capability"| PROXY
    PROXY --> BREAK
    BREAK --> HOST1
    BREAK --> HOST2
    LIFE -.->|"register / drain"| HOST1
    LIFE -.->|"register / drain"| HOST2
    BREAK -.->|"trip → withdraw capabilities"| DESC

    style RESOLVE fill:#fff4e5,stroke:#e8710a,stroke-width:3px
    style pp stroke-dasharray: 6 3
```

Three properties this diagram is asserting, each specified fully in [05]:

1. **Authorization precedes selection.** The resolver filters by the principal's claims *before* returning candidates. A capability the caller may not invoke never reaches the planner, and therefore never reaches the model. This closes an injection-escalation path structurally rather than by output filtering ([ADR-0000 §7.1.1], [18 §4]).
2. **Resolution pins versions.** Candidates come back with tool contract, plugin, and ABI versions fixed. A deploy mid-run cannot change what a run is executing against ([ADR-0000 §9.2 rule 7]).
3. **A tripped breaker withdraws capabilities from the catalogue.** A failing plugin does not produce failing invocations; it produces a smaller catalogue, and the planner plans without it. This is [ADR-0000 P8] applied to the extension surface.

---

### 3.5 Component catalogue and ownership

**Every component below is owned by exactly one document.** This table is the DoD of this document: no orphans, no shared ownership.

| # | Component | Plane | Responsibility (one sentence) | Owner |
|---|---|---|---|---|
| C1 | gRPC Server | Edge | Terminates gRPC, exposes unary and server-streaming RPCs | [20] |
| C2 | Interceptor Stack | Edge | Applies recover, trace, metric, log, authn, claims, tenant, rate-limit, validate in a fixed order — **tracing precedes authentication** so auth failures are traceable ([20 §10]) | [20 §10] |
| C3 | **ExecutionContext Factory** | Edge | Constructs the single `ExecutionContext` per request from authenticated input | [06 §3] |
| C3a | **`TenantResolver` port** | Edge | Yields the `TenantId` for a request; the sole expression of tenancy model, wired once at the composition root ([ADR-0000 P21]) | [19 §2], [03 §6] |
| C4 | Stream Transport | Edge | Maps the internal event stream onto gRPC streaming and the SSE edge | [16 §10] |
| C5 | Rate Limiter | Edge | Enforces per-tenant RPM, TPM, concurrency, and cost limits at ingress | [19 §6] |
| C6 | **Capability Registry** | Control | Indexes, scopes, authorizes, and resolves all plugin-contributed capabilities | [05 §3] |
| C7 | Semantic Index | Control | Enables discovery when the catalogue exceeds prompt capacity | [05 §3.2] |
| C8 | Policy Engine | Control | Evaluates capability-level authorization from verified claims | [18 §3] |
| C9 | **`ConfigurationProvider` port** | Control | The single, exclusive source of per-tenant configuration; exposes typed resolution per configuration class | [19 §5], [ADR-0014] |
| C9a | ConfigurationProvider gRPC Adapter | Control | Calls the consuming application's configuration service; handles etags, retries, and provider-suggested TTLs | [19 §5] |
| C9b | Configuration Cache | Control | Two-tier (L1 in-process, L2 Redis) cache with TTL, event invalidation, single-flight, and the staleness contract | [19 §5] |
| C10 | Plugin Lifecycle Manager | Control | Discover → load → validate → register → activate → drain → unload | [05 §5] |
| C11 | Manifest Validator | Control | Rejects non-conforming plugins at load, before registration | [05 §4] |
| C12 | Plugin Host Client | Control | Proxies capability invocation with deadlines, breakers, narrowed context | [05 §6] |
| C13 | **AI Orchestrator** | Execution | Runs a turn through the composable stage pipeline | [06] |
| C14 | Stage Middleware Chain | Execution | Applies tracing, timing, cost, retry, breaker uniformly to every stage | [06 §5] |
| C15 | Conversation Analyzer | Execution | Derives intent, entities, and turn classification from the conversation | [06 §2] |
| C15a | **Behavior Resolver** | Execution | Evaluates triggers and conditions, assigns rollout/experiment arms, and composes the immutable `ResolvedBehaviorSet` for a turn | [27], [ADR-0015] |
| C15b | Trigger Evaluators | Execution | Five bounded evaluator types: semantic, keyword, capability, event, workflow-state | [27 §3] |
| C15c | Behavior Cache | Control | Holds resolved behavior definitions per tenant with pre-computed trigger embeddings; a view over the `behaviors` configuration class | [27 §6], [19 §5] |
| C16 | **Planner** | Execution | Turns intent into a validated, budget-bounded, version-pinned plan, **consuming the `ResolvedBehaviorSet` as input and remaining correct when it is empty** | [08] |
| C17 | Workflow Builder | Execution | Compiles a plan into an executable workflow definition | [08 §7] |
| C18 | Tool Router | Execution | Resolves a pinned capability to a concrete Tool at execution time, validates arguments, and dispatches | [09 §3.6] |
| C18a | **Tool Registry** | Control | Indexes Tool implementations and their execution characteristics; answers *how* a capability can be executed, as distinct from the Capability Registry's *what* ([ADR-0000 P22]) | [09 §3.2] |
| C18b | Policy Gate | Control | Evaluates authorization, budget, safety, compliance, and tenant limits before **every** tool invocation | [09 §3.8] |
| C18c | Approval Coordinator | Execution | Manages human-in-the-loop pause, approval, rejection, timeout, and resume | [09 §3.9] |
| C19 | Agent Runtime | Execution | Executes agents, supervisors, delegation, and handoff within bounds | [10] |
| C20 | Agent Registry | Execution | Advertises agent capabilities — a registry view, not a parallel store | [10 §4] |
| C21 | Workflow Engine — Scheduler | Execution | Leases tasks, fires timers, enforces heartbeats | [07 §6] |
| C22 | Workflow Engine — Executor | Execution | Executes nodes and appends to history | [07 §5] |
| C23 | Workflow History Store | Execution | Event-sourced instance history with snapshot and replay | [07 §5] |
| C24 | Validator Chain | Execution | Validates output structurally, semantically, and for safety — stream-compatible | [06 §2], [09 §11] |
| C25 | Memory Manager | Data | Reads, writes, and evicts across the six memory layers ([ADR-0026]) | [11] |
| C26 | Summarizer | Data | Compacts conversation history under a fidelity contract | [11 §5] |
| C27 | Retrieval Service | Data | Executes hybrid retrieval, reranking, dedup, and citation binding | [12 §8] |
| C28 | Ingestion Pipeline | Data | Fetch → parse → chunk → enrich → embed → index | [12 §3] |
| C29 | Embedding Service | Data | Manages embedding models, dimensions, and index generations | [12 §6] |
| C30 | VectorStore Port + adapters | Data | One capability-negotiated port over five vector backends | [13] |
| C31 | Conversation Store | Data | Durable conversation and turn persistence | [11 §4] |
| C32 | Blob Store Adapter | Data | Object storage for documents, large payloads, prompt logs | [22 §11] |
| C33 | **AI Gateway** | Model | Normalizes, routes, falls back, caches, and meters all model traffic | [14] |
| C34 | Provider Router | Model | Selects a model from requirements, policy, cost, and availability | [14 §3] |
| C35 | Fallback Controller | Model | Classifies errors and executes the degradation ladder | [14 §4] |
| C36 | Cost & Token Meter | Model | Counts tokens, prices calls, attributes spend, enforces budgets | [14 §6] |
| C37 | Response Cache | Model | Exact, prefix, and semantic caching with tenant-composed keys | [14 §7] |
| C38 | Provider Adapters ×6 | Model | Per-provider mapping of requests, streams, tools, and errors | [15] |
| C39 | Plugin Runtime | Plugin | Hosts one plugin in an isolated process under resource limits | [05 §6] |
| C40 | Sandbox Supervisor | Plugin | Enforces network, filesystem, and resource policy on a plugin | [18 §8] |
| C41 | Event Publisher + Outbox Relay | Control | Guarantees publish-after-commit via the transactional outbox | [17 §6] |
| C42 | Event Consumers | Control | Durable subscribers, projections, DLQ handling | [17 §7] |
| C43 | Observability Facade | Observability | Single entry point for traces, metrics, logs, audit, and cost | [23] |
| C44 | Audit Writer | Observability | Appends immutable audit records | [23 §8] |
| C45 | Prompt Log Sink | Observability | Captures redacted prompts and completions, opt-in per tenant | [23 §5] |

---

### 3.6 Communication model

Four mechanisms, with a decision rule rather than a preference.

| Mechanism | Used when | Latency | Guarantees | Examples |
|---|---|---|---|---|
| **In-process call** | Both parties are in the same run mode and the same failure domain | ~0 | Synchronous, transactional, compile-time typed | Orchestrator → Planner; Memory → Conversation Store |
| **gRPC** | Crossing a process boundary where the caller needs the result now | 1–3 ms p50 + work | Deadline-propagating, typed, streaming-capable | Client → runtime-api; runtime-api → plugin-host |
| **Event (JetStream)** | The caller does not need the result, or the work must survive the caller | ~ms publish | At-least-once, ordered per subject, durable | Turn completed; memory extraction; audit; usage records |
| **Durable task (JetStream + Postgres)** | The work must survive process death and resume exactly where it stopped | queue-dependent | At-least-once with idempotent nodes; leased | Workflow node execution; ingestion jobs |

#### 3.6.1 The decision rule

```mermaid
flowchart TD
    START["A needs B to do work"] --> Q1{"Does A need<br/>the result to<br/>continue?"}
    Q1 -->|No| Q2{"Must the work survive<br/>A's process dying?"}
    Q2 -->|No| INPROC_ASYNC["In-process goroutine<br/><i>bounded, supervised</i>"]
    Q2 -->|Yes| EVENT["<b>Publish event</b><br/>via outbox"]

    Q1 -->|Yes| Q3{"Same process<br/>and failure domain?"}
    Q3 -->|Yes| INPROC["<b>In-process call</b>"]
    Q3 -->|No| Q4{"Can it take<br/>longer than a<br/>request deadline?"}
    Q4 -->|No| GRPC["<b>gRPC call</b><br/>with propagated deadline"]
    Q4 -->|Yes| DURABLE["<b>Durable task</b><br/>+ suspend the workflow"]

    style EVENT fill:#e6f4ea,stroke:#137333
    style GRPC fill:#e8f0fe,stroke:#1a73e8
    style DURABLE fill:#fff4e5,stroke:#e8710a
```

**Rule 1: no synchronous chain crosses more than two process boundaries.** Client → runtime-api → plugin-host is the maximum. A plugin needing another plugin's capability goes back through the runtime, so budgets, authorization, and tracing apply to every hop. Direct plugin-to-plugin calls are forbidden.

**Rule 2: every asynchronous publish uses the transactional outbox.** A state change and its event are committed together or not at all ([17 §6]). Publishing directly from application code is a defect.

---

### 3.7 Request lifecycles

#### 3.7.1 Synchronous streaming turn — the common path

```mermaid
sequenceDiagram
    autonumber
    participant C as Consuming App
    participant E as Edge<br/>(interceptors)
    participant O as Orchestrator
    participant R as Capability<br/>Registry
    participant P as Planner
    participant M as Memory
    participant RET as Retrieval
    participant PH as Plugin Host
    participant G as AI Gateway
    participant LLM as Provider

    C->>E: RunTurn(conversation, input, signed claims)
    E->>E: authn caller · verify claims · resolve tenant
    E->>E: construct ExecutionContext<br/>(tenant, principal, budgets, deadline)
    E->>O: Run(ctx, ExecutionContext)
    O-->>C: stream: turn.started

    O->>M: load working + conversation memory
    M-->>O: history (compacted if over budget)
    O->>P: plan(intent, ExecutionContext)
    P->>R: resolve(requirements, ExecutionContext)
    Note over R: scope by tenant + principal<br/>authorize BEFORE selection<br/>pin versions
    R-->>P: ranked, authorized candidates
    P-->>O: validated plan (budget-bounded)
    O-->>C: stream: plan.ready

    O->>PH: invoke pinned capability (narrowed ctx)
    PH-->>O: result
    O-->>C: stream: tool.completed

    O->>RET: retrieve(query, ExecutionContext)
    RET-->>O: cited chunks
    O->>O: build context (token budget allocation)

    O->>G: complete(request, ExecutionContext)
    G->>G: route · check cache · check budget
    G->>LLM: stream completion
    loop token stream
        LLM-->>G: delta
        G-->>O: normalized event
        O->>O: streaming validators
        O-->>C: stream: token
    end
    LLM-->>G: usage
    G->>G: meter cost, attribute to tenant

    O->>M: write turn + schedule extraction (async)
    O-->>C: stream: turn.completed (usage, versions)
```

**The provider-failure branch** ([ADR-0000 P8] — model calls are on the safety-critical path in the sense that they cannot be silently skipped, but provider *choice* degrades):

```mermaid
sequenceDiagram
    autonumber
    participant O as Orchestrator
    participant G as AI Gateway
    participant P1 as Primary Provider
    participant P2 as Fallback Provider
    participant C as Client

    O->>G: complete(request, ExecutionContext)
    G->>P1: stream
    P1--xG: 429 / 5xx / timeout
    G->>G: classify error → retryable?
    alt retryable, budget remains
        G->>G: backoff (deadline-aware)
        G->>P2: stream on fallback model
        P2-->>G: deltas
        G-->>O: events + degradation flag
        O-->>C: stream: degraded(reason, model)
    else terminal, or deadline exhausted
        G-->>O: terminal error (typed)
        O-->>C: stream: error(code, retryable, partial output retained)
    end
```

Note what is **not** silent: degradation emits a client-visible event and a trace attribute. An operator can alert on degradation rate; a consumer can surface it. [ADR-0000 P8] requires degradation be observable, never invisible.

#### 3.7.2 Durable workflow turn — long-running path

```mermaid
sequenceDiagram
    autonumber
    participant C as Consuming App
    participant API as runtime-api
    participant PG as Postgres
    participant NATS as JetStream
    participant W as runtime-workflow
    participant PH as Plugin Host

    C->>API: StartRun(input, signed claims)
    API->>API: construct ExecutionContext
    API->>API: plan → compile to workflow definition
    API->>PG: BEGIN · persist instance + history[0] · outbox row · COMMIT
    API-->>C: run_id (immediately)
    PG->>NATS: outbox relay publishes task

    NATS->>W: deliver task (lease)
    W->>PG: load history · replay to current state
    W->>W: rehydrate ExecutionContext (re-validate claims)
    W->>PH: execute node (narrowed ctx, deadline)
    PH-->>W: result
    W->>PG: BEGIN · append history · next task to outbox · COMMIT
    W->>NATS: ack

    Note over W,PG: crash here → lease expires →<br/>redelivered → replay is deterministic →<br/>node re-executed idempotently

    loop until terminal
        NATS->>W: next task
        W->>PG: append history
    end

    W->>PG: mark complete · emit run.completed
    C->>API: StreamRun(run_id) — reconnect any time
    API->>PG: read history from sequence
    API-->>C: replay events + live tail
```

**Three properties this asserts**, each owned by [07]:

- **Durability boundary is the Postgres commit.** Before it, work is lost on crash and the caller knows. After it, work resumes. There is no ambiguous third state ([ADR-0000 P7]).
- **Replay is deterministic**, which requires nodes be idempotent and forbids ambient non-determinism in node code ([ADR-0000 P9]).
- **`ExecutionContext` is rehydrated and re-validated**, never trusted from history alone. A revoked grant does not keep executing because a run started before revocation ([ADR-0000 P18]).

---

### 3.8 State topology

| Store | Holds | Consistency | Durability | Tenant isolation | Failure behaviour |
|---|---|---|---|---|---|
| **PostgreSQL** | Conversations, turns, workflow instances + history, capability descriptors, audit, outbox, embeddings (pgvector). **No tenant configuration, no secrets** ([ADR-0000 P19]) | Strong, transactional | Primary + replicas, PITR | **Row-level security**, tenant column on every table ([19 §4]) | **Fail closed.** Safety-critical; no degraded mode |
| **Redis** | Configuration cache L2 (**never secrets**), response cache, rate-limit counters, stream resume buffers, distributed locks | Eventual, best-effort | Ephemeral — nothing exclusively here | Tenant-composed key prefixes | **Degrade.** Config falls back to the provider call; cache misses; conservative local rate limits; streams lose resumability |
| **Process memory** | Configuration cache L1, including **secrets — which live nowhere else** | Per-pod; bounded staleness vs L2 | None by design | Tenant-composed keys, bounded LRU | Repopulated from L2 or the provider. Secrets always re-fetched |
| **Object Storage** | Source documents, large payloads, exported prompt logs | Read-after-write | Replicated by provider | Tenant-prefixed paths, per-tenant keys where required | **Degrade** for reads of enrichment data; **fail closed** for audit export |
| **Vector Store** (pgvector default) | Embeddings + metadata | Eventual on write visibility, backend-dependent ([13 §5]) | Backend-dependent | Namespace or collection per tenant ([13 §3]) | **Degrade.** Retrieval returns empty with an explicit low-confidence signal to the LLM ([12 §13]) |
| **NATS JetStream** | Events, task queues, DLQ, KV | Per-subject ordering, at-least-once | File-backed, replicated | Tenant encoded in the subject ([17 §3]) | **Fail closed** for durable task dispatch; **buffer then fail** for events — the outbox retains them |

**Two rules make this table trustworthy:**

1. *Nothing that must survive lives only in Redis.* Redis is an accelerator and a coordination surface, never a system of record. An operator can flush it during an incident and lose only performance and stream resumability.
2. *No tenant configuration or secret is durable anywhere in the runtime.* Configuration exists only in bounded caches; secrets exist only in process memory. A full backup of every runtime datastore contains no consumer credential and no consumer policy — which is a deliberate and significant reduction in what a compromise of our storage would yield ([ADR-0000 P19]).

---

### 3.9 Trust boundaries and the authorization split

```mermaid
flowchart TB
    subgraph tb1["Trust Boundary 1 — Public / Consumer"]
        CLIENT["Consuming Application<br/><b>owns users, roles, permissions,<br/>and all tenant configuration</b>"]
        CPROV["ConfigurationProvider<br/><i>supplies grants, policy,<br/>secrets, budgets</i>"]
    end

    subgraph tb2["Trust Boundary 2 — Runtime"]
        EDGE["Edge<br/><i>authenticate caller<br/>verify claim signature<br/>enforce grant ceiling</i>"]
        CORE["Execution · Data · Model<br/><i>operates under ExecutionContext</i>"]
        REGISTRY["Capability Registry<br/><i>capability-level authorization</i>"]
    end

    subgraph tb3["Trust Boundary 3 — Plugin (untrusted)"]
        PLUGIN["Plugin Host<br/><i>narrowed context only</i>"]
    end

    subgraph tb4["Trust Boundary 4 — External"]
        PROVIDER["LLM Providers"]
        SOR["Domain systems of record"]
    end

    CLIENT -->|"① mTLS / service JWT<br/>+ signed user claims"| EDGE
    EDGE -->|"⓪ mTLS pull: grants, ceiling,<br/>policy, secrets, budgets"| CPROV
    EDGE -->|"② ExecutionContext<br/>(verified, ceiling-capped)"| CORE
    CORE -->|"③ resolve — authz before selection"| REGISTRY
    REGISTRY -->|"④ narrowed context<br/>+ pinned capability"| PLUGIN
    PLUGIN -->|"⑤ plugin's own credentials —<br/>never the user's"| SOR
    CORE -->|"⑥ platform credentials<br/>+ redacted content"| PROVIDER

    style tb3 stroke-dasharray: 6 3
    style tb4 stroke-dasharray: 6 3
    style REGISTRY fill:#fff4e5,stroke:#e8710a,stroke-width:3px
```

#### 3.9.1 The authorization split ([ADR-0013])

This is the decision that most shapes the runtime's security surface, and it is worth stating precisely.

| Concern | Owner | Rationale |
|---|---|---|
| Who the user is | **Consuming application** | It owns the user relationship and the IdP integration |
| What roles and permissions the user has | **Consuming application** | Business permissions are business logic ([ADR-0000 P1]). A permission model in the runtime would be a domain model in the runtime |
| Whether a user may perform a *business* action | **Consuming application** | Same |
| Whether the *calling application* is who it claims | **Runtime** | Service-to-service authentication is infrastructure |
| Whether asserted claims are authentic and unexpired | **Runtime** | Signature, issuer, audience, expiry verification |
| The value of the tenant grant ceiling | **Consuming application**, supplied via `ConfigurationProvider` | The ceiling is configuration, not platform state ([ADR-0000 P19]) |
| Whether asserted claims exceed that ceiling | **Runtime** | The bound on how much a compromised or buggy consumer can assert |
| Whether *this caller* may invoke *this capability* | **Runtime** | Capability-level authorization at registry resolution |
| Whether a capability requires human confirmation | **Runtime**, from the capability's declared side-effect class | Destructive-action gating is a runtime concern ([09 §10]) |

**How it works concretely:**

1. The consuming application authenticates its user against its own IdP and decides what that user is allowed to do.
2. It calls the runtime with (a) its own service identity — mTLS or a service JWT — and (b) a **signed claim set** asserting subject, tenant, and **granted capability scopes** on the user's behalf.
3. The Edge Plane verifies the caller's identity, verifies the claim signature, issuer, audience, and expiry, and checks the asserted scopes against the **tenant grant ceiling** — the maximum set provisioned for that tenant. Assertions beyond the ceiling are rejected, not clamped, and are alerted on as a potential compromise.
4. The verified claims become part of the `ExecutionContext` and are propagated, narrowed at every derivation, never widened.
5. The Capability Registry filters candidates by required-scope against granted-scope **before selection**. Unauthorized capabilities are never presented to the planner or the model.
6. Plugins receive a **narrowed** context — the tenant, the correlation IDs, and only the claims relevant to the invoked capability. A plugin never sees the raw token or the full claim set.
7. Plugins authenticate to domain systems with **their own** credentials. The runtime never forwards user credentials to a system of record.

**What the runtime deliberately does not have:** a user table, a role model, a permission store, a group hierarchy, an admin UI for permissions, or any ability to answer "what can Alice do?" It can only answer "does this verified claim set grant this capability scope?"

#### 3.9.2 Residual risk, stated plainly

**The runtime's authorization correctness is bounded by its consumers' claim-assertion correctness.** A consuming application that over-asserts — through a bug or a compromise — obtains capabilities its user should not have.

This is inherent to the decision, not an oversight, and it is the correct trade: the alternative is a permission model in the runtime, which is a domain model in the runtime, which falsifies the platform thesis ([ADR-0000 §3.2]).

Four controls bound the damage; none eliminate it:

- **The tenant grant ceiling** caps the blast radius at what the tenant was provisioned, regardless of what the request path asserts.
- **Claims are short-lived and audience-bound**, limiting replay.
- **Every resolution and invocation is audited** with the asserting application, the claim set, and the resolved capability — so over-assertion is detectable after the fact ([23 §8]).
- **Destructive capabilities require confirmation** independent of claims ([09 §10]).

#### 3.9.3 A weakening introduced by P19, stated explicitly

Adding [ADR-0000 P19] means the consuming application now supplies **both** the asserted claims *and* the grant ceiling that bounds them. Those are no longer independent, and the ceiling therefore defends against a narrower threat than it did before.

**What the ceiling still defends against:**
- A compromised or stolen claim-signing key. Claims are asserted on the request path; the ceiling arrives on a separate, mTLS-authenticated channel with its own service identity, so forging claims does not let an attacker raise the ceiling.
- Bugs in the consumer's request path — the common, non-adversarial case, and the one that actually happens.
- Privilege escalation *within* a compromised session, since the ceiling is cached with a TTL and cannot be changed per request.

**What it no longer defends against:**
- Full compromise of the consuming application, which can raise its own ceiling on the next configuration refresh.

**This is a real reduction in defense-in-depth, and it is accepted.** The alternative — a runtime-held ceiling provisioned out-of-band — would mean the runtime owns a per-tenant permission setting, which is exactly the tenant configuration P19 exists to exclude. Choosing otherwise would trade a security property we can partially recover elsewhere for a coupling we cannot.

Two compensating controls narrow the remaining gap, and [18] owns whether they are sufficient:
- **Ceiling changes are audited and alertable.** A ceiling that widens is an auditable event with the asserting service identity attached, so full-consumer compromise is *detectable* even though it is not *preventable*.
- **Ceiling widening beyond a configured rate is treated as an incident signal**, not silently applied.

[18] owns the full threat model. This section states the boundary and its cost; it does not claim the boundary is free.

---

### 3.10 Cross-cutting propagation

Every cross-cutting concern travels one way: inside `ExecutionContext` ([ADR-0000 P18]).

```mermaid
flowchart LR
    subgraph construct["Constructed once — Edge Plane"]
        direction TB
        IN["Verified caller identity<br/>Verified claims (ceiling-capped)<br/>Tenant<br/>Request deadline<br/>Tenant budgets"]
    end

    EC["<b>ExecutionContext</b><br/><br/>identity · correlation<br/>governance · facilities<br/>runtime access · metadata"]

    subgraph derive["Derived — narrowing only"]
        direction TB
        D1["Stage<br/><i>− stage timeout</i>"]
        D2["Sub-agent<br/><i>− depth, − budget share,<br/>− tool grants</i>"]
        D3["Plugin call<br/><i>− claims to capability scope,<br/>− deadline</i>"]
        D4["Child workflow<br/><i>serialized, re-validated on resume</i>"]
    end

    IN --> EC
    EC --> D1
    EC --> D2
    EC --> D3
    EC --> D4

    D2 -.->|"cannot widen"| EC
    D3 -.->|"cannot widen"| EC

    style EC fill:#e6f4ea,stroke:#137333,stroke-width:3px
```

| Concern | Carried how | Enforced where |
|---|---|---|
| **Tenancy** | Tenant ID, non-nullable | Postgres RLS session variable; vector namespace; cache key; event subject ([19 §4]) |
| **Identity** | Verified claims + granted scopes | Registry resolution, before selection (§3.9) |
| **Tracing** | W3C trace context | Interceptors; gRPC metadata; event envelope; plugin call metadata ([23 §2]) |
| **Deadline** | Absolute time, monotonic-safe | `context.Context` for cancellation; re-derived per hop, never extended |
| **Budgets** | Remaining tokens, cost, depth, steps | Checked before each LLM call, agent step, and capability invocation ([ADR-0000 P6]) |
| **Cost attribution** | Tenant, product, feature, request | Gateway meter writes to the cost ledger ([14 §6]) |
| **Logging** | Logger pre-bound to all correlation fields | No component constructs its own logger ([25 §8]) |

**The narrowing rule is one-directional and absolute:** derivation may remove privilege, shrink a budget, or shorten a deadline. It may never add, grow, or extend. This makes privilege escalation across an agent-delegation tree structurally impossible rather than merely unlikely.

#### 3.10.1 Tenancy at any cardinality

There is **no single-tenant mode** ([ADR-0000 P21], [ADR-0016]). A standalone application is a deployment whose tenant set has cardinality one, and the runtime cannot tell the difference — because nothing in it is permitted to ask.

The entire expression of tenancy model is one adapter choice at the composition root:

```mermaid
flowchart LR
    REQ["Authenticated<br/>request"] --> TR["<b>TenantResolver</b><br/><i>port, Edge Plane</i>"]

    subgraph adapters["Exactly one adapter is wired, at the composition root"]
        direction TB
        CTR["<b>ClaimTenantResolver</b><br/><i>reads the verified tenant claim</i>"]
        FTR["<b>FixedTenantResolver</b><br/><i>returns a configured constant</i>"]
    end

    TR -.->|"multi-tenant deployment"| CTR
    TR -.->|"standalone deployment"| FTR
    CTR --> EC["ExecutionContext<br/><i>TenantId always present,<br/>always non-empty</i>"]
    FTR --> EC
    EC --> REST["<b>Everything downstream —<br/>identical in both cases</b>"]

    style EC fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style REST fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
```

| Concern | Behaviour at cardinality one |
|---|---|
| `TenantId` | A configured constant. Present, non-empty, and **never a sentinel any code checks for** |
| Postgres RLS | **Stays engaged.** The predicate always matches; the code path is identical |
| Cache keys, vector namespaces, event subjects | Still tenant-composed. One value, same composition |
| Quotas, budgets, rate limits | Still enforced. They bound absolute usage; contention simply never occurs |
| `ConfigurationProvider` | Identical contract. A standalone consumer's implementation may ignore the tenant argument entirely, and the runtime never knows |
| Capability Registry scoping | Identical. Resolution still filters by tenant and principal |
| Behaviors, memory, workflow, gateway, streaming | Identical. **No feature requires cardinality > 1 to be meaningful** |
| Telemetry | Tenant label present with a constant value — a small, accepted cost |

**The fixed tenant ID is *deployment* configuration, not tenant configuration** (§3.12.5). It comes from environment or ConfigMap and is validated at startup. Sourcing it from `ConfigurationProvider` would be circular — you would need a tenant to resolve the tenant.

**Adding a second tenant to a standalone deployment is a configuration change**: swap the resolver adapter and provision the tenant with the consumer. No migration, no schema change, and no previously-dead code path becoming live. That reversibility is the point, and it is why the tempting optimizations — disable RLS, drop the tenant predicate, skip cache-key composition — are all rejected. Each buys a few percent and costs this property permanently ([ADR-0000 P21]).

---

### 3.11 Deployment view

```mermaid
flowchart TB
    subgraph ingress["Ingress"]
        LB["Load Balancer / Ingress<br/><i>gRPC + HTTP/2, SSE passthrough</i>"]
    end

    subgraph ns["Kubernetes namespace: ai-runtime"]
        direction TB

        subgraph d1["Deployment: runtime-api"]
            A1["pod"] --- A2["pod"] --- A3["pod"]
            HPA1["HPA: in-flight concurrency<br/>PDB: minAvailable 50%<br/>preStop: drain streams"]
        end

        subgraph d2["Deployment: runtime-workflow"]
            W1["pod"] --- W2["pod"]
            HPA2["KEDA: JetStream queue depth<br/>preStop: release leases"]
        end

        subgraph d3["Deployment: runtime-consumer"]
            K1["pod"] --- K2["pod"]
            HPA3["KEDA: consumer lag<br/>preStop: ack in-flight"]
        end

        subgraph d4["Deployment: runtime-ingest"]
            I1["pod"]
            HPA4["KEDA: job queue depth<br/>CPU-weighted"]
        end

        subgraph d5["Deployments: plugin-host (one per plugin)"]
            P1["CRM plugin<br/><i>own limits, own SA,<br/>NetworkPolicy: egress allowlist</i>"]
            P2["HR plugin"]
        end

        CM["ConfigMaps · Secrets<br/><i>via CSI secret store</i>"]
        JOB["Job: schema migration<br/><i>expand/contract, runs before rollout</i>"]
    end

    subgraph data["Data services"]
        PG[("PostgreSQL<br/>primary + replica<br/>pgvector")]
        RD[("Redis")]
        NT{{"NATS JetStream<br/>3-node cluster"}}
        OS[("Object Storage")]
    end

    LB --> d1
    d1 --> PG & RD & NT & OS
    d2 --> PG & NT
    d3 --> PG & NT
    d4 --> PG & NT & OS
    d1 -->|"gRPC, mTLS"| d5
    d2 -->|"gRPC, mTLS"| d5
    JOB --> PG

    style d5 stroke-dasharray: 6 3
```

#### 3.11.1 The run-mode model

One image, one binary, a `--role` flag. The composition root wires only the components that role needs ([03 §6]).

| Property | Consequence |
|---|---|
| **One image, one build, one version** | No cross-service version skew within a release. Internal contract changes fail at compile time |
| **Separate Deployments per role** | Independent replicas, resources, HPA signals, and disruption budgets |
| **Separate failure domains** | An ingest pod OOM cannot affect a live conversation |
| **Extraction is a packaging change, not a rewrite** | If a role must become its own service, its module boundary already exists ([04 §4]) |

**The honest cost:** the image contains code every role does not run, so it is larger than four purpose-built images and its security surface is the union of all roles'. Accepted at this stage — the compile-time coupling guarantee is worth more than image size while the internal contracts are still moving. [04] states the condition under which this inverts.

#### 3.11.2 Plugin deployment

Plugins are **separate Deployments, not sidecars**. Each gets its own service account, resource limits, and NetworkPolicy egress allowlist. The reasoning: a sidecar shares the pod lifecycle and the node's blast radius with the runtime, which contradicts the isolation that [ADR-0002] exists to provide. Separate deployments also let a plugin scale on its own invocation rate rather than on runtime-api's replica count.

The cost is a network hop rather than a loopback call — roughly 1–3 ms p50, which is a rounding error against provider latency ([ADR-0000 §10.1]) and squarely worth crash isolation.

---

### 3.12 Configuration architecture

The runtime is **configuration-driven and configuration-stateless** ([ADR-0000 P19]). Every per-tenant setting is pulled from the consuming application through one port. This section specifies the flow, the classes, the caching strategy, and the staleness contract. [ADR-0014] and [19 §5] own the full contract.

#### 3.12.1 The flow

```mermaid
sequenceDiagram
    autonumber
    participant APP as Consuming App
    participant CP as ConfigurationProvider<br/>(consumer-operated)
    participant ADPT as gRPC Adapter
    participant L2 as L2 Cache<br/>(Redis, shared)
    participant L1 as L1 Cache<br/>(in-process)
    participant PORT as ConfigurationProvider<br/>port
    participant RT as Runtime components

    APP->>CP: operator changes a model preference

    Note over RT,PORT: Turn begins — Edge constructs ExecutionContext
    RT->>PORT: resolve(tenant, class)
    PORT->>L1: lookup
    alt L1 fresh
        L1-->>PORT: config (0 network hops)
    else L1 miss or expired
        PORT->>L2: lookup
        alt L2 fresh
            L2-->>L1: populate
            L1-->>PORT: config
        else L2 miss or expired
            PORT->>ADPT: fetch
            ADPT->>CP: GetTenantConfiguration(tenant, classes, etag)
            alt provider healthy
                CP-->>ADPT: config + etag + provider-suggested TTL
                ADPT->>L2: store (TTL)
                ADPT->>L1: store (shorter TTL)
                ADPT-->>PORT: config
            else provider unavailable
                ADPT->>L2: read last-known-good
                alt within stale window
                    L2-->>PORT: stale config + degradation flag
                    Note over PORT,RT: emits config.stale event<br/>+ trace attribute
                else beyond hard expiry
                    PORT-->>RT: error — see §3.12.4
                end
            end
        end
    end
    PORT-->>RT: resolved configuration (immutable snapshot)

    CP--)L2: invalidation event (subject: config.<tenant>.<class>)
    L2--)L1: fan-out invalidation via JetStream
```

**Two refresh mechanisms, deliberately both:**

- **TTL expiry (pull)** is the correctness floor. It works with no cooperation from the consumer beyond answering the RPC, so a consumer that implements nothing else is still correct — just slower to see changes.
- **Invalidation events (push)** are the latency optimization. A consumer that publishes them gets near-immediate propagation. A consumer that does not still works.

Making push optional is the difference between a contract teams can adopt in a day and one that requires them to operate an event publisher before their first turn ([00 §7.2]).

#### 3.12.2 Configuration classes

Classes exist because different configuration has different freshness needs, different failure behaviour, and different sensitivity. They are resolved and cached independently.

| Class | Contents | TTL | Stale window | Behaviour at hard expiry | Sensitivity |
|---|---|---|---|---|---|
| **Grants** | Capability permissions, tenant grant ceiling | 60 s | 5 min | **Fail closed** — deny the turn | High |
| **Policy** | Content rules, safety thresholds, confirmation requirements | 60 s | 5 min | **Fail closed** | High |
| **Secrets** | Provider credentials | 5 min | **None** | **Fail closed** — never served stale | **Critical** |
| **Providers** | Model preferences, routing policy, fallback order | 5 min | 30 min | **Degrade** to platform defaults | Medium |
| **Prompts** | Prompt templates by label | 5 min | 30 min | **Degrade** to last-known-good, then fail the affected stage | Medium |
| **Budgets** | Token, cost, rate, concurrency limits | 60 s | 5 min | **Fail closed** — treat as exhausted | High |
| **Composition** | Enabled plugins, pipeline overrides | 5 min | 30 min | **Degrade** to last-known-good | Low |
| **Behaviors** | Behavior definitions: triggers, conditions, instructions, filters, escalation, rollout stage, experiment arms (§3.13) | 5 min | 30 min | **Degrade** to last-known-good, then to the **empty Behavior set** — unless a definition declares `safety_critical`, in which case **fail closed** | Medium |

The split follows [ADR-0000 P8] exactly: **safety configuration fails closed, enrichment configuration degrades.** A tenant whose grant configuration cannot be resolved gets an error, not a default — because the only safe default for "what is this tenant allowed to do" is *nothing*. A tenant whose model preference cannot be resolved gets the platform default and a degradation signal.

**Secrets are never served stale.** A revoked credential must stop working promptly, and a 5-minute TTL with no stale window is the bound on how long a revocation takes effect.

#### 3.12.3 Cache design

| Property | Decision | Rationale |
|---|---|---|
| **Topology** | Two tiers: L1 in-process per pod, L2 Redis shared | L1 keeps the common path at zero network hops, satisfying the ≤5 ms p95 budget. L2 means a pod restart or scale-out does not stampede the consumer |
| **Key** | `tenant : class : config-version` | Tenant-composed, per [ADR-0000 P14]. Version in the key makes invalidation a write of a new key rather than a delete race |
| **L1 TTL** | Class TTL, capped at 30 s | Bounds the window in which two pods disagree |
| **Bounds** | Per-pod entry cap with LRU eviction | [ADR-0000 P6] — a large tenant count must not become unbounded memory |
| **Stampede control** | Single-flight per key; jittered TTLs | A popular tenant's expiry must not produce N simultaneous calls to the consumer |
| **Negative caching** | Errors cached briefly (5 s), separately from values | A consumer outage must not become a request-rate amplifier against them |
| **Secrets** | L1 only, never written to L2 | Credentials do not go to Redis. The blast radius of a Redis compromise must not include consumer credentials |
| **Persistence** | **None.** Never written to Postgres | [ADR-0000 P19]. Flushing every cache must cost latency and nothing else |
| **Snapshot semantics** | Configuration resolved at the start of a turn is **pinned for that turn** | A mid-turn refresh must not change the model between two calls in the same turn. Consistent with version pinning at decision time ([ADR-0000 §9.2 rule 7]) |

#### 3.12.4 Failure and the staleness contract

Three states, in order:

1. **Fresh** — within TTL. Normal operation, no signal.
2. **Stale-but-serving** — TTL expired, within the class's stale window, provider unreachable. Configuration is served, a `config.stale` trace attribute and metric are emitted, and the turn proceeds. **Visible degradation, never silent** ([ADR-0000 P8]).
3. **Hard expiry** — past the stale window. Behaviour is per class (§3.12.2): safety classes deny; enrichment classes fall back to platform defaults and emit a degradation event.

This is the concrete bound on the availability coupling P19 introduces. A consumer's `ConfigurationProvider` outage does **not** immediately break their AI features: for the length of the stale window, everything continues with a degradation signal. Past it, safety-critical operations stop.

**What this does not do:** it does not make the runtime independent of consumer availability. A consumer whose config service is down for longer than 5 minutes loses AI functionality. That is a real, accepted cost of P19, recorded as risk R8 in [00 §9] with [ADR-0000 §14 trigger 12] as the reopening condition.

#### 3.12.5 What is *not* tenant configuration

Deliberately distinguished, because conflating the two would put operator settings behind a consumer's RPC:

| Deployment configuration (operator-owned) | Tenant configuration (consumer-owned) |
|---|---|
| Listen ports, TLS material for our own endpoints | Provider credentials |
| Database connection strings, pool sizes | Which provider a tenant uses |
| JetStream cluster addresses, stream settings | Which plugins a tenant enables |
| Log level, sampling rates, telemetry endpoints | A tenant's budget |
| Feature flags for platform rollout | A tenant's prompts |

Deployment configuration comes from environment and ConfigMaps, is validated at startup, and fails fast ([22 §2]). It is never tenant-scoped, and a tenant can never influence it.

---

### 3.13 Conversation Behavior Framework

A first-class platform capability ([ADR-0000 P20]) letting consumers steer AI conduct declaratively, without forking the platform or writing a plugin. This section places it architecturally; **[27] owns the full specification** and [ADR-0015] owns the design decision.

#### 3.13.1 Position in the turn

```mermaid
flowchart LR
    IN["Turn input"] --> ANA["Conversation<br/>Analyzer"]
    ANA --> BR["<b>Behavior Resolver</b>"]

    subgraph br["Behavior resolution — bounded, ≤15ms p95"]
        direction TB
        T["1 · Evaluate triggers<br/><i>semantic · keyword · capability<br/>event · workflow-state</i>"]
        C["2 · Apply conditions<br/><i>filters over context</i>"]
        A["3 · Assign rollout + experiment arm<br/><i>deterministic hash — no stored buckets</i>"]
        K["4 · Compose activated set<br/><i>total, reproducible ordering</i>"]
        T --> C --> A --> K
    end

    BR --> br
    br --> RB["<b>ResolvedBehaviorSet</b><br/><i>immutable, pinned for the turn</i>"]
    RB --> PLAN["Planner"]

    RB -.->|"instructions"| PLAN
    RB -.->|"capability filters"| REG["Capability<br/>Registry"]
    RB -.->|"knowledge scope"| RET["Retrieval"]
    RB -.->|"output contract"| VAL["Validators"]
    RB -.->|"escalation rules"| AG["Agent Runtime"]
    RB -.->|"budget narrowing"| MET["Cost Meter"]

    PLAN --> OUT["Plan → execution"]

    EMPTY["No matches, stale config,<br/>or budget exceeded"] -.->|"empty set —<br/><b>the primary path</b>"| PLAN

    style br fill:#f3e8fd,stroke:#7627bb
    style RB fill:#f3e8fd,stroke:#7627bb,stroke-width:3px
    style EMPTY stroke-dasharray: 4 4
```

**Behaviors influence eight downstream consumers, and only these eight** ([27 §3.5]). Each is an *input constraint*, never a post-hoc interception:

| Influence | Consumer | Constraint |
|---|---|---|
| Instruction overrides | Planner, Prompt Builder | Composed in priority order; appended to system context, never replacing platform safety instructions |
| Capability selection rules | Capability Registry resolution | Expressed as constraints on a `Requirement` — kind, side-effect class, tag, or explicit ID. **Denials always win** |
| Knowledge source scoping | Retrieval | Union of includes minus union of excludes; can never widen beyond the tenant's granted sources |
| Output contract | Validator chain | Constrains generation shape; the LLM still generates |
| Escalation rules | Agent Runtime | May force human handoff; may never suppress one another behavior requires |
| Budget modifiers | Cost Meter | **Narrowing only** — a Behavior may lower a budget, never raise it, mirroring [ADR-0000 P18]'s derivation rule |

#### 3.13.2 Composition and conflict resolution

Multiple Behaviors may activate on one turn. Resolution is **total, deterministic, and never load-order dependent** — the same requirement placed on capability conflict resolution ([ADR-0000 §7.4]).

Ordering: **priority (descending) → trigger specificity (descending) → behavior ID (ascending)**. The final tiebreak guarantees totality.

| Influence | Composition rule | Rationale |
|---|---|---|
| Instructions | **Append**, in resolved order | Multiple steers can coexist; order is reproducible |
| Capability filters | **Intersect**; deny beats allow | Preserves deny-by-default ([18 §3]). A Behavior can never grant what the Principal lacks |
| Knowledge scope | Union of includes, minus union of excludes | Excludes are safety-shaped and must dominate |
| Output contract | **Exclusive** — highest priority wins | Two contracts cannot both hold. A tie is a **configuration validation error**, surfaced to the consumer at resolution, not silently broken |
| Escalation | **Union** — any match applies | Escalation is safety-shaped; suppression is not composable |
| Budget modifiers | **Minimum wins** | Narrowing-only, per [ADR-0000 P18] |
| Model policy override | Exclusive — highest priority wins | Within the tenant's configured provider grants |

#### 3.13.3 Rollout and experimentation without state

Staged rollout and A/B testing are expressed **in the definition** and assigned **statelessly**:

- Assignment is a deterministic function of `(subject identity, experiment identity, arm weights)` — a stable hash. The same subject always lands in the same arm without the runtime storing a single bucket.
- A consumer may **override** assignment by asserting it in the request, for their own held-out cohorts.
- Rollout stage (`draft` → `canary(percent)` → `active` → `deprecated`) gates whether a definition is eligible at all.
- Every turn records the resolved Behavior IDs, versions, content hashes, and assigned arms in its `VersionSet` ([ADR-0000 §9.2 rule 4]), so any result is attributable to an exact configuration.

**Why stateless matters here:** bucket assignment state would be per-tenant, per-subject configuration — precisely what [ADR-0000 P19] excludes. Deterministic hashing gets stickiness, reproducibility, and zero storage in one move.

#### 3.13.4 Domain-agnosticism of the framework

The platform's Behavior schema knows about triggers, conditions, instructions, filters, scopes, contracts, escalation, priority, and rollout. **It knows nothing about what any of them mean.**

A tenant may name their own capabilities and knowledge sources inside their own Behaviors — that is their domain knowledge, in their configuration. **The platform still never names one** ([02 §3.7]): no core component contains a capability literal, and the Behavior evaluator treats every identifier as an opaque string it matches but does not interpret.

The banned-noun CI gate ([ADR-0000 §4.1]) applies to the schema, not to tenant data. A `Behavior` struct field named `order_status` would fail the build; a tenant's Behavior *containing* the string `"order_status"` is data flowing through, exactly like an `ExternalRef` ([02 §3.9]).

#### 3.13.5 The deterministic short-circuit, and why it is dangerous

A Behavior may declare a deterministic response that bypasses generation entirely — needed for cases like a mandated legal disclaimer, where a generated approximation is unacceptable.

It is deliberately hostile to casual use: explicitly declared, separately audited, emitted with a distinct stream event so clients can tell, and **counted as a first-class metric per tenant**.

**This is the framework's single largest design risk.** Enough short-circuits and the system is an intent tree with an LLM attached — the exact architecture the framework exists to avoid. [ADR-0000 §14.14] makes a rate above 10% of turns a trigger to revisit whether the mode should exist at all. The enforcement is a metric and a review, not a structural impossibility, which makes it the **weakest guarantee in this document** — named here rather than assumed solved.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | The Control Plane **MUST NOT** initiate a call into the Execution Plane | Package structure | Import-boundary linter ([03 §9]) |
| I2 | The Execution Plane **MUST NOT** invoke a plugin except through the Plugin Host Client | Package visibility | Import-boundary linter |
| I3 | No plane **MAY** read from the Observability Plane, or branch on telemetry | Facade is write-only | Interface shape; review checklist |
| I4 | Every request-scoped operation **MUST** receive an `ExecutionContext` | Function signatures | Compile time; signature lint ([25 §5]) |
| I5 | `ExecutionContext` **MUST** be constructed exactly once per request, in the Edge Plane | Constructor is unexported outside the factory | Package visibility; grep gate in CI |
| I6 | Derivation **MUST NOT** widen privilege, budget, or deadline | Derivation API accepts only narrowing operations | Unit tests; property test over derivation |
| I7 | Every persisted row **MUST** carry a non-null tenant ID, and every query **MUST** execute under a tenant-scoped session | Postgres RLS + schema constraint | Migration lint; cross-tenant leakage suite ([24 §8]) |
| I8 | Capability authorization **MUST** occur at resolution, before candidates are returned | Resolver API returns only authorized candidates | Contract test: resolver never emits an unauthorized descriptor |
| I9 | Core components **MUST NOT** reference any capability by name | No name literals in core | Banned-literal CI gate ([ADR-0000 §4.1], P17) |
| I10 | A state change and its event **MUST** commit atomically | Transactional outbox | Integration test with induced crash between commit and publish |
| I11 | No synchronous call chain **MAY** cross more than two process boundaries | Architecture review; plugin-to-plugin calls unroutable by construction | Trace-depth assertion in integration tests |
| I12 | Nothing that must survive **MAY** live only in Redis | Design review | Chaos test: flush Redis, assert only performance degrades |
| I13 | Provider degradation **MUST** be visible to the client and to traces | Gateway emits a degradation event | Contract test on the fallback path |
| I14 | A workflow instance **MUST** complete on the definition version it started with | Version pinned in history at instantiation | Replay test across a definition change |
| I15 | Asserted claims exceeding the tenant grant ceiling **MUST** be rejected, not clamped | Edge verification | Security test suite ([24 §8]) |
| I16 | Every component in §3.5 **MUST** have exactly one owning document | This table | Review of each subsequent document against §3.5 |
| I17 | The runtime **MUST NOT** persist tenant configuration or tenant secrets to any durable store | No schema for it; cache-only code paths | Schema review; a test asserting a full DB dump contains no configuration key |
| I18 | The runtime **MUST NOT** open a connection to any consumer-owned datastore | Only `ConfigurationProvider` and plugin clients exist as consumer-facing egress | Egress NetworkPolicy allowlist; connection-string audit in CI |
| I19 | Per-tenant configuration **MUST** be obtained only through the `ConfigurationProvider` port | Port is the sole typed accessor; no env or file source for tenant values | Import-boundary linter; review checklist |
| I20 | Secrets **MUST NOT** be written to L2 cache, logs, traces, errors, or disk | L1-only code path; redaction at the logging facade | Secret-scanning test over logs and traces in integration runs |
| I21 | Configuration resolved at turn start **MUST** be pinned for that turn | Immutable snapshot passed via `ExecutionContext` | Test: mutate config mid-turn, assert no behavioural change within the turn |
| I30 | No component **MAY** branch on tenancy model; no `singleTenant`/`multiTenant` conditional may exist outside the composition root's adapter selection | Only `TenantResolver` adapters differ | Static check for tenancy-mode conditionals; **full suite run at both cardinalities** ([24]) |
| I31 | `TenantId` **MUST** be non-empty in every `ExecutionContext`, at any cardinality, and **MUST NOT** be treated as a sentinel | Constructor validation; no equality check against a default value in core | Property test; grep gate for default-tenant comparisons |
| I32 | Isolation mechanisms **MUST** remain engaged at cardinality one | No conditional disabling exists | Integration suite runs with RLS on in single-tenant configuration |
| I22 | Safety-class configuration at hard expiry **MUST** deny; enrichment-class **MUST** degrade with a visible signal | Per-class failure policy in the cache | Contract test per class in §3.12.2 |
| I23 | The runtime **MUST** produce a correct turn with an empty `ResolvedBehaviorSet` | Planner requires no Behavior input | **The P20 removal test**: full integration suite runs with all Behaviors disabled and must pass unchanged |
| I24 | Behavior composition **MUST** be total and deterministic, independent of definition order | Ordering ends in an ID tiebreak | Property test: shuffle definition order, assert identical `ResolvedBehaviorSet` |
| I25 | A Behavior **MUST NOT** widen any grant, scope, or budget | Filters intersect; denials dominate; budgets take the minimum | Property test over composition; security suite ([24 §8]) |
| I26 | Behavior evaluation **MUST** complete within budget or yield the empty set | Deadline on the resolver stage | Latency test with a pathological Behavior set |
| I27 | The Behavior **schema** **MUST NOT** contain a business-domain term | Banned-noun CI gate applies to the schema, not to tenant data | CI gate ([ADR-0000 §4.1]) |
| I28 | Every turn **MUST** record activated Behavior IDs, versions, hashes, and experiment arms | Required in the turn's `VersionSet` | Telemetry completeness check ([23]) |
| I29 | Experiment assignment **MUST** be deterministic and stateless | Pure hash of subject and experiment identity | Property test: same inputs, same arm, across processes and restarts |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| **Provider unavailable** | Gateway error classification | Fallback ladder, then typed terminal error with partial output retained | One request; widens to a tenant if the primary is tenant-pinned | `gateway.degraded` rate; provider availability SLI |
| **Provider slow** | Deadline pressure, TTFT breach | Hedge or fall back if budget allows; otherwise fail with a deadline error | One request | TTFT p95 breach alert |
| **Plugin crash** | Health check, gRPC unavailable | Breaker trips; **capabilities withdrawn from the catalogue**; planner plans without them | That plugin's capabilities, that tenant | `plugin.breaker.open`; capability count drop |
| **Plugin hang** | Deadline expiry | Call cancelled; breaker counts it; resources reclaimed | One invocation, then that plugin | Plugin p99 latency; timeout rate |
| **Plugin resource exhaustion** | Container limits | Pod OOM-killed and restarted; **runtime unaffected** — the reason for out-of-process isolation | That plugin only | Pod restart count |
| **Postgres unavailable** | Connection failure | **Fail closed.** Safety-critical; no degraded mode | Global for writes; reads may serve from replica | Availability alert, page |
| **Redis unavailable** | Connection failure | **Degrade.** Cache misses; conservative local rate limits; stream resumption lost | Global performance, no correctness loss | Cache hit-rate collapse; latency rise |
| **Vector store unavailable** | Query error | **Degrade.** Empty retrieval with explicit low-confidence signal to the LLM ([12 §13]) | Answer quality | Retrieval error rate; low-confidence rate |
| **JetStream unavailable** | Publish/consume failure | Outbox retains events, drains on recovery. Durable task dispatch **fails closed** | Async work delayed; sync turns unaffected | Outbox backlog depth |
| **Registry resolution returns empty** | Zero candidates | Planner reports unplannable intent with the reason; never fabricates a capability | One request | `planner.no_capability` rate — often signals a misconfigured tenant |
| **Budget exhausted mid-turn** | Meter check before each call | Terminate cleanly at the boundary; return partial output with an explicit reason | One request | Budget-exhaustion rate per tenant |
| **Claim assertion over ceiling** | Edge verification | **Reject** the request; alert as potential compromise | One request; investigated as a security event | `authz.ceiling_exceeded` — alerts immediately |
| **`ConfigurationProvider` unavailable, within stale window** | gRPC error, cache miss | Serve last-known-good; emit `config.stale`; turn proceeds | That tenant, quality only | `config.stale` rate; provider availability SLI |
| **`ConfigurationProvider` unavailable, past stale window** | Hard expiry | **Per class** (§3.12.2): grants, policy, secrets, budgets **fail closed**; providers, prompts, composition **degrade** to defaults | That tenant loses AI functionality | `config.hard_expiry` — pages, and the page names the consumer |
| **`ConfigurationProvider` slow** | Latency budget breach | Single-flight prevents amplification; serve cached; if no cache, fail within the request deadline | That tenant | Config resolution p95 vs the 5 ms budget |
| **Consumer returns malformed configuration** | Schema validation at the adapter | **Reject and keep last-known-good.** Never partially apply | That tenant, quality only | `config.invalid` — alerts the consumer, not us |
| **Config cache stampede** | Simultaneous expiry on a hot tenant | Single-flight + jittered TTL collapses to one upstream call | Bounded to one call | Upstream call rate vs cache miss rate |
| **Credential rotated by consumer** | New secret at next TTL boundary (≤5 min) | Old credential fails at the provider; gateway retries and picks up the new one | Requests in the rotation window degrade | Provider 401 rate spike, self-resolving |
| **Behavior evaluation over latency budget** | Resolver deadline | **Yield the empty set**; turn proceeds on the baseline path with a degradation signal | Specificity of one turn, never its latency | `behavior.budget_exceeded` rate |
| **Behavior definition invalid** | Schema validation at configuration resolution | **Reject that definition**, keep the rest. Never apply a partially-parsed Behavior | One Behavior; the tenant's others still apply | `behavior.invalid` — alerts the consumer, not us |
| **Conflicting exclusive influences** (two output contracts at equal priority) | Composition validation | **Configuration validation error** surfaced to the consumer; both are dropped rather than one chosen arbitrarily | Those Behaviors only | `behavior.conflict_unresolvable` |
| **Semantic trigger index unavailable** | Embedding lookup failure | Semantic triggers evaluate to no-match; deterministic trigger types still work | Reduced specificity | `behavior.semantic_unavailable` |
| **Deterministic short-circuit rate climbing** | Per-tenant metric | No automated action — this is a **design-review trigger**, not a runtime failure | Architectural, not operational | `behavior.shortcircuit_rate` > 10% ([ADR-0000 §14.14]) |
| **runtime-api pod loss** | Readiness failure | In-flight streams drop; clients resume from sequence ([16 §6]) | Streams on that pod | Pod restart; stream-resume rate |
| **runtime-workflow pod loss** | Lease expiry | Task redelivered; deterministic replay; idempotent node re-execution | None — no work lost | Lease-expiry rate |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: seven planes, one binary in four run modes, out-of-process plugins

**Gains:** compile-time coupling between internal modules with runtime isolation between scaling profiles; plugin crashes cannot take down the runtime; a single dependency graph an engineer can hold in their head; extraction seams that are real rather than aspirational.

**Costs:** an image larger than any single role needs, with a security surface that is the union of all roles'; a network hop per capability invocation; four deployments to operate instead of one.

**Accepted risks:** the run-mode model can become a way to avoid ever splitting properly — roles accreting responsibility because adding to an existing binary is easier than justifying a new service. [04] owns the extraction criteria that make that visible.

### Rejected: microservices per plane from the start

**What it offered:** true independent deployability, per-plane technology freedom, textbook-clean boundaries, and independent team ownership from day one.

**Why rejected:** seven services before a single production consumer means distributed-systems cost — network partitions, distributed tracing across every hop, version skew, seven deployment pipelines — paid entirely up front, in exchange for scaling flexibility we have no evidence of needing. The scaling profiles that genuinely differ are already separated by run mode, which captures most of the benefit at a fraction of the cost.

**What would change our mind:** a plane needing a materially different release cadence, or a team boundary forming around one plane such that shared-binary coordination becomes the bottleneck ([04 §2]).

### Rejected: in-process plugins

**What it offered:** no serialization, no network hop, direct Go interface calls, dramatically simpler local development.

**Why rejected:** Go's `plugin` package is Linux-only, exact-toolchain-locked, and cannot unload — so it delivers neither hot-pluggability nor sandboxing, the two properties plugins exist to provide ([ADR-0002]). Compiling plugins into the binary would make every domain a platform release, falsifying the thesis directly.

**What would change our mind:** nothing for third-party plugins. First-party plugins may be compiled in behind the *identical* interface for latency-critical paths, which [ADR-0002] already permits — and [ADR-0000 P3] requires they gain no privilege from it.

### Rejected: intent classification instead of the Behavior framework

**What it offered:** the familiar, well-understood model. Classify input into one of N intents, route deterministically, and get predictable, testable, cheap behaviour that non-engineers can reason about. It is what most consumers migrating from an existing chatbot will expect and ask for.

**Why rejected:** intent classification requires coverage — every input must land somewhere, so the catch-all becomes the quality ceiling and the system degrades exactly where language is most varied. It also inverts the platform's premise: the LLM becomes a formatter for a decision tree rather than the reasoning engine, and every new situation is a new branch someone must author. Behaviors invert this: **zero matches is the normal, fully-functional case**, and a Behavior is an exception layered on a working system.

**What would change our mind:** nothing about the default. But if a consumer genuinely needs deterministic routing for a bounded, compliance-driven subset, §3.13.5's short-circuit covers it explicitly and audibly — which is the honest version of this alternative rather than its rejection.

### Rejected: Behaviors as post-generation interception

**What it offered:** a much more powerful hook. Inspect the model's output, then rewrite, block, or replace it. Behaviors could then guarantee outcomes rather than merely bias toward them.

**Why rejected:** it breaks streaming ([ADR-0000 P5]) — you cannot inspect complete output that has not been produced without buffering the whole response, which destroys time-to-first-token, the platform's most visible quality metric. It is also the mechanism by which a steering layer becomes an outcome-deciding layer, which is precisely the NG7 line P20 draws. Validators already handle the legitimate cases (structural and safety enforcement) in a stream-compatible way ([16 §9]).

**What would change our mind:** if a compliance requirement genuinely demands post-hoc output replacement, it belongs in the validator chain with explicit streaming-retraction semantics ([16 §9]), not in the Behavior framework.

### Rejected: a runtime-owned tenant configuration store

**What it offered:** no availability coupling to consumers, no network hop on the critical path, no cache-invalidation problem, no adoption obligation on consuming teams, and a single admin surface we could build well once.

**Why rejected:** it makes the runtime the operator of every consumer's admin surface and the custodian of their provider credentials. Every consumer's configuration schema change becomes our migration; every consumer's credential rotation becomes our incident surface; every consumer's admin UI needs our API. It is [ADR-0000 P1] violated through the back door — not business *logic* in the core, but business *operations* in the core, with the same coupling consequences and a much larger security surface. It also directly contradicts [ADR-0013]: having decided the consumer owns permissions, having the runtime own the permission *ceiling* would be incoherent.

**What would change our mind:** if consumer `ConfigurationProvider` outages become a recurring source of runtime incidents ([ADR-0000 §14 trigger 12]), the answer is a longer stale-serving window, a push-first refresh model, or a runtime-side durable last-known-good store that is explicitly a *cache of record* rather than a system of record. Owning the configuration outright remains the wrong answer at every severity.

### Rejected: a separate Capability Registry service

**What it offered:** independent scaling of a component on the critical path of every plan; a clean seam; the ability to share one registry across future runtimes.

**Why rejected:** resolution is on the synchronous planning path, and a network hop there costs latency on every turn for no isolation benefit — the registry's state is Postgres, which is already shared. Registry reads are cache-friendly and cheap in-process.

**What would change our mind:** if semantic indexing grows heavy enough to warrant its own memory and CPU envelope, the index — not the resolver — extracts first. The module boundary is drawn to permit exactly that.

---

## 7. Extension points

| Extension point | Mechanism | Who uses it | Specified in |
|---|---|---|---|
| **New capability of an existing kind** | Register a descriptor with the Capability Registry | Any plugin author | [05 §3] |
| **New pipeline stage** | Implement the stage contract; register via plugin; insert by configuration | Plugin author | [06 §6] |
| **New workflow node type** | Implement the node contract; register as a capability | Plugin author | [07 §4] |
| **New vector backend** | Implement `VectorStore`; pass the conformance suite | Platform or contributor | [13 §10] |
| **New model provider** | Implement the adapter contract; pass the conformance suite | Platform or contributor | [15 §12] |
| **New memory tier provider** | Implement the memory provider port | Plugin author | [11 §8] |
| **New validator** | Implement the validator contract; stream-compatible | Plugin author | [06 §2], [09 §11] |
| **New event consumer** | Durable subscription with an idempotent handler | Plugin author | [17 §10] |
| **New configuration class** | New optional field in the `ConfigurationProvider` contract, with defined absent-behaviour | Platform only, additive-only | [ADR-0014], [ADR-0000 §6.1 rule 6] |
| **New Behavior trigger type** | New evaluator implementing the bounded trigger contract | Platform only; must be evaluable within the §3.13 latency budget | [27 §3] |
| **New Behavior influence type** | New field in the Behavior schema with a declared composition rule | ADR required. Must be *narrowing or additive-input only* — never an interception point ([ADR-0000 P20]) | [27 §4], [ADR-0015] |
| **New run mode** | New role in the composition root | Platform only | [03 §6] |

**Deliberately not extensible:** the plane model, the dependency law (§3.1.1), `ExecutionContext`'s core fields, the trust boundaries, the authorization split, and the rule that configuration has exactly one source. These are the architecture; changing them is an ADR, not a plugin.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Does the Capability Registry's semantic index live in pgvector alongside knowledge embeddings, or in a separate index? | Sharing couples registry availability to knowledge-index operations; separating adds a component | Platform | [05 §3.2], [13] |
| ~~Q2~~ | ~~Is the claim assertion format a JWT the consumer signs, or a runtime-issued exchange token?~~ | — | ✅ **Resolved 2026-08-22 — consumer-signed JWT.** [ADR-0045]: signature/issuer/audience/expiry verified against a deployment-configured key; the runtime never issues or exchanges tokens. Grant-ceiling enforcement ([18 §3.4.3]) stays open pending `ConfigurationProvider` |
| Q3 | Does the runtime need a separate read path (CQRS) for conversation history at scale, or does the write model serve reads adequately? | Retrofitting a read model after schema commitments is expensive | Platform | [02], [A5] |
| Q4 | Should `runtime-consumer` and `runtime-workflow` be one role? Their scaling signals differ but their workloads are both queue-driven | Merging simplifies ops; splitting is already done and cheap to keep | Platform | [04 §3] |
| Q5 | What is the scale envelope — tenants, concurrent conversations, corpus size — at 12 months? (inherited [00 Q5]) | Order-of-magnitude errors change [ADR-0001] and [ADR-0006] | Product owner | [04], [22 §12] |
| Q6 | Do any near-term consumers have hard data-residency requirements? (inherited [00 Q4]) | Regional partitioning is architectural and very expensive to retrofit | Product owner | [19 §9] |
| Q7 | Are the §3.12.2 TTLs and stale windows right for TNT AI CRM's operational reality? They are a first proposal, not a measurement | Too short amplifies load on the consumer; too long delays permission and credential revocation | Platform + first consumer | [ADR-0014], validated in P2 |
| Q8 | Does `ConfigurationProvider` return configuration per tenant, or per tenant *and principal*? Per-principal grants would be more precise but multiply cache cardinality by the user count | Per-principal caching may be infeasible at scale; per-tenant may be too coarse for fine-grained grants | Platform + first consumer | [ADR-0014], [19 §5] |
| Q9 | Should the runtime accept configuration **pushed** by the consumer as an alternative to pulling, for consumers who prefer it? | Push-only would remove the availability coupling but requires the consumer to guarantee delivery | Platform | [ADR-0014] |
| Q10 | Should semantic trigger embeddings be computed by the runtime at configuration-resolution time, or supplied pre-computed by the consumer? | Runtime-computed costs embedding calls on config refresh and couples trigger matching to our embedding model; consumer-supplied pushes real complexity onto them | Platform | [27 §3], [ADR-0015] |
| Q11 | Does the deterministic short-circuit (§3.13.5) belong in the framework at all, or should mandated fixed content be a validator concern? | Including it risks the intent-tree failure mode; excluding it forces consumers into worse workarounds | Platform + first consumer | [ADR-0015], settled before P2 |
| Q12 | Is a per-tenant hard cap on Behavior count needed at launch, or is the metric-plus-review approach sufficient? | A soft limit relies on someone noticing; a hard cap may block a legitimate large tenant | Platform | [27 §7] |

Q11 is the one I would most want settled early: it decides whether the framework has a structural guarantee against the intent-tree failure mode or only a behavioural one.

Q5 and Q6 should be answered during W1 — both affect [04]'s topology decision. Q7 and Q8 are due before P2 and should be settled with TNT AI CRM rather than guessed; Q8 in particular changes the cache design in §3.12.3.

---

## 9. References

- [ADR-0000 Platform Philosophy](26-adrs/ADR-0000-platform-philosophy.md) — planes realize P1, P14, P17, P18; budgets in §10.2 constrain §3.7
- [ADR-0001] topology · [ADR-0002] plugin isolation · [ADR-0003] workflow runtime · [ADR-0004] JetStream · [ADR-0006] pgvector · [ADR-0011] registry · [ADR-0012] ExecutionContext · [ADR-0013] authorization boundary · [ADR-0014] configuration · [ADR-0015] behaviors · [ADR-0016] tenancy
- [00 Vision](00-vision.md) — consumers (§4), success criteria (§6), adoption phases (§7)
- [diagrams/README.md](diagrams/README.md) — C4 level definitions and conventions
- External: C4 model (Simon Brown) · Kubernetes workload patterns · transactional outbox pattern

---

## Definition of done

**Every component named in §3.5 is assigned to exactly one owning document, with no orphans and no shared ownership** — verified by review of each subsequent document against that table.

Secondary bar: an engineer can locate any behaviour in the system by reading §3.1 and §3.5 alone, and can determine from §3.6.1 whether a proposed interaction should be an in-process call, a gRPC call, an event, or a durable task, without further consultation.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Records [ADR-0013] authorization boundary and the run-mode deployment model | Pending |
| 1.4 | 2026-07-23 | Adds Tool Registry, Policy Gate, and Approval Coordinator (C18a–c) per [ADR-0000 P22] / [ADR-0019] | Pending |
| 1.7 | 2026-07-23 | Interceptor order corrected per [20 §10] — tracing and metrics now precede authentication, so auth failures produce spans; C2 updated | Pending |
| 1.6 | 2026-07-23 | Memory taxonomy five tiers → six layers per [ADR-0026] | Pending |
| 1.5 | 2026-07-23 | Behavior trigger types five → eight and influence types six → eight, per [27 §3.3, §3.5]; tool preference clarified as an execution-time ranking hint, not a planning influence | Pending |
| 1.3 | 2026-07-23 | Adds single/multi-tenant compatibility per [ADR-0000 P21] / [ADR-0016]: new §3.10.1 (tenancy at any cardinality, `TenantResolver` adapter model, per-concern behaviour at cardinality one); C3a in the catalogue; I30–I32 | Pending |
| 1.2 | 2026-07-23 | Adds the **Conversation Behavior Framework** per [ADR-0000 P20] / [ADR-0015]: new §3.13 (position in the turn, six influence types, composition and conflict semantics, stateless rollout and experimentation, domain-agnosticism, the short-circuit risk); Behavior Resolver in the L3 diagram and pipeline; C15a–C15c in the catalogue; `behaviors` configuration class; I23–I29; six failure modes; two rejected alternatives; Q10–Q12 | Pending |
| 1.1 | 2026-07-23 | Adds `ConfigurationProvider` as a first-class component per [ADR-0000 P19] / [ADR-0014]: new §3.12 (configuration architecture, classes, caching, staleness contract); L1/L2/L3 diagrams updated with the config flow and the forbidden consumer-database edge; C9/C9a/C9b in the catalogue; plane invariant 5; I17–I22; seven new failure modes; §3.9.3 documenting the defense-in-depth weakening this introduces; Q7–Q9 | Pending |
