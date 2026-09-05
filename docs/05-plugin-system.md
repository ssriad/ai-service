# 05 — Plugin System

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W2
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [02](02-domain-model.md), [03](03-hexagonal-architecture.md), [04](04-service-boundaries.md)
> **Depended on by:** [06], [08], [09], [10], [11], [12], [18], [24], [27]
> **ADRs:** [ADR-0002] isolation · [ADR-0011] capability registry · [ADR-0014] configuration · [ADR-0017] API surface · [ADR-0018] plugin distribution
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The plugin system is **the reason the platform can be domain-agnostic**. Everything a consuming product contributes — every tool, agent, knowledge source, workflow node, validator, policy, prompt, memory provider, and event handler — arrives through it. If this document is wrong, [ADR-0000 §3.2]'s thesis fails regardless of how good the rest is.

It is specified as a **long-term extensibility framework**, not a gRPC integration mechanism. The difference shows up in what it must get right: developer experience, lifecycle safety, version isolation, failure containment, and a distribution story that does not require re-architecting when it arrives.

**In scope:** the plugin model · nine registration surfaces · the Capability Registry · self-description and the manifest · lifecycle and hot-plugging · isolation and transport · version isolation and coexistence · failure containment · resource governance · the configuration split · the SDK and developer experience · distribution and the marketplace · certification.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Tool-specific semantics: schemas, routing, argument validation | [09] |
| Threat model, sandbox threat analysis, supply-chain attack surface | [18] |
| How the planner *uses* resolved capabilities | [08] |
| Proto style, service definitions, error codes | [20], [21] |
| Kubernetes manifests and scaling | [22] |

### 1.1 Plugins are extensions, not integrations

The distinction drives every decision below.

| An integration | A plugin (what we build) |
|---|---|
| Connects the platform to a system | **Extends what the platform can do** |
| Platform knows the integration exists and is coded against it | Platform knows only that *capabilities* exist ([ADR-0000 P17]) |
| Adding one is a platform release | Adding one is an installation |
| Bespoke per system, ad hoc shape | One contract, one lifecycle, one certification path |
| Failure is a platform incident | Failure is a smaller catalogue |
| Versioned with the platform | Versioned independently, coexisting ([ADR-0000 V2, V6]) |

**Every domain capability — CRM, HR, Healthcare, ERP, Commerce — is one or more plugins.** There is no other mechanism, no privileged path for first-party code ([ADR-0000 P3]), and no domain the platform special-cases.

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Out-of-process gRPC plugins ([ADR-0002]) | A serialization boundary and ~1–3 ms hop per invocation. Crash isolation by construction |
| Capabilities resolved by requirement ([ADR-0000 P17]) | The descriptor must carry enough semantics for selection **without a name**. This is the platform's central design risk ([00 §9 R5]) |
| No tenant configuration ([ADR-0000 P19]) | A plugin declares its configuration **schema**; the consumer supplies **values** via `ConfigurationProvider` (§11) |
| No user authorization ([ADR-0013]) | A plugin receives narrowed claims, never a token, never a permission model |
| Public contracts only ([04 §3.6]) | Plugins touch `airuntime.plugin.v1` and nothing else. No runtime internals, no runtime database, no other plugin |
| Everything bounded ([ADR-0000 P6]) | Every plugin dimension — invocation time, payload size, concurrency, memory, catalogue size, version retention — has a stated bound |
| Fail closed on safety ([ADR-0000 P8]) | A failing plugin yields a **smaller catalogue**, not failing invocations |
| One tenancy model ([ADR-0000 P21]) | Nothing in the plugin contract varies by tenant cardinality |

---

## 3. Design

### 3.1 The nine registration surfaces

Everything a plugin contributes is a **Capability** ([02 §3.2.5]). Nine kinds share one descriptor, one lifecycle, one authorization path, and one version scheme — the generalization that makes discovery uniform ([ADR-0000 P17]).

| # | Kind | Contributes | Invoked by | Owner |
|---|---|---|---|---|
| 1 | `tool` | **A Capability declaring achievable intent, plus one or more Tool implementations that fulfil it** ([ADR-0000 P22]). The capability is registered here; its implementations are registered in the Tool Registry ([09 §3.2]) | Planner selects the capability; the execution engine resolves the tool | [09] |
| 2 | `knowledge_source` | An ingestible origin with sync semantics | Ingestion pipeline | [12 §2] |
| 3 | `prompt` | A named prompt fragment or template contribution | Prompt Builder | [06] |
| 4 | `agent` | An agent definition: instructions, requirements, guardrails | Agent Runtime | [10 §12] |
| 5 | `event_handler` | A durable subscription to platform or plugin events | Event consumers | [17 §10] |
| 6 | `memory_provider` | An external memory tier implementation | Memory Manager | [11 §8] |
| 7 | `policy` | A decision function over a policy point | Policy Engine | [18 §3] |
| 8 | `workflow_node` | An executable node type for durable workflows | Workflow Executor | [07 §4] |
| 9 | `validator` | A stream-compatible output validator | Validator Chain | [06 §2] |

**Adding a tenth kind requires an ADR** and must not change resolution, authorization, or versioning. If it does, the generalization has failed ([02 §6]).

### 3.2 Self-description

> **A plugin describes itself completely at registration. The runtime learns nothing about a plugin from anywhere else.**

There is no platform-side registry of known plugins, no configuration file listing expected capabilities, and no code path that knows a plugin's name. Everything the runtime knows arrives from the plugin itself, is validated against a schema, and is rejected wholesale if invalid.

#### 3.2.1 The manifest

Presented once at handshake, before any capability is admitted.

| Section | Fields | Validation |
|---|---|---|
| **Identity** | `name` (reverse-DNS, immutable), `display_name`, `publisher`, `homepage`, `description` | Name uniqueness within a publisher; format check |
| **Version** | `version` (SemVer), `abi_version` (integer), `min_host_abi`, `max_host_abi` | Host ABI range overlap ([ADR-0000 V2]) |
| **Capabilities** | Array of Capability descriptors (§3.3) | Each validated; **all must pass or none are admitted** |
| **Required permissions** | Scopes this plugin needs to function, per capability | Must be within what any tenant could grant; no wildcard |
| **Configuration schema** | JSON Schema for the values the consumer will supply (§11) | Valid schema; no secrets marked as plain fields |
| **Supported workflows** | Workflow definitions the plugin contributes or requires | Well-formed graph; node types resolvable |
| **Resource declarations** | Expected concurrency, typical and max latency, payload size envelope | Used for admission and governance (§10) |
| **Health** | Health endpoint semantics, readiness criteria, drain support | Must implement the health contract |
| **Provenance** | Signature, publisher identity, SBOM reference, build attestation | Verified before admission (§13.2) |

