# 02 — Domain Model

> **Status:** Draft — awaiting approval
> **Version:** 1.6
> **Wave:** W1
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [00](00-vision.md), [01](01-architecture.md)
> **Depended on by:** [03], [04], [05], [06]–[19] for vocabulary; [20], [21] for wire shapes
> **ADRs:** [ADR-0011] capability registry · [ADR-0012] ExecutionContext · [ADR-0013] authorization boundary · [ADR-0014] configuration · [ADR-0015] behaviors · [ADR-0016] tenancy
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document fixes the **ubiquitous language** and the **aggregates** of the platform's own domain: orchestration. Every later document is written in these terms, and a term used in a later document that is not defined here — or explicitly declared out of domain — is a defect in that document.

**In scope:** bounded contexts and their relationships · the language, including anti-definitions · aggregates, identity, invariants, transactional boundaries · lifecycle state machines · domain events · the ID strategy · the plugin/domain seam.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Physical schema, indexes, partitioning, migrations | [A5], [22 §7] |
| Layer placement of these types | [03] |
| Behaviour of the components that manipulate them | [06]–[19] |
| Wire representation | [20], [21] |
| **Any business domain concept** | A plugin. Permanently ([ADR-0000 P1, §4.1]) |

### 1.1 The domain of a domain-agnostic platform

There is an apparent paradox worth dispatching immediately: how does a platform that owns no business domain have a domain model?

Because **orchestration is itself a domain.** It has entities with identity and lifecycle (a Conversation, a Run, an Agent), invariants that must hold (a Run never exceeds its budget; a Turn belongs to exactly one Conversation), and a language practitioners argue about (is that a Plan or a Workflow?). The platform's domain is the *execution* of AI work — never the *subject* of it.

The dividing line, stated as a rule and used throughout: **the runtime owns what it produces; the consumer owns what it configures** ([00 §10.1]). A Conversation is produced by the runtime and is therefore ours. A prompt template is configured by the consumer and is therefore theirs — the runtime models only the *resolved, hashed reference* to it.

---

## 2. Context & constraints

| Force | Consequence for this model |
|---|---|
| No business domain in core ([ADR-0000 P1]) | Every aggregate here is an orchestration artifact. Business entities appear only as opaque `ExternalRef` values (§9) |
| Capabilities resolved by requirement ([ADR-0000 P17]) | `Capability` is a first-class aggregate, and it generalizes all nine plugin registration surfaces |
| No tenant configuration ([ADR-0000 P19]) | Prompts, policies, grants, and budgets are **not aggregates**. They are resolved values, referenced by hash or identity, never owned |
| No user authorization ([ADR-0013]) | There is no `User` aggregate, no `Role`, no `Permission`. `Principal` is a *value object* derived from verified claims |
| Everything bounded ([ADR-0000 P6]) | Budget is a modelled concept, not an afterthought; every long-lived aggregate carries one |
| Durable execution ([ADR-0003]) | `WorkflowInstance` is event-sourced; its history is the aggregate, and current state is a projection |
| Tenant-scoped at any cardinality ([ADR-0000 P14], [P21]) | Tenancy is intrinsic to identity (§8), not a column added later — and `TenantId` is never optional, never a sentinel, even when there is exactly one tenant |

---

## 3. Design

### 3.1 Bounded contexts

Seven contexts. Each has an owning plane from [01 §3.1], a single team-facing purpose, and explicit relationships.

```mermaid
flowchart TB
    CONV["<b>Conversation</b><br/><i>Execution plane</i><br/>Conversation · Turn · Message<br/>ConversationSummary"]
    EXEC["<b>Execution</b><br/><i>Execution plane</i><br/>Run · Plan · Step<br/>CapabilityInvocation"]
    WORK["<b>Workflow</b><br/><i>Execution plane</i><br/>WorkflowDefinition<br/>WorkflowInstance · HistoryEvent"]
    AGENT["<b>Agent</b><br/><i>Execution plane</i><br/>AgentDefinition<br/>AgentActivation · Handoff"]
    CAP["<b>Capability</b><br/><i>Control plane</i><br/>Capability · Plugin<br/>CapabilityBinding"]
    KNOW["<b>Knowledge</b><br/><i>Data plane</i><br/>KnowledgeSource · Document<br/>Chunk · Embedding · Retrieval"]
    MEM["<b>Memory</b><br/><i>Data plane</i><br/>MemoryRecord · MemoryScope<br/>Summary"]

    EXEC -->|"customer/supplier<br/>consumes turns"| CONV
    EXEC -->|"customer/supplier<br/>resolves capabilities"| CAP
    EXEC -->|"customer/supplier<br/>compiles plans to"| WORK
    AGENT -->|"customer/supplier"| EXEC
    AGENT -->|"registers as"| CAP
    EXEC -->|"conformist<br/>reads context"| MEM
    EXEC -->|"conformist<br/>reads context"| KNOW
    MEM -->|"partner<br/>shares Reference"| KNOW
    WORK -->|"conformist<br/>invokes"| CAP

    style CAP fill:#fff4e5,stroke:#e8710a,stroke-width:3px
```

| Context | Purpose | Relationship notes |
|---|---|---|
| **Conversation** | The record of interaction: what was said, by whom, in what order | Supplier to Execution. Never knows why a turn was slow or what it cost — that is Execution's |
| **Execution** | A unit of work from intent to response: plan, steps, invocations, budget | The hub. Customer of every other context |
| **Workflow** | Durable, resumable execution of a compiled plan | Supplier to Execution. Has no concept of a conversation or an LLM |
| **Agent** | Definitions and activations of autonomous actors, including delegation | Both a customer of Execution and a supplier *to* Capability — an agent is itself a capability |
| **Capability** | Everything a plugin contributes, and its resolution | Supplier to everyone. **Never a customer** — it is queried and never queries ([01 §3.1.1 invariant 1]) |
| **Knowledge** | Ingested external knowledge and its retrieval | Conformist supplier. Execution takes what it gives |
| **Memory** | What is remembered across and within interactions | Conformist supplier. Partner to Knowledge — they share `Reference` and provenance value objects |

**Why Conversation and Execution are separate**, given they are always used together: they have different lifetimes and different consistency needs. A Conversation lives for months and is read constantly; a Run lives for seconds to hours and is written constantly. Merging them would put hot execution writes in the same aggregate as cold conversational reads, and would make "delete this conversation" entangle with "audit this run" — which have opposite retention requirements ([11 §11] vs [23 §8]).

---

### 3.2 Ubiquitous language

Each term carries an **anti-definition** — what it is *not* — because in this domain the confusions are predictable and expensive. Terms are grouped by context.

#### 3.2.1 Conversation context

| Term | Definition | It is NOT |
|---|---|---|
| **Conversation** | A durable, ordered sequence of Turns between a set of participants, scoped to one tenant, with an identity that outlives any process | A session (transport-level), a thread (UI concept), or a Run |
| **Turn** | One complete request/response cycle within a Conversation: an input, everything done to answer it, and the output | An LLM call — a Turn may make many, or none. Not a Message |
| **Message** | An immutable, attributed unit of content within a Turn: user input, assistant output, tool result, or system content | A Turn. Several Messages compose one Turn |
| **Participant** | An identified actor in a Conversation: an end user (by opaque subject), an agent, or the system | A `User` — the runtime has no user model ([ADR-0013]) |
| **ConversationSummary** | A generated, versioned compaction of a Turn range, with a fidelity class and provenance | A Message. It is derived, regenerable, and never itself summarized without recording the chain |

#### 3.2.2 Execution context

| Term | Definition | It is NOT |
|---|---|---|
| **Run** | One bounded execution of orchestration work, with a budget, a lifecycle, and a terminal outcome. Usually one Run per Turn | A Turn (the conversational unit), a Workflow (the durable mechanism), or a Request (the transport unit) |
| **Plan** | An immutable, validated, version-pinned description of intended steps, produced by the Planner | A Workflow — a Plan is a *description*; a Workflow is the *machinery* that executes one. A Plan is data; it never executes itself |
| **Step** | One node of a Plan: an intent to invoke a capability, call a model, retrieve, or delegate, with declared inputs and dependencies | A CapabilityInvocation — a Step is intent, an Invocation is what happened. One Step may produce zero, one, or many Invocations (retries) |
| **CapabilityInvocation** | The record of one attempt to execute a capability: resolved identity and version, arguments, outcome, timing, cost | A Step. Not a "tool call" — that is the LLM-facing subset |
| **Budget** | The bounded resources allocated to a Run: time, tokens, cost, capability invocations, recursion depth, step count | A quota (tenant-level, configuration-sourced) or a rate limit (edge-level) |
| **Outcome** | The terminal state of a Run with its reason: completed, failed, cancelled, budget-exhausted, denied, degraded-complete | An error. `degraded-complete` is a success with reduced quality ([ADR-0000 P8]) |
| **Behavior** | A tenant-authored, versioned declaration of *when* to steer AI conduct (triggers, conditions) and *how* (instructions, capability filters, knowledge scope, output contract, escalation, budget narrowing) | **An intent.** A Behavior does not classify input, does not need coverage, and does not decide the answer. Zero, one, or many may match; zero is the normal case ([ADR-0000 P20]) |
| **Trigger** | A bounded predicate over turn context that makes a Behavior a candidate: semantic, keyword, capability, event, or workflow-state | A classifier. Triggers are independent predicates, not mutually exclusive buckets |
| **BehaviorActivation** | The record that a Behavior matched and was applied to a Run, with its resolved version, content hash, experiment arm, and which influences it contributed | A Behavior. The definition is the consumer's configuration; the Activation is the runtime's audit record |
| **ResolvedBehaviorSet** | The immutable, composed, order-independent set of activated Behaviors pinned for one turn, with conflicts already resolved | A list. Composition has already happened; the planner receives a result, not a rule set to evaluate |
| **Influence** | One typed way a Behavior affects execution — one of exactly six ([01 §3.13.1]) | A hook. An Influence is an input constraint applied before planning, never an interception after generation |

**A note on `Behavior` vs `Plan`**, since both describe intended conduct: a Behavior is *standing* configuration authored by a human ahead of time; a Plan is *situational* output produced by the planner for one Run. Behaviors are among a Plan's inputs. A Behavior never executes; a Plan is compiled and executed.

#### 3.2.3 Workflow context

| Term | Definition | It is NOT |
|---|---|---|
| **WorkflowDefinition** | An immutable, versioned graph of nodes and edges describing durable execution | A Plan. A Plan compiles *into* a Definition. A Definition may also be authored directly by a plugin |
| **WorkflowInstance** | One executing occurrence of a Definition, pinned to the version it started with, with an event-sourced history | A Run. A Run may start an Instance and outlive the request that created it |
| **HistoryEvent** | An immutable, ordered fact appended to an Instance: node scheduled, started, completed, failed, timer fired, signal received | A log line. History is the aggregate's source of truth; current state is its projection |
| **Node** | One executable unit within a Definition, of a built-in or plugin-contributed type | A Step. A Step is planning-time intent; a Node is execution-time machinery |
| **Task** | A leased unit of work dispatched to a worker for one Node execution | A Node (the definition) or a HistoryEvent (the record). A Task is transient |

#### 3.2.4 Agent context

| Term | Definition | It is NOT |
|---|---|---|
| **AgentDefinition** | A versioned specification of an autonomous actor: instructions, capability requirements, model policy, memory scope, guardrails, budgets | An Agent "instance" — the definition is the artifact; the activation is the occurrence |
| **AgentActivation** | One bounded execution of an AgentDefinition within a Run, with its own budget slice, step count, and delegation depth | A Run. Many Activations may occur within one Run |
| **Handoff** | The transfer of control from one Activation to another, with an explicit, narrowed context transfer and recorded provenance | A function call. A Handoff transfers *control*, and control may not return |
| **Delegation** | A supervisor Activation creating a subordinate Activation and awaiting its outcome | A Handoff. Delegation returns; Handoff does not |
| **AgentTree** | The graph of Activations rooted at one Run, used for depth limits, budget division, and termination proofs | An org chart. It exists per Run and is discarded with it |

#### 3.2.5 Capability context