**Atomicity of registration is deliberate:** a manifest with one invalid capability registers *nothing*. Partial registration would mean a plugin's behaviour depends on which of its capabilities happened to validate — non-obvious, version-dependent, and very hard to debug.

#### 3.2.2 The Capability descriptor

The single most important schema in the platform. Its adequacy determines whether [ADR-0000 P17] works.

| Field | Purpose | Why the planner needs it |
|---|---|---|
| `id` | `<plugin>.<name>` | Identity for binding, audit, telemetry. **Never typed into core code** ([02 §3.7]) |
| `kind` | One of the nine | Determines which subsystem consumes it |
| `version` | SemVer of the *contract* ([ADR-0000 V6]) | Compatibility and pinning |
| `summary` | One-line natural-language statement of what it does | Primary selection signal |
| `semantics` | Structured intent: verbs, object classes (plugin-defined strings), preconditions, postconditions | Selection without a name — the core of P17 |
| `tags` | Free-form, plugin-defined labels | Filtering and Behavior capability rules ([27 §5]) |
| `input_schema` / `output_schema` | JSON Schema | Argument validation, output typing ([09 §6]) |
| `side_effect_class` | `read` · `write` · `destructive` · `external_effect` | Gating, retryability, confirmation ([09 §1]) |
| `idempotent` | Whether repeated invocation with identical args is safe | Retry policy ([09 §7]) |
| `required_scopes` | Scopes a principal must hold | **Authorization before selection** (§3.4.3) |
| `cost_hint` / `latency_hint` | Expected cost and p50/p99 latency | Planner budgeting; ranking ([08 §4]) |
| `dependencies` | Requirements on *other capabilities*, expressed as requirements not IDs | Composition without coupling |
| `examples` | Input/output exemplars | Selection quality; eval fixtures ([24 §6]) |
| `deprecation` | Optional: replacement requirement, sunset date | Managed migration |

**`semantics` is the field the platform lives or dies by.** It is what lets a planner choose correctly in a domain nobody on the platform team has heard of. If it proves inadequate, the fix is this schema — never a name in the planner ([ADR-0000 §14.9]).

**Every string in `semantics` and `tags` is opaque to the runtime.** They are matched, embedded, and passed through; they are never parsed or branched on. A core `switch` over a semantic verb would be a [ADR-0000 P1] violation and a CI failure ([03 §9.2]).

---

### 3.3 The Capability Registry

A first-class runtime component ([01 §3.4.2]), not a plugin-loader detail.

#### 3.3.1 Responsibilities

| Responsibility | Behaviour |
|---|---|
| **Admission** | Validate manifest, verify provenance, check ABI range, validate every descriptor. All-or-nothing |
| **Indexing** | Structured index by kind, tags, side-effect class; semantic index over `summary` + `semantics` for discovery at catalogue scale |
| **Scoping** | Every query resolved against tenant + principal + granted scopes. Two callers see different catalogues |
| **Resolution** | Requirements in → ranked, authorized, version-pinned candidates out |
| **Version routing** | Maintain the version→instance table; route an invocation to the exact pinned version (§8) |
| **Lifecycle coupling** | Capabilities appear and vanish as plugins load, drain, quarantine, and retire — without disturbing in-flight work |
| **Governance** | Deny-by-default. An unauthorized capability is never returned |

#### 3.3.2 Resolution

```mermaid
sequenceDiagram
    autonumber
    participant P as Planner
    participant R as Registry Resolver
    participant CFG as ConfigurationProvider<br/>(cached)
    participant IDX as Semantic + structured index
    participant VR as Version router

    P->>R: Resolve(Requirement, ExecutionContext)
    Note over R: Requirement = kind + semantic intent<br/>+ side-effect constraints + tags.<br/>NEVER an id.

    R->>CFG: tenant's enabled plugins, grants, ceiling
    CFG-->>R: enablement + granted scopes

    R->>R: 1 · filter to tenant-enabled plugins
    R->>R: 2 · filter to ACTIVE versions
    R->>R: 3 · <b>filter by required_scopes ⊆ granted_scopes</b>
    Note over R: authorization happens HERE —<br/>before anything is returned

    R->>IDX: 4 · match semantics + tags + kind
    IDX-->>R: scored candidates
    R->>R: 5 · apply Behavior capability rules (deny wins) [27 §5]
    R->>R: 6 · rank: semantic score → cost → latency → version
    R->>VR: 7 · pin concrete version per candidate
    VR-->>R: plugin@version, abi, instance route

    R-->>P: ranked CapabilityBindings (immutable, pinned)

    Note over P: Planner never sees an<br/>unauthorized or unpinned candidate
```

**Ordering of steps 3 and 4 is load-bearing.** Authorization precedes matching, so an unauthorized capability is never scored, never ranked, and never presented to a model. This removes a class of prompt-injection escalation: the model cannot be talked into calling something it was never shown ([ADR-0000 §7.1.1], [18 §4]).

#### 3.3.3 Catalogue scale

A tenant with fifty plugins may have several hundred capabilities — far more than fits usefully in a prompt.

| Strategy | When | Cost |
|---|---|---|
| **Structured pre-filter** | Always. Kind, side-effect, tags, scopes | Negligible; runs first and cuts the space hard |
| **Semantic retrieval** | Catalogue exceeds the prompt budget | One embedding of the requirement; ANN query over descriptor embeddings |
| **Hierarchical grouping** | Very large catalogues | Group by semantic cluster, present groups, drill down ([09 §4]) |
| **Progressive disclosure** | Agentic loops | Present a working set; expand on demand within the step budget |

Descriptor embeddings are computed **at registration**, not per request, and are invalidated when a version registers or retires. This keeps resolution inside the ≤5 ms budget ([ADR-0000 §10.2]).