| Term | Definition | It is NOT |
|---|---|---|
| **Capability** | *What can be achieved* — a declarative, semantically described unit of intent, sufficient for selection **without knowing its name** ([ADR-0000 P17]) | **A Tool.** A Capability is intent; a Tool is one implementation of it. Zero, one, or many Tools may fulfil one Capability ([ADR-0000 P22]) |
| **Tool** | *How something is achieved* — a concrete, strongly-typed, executable implementation that fulfils one or more Capabilities | A Capability, a plugin, or a function. A model call, vector search, HTTP request, plugin action, workflow node, and composed chain are **all** Tools ([09 §3.5]) |
| **ToolBinding** | The resolution of a pinned Capability requirement to a concrete Tool at a concrete version, **at execution time** | A CapabilityBinding, which is pinned earlier, at planning time. The two binding times are deliberately different ([ADR-0000 P22]) |
| **ToolChain** | A composition of Tools with declared data flow, executed as one unit and optionally registered as a single Tool | A Plan. A Plan is situational and produced per Run; a ToolChain is a reusable authored artifact |
| **CapabilityKind** | The registration surface a Capability belongs to — one of the nine | A type hierarchy. Kinds do not subtype one another |
| **CapabilityDescriptor** | The self-describing metadata of a Capability: semantic description, I/O schema, side-effect class, cost and latency hints, required scopes, dependencies, version | Documentation. It is the machine-consumed selection input, and its adequacy is the platform's central design risk ([00 §9 R5]) |
| **SideEffectClass** | `read` · `write` · `destructive` · `external-effect`. Determines gating, retryability, and confirmation requirements | A permission. It describes what the capability *does*, not who may call it |
| **Plugin** | A deployable unit contributing one or more Capabilities, with a manifest, an ABI version, and a lifecycle | A Capability. A Plugin is the container; Capabilities are the contents |
| **CapabilityBinding** | The resolution of a *requirement* to a specific Capability at a specific version, pinned at **planning** time | A ToolBinding. A CapabilityBinding says *what will be done*; a ToolBinding says *by which implementation* |
| **Requirement** | A description of *needed behaviour* — kind, semantic intent, side-effect constraints, required scopes — used to query the registry | A name, an ID, or a selector matching one known capability. A Requirement that can match only one thing is a name in disguise, and is a P17 violation |

#### 3.2.6 Knowledge and Memory contexts

| Term | Definition | It is NOT |
|---|---|---|
| **KnowledgeSource** | A plugin-contributed origin of ingestible content, with sync semantics and provenance | A vector store. The store is infrastructure; the Source is the domain concept |
| **Document** | An identified, versioned unit of ingested content with metadata and provenance | A file. A Document may come from an API, a stream, or a database via a plugin |
| **Chunk** | A retrievable fragment of a Document, with position, its own embedding, and inherited provenance | A paragraph. Chunking strategy is a decision, not a fact about the text ([12 §5]) |
| **Embedding** | A vector representation, bound to a model identity and an index generation ([ADR-0000 V10]) | Interchangeable data. Two embeddings from different models are not comparable |
| **Retrieval** | The record of one retrieval operation: query, strategy, candidates, selections, scores, and the citations produced | A search. A Retrieval is auditable and reproducible ([ADR-0000 P9]) |
| **MemoryRecord** | One remembered fact with a layer, a scope, a salience, a **mandatory provenance link to the Execution Graph node that created it**, and a lifetime | A Message, or application state. Memory is *produced by execution*, never written by a consumer ([11 §3.1.2]) |
| **MemoryScope** | The visibility boundary of a MemoryRecord: tenant, subject, conversation, agent, or run | A namespace, or a post-query filter. Scope is enforced **inside the query**, never applied afterward ([11 §3.4.2]) |
| **MemoryLayer** | `working` · `conversation` · `episodic` · `semantic` · `procedural` · `reference`. Each has independent retention, indexing, and consolidation policy ([ADR-0026], [11 §3.2]) | A cache level, or a tag. Layers differ in *semantics*, not speed. **`knowledge` is not a memory layer** — ingested corpora belong to [12]; the Reference layer links to them |
| **Reference** | A provenance-carrying pointer to source content, shared by Knowledge and Memory, enabling citation | A URL. A Reference survives the source moving, and records what was true when read |

#### 3.2.7 Cross-cutting value objects

These belong to no single context and are shared by all.

| Term | Definition | It is NOT |
|---|---|---|
| **TenantId** | The isolation boundary. Present on every aggregate, every query, every cache key, every event — **at any cardinality**, including one ([ADR-0000 P21]) | An organization or a customer (business concepts), an optional field, or a value any code compares against a default. In a standalone deployment it is a constant, and nothing may detect that |
| **Principal** | The verified, ceiling-capped claim set on whose behalf a Run executes: subject, granted scopes, asserting application | A User. There is no user model ([ADR-0013]). A Principal is a *value*, derived per request, never stored as an entity |
| **ExecutionContext** | The mandatory carrier of identity, correlation, governance, facilities, and runtime access, threaded through every operation ([ADR-0000 P18]) | A `context.Context`, a session, or a request object. It is derived and narrowed, never mutated or widened |
| **ExternalRef** | An opaque, typed reference to a business entity the runtime cannot interpret (§9) | An entity. The runtime may route, count, and audit it; it may never branch on its contents |
| **ResolvedConfiguration** | An immutable snapshot of tenant configuration pinned for the life of a Run, sourced from `ConfigurationProvider` ([ADR-0000 P19]) | An aggregate. It is *not owned*, has no lifecycle here, and is never persisted. `ResolvedBehaviorSet` is one of its parts |
| **VersionSet** | The complete set of resolved versions active for a Run — plugin ABI, capability contracts, agent and workflow definitions, prompt hash, model, memory schema ([ADR-0000 §9.1]) | Metadata. It is a first-class, mandatory part of every Run's record ([ADR-0000 §9.2 rule 4]) |
| **Money / TokenCount / Cost** | Explicit typed quantities for spend accounting | Floats. Currency and token counts are never bare numbers ([25 §3]) |

---

### 3.3 Aggregate catalogue

An aggregate is a transactional consistency boundary. **Nothing outside an aggregate may hold a reference to anything inside it except the root**, and every listed invariant holds at every commit.

| # | Aggregate root | Context | Identity | Transactional boundary | Tenant-scoped |
|---|---|---|---|---|---|
| A1 | **Conversation** | Conversation | `conv_<ULID>` | Conversation + its Turns' identities. **Messages are a separate boundary** — a long conversation must not be one transaction | Yes |
| A2 | **Turn** | Conversation | `turn_<ULID>` | Turn + its Messages | Yes |
| A3 | **Run** | Execution | `run_<ULID>` | Run + Plan + Steps + Budget ledger + **the Execution Graph**, append-only, the run's authoritative record ([ADR-0021]) | Yes |
| A4 | **CapabilityInvocation** | Execution | `inv_<ULID>` | **A node type within the Execution Graph** ([06 §3.7.3]), not an independent aggregate. Keeps its identity and remains queryable | Yes |
| A4a | **BehaviorActivation** | Execution | `bac_<ULID>` | **A node type within the Execution Graph** ([06 §3.7.3]). The *record* that a Behavior applied — never the definition | Yes |
| A4b | **Tool** | Capability | `tool_<plugin-or-builtin>.<name>@<semver>` | Itself. The registered implementation and its execution characteristics | **No** — global like Capability; availability is computed (§3.3.1) |
| A5 | **WorkflowInstance** | Workflow | `wfi_<ULID>` | Instance + its HistoryEvents. **The history is the aggregate** | Yes |
| A6 | **WorkflowDefinition** | Workflow | `wfd_<name>@<version>` | Itself. Immutable once published | Yes |
| A7 | **AgentActivation** | Agent | `act_<ULID>` | Itself + its Handoff records | Yes |
| A8 | **Capability** | Capability | `cap_<plugin>.<name>@<semver>` | Itself | **No** — a Capability is global; *availability* is tenant-scoped (§3.3.1) |
| A9 | **Plugin** | Capability | `plg_<name>@<version>` | Plugin + its Capabilities' registration state | No — same reason |
| A10 | **Document** | Knowledge | `doc_<ULID>` | Document + its Chunks' identities. Chunk bodies are separate | Yes |
| A11 | **MemoryRecord** | Memory | `mem_<ULID>` | Itself | Yes |
| A12 | **KnowledgeSource** | Knowledge | `ksr_<ULID>` | Itself + sync state | Yes |