#### 3.3.4 Conflict resolution

Two plugins may offer capabilities matching the same requirement. Resolution is **total and deterministic, never load-order dependent** ([ADR-0000 §7.4]):

1. Tenant preference from configuration, if expressed
2. Behavior capability rules ([27 §5]) — **denials always win**
3. Semantic match score
4. Lower `cost_hint`, then lower `latency_hint`
5. Higher capability version
6. Capability ID ascending — the tiebreak that guarantees totality

**Namespacing prevents identity collision outright:** capability IDs are `<plugin>.<name>` and plugin names are reverse-DNS with publisher-scoped uniqueness. Two plugins cannot claim the same ID; they can only both *satisfy* the same requirement, which is competition rather than conflict.

---

### 3.4 Lifecycle and hot-plugging

> **Plugins are installed, upgraded, disabled, and removed without restarting the runtime.**

```mermaid
stateDiagram-v2
    [*] --> Discovered: source reports an artifact
    Discovered --> Verifying: fetch + provenance check
    Verifying --> Rejected: bad signature / untrusted publisher
    Verifying --> Validating: provenance OK
    Validating --> Rejected: invalid manifest / ABI mismatch /<br/>descriptor schema failure / permission overreach
    Validating --> Registered: all capabilities admitted (atomic)
    Registered --> Active: health check passed,<br/>capabilities enter catalogue
    Active --> Degraded: breaker half-open,<br/>elevated error rate
    Degraded --> Active: recovered
    Degraded --> Quarantined: breaker open —<br/><b>capabilities withdrawn</b>
    Quarantined --> Probation: recovery probe succeeds
    Probation --> Active: probation window clean
    Probation --> Quarantined: fails again
    Active --> Superseded: newer compatible version Active
    Superseded --> Draining: no new bindings issued
    Active --> Draining: disable / uninstall requested
    Quarantined --> Draining
    Draining --> Retired: refcount 0, or grace deadline
    Rejected --> [*]
    Retired --> [*]
```

| Transition | Trigger | Effect on in-flight work |
|---|---|---|
| → `Active` | Health passes | New resolutions may bind it |
| → `Degraded` | Error rate above threshold | Still bindable; ranked lower |
| → `Quarantined` | Breaker opens | **Capabilities leave the catalogue.** In-flight invocations fail with a typed error; the planner replans without it |
| → `Superseded` | Newer compatible version becomes `Active` | **No effect.** Existing bindings continue; new bindings go to the newer version |
| → `Draining` | Superseded + retention policy, or explicit disable | No new bindings. In-flight executions continue (§8.3) |
| → `Retired` | Refcount zero, or grace deadline | Instance torn down. A later resume finds it gone (§8.4) |

**`Quarantined` is the design's most important safety property.** A misbehaving plugin does not produce a burst of failing invocations — it produces a **smaller catalogue**, and the planner plans without it ([ADR-0000 P8]). The visible symptom of a broken plugin is reduced capability, not errors.

#### 3.4.1 Hot-plug sequence

```mermaid
sequenceDiagram
    autonumber
    participant OP as Operator / marketplace
    participant SRC as PluginSource
    participant LM as Lifecycle Manager
    participant REG as Registry
    participant INST as Plugin instance (new pod)
    participant BUS as Event bus

    OP->>SRC: install plugin@2.1.0
    SRC->>LM: artifact + signature + manifest
    LM->>LM: verify provenance, publisher trust
    LM->>LM: validate manifest, ABI range, all descriptors
    LM->>INST: start instance (own deployment, own limits)
    INST-->>LM: handshake: abi, manifest echo
    LM->>INST: health probe
    INST-->>LM: ready
    LM->>REG: register capabilities @2.1.0 (atomic)
    REG->>REG: compute descriptor embeddings
    REG->>BUS: capability.catalogue_changed(tenant scope)
    BUS-->>REG: planner caches invalidated
    Note over REG: v2.1.0 now Active.<br/>v2.0.x becomes Superseded —<br/>still serving its bindings.

    Note over INST,REG: No runtime restart.<br/>No in-flight execution disturbed.
```

**What "no restart" actually guarantees, stated precisely** — because "hot-pluggable" is often claimed loosely:

| Guaranteed | **Not** guaranteed |
|---|---|
| No runtime process restarts | That a removed capability's in-flight *plans* remain valid — they fail at invocation and replan |
| No in-flight execution is interrupted | That a tenant sees the new version instantly — catalogue caches have a bounded invalidation window |
| Capability catalogue updates within the invalidation window | That an incompatible major version is a drop-in — that requires consumer-side range updates |
| Registration is atomic — no partial state is ever visible | That plugin-side data migrations happen. Those are the plugin's responsibility |

---

### 3.5 Isolation and transport

> **Plugins never access runtime internals, runtime databases, or other plugins.**

```mermaid
flowchart TB
    subgraph rt["AI Runtime — trust boundary"]
        HOST["Plugin Host Client<br/><i>proxy · breaker · budget<br/>context narrowing</i>"]
        REG["Capability Registry"]
        PGDB[("Runtime Postgres<br/>Redis · JetStream")]
    end

    subgraph sb["Plugin sandbox — own pod, own SA, own limits"]
        PL["Plugin instance<br/><i>airuntime.plugin.v1 only</i>"]
    end

    SOR[("Plugin's own systems<br/>of record")]
    OTHER["Another plugin"]

    HOST <-->|"gRPC + mTLS<br/>narrowed ExecutionContext"| PL
    PL -->|"plugin's OWN credentials"| SOR
    PL -.->|"❌ NetworkPolicy denies"| PGDB
    PL -.->|"❌ NetworkPolicy denies"| OTHER
    PL -->|"✔ host services only"| HOST
    HOST --> REG

    style sb fill:#fce8e6,stroke:#c5221f,stroke-dasharray: 6 3
    style PGDB fill:#f5f5f5
```

| Plugin **may** | Plugin **may not** |
|---|---|
| Serve `airuntime.plugin.v1` | Reach any runtime datastore |
| Call host services: resolve capability, invoke capability, emit event, write structured logs, read its own resolved configuration | Call another plugin directly ([04 §3.6.1]) |
| Reach its own systems of record with **its own** credentials | Receive or use a user's credentials |
| Use any language with a gRPC implementation | Depend on runtime internal contracts ([04 §3.7]) |
| Hold its own state, in its own storage | Assume co-location, shared memory, or process identity of the runtime |