**Not aggregates, deliberately:** `AgentDefinition` and `WorkflowDefinition` bodies authored by plugins are Capabilities (A8). Prompts, policies, grants, budgets, and **Behavior definitions** are `ResolvedConfiguration` values, owned by the consumer ([ADR-0000 P19, P20]). `Principal`, `ExecutionContext`, and `ResolvedBehaviorSet` are request-scoped value objects.

**The Behavior asymmetry is deliberate and worth stating**: the *definition* is not modelled — it is consumer configuration the runtime never stores. The *activation* is modelled (A4a) — it is a fact the runtime produced, and reconstructability requires it ([ADR-0000 §9.2 rule 4]). This is §1.1's rule applied cleanly: **the runtime owns what it produces; the consumer owns what it configures.**

#### 3.3.1 Why Capability and Plugin are not tenant-scoped

A Capability is *defined* globally — its descriptor, schema, and behaviour do not vary by tenant. What varies is **availability**: which tenants may see and invoke it. That is a resolution-time decision made from `ConfigurationProvider` grants ([ADR-0000 P19]) combined with the Principal's scopes, and it is deliberately **not** stored as a per-tenant capability row.

This matters more than it appears. If availability were modelled as tenant-scoped capability records, the runtime would own a per-tenant permission table — a direct P19 violation, and the exact coupling [ADR-0013] exists to prevent. Instead: **the catalogue is global, the view is computed** ([05 §3.3]).

#### 3.3.2 Aggregate invariants

| Aggregate | Invariants that MUST hold at every commit |
|---|---|
| **Conversation** | Non-empty TenantId · Turns strictly ordered by sequence, no gaps, no reuse · terminal state accepts no new Turns · participant set only grows |
| **Turn** | Belongs to exactly one Conversation · has ≥1 input Message · Messages ordered and immutable once written · terminal Turn has an Outcome |
| **Run** | Has a Budget at creation · consumed never exceeds allocated · has exactly one Plan once planning completes · Steps form a DAG (no cycles) · terminal Run has an Outcome and a complete VersionSet · terminal state is final |
| **CapabilityInvocation** | References a CapabilityBinding with a pinned version · has a SideEffectClass copied at invocation, not looked up later · `destructive` invocation carries a confirmation record · timing and cost present when terminal |
| **WorkflowInstance** | Pinned to one DefinitionVersion for life ([ADR-0000 V4]) · history append-only with contiguous sequence numbers · at most one active lease per Task · replay from history reproduces current state exactly ([ADR-0000 P9]) · terminal instance appends no further events |
| **WorkflowDefinition** | Immutable once published · node graph is well-formed and reachable · every referenced capability requirement is expressible (not necessarily currently resolvable) |
| **AgentActivation** | Belongs to exactly one Run · depth ≤ the Run's limit · budget slice ≤ parent's remaining · Handoff records both parties and the narrowed context · terminates within its step limit ([10 §7]) |
| **BehaviorActivation** | Belongs to exactly one Run · records the definition ID, version, content hash, and experiment arm · records which of the six Influences it actually contributed · **no Influence widens a grant, scope, or budget** ([01 I25]) |
| **Capability** | Descriptor validates against the schema · version is SemVer and immutable · required scopes declared · SideEffectClass declared · **descriptor contains no tenant-specific value** |
| **Plugin** | Manifest valid · ABI version within the host's supported range · declared capabilities all validate · lifecycle state transitions follow §3.4.5 |
| **Document** | Belongs to one KnowledgeSource · has a content version · Chunks reference an EmbeddingModel identity and index generation · provenance present |
| **MemoryRecord** | Has a Tier and a Scope · scope never widens after creation · has provenance · has an expiry, or an explicit permanent-retention justification |

#### 3.3.3 Cross-aggregate consistency

Relationships crossing aggregate boundaries are **eventually consistent, by identity reference only**, and reconciled through events ([17]).

| Relationship | Mechanism | Reconciliation |
|---|---|---|
| Turn → Run | Run holds `turn_id`; Turn holds `run_id` after completion | `run.completed` event updates the Turn |
| Run → WorkflowInstance | Run holds `wfi_id` | `workflow.completed` event resolves the Run |
| Run → CapabilityInvocations | Invocations hold `run_id` | Queried, never joined transactionally |
| Conversation → Summaries | Summary holds the Turn range | Regenerable; loss is a quality event, not a correctness one |
| Document → Chunks → Embeddings | Identity references, index generation tracked | Reindex is a generation change, not a mutation ([12 §6]) |

---

### 3.4 Lifecycle state machines

#### 3.4.1 Run

```mermaid
stateDiagram-v2
    [*] --> Created
    Created --> Analyzing: budget allocated,<br/>config + behaviors pinned
    Analyzing --> Planning: ResolvedBehaviorSet<br/>composed (may be empty)
    Planning --> Executing: plan validated<br/>+ versions pinned
    Planning --> Failed: unplannable /<br/>no capability
    Planning --> Denied: authorization<br/>or policy denial
    Executing --> Executing: step completes
    Executing --> Suspended: awaits human,<br/>timer, or signal
    Suspended --> Executing: resumed<br/>(context re-validated)
    Executing --> Replanning: step failed,<br/>new information
    Replanning --> Executing: revised plan
    Replanning --> Failed: replan limit reached
    Executing --> Completed: outcome produced
    Executing --> DegradedComplete: outcome produced<br/>with degradation
    Executing --> BudgetExhausted: any budget<br/>dimension hit
    Executing --> Cancelled: caller cancelled
    Executing --> Failed: terminal error

    Completed --> [*]
    DegradedComplete --> [*]
    Failed --> [*]
    Denied --> [*]
    Cancelled --> [*]
    BudgetExhausted --> [*]
```

`Analyzing` is a distinct state because Behavior resolution is bounded and may fail independently of planning ([01 §3.13]). Its normal outcome is an **empty** `ResolvedBehaviorSet`, and the transition to `Planning` is unconditional — a Run never fails because no Behavior matched.

`DegradedComplete` is a distinct terminal state, not a flag on `Completed`. It is a success the caller can act on, and it is separately measurable — which is what makes [ADR-0000 P8]'s "degradation must be visible" enforceable rather than aspirational.

`BudgetExhausted` is likewise distinct from `Failed`: nothing went wrong, a bound was reached ([ADR-0000 P6]). Conflating them makes budget tuning invisible in error dashboards.

#### 3.4.2 Turn

```mermaid
stateDiagram-v2
    [*] --> Open: input received
    Open --> Streaming: first output event
    Streaming --> Streaming: output events
    Open --> Closed: completed without streaming
    Streaming --> Closed: terminal event
    Open --> Abandoned: client gone,<br/>no durable run
    Streaming --> Abandoned: client gone,<br/>no durable run
    Streaming --> Detached: client gone,<br/>durable run continues
    Detached --> Closed: run completes
    Closed --> [*]
    Abandoned --> [*]
```

`Detached` is the state that makes durable execution honest: the client left but the work continues, and the Turn will close without anyone watching. A client reconnecting to a `Detached` Turn resumes its stream ([16 §6]).

#### 3.4.3 WorkflowInstance

```mermaid
stateDiagram-v2
    [*] --> Scheduled: instance created,<br/>version pinned
    Scheduled --> Running: first task leased
    Running --> Running: node completes,<br/>history appended
    Running --> Waiting: timer / signal / human
    Waiting --> Running: condition met
    Running --> Compensating: failure requiring<br/>saga rollback
    Compensating --> Failed: compensation done
    Compensating --> CompensationFailed: compensation<br/>itself failed
    Running --> Completed: terminal node
    Running --> Failed: unrecoverable
    Running --> Terminated: operator or<br/>caller termination
    Running --> TimedOut: instance deadline

    Completed --> [*]
    Failed --> [*]
    CompensationFailed --> [*]
    Terminated --> [*]
    TimedOut --> [*]
```

`CompensationFailed` is separate from `Failed` because it demands human attention: the system is in a state it could not roll back, and no automated path remains ([07 §8]).

#### 3.4.4 AgentActivation

```mermaid
stateDiagram-v2
    [*] --> Activated: budget slice + depth assigned
    Activated --> Reasoning
    Reasoning --> Acting: capability invocation
    Acting --> Reasoning: observation
    Reasoning --> Delegating: creates subordinate
    Delegating --> Reasoning: subordinate terminal
    Reasoning --> HandedOff: control transferred
    Reasoning --> Completed: produced outcome
    Reasoning --> StepLimitReached: step bound hit
    Acting --> Failed: unrecoverable
    Reasoning --> Escalated: guardrail requires human

    Completed --> [*]
    HandedOff --> [*]
    Failed --> [*]
    StepLimitReached --> [*]
    Escalated --> [*]
```

**Every path terminates.** `Reasoning → Acting → Reasoning` is the only cycle, and it is bounded by the step limit that forces `StepLimitReached`. This is the aggregate-level half of the termination guarantee [10 §7] must prove for each topology.

#### 3.4.5 Plugin

```mermaid
stateDiagram-v2
    [*] --> Discovered
    Discovered --> Validating: manifest read
    Validating --> Rejected: invalid manifest /<br/>ABI mismatch /<br/>schema failure
    Validating --> Registered: capabilities admitted
    Registered --> Active: health check passed
    Active --> Degraded: breaker half-open
    Degraded --> Active: recovered
    Degraded --> Quarantined: breaker open —<br/>capabilities withdrawn
    Quarantined --> Active: recovered + probation
    Active --> Draining: unload requested
    Draining --> Unloaded: in-flight complete<br/>or deadline
    Quarantined --> Draining
    Rejected --> [*]
    Unloaded --> [*]
```

`Quarantined` is the state that realizes [01 §5]'s promise: a failing plugin's capabilities **leave the catalogue**, so the planner plans without them, rather than the planner producing plans that fail on invocation. The visible symptom of a broken plugin is a smaller catalogue, not a burst of errors.

---

### 3.5 Domain events

Events are the integration mechanism between contexts ([17]). Each carries the standard envelope: id, type, version, tenant, subject, causation, correlation, timestamp, trace context ([17 §4]).

| Event | Published by | Ordering guarantee | Primary consumers |
|---|---|---|---|
| `conversation.started` | Conversation | Per conversation | Analytics, memory |
| `turn.completed` | Conversation | Per conversation | Memory extraction, cost rollup, analytics |
| `run.started` | Execution | Per run | Observability, quota accounting |
| `run.completed` | Execution | Per run | Turn reconciliation, cost ledger, eval capture |
| `run.degraded` | Execution | Per run | **Alerting** — degradation must be visible ([ADR-0000 P8]) |
| `run.budget_exhausted` | Execution | Per run | Alerting, tenant notification |
| `capability.resolved` · `tool.invoked` · `tool.completed` · `tool.failed` | Execution | Per run | Audit ([23 §8]), cost attribution. **Resolution and invocation are distinct events** ([ADR-0019]) |
| `capability.denied` | Execution | Per run | **Security signal** — a denial pattern is an attack indicator |
| `behavior.activated` | Execution | Per run | Audit, experiment analysis, activation-distribution metrics |
| `behavior.short_circuited` | Execution | Per run | **Design-review signal** — the detector for [ADR-0000 §14.14] |
| `workflow.started` / `.completed` / `.failed` / `.suspended` / `.resumed` | Workflow | Per instance | Run reconciliation, operator dashboards |
| `workflow.compensation_failed` | Workflow | Per instance | **Paging** — human intervention required |
| `agent.delegated` / `.handed_off` | Agent | Per run | Delegation-tree tracing, loop detection |
| `agent.escalated` | Agent | Per run | Human-in-the-loop queue |
| `plugin.registered` / `.quarantined` / `.unloaded` | Capability | Per plugin | **Registry invalidation**, operator alerting |
| `capability.catalogue_changed` | Capability | Per tenant | Planner cache invalidation |
| `document.ingested` / `.reindexed` / `.deleted` | Knowledge | Per document | Retrieval cache invalidation, tombstoning |
| `memory.created` / `.updated` / `.consolidated` / `.expired` / `.forgotten` | Memory | Per scope | Memory consolidation, downstream indexing |
| `config.stale` / `.hard_expiry` | Control | Per tenant | **Alerting** — names the consumer ([01 §3.12.4]) |