Enforcement is layered: NetworkPolicy egress allowlist, dedicated service account, mTLS with plugin identity, no runtime credentials in the plugin's environment, and resource limits (§10). [18 §8] owns what this does and does not prevent.

#### 3.5.1 The plugin's inward path

The **only** way a plugin reaches back in is host services on `airuntime.plugin.v1` — which is public, versioned, and identical for first-party and third-party plugins ([ADR-0000 P3]).

| Host service | Purpose | Constraint |
|---|---|---|
| `ResolveCapability` | Find a capability by requirement | **Scoped by the original principal** — no confused-deputy escalation ([04 I8]) |
| `InvokeCapability` | Invoke a resolved binding | Budget, deadline, depth, and audit apply |
| `PublishEvent` | Emit a domain event | Tenant-scoped subject; rate-limited |
| `Log` / `RecordMetric` | Structured telemetry | Merged into the runtime's trace ([23 §2]) |
| `GetConfiguration` | Read its own resolved configuration values | Only its own schema's values; never another plugin's (§11) |

### 3.6 `ExecutionContext` at the plugin boundary

`ExecutionContext` is **narrowed, serialized, and re-validated** on the way in ([ADR-0000 P18]).

| Field | Crosses? | Notes |
|---|---|---|
| `TenantId` | **Yes** | Always. The plugin needs it for its own scoping |
| Principal subject | Yes | Opaque identifier only |
| Granted scopes | **Narrowed** | Only scopes relevant to the invoked capability |
| Raw claims token | **Never** | The plugin never receives credentials |
| Correlation, trace context | Yes | So plugin spans join the runtime trace |
| Deadline | **Yes, shortened** | Always strictly less than the caller's remaining time |
| Budgets | Narrowed | The slice allocated to this invocation |
| Recursion depth | Yes, incremented | Bounds plugin→host→plugin chains |
| Memory handle | **Never** | Plugins have no access to runtime memory |
| Capability resolver | Via host service only | Never as a direct handle |
| Logger, tracer | As host services | Not as objects |

**Re-validation on receipt is mandatory.** The plugin host verifies the context it receives back on host-service calls rather than trusting it, so a compromised plugin cannot widen its own scope by editing what it was handed.

---

### 3.7 Version isolation

> **Multiple versions of the same plugin coexist. Every execution is pinned to the version resolved at planning time.**

This is the requirement with the largest architectural footprint, and it is worth spelling out mechanically.

#### 3.7.1 Versions are deployments

Each plugin **version** is its own deployment and its own process — `plugin-crm-2-1-0`, `plugin-crm-2-0-4` — with its own resource limits, health, breaker, and metrics. The registry keeps a version routing table; a `CapabilityBinding` carries `plugin@version` + `abi`, and the host routes to the exact instance.

#### 3.7.2 Pinning

```mermaid
flowchart TB
    T0["<b>t₀</b> — Planning<br/>Requirement resolved →<br/>binding pinned to crm@2.0.4"]
    T1["<b>t₁</b> — crm@2.1.0 installed<br/>2.1.0 → Active<br/>2.0.4 → Superseded"]
    T2["<b>t₂</b> — Run A continues<br/>still invoking <b>2.0.4</b>"]
    T3["<b>t₂</b> — Run B starts<br/>resolves to <b>2.1.0</b>"]
    T4["<b>t₃</b> — Run A completes<br/>2.0.4 refcount → 0"]
    T5["<b>t₄</b> — 2.0.4 Draining → Retired<br/>instance torn down"]

    T0 --> T1
    T1 --> T2
    T1 --> T3
    T2 --> T4 --> T5

    style T2 fill:#e8f0fe,stroke:#1a73e8
    style T3 fill:#e6f4ea,stroke:#137333
```

Pinning happens **at planning time**, not invocation time, consistent with [ADR-0000 §9.2 rule 7]. A deployment mid-run never changes what that run is executing against — which is what makes long-running work reproducible and auditable.

#### 3.7.3 Reference counting and retirement

A version tracks a reference count: every plan holding a binding to it, plus every suspended workflow instance that will resume into it. `Draining` begins when a version is superseded and the retention policy allows; `Retired` when the count reaches zero **or** a grace deadline expires.

| Bound | Default | Rationale |
|---|---|---|
| Superseded-version retention | 7 days | Covers ordinary runs and most suspended workflows |
| Max coexisting versions per plugin | 3 | Bounds the deployment and memory footprint ([ADR-0000 P6]) |
| Grace deadline after `Draining` | 24 h | Bounds indefinite retention by a stuck run |

#### 3.7.4 The hard case: a resumed run whose version is gone

A workflow suspended for thirty days awaiting a human, whose pinned plugin version retired, is the case where the three requirements — version isolation, bounded resources, and durable execution — genuinely conflict. The honest answer:

1. **Re-resolve to a compatible version** — same capability ID, SemVer-compatible contract ([ADR-0000 V6]).
2. **Record a substitution event** (`capability.version_substituted`) on the run and in the audit trail. The `VersionSet` records both the original pin and the substitution, so reconstructability survives ([ADR-0000 §9.2 rule 4]).
3. **If no compatible version exists**, the run fails with a typed, actionable error naming the missing version. It does **not** silently fall back to an incompatible version, and it does not hang.

**Substitution is a compromise, not a clean win**, and it is visible for exactly that reason: it can change behaviour mid-run. A plugin whose contract genuinely cannot tolerate substitution declares `substitution: forbidden` on the capability, and its runs fail rather than substitute. That is the plugin author's call, since only they know.

---

### 3.8 Failure containment

Per **plugin version**, not per plugin — a bad 2.1.0 must not quarantine a healthy 2.0.4.