> **The authoritative taxonomy and naming convention is [17 §3.3].** This table is the domain-model view of it; [17] owns the closed entity set, the envelope, and the subject grammar.

**Ordering is guaranteed only within the stated scope.** No consumer may assume global ordering; every consumer is idempotent ([17 §5]).

---

### 3.6 Identity strategy

| Property | Decision | Rationale |
|---|---|---|
| **Format** | `<prefix>_<ULID>` — e.g. `run_01J8ZQ...` | The prefix makes an ID self-describing in logs, traces, and errors — worth 4 bytes many times over during an incident |
| **Generator** | ULID | Lexicographically sortable by creation time (good B-tree locality, unlike UUIDv4), 128-bit, no coordination, monotonic within a millisecond |
| **Tenant embedding** | **No.** TenantId is a separate field | Embedding tenant in an ID leaks it into every log and URL, and makes tenant migration require re-identification. Isolation is enforced by RLS and `ExecutionContext`, not by ID structure ([ADR-0000 P14]) |
| **External exposure** | IDs are exposed to consumers and are stable forever | They appear in consumer databases; treating them as internal would be a lie |
| **Capability IDs** | Semantic: `cap_<plugin>.<name>@<semver>` | Must be human-readable in descriptors, manifests, and audit. **This is not a P17 violation** — the *registry* uses these IDs; the *planner* never types one (§3.7) |
| **Definition IDs** | Semantic + version: `wfd_<name>@<version>` | Definitions are authored artifacts referenced by name across deployments |
| **Uniqueness** | Globally unique, not per-tenant | A leaked ID reveals existence, never content. Per-tenant sequences would leak volume |

---

### 3.7 The name boundary — reconciling identity with P17

There is an apparent contradiction worth resolving explicitly, because it will otherwise be raised in every review: capabilities have *names*, yet [ADR-0000 P17] forbids referencing capabilities *by name*.

Both are true, and the boundary is precise:

| Layer | May use a capability name? | Why |
|---|---|---|
| Plugin manifest and descriptor | **Yes** | A capability must identify itself |
| Capability Registry internals | **Yes** | Storage, indexing, and conflict resolution operate on identity |
| Audit, traces, logs, cost records | **Yes, and MUST** | Reconstructability requires knowing exactly what ran ([ADR-0000 §9.2 rule 4]) |
| A `CapabilityBinding` after resolution | **Yes** | A Binding *is* a resolved name, pinned |
| **Planner, orchestrator, agent runtime, any core component** | **No, ever** | These must work for a domain nobody has heard of |
| A `Requirement` | **No** | A Requirement that can match only one capability is a name in disguise |

**The rule:** a name may be *produced* by resolution and *recorded* afterward. A name may never be *authored* into core logic or into a Requirement. Resolution is the one-way door — names exist on the far side of it.

The mechanical test in [24]: no string literal matching a capability-name pattern may appear in any core package. Descriptors, audit records, and bindings hold names as *data*, not as *code*.

---

### 3.8 Tenancy in the model

| Rule | Consequence |
|---|---|
| Every tenant-scoped aggregate carries a non-nullable `TenantId` | Enforced by schema constraint and RLS ([19 §4]) — **including in single-tenant deployments**, where the constraint is identical and the value constant ([ADR-0000 P21]) |
| `TenantId` is set at creation from `ExecutionContext` and is **immutable** | There is no "move to another tenant" operation. Migration is export-and-recreate |
| No aggregate references another across tenants | Enforced by a foreign-key + RLS combination; violation is a leakage bug, not a data error |
| Global aggregates (Capability, Plugin) carry **no** TenantId | Their tenant-visibility is computed at resolution (§3.3.1) |
| `MemoryScope` narrows *within* a tenant, never across | Scope is a sub-tenant concept and cannot widen after creation |

---

### 3.9 The plugin/domain seam

This is the mechanism that makes [ADR-0000 P1] operational at the data level: how the runtime refers to business entities it must never understand.

#### 3.9.1 `ExternalRef`

```mermaid
flowchart LR
    subgraph runtime["Runtime — cannot interpret"]
        SR["<b>ExternalRef</b><br/><br/>type: opaque namespace string<br/>id: opaque string<br/>display: optional, for humans<br/>digest: content hash, for change detection"]
        USE["Runtime may:<br/>store · pass · route · count<br/>audit · detect change · cite"]
        NOT["Runtime may NOT:<br/>parse · branch on · validate<br/>enrich · join · index by meaning"]
    end

    subgraph plugin["Plugin — sole interpreter"]
        RES["Resolves ExternalRef to<br/>a domain entity"]
        SOR[("System of record")]
    end

    SR --> USE
    SR --> NOT
    SR -->|"passed back on invocation"| RES
    RES --> SOR

    style NOT fill:#fce8e6,stroke:#c5221f
    style runtime stroke-width:2px
```

| Field | Meaning | Runtime's permitted use |
|---|---|---|
| `type` | A namespace string owned by the plugin | Grouping, metrics label (bounded cardinality), routing to the owning plugin |
| `id` | Opaque identifier | Equality, storage, pass-through |
| `display` | Optional human-readable label | Rendering in a citation or a confirmation prompt — **never** parsed |
| `digest` | Content hash supplied by the plugin | Change detection for cache and memory invalidation, without knowing what changed |

**The critical constraint:** `type` is a *namespace*, not a *type system*. The runtime never has a switch over `type` values in core logic. It uses `type` only to route back to the plugin that owns it. A core `switch ref.Type { case "customer": ... }` is a P1 violation and a CI failure ([ADR-0000 §4.1]).

#### 3.9.2 Why `digest` exists

Without it, the runtime cannot know that a remembered or cited business entity has changed, and would either serve stale citations forever or re-fetch everything constantly. With it, cache and memory invalidation work correctly **without the runtime understanding a single field of the entity** — which is a small design detail carrying a disproportionate amount of the domain-agnosticism claim.

#### 3.9.3 What crosses the seam

| Direction | Carries | Never carries |
|---|---|---|
| Runtime → Plugin | Narrowed `ExecutionContext`, capability arguments, `ExternalRef`s | Raw claims token, full claim set, other tenants' data, other plugins' state |
| Plugin → Runtime | Structured results conforming to the declared schema, `ExternalRef`s, provenance, cost hints | Business logic, executable content, unbounded payloads ([05 §10]) |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every tenant-scoped aggregate **MUST** carry a non-null `TenantId`, immutable after creation | Schema constraint; no setter | Migration lint; leakage suite ([24 §8]) |
| I2 | No core type **MAY** name a business domain concept | [ADR-0000 §4.1] banned-noun list | CI gate |
| I3 | No core logic **MAY** branch on `ExternalRef.type` | Review + lint on switch statements over the field | Static analysis rule ([24 §8]) |
| I4 | Aggregate boundaries **MUST NOT** be crossed transactionally; only identity references cross | Repository interfaces expose one aggregate each | Repository contract tests |
| I5 | A `Run` **MUST** have a `Budget` before entering `Planning`, and consumed **MUST NEVER** exceed allocated | Constructor requires it; ledger checked before each spend | Property test over the ledger |
| I6 | A `WorkflowInstance` **MUST** complete on the `DefinitionVersion` it started with | Version pinned in history event 0 | Replay test across a definition change |
| I7 | `WorkflowInstance` history **MUST** be append-only with contiguous sequence numbers | Insert-only; sequence allocated by the transactional per-instance allocator (physical realization in [A5 §4.3.1], [ADR-0041]) with a partition-local unique index backstop | Integration test with concurrent appends; uniqueness property test |
| I8 | Replaying history **MUST** reproduce current state exactly | Deterministic reducer; no ambient non-determinism | Replay-equivalence test on every instance in CI fixtures |
| I9 | A terminal aggregate **MUST NOT** accept further state transitions | State machine guards | Table-driven transition tests |
| I10 | `MemoryScope` **MUST NEVER** widen after creation | No widening operation exists on the type | Property test |
| I11 | A `Capability` descriptor **MUST NOT** contain a tenant-specific value | Descriptor schema validation at registration | Manifest validator; registration test |
| I12 | Every terminal `Run` **MUST** record a complete `VersionSet` | Required field on the terminal transition | Contract test; telemetry completeness check ([23]) |
| I13 | A `destructive` `CapabilityInvocation` **MUST** carry a confirmation record | Invocation constructor requires it for that class | Contract test per side-effect class |
| I14 | An `AgentActivation`'s budget slice **MUST NOT** exceed its parent's remaining | Derivation narrows only ([ADR-0000 P18]) | Property test over the activation tree |
| I15 | Every `AgentActivation` path **MUST** terminate | Step limit forces `StepLimitReached` | Model-check the state machine; [10 §7] proves per topology |
| I16 | A `Requirement` **MUST NOT** be satisfiable by exactly one capability by construction | Requirement type has no identity field | Review; P17 test part 1 ([24]) |
| I17 | `ResolvedConfiguration` **MUST NOT** be persisted as an aggregate | No repository exists for it | Schema review ([01 I17]) |
| I18 | A Behavior *definition* **MUST NOT** be modelled as an aggregate; a Behavior *activation* **MUST** be | No definition repository; A4a exists | Schema review |
| I19 | Every terminal `Run` **MUST** record its activated Behavior set, including the empty set explicitly | Required field on the terminal transition | Telemetry completeness check ([23]) |
| I20 | A `BehaviorActivation` **MUST NOT** record an Influence that widened any grant, scope, or budget | Composition narrows only ([01 I25]) | Property test over composition |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Aggregate invariant violated on write | Constructor or transition guard | **Reject the write**, fail the operation. Never persist an invalid aggregate | One operation | `domain.invariant_violated` — always a bug, always alerts |
| Concurrent modification of one aggregate | Optimistic concurrency (version column) | Retry with fresh state; fail after bounded attempts | One operation | Contention rate per aggregate type |
| Cross-aggregate reference dangles (target deleted) | Read-time resolution failure | Treat as absent; degrade. **Never cascade-delete across aggregates** | Quality of one read | Dangling-reference rate |
| Event lost or delayed | Consumer lag, reconciliation sweep | Aggregates reconcile from events on a periodic sweep; the system is eventually consistent by design | Delayed reconciliation | Consumer lag; sweep-correction count |
| Duplicate event delivered | At-least-once by design | Idempotent handlers; no aggregate transitions twice for one causation ID | None | Duplicate rate (informational) |
| History corruption or sequence gap | Replay-equivalence check | **Halt the instance**, mark it for inspection. Never guess | One instance | `workflow.history_corrupt` — pages |
| Terminal state reached with missing `VersionSet` | Transition guard | Reject the transition; the Run cannot terminate incompletely | One run | `run.versionset_incomplete` — always a bug |
| `ExternalRef` no longer resolvable at the plugin | Invocation error | Treat as a data-change event; invalidate dependent memory and citations | Quality of dependent answers | Unresolvable-ref rate per plugin |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: seven contexts, twelve aggregates, capability as a first-class generalization

**Gains:** contexts align with [01]'s planes so the model and the architecture do not drift apart; the Capability generalization means nine registration surfaces share one lifecycle, one authorization path, and one version scheme instead of nine; separating Conversation from Execution lets hot and cold data diverge in storage and retention.

**Costs:** more aggregates than a naive model, so more repositories and more reconciliation; the Capability generalization means a Tool carries descriptor fields that only make sense for other kinds.

**Accepted risks:** the Capability abstraction could prove too general — if the nine kinds turn out to share little beyond identity, the generalization is dead weight and each kind will grow its own parallel path anyway. [ADR-0011] revisits if that shows up.

### Rejected: Conversation and Run as one aggregate

**What it offered:** the obvious simplification. One aggregate, no reconciliation between Turn and Run, no eventual consistency between "what was said" and "what it cost."

**Why rejected:** they have opposite access patterns and opposite retention requirements. A Conversation is read constantly and lives for months; a Run is written constantly and lives for seconds. Merging them means every execution write contends with conversational reads, and "delete this conversation" ([11 §11]) entangles with "retain this audit record" ([23 §8]) — two requirements that are frequently in legal tension.

**What would change our mind:** if reconciliation between them proves to be a recurring source of bugs, a single aggregate with a strict internal partition would be worth reconsidering.

### Rejected: modelling Prompt, Policy, Grant, and Budget as aggregates

**What it offered:** a complete, self-contained model. No dependency on a consumer's availability to know a tenant's configuration.

**Why rejected:** it contradicts [ADR-0000 P19] directly. Modelling them as aggregates means owning them — persistence, lifecycle, versioning, an admin API — which makes the runtime the operator of every consumer's admin surface. They are `ResolvedConfiguration` values instead: pinned per Run, referenced by hash or identity, never persisted.

**What would change our mind:** nothing about ownership. If configuration *unavailability* becomes a recurring incident source, a durable last-known-good cache is the answer ([ADR-0000 §14 trigger 12]) — a cache of record, explicitly not a system of record.

### Rejected: modelling Behavior definitions as aggregates

**What it offered:** a complete Behavior lifecycle in the domain — draft, review, publish, deprecate — with the runtime able to validate, version, and diff definitions properly, and an admin API consumers could build against.