| Failure | Detection | Response | Blast radius |
|---|---|---|---|
| **Crash** | gRPC unavailable, pod restart | Breaker counts; pod restarts; capabilities withdrawn if the breaker opens | That version |
| **Hang** | Invocation deadline | Call cancelled, resources reclaimed, counted toward the breaker | One invocation, then that version |
| **Resource exhaustion** | Container limits | OOM-kill and restart. **The runtime is untouched** — the reason for [ADR-0002] | That version's pod |
| **Slow** | Latency above declared envelope | Ranked lower; sustained breach → `Degraded` | Quality only |
| **Malformed output** | Schema validation at the host | Invocation fails with a typed error; counted | One invocation |
| **Misbehaviour** — scope escalation attempt, policy violation | Host re-validation, NetworkPolicy | **Immediate quarantine + security event** | That version, investigated |
| **Flapping** | Repeated quarantine/recovery | Probation with exponential backoff; manual clear required after N cycles | That version |

**The circuit breaker's output is catalogue change, not error propagation.** Half-open probes use synthetic invocations where the capability declares an idempotent probe; otherwise recovery requires the health endpoint alone.

### 3.9 Resource governance

Every dimension bounded ([ADR-0000 P6]):

| Dimension | Enforced at | Default | On breach |
|---|---|---|---|
| Invocation timeout | Host client | min(declared p99 × 3, remaining deadline) | Cancel; count toward breaker |
| Concurrency per version | Host client semaphore | Declared, capped by policy | Queue with bound, then reject |
| Concurrency per tenant per plugin | Host client | Derived from tenant quota | Reject with retry-after |
| Request payload size | Host client | 4 MiB; larger via object-store reference | Reject before dispatch |
| Response payload size | Host client | 4 MiB; truncation policy per kind ([09 §8]) | Truncate with an explicit marker |
| CPU / memory | Container limits | Declared, admission-checked | Throttle / OOM-kill |
| Egress destinations | NetworkPolicy | Declared allowlist | Connection denied; policy event |
| Host-service call rate | Host services | Per version, per tenant | Rate-limited with backpressure |
| Recursion depth | `ExecutionContext` | Shared with agent depth | Reject at the boundary |

---

### 3.10 Configuration: the schema/value split

The cleanest resolution of a genuine tension between "plugins are self-describing" and [ADR-0000 P19] "the runtime owns no tenant configuration":

| Artifact | Owner | Where it lives | Runtime's role |
|---|---|---|---|
| Configuration **schema** | **Plugin author** | The manifest | Validates values against it. Never interprets a field's meaning |
| Configuration **values** | **Consuming application** | Their own store, served via `ConfigurationProvider` | Fetches, caches, validates, passes through opaquely |
| **Secrets** among those values | Consuming application | Same, marked `secret` in the schema | Memory-only, never L2 cached, never logged ([01 §3.12.3]) |
| Which plugins a tenant **enables** | Consuming application | `ConfigurationProvider`, `composition` class | Filters the catalogue at resolution |

```mermaid
flowchart LR
    PA["Plugin author"] -->|"declares SCHEMA<br/>in manifest"| RT["AI Runtime<br/><i>validates, never interprets</i>"]
    CA["Consuming app"] -->|"supplies VALUES<br/>via ConfigurationProvider"| RT
    RT -->|"validated values,<br/>opaque to the runtime"| PL["Plugin instance"]
    RT -.->|"❌ never stores"| STORE[("runtime storage")]

    style RT fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

**The runtime is a validating conduit.** It checks values against the declared schema, and it never learns what a field means. A schema field named `warehouse_region` is validated as a string; the runtime does not know what a warehouse is, and the banned-noun gate applies to *the platform's* schema, not to plugin-declared field names ([01 §3.13.4]).

---

### 3.11 The Plugin SDK — the primary developer experience

> **The SDK is the platform's developer experience.** Most people who ever touch this platform will experience it as "writing a plugin." If that is unpleasant, nothing else compensates.

Two commitments follow: **friction we feel building a first-party plugin is a platform defect** ([ADR-0000 §7.7]), and the SDK ships every cross-cutting concern **by default**, because anything optional will be omitted by someone under deadline.

#### 3.11.1 The golden path

```mermaid
flowchart LR
    A["<b>1</b> airuntime plugin new<br/><i>scaffold from template</i>"] --> B["<b>2</b> declare descriptors<br/><i>YAML or Go</i>"]
    B --> C["<b>3</b> airuntime plugin gen<br/><i>typed handler stubs</i>"]
    C --> D["<b>4</b> implement handlers"]
    D --> E["<b>5</b> airuntime plugin dev<br/><i>local runtime harness,<br/>no cluster</i>"]
    E --> F["<b>6</b> airuntime plugin verify<br/><i>conformance + lint</i>"]
    F --> G["<b>7</b> publish"]
    E -.->|"iterate"| D

    style E fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
    style F fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

**Target: a working, conformant plugin in under one working day** — against [00 §6]'s S4 of five days, which is the outer bound including a team new to the platform.

Two steps carry disproportionate weight:

- **Step 5, `plugin dev`** — a local harness running an in-process runtime: registry, host services, `ExecutionContext` construction, and a REPL to invoke capabilities. **No cluster, no Postgres, no deployment.** A plugin author who must deploy to test will iterate slowly and blame the platform, correctly.
- **Step 6, `plugin verify`** — runs the full conformance suite locally, so certification failures are found before publishing rather than at admission.

#### 3.11.2 What the template includes by default

| Included | Why it is not optional |
|---|---|
| Descriptor scaffolding for the chosen kinds | The descriptor is the hard part; a good starting shape is most of the battle |
| Health and readiness endpoints | Lifecycle requires them (§3.4) |
| Graceful drain handling | Hot-plug safety depends on plugins draining correctly |
| Telemetry: spans, metrics, structured logs, trace propagation | An unobservable plugin is unoperable ([ADR-0000 P15]) |
| Input validation from `input_schema` | Otherwise every plugin invents its own, inconsistently |
| Typed error mapping to the platform taxonomy | Vendor or ad-hoc errors reaching the runtime break retry classification ([25 §4]) |
| Conformance test suite, wired to CI | Certification is continuous, not a gate at the end |
| Configuration schema binding with secret handling | Secrets mishandled by default is the highest-severity DX failure |
| Dockerfile, K8s manifests, NetworkPolicy skeleton | Sandbox posture correct from the first commit |
| `README` with the capability-authoring guide | The descriptor's `semantics` field needs teaching |

#### 3.11.3 Descriptor-first authoring