**Why rejected:** identical reasoning to prompts and policies. Owning Behavior definitions means owning a versioned authoring surface, a review workflow, and an admin UI for every consumer, which is [ADR-0000 P19] and NG11 violated. The asymmetry we chose instead — definition unmodelled, activation modelled — gives full auditability and reconstructability without a single stored definition.

**What would change our mind:** nothing about ownership. If consumers struggle to author valid definitions, the answer is a published schema, a validator they can run in their own CI, and a reference authoring library — not a runtime-hosted store.

### Rejected: separate aggregates per capability kind

**What it offered:** each of the nine kinds modelled precisely, with no unused fields and no lowest-common-denominator descriptor.

**Why rejected:** the registry would become nine registries, each with its own resolution path, authorization check, version scheme, and lifecycle. The planner would need nine query paths, and adding a tenth kind would touch every one of them. The point of [ADR-0000 P17] is that *discovery is uniform*; nine models make it nine times.

**What would change our mind:** if kind-specific fields come to dominate the descriptor — say, more than half of it being kind-conditional — the generalization is not paying for itself and a tagged union of kind-specific descriptors behind one resolution interface would be the better shape.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New capability kind** | Add to `CapabilityKind`; define its descriptor extension and registration contract | ADR required. The tenth kind must not require changes to resolution, authorization, or versioning — if it does, the generalization has failed |
| **New memory layer** | Add to `MemoryLayer` | **ADR required.** Must have distinct retention, indexing, and consolidation. Must not widen `MemoryScope` semantics |
| **Plugin-defined `ExternalRef` types** | Any namespace string; no registration required | The runtime never validates or interprets it (§3.9.1) |
| **New workflow node type** | Registered as a Capability of kind `workflow_node` | Must be idempotent; replay determinism is non-negotiable ([ADR-0000 P9]) |
| **New domain event** | New type in the envelope with a version | Additive; consumers tolerate unknown types ([17 §9]) |
| **New Run outcome** | Add to the terminal set | Must be genuinely distinct in *caller behaviour*, not merely in reason. Otherwise it is a reason code on an existing outcome |

**Deliberately not extensible:** aggregate boundaries, the identity format, the `ExternalRef` shape, and the tenancy rules. These are load-bearing for isolation and auditability.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Is `Turn` genuinely a separate aggregate from `Conversation`, or a nested entity? Separate adds reconciliation; nested makes long conversations one large aggregate | Wrong choice shows up as either lock contention or reconciliation bugs, both expensive to fix after schema commitment | Platform | [A5], validated by first-consumer load |
| Q2 | Does `CapabilityInvocation` need to be a separate aggregate, or can it live inside `Run`? | Volume-dependent — high invocation rates make in-Run storage a contention problem | Platform | [A5], needs [00 Q5] scale envelope |
| Q3 | Should `Plan` be a first-class aggregate rather than part of `Run`? Plugin-contributed planners might want to persist and reuse plans | Retrofitting plan identity later is a migration | Platform | [08 §2] |
| Q4 | Does `ExternalRef` need a `version` field distinct from `digest`, for plugins whose entities are explicitly versioned? | Without it, optimistic concurrency against a business entity is not expressible through the seam | Platform + first consumer | [05 §2], validated with TNT AI CRM |
| Q5 | Is a single global `Capability` catalogue right when two tenants have the same plugin at different versions? | Affects whether A8 stays global or becomes per-installation | Platform | [05 §3.5] |

Q4 and Q5 should be settled with TNT AI CRM during W2 — both are shaped by real plugin authorship rather than by reasoning.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.9), P6 (Budget), P8 (`DegradedComplete`), P9 (replay), P14 (§3.8), P17 (§3.7), P18/P19 (§3.2.7)
- [ADR-0011] capability registry · [ADR-0012] ExecutionContext · [ADR-0013] authorization · [ADR-0014] configuration
- [01 §3.1] planes ↔ contexts · [01 §3.5] component ownership · [01 §3.12] configuration
- External: *Domain-Driven Design* (Evans) · *Implementing DDD* (Vernon) · ULID specification · event sourcing as practised in Temporal's history model

---

## Definition of done

**Every noun used in documents 03–25 appears in §3.2 or is explicitly declared out of domain**, and two engineers given §3.3 independently produce compatible schemas.

Secondary bar: §3.7's name boundary resolves the identity/P17 tension well enough that no later document needs to re-argue it, and §3.9 specifies the seam precisely enough that a plugin author can pass business entities through the runtime without the runtime gaining any ability to interpret them.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.6 | 2026-07-23 | **Amendment — re-approval required.** Event names aligned to [17 §3.3]'s taxonomy: `workflow.instance_started` → `workflow.started`; `capability.invoked` split into `capability.resolved` and `tool.invoked`; `memory.extracted` → `memory.created` | Pending |
| 1.6 | 2026-07-24 | **[ADR-0041] applied.** I7 enforcement restated: `WorkflowInstance` history uniqueness/contiguity is guaranteed by the transactional per-instance allocator (physical realization in [A5 §4.3.1]) with a partition-local index backstop, not a live global `unique (instance, seq)` constraint (impossible under `occurred_at` range partitioning) | Accepted 2026-07-24 |
| 1.5 | 2026-07-23 | **Amendment — re-approval required.** `MemoryTier` → `MemoryLayer` with six layers per [ADR-0026]: `long-term` splits into episodic/semantic/procedural; `knowledge` removed and owned by [12]. Provenance made mandatory on `MemoryRecord`; scope enforcement clarified as in-query | Pending |
| 1.4 | 2026-07-23 | **Amendment — re-approval required.** `CapabilityInvocation` and `BehaviorActivation` become node types within the Execution Graph rather than independent aggregates ([ADR-0021], [06 §3.7.3]); Run's boundary extended to include the graph | Pending |
| 1.3 | 2026-07-23 | **Amendment — re-approval required.** Separates Capability (what) from Tool (how) per [ADR-0000 P22] / [ADR-0019]. Tool is no longer a *kind* of Capability but an implementation of one. Adds `Tool`, `ToolBinding`, `ToolChain`; A4b aggregate; CapabilityBinding clarified as planning-time | Pending |
| 1.2 | 2026-07-23 | Clarifies `TenantId` semantics at any cardinality per [ADR-0000 P21] | Pending |
| 1.1 | 2026-07-23 | Adds Conversation Behavior Framework vocabulary per [ADR-0000 P20]: `Behavior`, `Trigger`, `BehaviorActivation`, `ResolvedBehaviorSet`, `Influence`; A4a aggregate; the definition/activation asymmetry; `Analyzing` state; two events; I18–I20; a rejected alternative | Pending |
| 1.0 | 2026-07-23 | Initial draft | Pending |