Descriptors are the source of truth; handler signatures are **generated** from them. This makes drift between what a plugin advertises and what it does structurally impossible — the single most likely source of confusing plugin bugs, and worth the codegen step to eliminate.

#### 3.11.4 Language support

| Language | Priority | Scope |
|---|---|---|
| **Go** | P1 | Full SDK: scaffolding, codegen, dev harness, conformance |
| **TypeScript** | P2 | Full SDK |
| **Python** | P2 | Full SDK — likely the second-most-common plugin language given the AI ecosystem |
| **Java / .NET** | P3 | Client + conformance; scaffolding later |

The wire contract is language-neutral gRPC, so any language *can* implement a plugin. The SDK is what makes it pleasant, and an unpleasant path is one people route around.

---

### 3.12 Distribution and the marketplace

> **The architecture supports discovering, publishing, installing, and managing signed plugins without changing the runtime architecture** ([ADR-0018]).

The marketplace may be built later. What must be true **now** is that its arrival changes nothing structural — achieved by making installation source-agnostic from day one.

#### 3.12.1 The `PluginSource` port

```mermaid
flowchart LR
    LM["Lifecycle Manager"] --> PS["<b>PluginSource</b><br/><i>port</i>"]
    PS -.-> S1["LocalSource<br/><i>filesystem — dev</i>"]
    PS -.-> S2["OCISource<br/><i>container registry — P1</i>"]
    PS -.-> S3["MarketplaceSource<br/><i>curated catalogue — later</i>"]

    S1 & S2 & S3 --> V["<b>Identical admission path</b><br/>verify provenance → validate manifest →<br/>check ABI → admit atomically"]

    style V fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

**Every source funnels into one admission path.** The marketplace is a *discovery and distribution* concern; it gains no privileged admission, and a marketplace plugin is validated exactly as a local one is. This is what makes "add the marketplace later" true rather than hopeful.

#### 3.12.2 Provenance and signing

| Control | Mechanism | Enforced |
|---|---|---|
| Artifact signature | Sigstore/cosign-style, keyless or key-based | At fetch, before start. Unsigned → rejected |
| Publisher identity | Signature bound to a publisher; trust policy per deployment | At verification |
| SBOM | Attached attestation | Recorded; scanned; policy-configurable blocking |
| Build provenance | SLSA-style attestation | Recorded; policy-configurable |
| Manifest integrity | Manifest hash covered by the signature | Manifest cannot be altered post-signing |
| Version immutability | A published `plugin@version` is immutable | Re-publish requires a new version |

**Trust policy is a deployment decision, not a marketplace one** — an operator chooses which publishers are trusted. A regulated deployment may trust only first-party publishers while an internal one trusts an organizational namespace, and neither requires a code change.

**Key-based verification is implemented; keyless is deferred** ([ADR-0044]): `lifecycle.Ed25519Verifier` checks an Ed25519 signature over the manifest digest against a per-deployment allowlist of (publisher identity → public key) configured through `lifecycle.Config`, matching this section's "trust policy per deployment." No `PluginSource` in this codebase produces a Fulcio/Rekor keyless bundle yet; when one does, that is the trigger to add a keyless `SignatureVerifier` implementation alongside the key-based one — the interface does not change.

#### 3.12.3 Marketplace concerns and their homes

| Concern | Where it lives | Why |
|---|---|---|
| Discovery, search, ratings, docs | Marketplace service | Not a runtime concern |
| Publishing, review, certification results | Marketplace service | Not a runtime concern |
| Artifact storage and distribution | OCI registry | Standard infrastructure |
| **Which plugins a tenant has enabled** | **`ConfigurationProvider`** | It is tenant configuration ([ADR-0000 P19]) |
| Installation into a deployment | Lifecycle Manager via `PluginSource` | Runtime concern |
| Signature and provenance verification | Lifecycle Manager | Runtime concern — never delegated to the source |

The split worth noting: **the marketplace distributes; the consumer enables.** A plugin available in a deployment is not thereby active for a tenant — enablement is configuration the consumer owns. This keeps [ADR-0000 P19] intact even with a marketplace present, and it means a marketplace cannot grant a tenant anything on its own.

---

### 3.13 Certification

A plugin is admissible only if it passes a tiered suite ([24 §7]).

| Tier | Checks | Required for |
|---|---|---|
| **T1 — Structural** | Manifest validity, descriptor schema, ABI range, signature | Admission. Automatic, at load |
| **T2 — Behavioural** | Handshake, health, drain, cancellation, deadline honouring, error taxonomy, schema conformance of I/O | Admission |
| **T3 — Safety** | No scope escalation attempts, egress within allowlist, resource limits respected, no secret leakage in logs or errors | Admission |
| **T4 — Quality** | Descriptor selection accuracy against its own examples, latency within declared envelope, idempotency claims verified | Marketplace listing |
| **T5 — Certified** | T4 + independent review + SBOM scan + published support commitment | "Certified" badge |

**T1–T3 are enforced by the runtime at admission** — a non-conforming plugin cannot register. T4–T5 are marketplace concerns. The split matters: the runtime enforces *safety*, the marketplace signals *quality*.

---

### 3.14 Worked example — Commerce

**Illustration only.** Its purpose is to demonstrate that no commerce concept reaches the core.

A Commerce plugin registers capabilities such as: a `read` tool with semantics *"retrieve a purchasable item by identifier"*; a `write` tool with semantics *"create a reservation against inventory"*, declared non-idempotent; a `destructive` tool with semantics *"cancel a reservation"*, requiring confirmation; and a `knowledge_source` over the product catalogue.

**What the runtime knows:** four capabilities with kinds, semantics, schemas, side-effect classes, and required scopes. It can rank them, authorize them, budget them, invoke them, and audit them.

**What the runtime does not know:** what a product is, what inventory means, that reservations expire, or that any of this is commerce. The strings `product`, `inventory`, and `reservation` appear **only** inside descriptor fields the runtime treats as opaque, and inside the plugin.

**The test:** swap the Commerce plugin for a Healthcare plugin registering *"retrieve a patient record by identifier"*, *"schedule an appointment"*, *"cancel an appointment"*, and a clinical-guidelines knowledge source. **Not one line of runtime code changes.** If any does, [ADR-0000 §3.2] is falsified and it is a design emergency, not a feature request.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | A plugin **MUST** be fully self-describing; the runtime **MUST NOT** hold plugin-specific knowledge | No plugin-name literal in core | Banned-literal CI gate ([03 §9.2]) |
| I2 | Registration **MUST** be atomic — all capabilities or none | Transactional admission | Integration test with one invalid descriptor |
| I3 | A capability descriptor **MUST NOT** contain a tenant-specific value | Schema validation at admission | Manifest validator test |
| I4 | Authorization **MUST** precede matching and ranking in resolution | Resolver filters by scope before scoring | Contract test: resolver never emits an unauthorized descriptor |
| I5 | Resolution **MUST** be total and deterministic, independent of registration order | Tiebreak on capability ID | Property test: shuffle order, assert identical results |
| I6 | Every **CapabilityBinding MUST** pin a concrete capability + version at planning time. **ToolBindings resolve at execution time** and are recorded on the invocation ([ADR-0000 P22], [09 §3.6]) | Binding constructors require it | Contract test; `VersionSet` completeness check |
| I7 | An in-flight execution **MUST** continue on its pinned version while that version exists | Reference counting gates retirement | Integration test: upgrade mid-run, assert old version still invoked |
| I8 | Version substitution **MUST** emit an event and be recorded in the `VersionSet` | Substitution path emits before proceeding | Test: retire a pinned version, resume, assert event and record |
| I9 | A capability declaring `substitution: forbidden` **MUST NOT** be substituted | Substitution path checks the flag | Contract test |
| I10 | A plugin **MUST NOT** reach any runtime datastore | NetworkPolicy egress allowlist | Deployment test; egress probe from a plugin pod |
| I11 | A plugin **MUST NOT** call another plugin directly | No plugin receives another's address | Network policy; conformance suite ([04 I7]) |
| I12 | A plugin-initiated resolution **MUST** be scoped by the **original** principal | Host inherits the narrowed context | Security test: plugin cannot reach a capability the caller lacks |
| I13 | A plugin **MUST NOT** receive a raw claims token or user credentials | Narrowing strips them | Contract test on the serialized context |
| I14 | A quarantined version's capabilities **MUST** leave the catalogue | Breaker withdraws on open | Integration test: fail a plugin, assert catalogue shrinks and planning succeeds without it |
| I15 | Every plugin dimension in §3.9 **MUST** have an enforced bound | Host client governance | Load test per dimension |
| I16 | Tenant configuration values **MUST NOT** be persisted by the runtime | No repository exists ([01 I17]) | Schema review |
| I17 | An unsigned or untrusted-publisher artifact **MUST NOT** be admitted | Verification precedes start | Admission test with an unsigned artifact |
| I18 | T1–T3 certification **MUST** pass before a capability enters the catalogue | Admission pipeline | Conformance suite ([24 §7]) |
| I19 | Coexisting versions per plugin **MUST NOT** exceed the configured maximum | Lifecycle manager admission check | Test: install N+1 versions, assert oldest drains |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Invalid manifest at install | Validation | **Rejected**, nothing registered, actionable error naming the field | None | `plugin.rejected` with reason |
| Signature invalid / publisher untrusted | Verification | Rejected before the instance starts | None | **Security event** |
| ABI outside host range | Handshake | Rejected with the supported range in the error | None | `plugin.abi_mismatch` |
| Plugin crash-loops on start | Health probe never passes | Never reaches `Active`; capabilities never enter the catalogue | None — the catalogue is unchanged | `plugin.start_failed` |
| Plugin degrades in production | Error rate / latency | `Degraded` → ranked lower → `Quarantined` → capabilities withdrawn | That version, that tenant scope | `plugin.breaker.open`; capability-count drop |
| Plugin returns schema-invalid output | Host validation | Typed error; counted toward the breaker; the model is told the call failed | One invocation | `plugin.invalid_output` |
| Plugin attempts scope escalation | Host re-validation | **Immediate quarantine**, security event | That version | **Pages** |
| Pinned version retired before resume | Resolution at resume | Compatible substitution + event, or typed failure (§3.7.4) | One run | `capability.version_substituted` |
| Catalogue invalidation lag after hot-plug | Bounded window | A planner may briefly plan against the previous catalogue; bindings still resolve correctly | Brief staleness only | Invalidation lag metric |
| Two plugins claim overlapping capability | Resolution | Deterministic ranking (§3.3.4); both remain available | None — competition, not conflict | Ranking distribution |
| All plugins for a tenant quarantined | Empty catalogue | Planner reports unplannable intent with the reason; **never fabricates a capability** | That tenant | `planner.no_capability` — pages |
| Plugin holds a host-service call open | Host-service deadline | Cancelled; counted; rate-limited | One call | Host-service latency |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: out-of-process gRPC plugins, versions as deployments, one Capability abstraction, descriptor-first SDK

**Gains:** crash isolation that a language-level plugin cannot provide; genuine hot-plugging including rollback; version coexistence with per-run pinning; one lifecycle, authorization path, and version scheme across nine surfaces; language-neutral authorship.

**Costs, quantified:** ~1–3 ms per invocation for the network hop; serialization of every argument and result; N deployments for N plugin versions (bounded at 3 per plugin); a descriptor schema that plugin authors must learn to write well — the real DX cost, and the reason §3.11.2 ships descriptor scaffolding.

**Accepted risks:** the descriptor's `semantics` field may prove insufficient for accurate selection, which is [00 §9 R5] and the platform's central unproven idea. Mitigation is the descriptor model, never a name in the planner ([ADR-0000 §14.9]) — and if the descriptor model cannot be made to work, the thesis is genuinely in question rather than something to route around.

### Rejected: in-process Go plugins

**What it offered:** zero serialization, direct interface calls, no network hop, dramatically simpler local development, and no separate deployment per plugin.

**Why rejected:** Go's `plugin` package is Linux-only, requires byte-identical toolchain and dependency versions, and **cannot unload** — so it delivers neither hot-pluggability nor sandboxing, the two properties plugins exist to provide. Compiling plugins into the binary would make every domain a platform release, falsifying the thesis by construction.

**What would change our mind:** nothing for third-party plugins. First-party plugins may be compiled in behind the *identical* interface for latency-critical paths, which [ADR-0002] permits and [ADR-0000 P3] constrains to zero added privilege.

### Rejected: WASM as the primary isolation mechanism

**What it offered:** genuinely strong sandboxing with a much smaller footprint than a pod per version, near-instant startup, and no network hop — an appealing combination.

**Why rejected:** the host-function surface for gRPC, HTTP, and database access from WASM is immature; most plugin authors will need to reach a system of record, and doing that from WASM today is painful enough to make the SDK unpleasant. Language support outside Rust and Go is uneven.

**What would change our mind:** WASI Preview 2 maturing to the point where a plugin author can call an HTTP API without ceremony. [ADR-0002] keeps WASM as a planned third tier behind the same contract, precisely so this can be adopted without re-architecting.

### Rejected: a single latest version, no coexistence

**What it offered:** far simpler lifecycle — one deployment per plugin, no reference counting, no retirement policy, no substitution problem, no version routing table.

**Why rejected:** it makes every plugin upgrade a potential mid-run behaviour change. A run planned against 2.0.4 would silently start invoking 2.1.0, with different semantics, halfway through — which breaks reproducibility ([ADR-0000 P9]) and makes auditing dishonest. For durable workflows spanning days, it would be actively dangerous.

**What would change our mind:** nothing. §3.7.4 shows even the *bounded* version of this problem is uncomfortable; the unbounded version is untenable.

### Rejected: the marketplace as a privileged installation path

**What it offered:** a smoother flow — marketplace plugins pre-verified and installable without local validation, which is how most plugin ecosystems work.

**Why rejected:** it creates two admission paths, and the more convenient one becomes the less scrutinized one. A marketplace compromise would then be a runtime compromise. The `PluginSource` port keeps one admission path with verification always performed by the runtime, never delegated to the source.

**What would change our mind:** nothing. Delegating verification to a distribution channel is precisely the supply-chain failure mode we are guarding against.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New capability of an existing kind** | Add a descriptor; re-register | No runtime change; no ADR |
| **New plugin** | Implement the contract; publish; install | No runtime change |
| **New capability kind (tenth)** | Extend `CapabilityKind`; define descriptor extension | **ADR required.** Must not change resolution, authorization, or versioning |
| **New `PluginSource`** | Implement the port | Verification stays in the Lifecycle Manager |
| **New isolation tier (WASM)** | New transport behind the identical plugin contract | Contract unchanged; certification suite unchanged |
| **New SDK language** | Generate from `airuntime.plugin.v1`; implement the harness | Must pass the same conformance suite |
| **New certification check** | Add to a tier | T1–T3 additions are breaking for existing plugins — deprecation window required |

**Deliberately not extensible:** the sandbox boundary, the prohibition on plugin-to-plugin calls, atomic registration, version pinning at planning time, and runtime-performed verification. These are the safety properties.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Is `semantics` structured (verbs + object classes + pre/post-conditions) or free-text embedded? Structured is more precise but harder to author; free-text is easier but weaker for filtering | **The platform's central risk.** Wrong here means poor capability selection, and the tempting fix is a name in the planner | Platform + TNT AI CRM | [ADR-0011], validated in P2 |
| Q2 | Should descriptor embeddings use the tenant's configured embedding model or a platform-fixed one? Tenant-configured means re-embedding on config change; platform-fixed adds a model dependency the tenant did not choose | Affects registration cost and cross-tenant index sharing | Platform | [ADR-0011], [12 §6] |
| Q3 | Is 3 coexisting versions and 7-day retention right? Both are proposals, not measurements | Too few breaks long-running workflows; too many multiplies deployments | Platform + first consumer | Validated in P2 |
| Q4 | Should `substitution: forbidden` default to true or false? Safe-by-default means more failed resumes; permissive means more silent behaviour change | Affects durable-workflow reliability under plugin churn | Platform | [07 §10], settle before P2 |
| Q5 | Do plugins need a *push* channel from the runtime (bidirectional streaming) for long-running invocations with progress, or is request/response plus events sufficient? | Retrofitting bidirectional streaming into the contract is a T0 wire change | Platform | [ADR-0002], before P1 |
| Q6 | Is per-version deployment too heavy for small plugins? An alternative is one process serving multiple versions of itself | 3 versions × N plugins × replicas may be a material footprint at scale | Platform | [22 §12], needs [00 Q5] |

**Q1 is the question this entire document rests on.** It should be settled empirically with TNT AI CRM during P2 — by authoring real capabilities and measuring selection accuracy — not by design argument.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.14), P3 (§1.1), P6 (§3.9), P8 (§3.4), P17 (§3.2.2, §3.3), P18 (§3.6), P19 (§3.10), §7 extension philosophy
- [ADR-0002] isolation · [ADR-0011] registry · [ADR-0014] configuration · [ADR-0017] API surface · [ADR-0018] distribution
- [01 §3.4.2] control/plugin plane · [02 §3.2.5] capability vocabulary · [02 §3.4.5] plugin lifecycle · [04 §3.6.1] inter-plugin collaboration · [04 §3.7] public contracts
- Forward: [08 §4] planner consumption · [09] tool specialization · [18 §8] sandbox threat analysis · [24 §7] certification suite
- External: HashiCorp go-plugin · Kubernetes CRD/operator extension model · Sigstore · SLSA · OCI distribution spec

---

## Definition of done

**A third party can author a conforming plugin from this document alone, and the platform can reject a non-conforming one automatically.**

Secondary bars:
1. §3.14 contains zero commerce logic in any core interface, and its swap test holds.
2. **§3.2.2's descriptor schema is sufficient for [08]'s planner to select correctly across two unrelated domains without a single name literal.** If it is not, the descriptor model is wrong and this document is not done.
3. §3.11's golden path produces a working, conformant plugin in under one working day.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.1 | 2026-07-23 | **Amendment — re-approval required.** Aligns with [ADR-0000 P22] / [ADR-0019]: the `tool` surface now registers a Capability plus its Tool implementations; I6 split into planning-time capability pinning and execution-time tool binding | Pending |
| 1.0 | 2026-07-23 | Initial draft. Records self-description, hot-plugging, version isolation, sandbox boundary, the configuration schema/value split, SDK-as-DX, and marketplace-ready distribution | Pending |
