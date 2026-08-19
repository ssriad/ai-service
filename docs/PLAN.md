# Documentation Plan — AI Runtime Platform

**Status:** Awaiting approval
**Scope of this document:** the plan and the document tree only. No architecture is decided here beyond the open forks listed in §7, which are surfaced early so they can be corrected cheaply.
**Deliverable type:** architecture documentation. No implementation code is produced by any document in this plan. Interface sketches appear only as Go-shaped pseudo-signatures where a prose description would be ambiguous, and are explicitly labelled as non-normative illustrations.

---

## 1. What this documentation set is for

The **AI Runtime Platform** is a domain-agnostic runtime for AI workloads, written in Go, reused by multiple SaaS products. It owns conversation, planning, memory, retrieval, tool calling, workflow, agents, model routing, streaming, and the cross-cutting concerns (security, tenancy, observability). It owns **no** business domain. Every domain concept — orders, patients, accounts, cases, students — enters exclusively through plugins.

> **Naming.** The platform is the *AI Runtime Platform*. The *AI Orchestrator* ([06]) is one subsystem within it, alongside the workflow engine, capability registry, agent framework, memory subsystem, AI gateway, plugin host, and event bus. Documents MUST NOT use "orchestrator" to mean the whole system. See [ADR-0000 §0.1].

Two concepts are load-bearing across every document and are established in [ADR-0000] rather than in any single one:

- **The Capability Registry** ([ADR-0000 P17, §7.1.1]) — everything a plugin contributes is a Capability with a machine-readable descriptor. The runtime resolves capabilities by *requirement*, never by *identity*. The planner discovers what exists at plan time; it has no compiled-in knowledge of any tool, agent, or knowledge source. This is the mechanism that makes domain-agnosticism structural rather than aspirational.
- **`ExecutionContext`** ([ADR-0000 P18]) — a mandatory, explicit value threaded through every runtime operation, carrying identity, tenancy, correlation, budgets, facilities, memory, and the tenant-scoped capability resolver. Constructed once at the boundary, derived (never mutated, never widened) as scope narrows. **Every document specifying a runtime operation must state its `ExecutionContext` obligations.**
- **The Conversation Behavior Framework** ([ADR-0000 P20], [01 §3.13], doc 27) — declarative, tenant-owned Behaviors that bias LLM-first planning. **Not an intent system**: zero matches is the normal, fully-functional case. A Behavior may constrain what the model is given and what it may do; it may never decide what the answer is. Any document specifying planning or execution must remain correct with an empty Behavior set.
- **Architecture Complete ≠ Implementation Complete** ([ADR-0000 P23], [ADR-0035]) — every port, contract, schema, and extension point ships in P1; implementations arrive incrementally behind them. **Every document with deferred implementation carries an `Implementation scope (P1)` note.** A phase may leave an implementation behind an interface; it may never leave the interface unspecified.
- **API surface classification** ([ADR-0017], [04 §3.7]) — every gRPC contract is **public** (stable, SDK-generated, tier T1/T0) or **internal** (no promise, never in an SDK, tier T2), carried in its proto package path. Internal components are never exposed directly; the internal surface is empty at P1, and its first entry is evidence of an extraction. **Any document introducing a contract must classify it**; unclassified defaults to internal.
- **`ConfigurationProvider`** ([ADR-0000 P19], [01 §3.12]) — the runtime owns **no** tenant configuration and **no** secrets. Providers, models, credentials, prompts, policies, capability grants, budgets, and pipeline composition are all supplied by the consuming application over gRPC and held in a bounded cache under a defined staleness contract. **The runtime connects to no consumer-owned datastore.** Any document that introduces a per-tenant setting must source it from this port — never from a table, a file, or an environment variable.

The documentation set has three jobs, in priority order:

1. **Be implementable.** An engineer who has not been in the design conversations must be able to build a component from its document without inventing semantics. Every document states its contracts, invariants, failure modes, and boundaries precisely enough that two engineers reading it independently would build compatible things.
2. **Be defensible.** Every non-obvious decision carries an explicit tradeoff analysis and a rejected-alternatives section. Where a decision is significant, reversible-at-cost, or likely to be re-litigated, it becomes an ADR.
3. **Be durable.** The documents outlive the first implementation. They describe contracts and rationale, not current code. When code and document disagree, that is a defect in one of them, and the document says which.

### 1.1 Explicit non-goals of the documentation set

- Not a tutorial, not a getting-started guide (that is a later, separate product artifact).
- Not an API reference generated from source (that is generated from `.proto` and Go doc comments).
- Not a sprint plan, roadmap, or estimate.
- Not a record of what the code currently does. It records what the code must do.

---

## 2. Document tree

```
docs/
├── README.md                          # Index, status board, reading paths
├── PLAN.md                            # This document
├── TEMPLATE.md                        # Mandatory structure for every numbered document
│
├── 00-vision.md                       # Problem, positioning, principles, non-goals
├── 01-architecture.md                 # System architecture, planes, C4 L1–L2, request lifecycle
├── 02-domain-model.md                 # Ubiquitous language, aggregates, bounded contexts, invariants
├── 03-hexagonal-architecture.md       # Ports/adapters, layering rules, repo layout, DI, dependency policy
├── 04-service-boundaries.md           # Deployment units, split criteria, extraction seams, ownership
├── 05-plugin-system.md                # Plugin contract, lifecycle, isolation, registration, versioning
├── 06-ai-orchestrator.md              # Pipeline model, stage contracts, middleware, extension points
├── 07-workflow-engine.md              # Durable execution, state machine, node model, retries, compensation
├── 08-planner.md                      # Intent → plan, plan IR, replanning, plan validation, budgets
├── 09-tool-system.md                  # Tool contract, schema, routing, arg validation, permissions, results
├── 10-agent-framework.md              # Agent runtime, supervisor, delegation, handoff, registry, agent memory
├── 11-memory.md                       # Six memory layers, extraction pipeline, hybrid retrieval, erasure
├── 12-rag.md                          # Knowledge Platform — sources, ingestion, generations, hybrid retrieval, citation
├── 13-vector-layer.md                 # VectorStore port, adapter matrix, index/namespace/filter semantics
├── 14-ai-gateway.md                   # Model routing, fallback, budgets, rate limits, caching, normalization
├── 15-provider-adapters.md            # Per-provider adapter specs, capability matrix, error taxonomy mapping
├── 16-streaming.md                    # Event stream model, backpressure, resumability, transport mapping
├── 17-event-bus.md                    # Broker choice, topics, delivery semantics, outbox, idempotency, DLQ
├── 18-security.md                     # AuthN/Z, injection defense, secrets, PII, tool RBAC, sandboxing
├── 19-multi-tenancy.md                # Isolation model, tenant context propagation, quotas, noisy neighbours
├── 20-grpc-contracts.md               # Service surface, streaming APIs, errors, deadlines, metadata, auth
├── 21-protobuf-standards.md           # Proto style, versioning, compatibility rules, codegen, lint/breaking CI
├── 22-deployment.md                   # Docker, K8s topology, scaling, config, migrations, rollout, DR
├── 23-observability.md                # Tracing, metrics, logs, audit, prompt logging, cost & latency tracking
├── 24-testing-strategy.md             # Test pyramid, contract tests, provider fakes, eval harness, load tests
├── 25-coding-standards.md             # Go conventions, error handling, context, concurrency, lint gates
├── 27-behavior-framework.md           # Conversation Behavior Framework — triggers, influences, composition, rollout
│
├── 26-adrs/
│   ├── README.md                      # ADR process, index, status lifecycle
│   ├── ADR-TEMPLATE.md
│   └── ADR-0001..NNNN-*.md            # One decision per file (backlog in §7)
│
├── appendices/                        # Proposed — see §6
│   ├── A1-glossary.md
│   ├── A2-versioning-and-compatibility.md
│   ├── A3-resilience-and-failure-modes.md
│   ├── A4-performance-and-cost-budgets.md
│   └── A5-data-model-and-migrations.md
│
└── diagrams/
    ├── src/                           # Mermaid / D2 / PlantUML sources (text, diffable)
    └── README.md                      # Diagram conventions, C4 level definitions
```

**Numbering is stable and permanent.** Numbers are never reused or renumbered. A retired document is marked `Superseded by NN` and kept in place. Cross-references use `[NN §x.y]` form so they survive title changes.

---

## 3. Standard document structure

Every numbered document follows `TEMPLATE.md`. Mandatory sections:

| Section | Purpose |
|---|---|
| Front matter | Status, version, owner, depends-on, superseded-by, last reviewed |
| 1. Purpose & scope | What this document decides. What it explicitly does not decide, with a pointer to where that lives |
| 2. Context & constraints | Forces acting on the design: requirements, prior decisions, physical limits |
| 3. Design | The substance. Concepts, contracts, data shapes, state machines, sequences |
| 4. Contracts & invariants | The normative core: what must always hold. Written so it can be turned into tests |
| 5. Failure modes | What breaks, how it is detected, how it degrades, what the operator sees |
| 6. Tradeoffs & rejected alternatives | Minimum two rejected alternatives with the reason each was rejected |
| 7. Extension points | How a plugin or future adapter hooks in without modifying the core |
| 8. Open questions | Explicitly deferred items, each with an owner and a target document or ADR |
| 9. References | Links to ADRs, other documents, external prior art |

### 3.1 Writing rules

- **Normative language is RFC 2119** (`MUST`, `SHOULD`, `MAY`), used deliberately. Anything not marked is descriptive, not binding.
- **Every interface is described as a port with a stated purpose, the invariants it guarantees, the errors it may return, and its concurrency and cancellation semantics.** A port description that omits error and cancellation semantics is incomplete.
- **Diagrams are text sources** (Mermaid preferred) committed under `diagrams/src/`. No binary images, no external diagram tools.
- **No vendor name appears in a core contract.** If a port mentions Pinecone, OpenAI, or NATS, that is a design defect and the document must be rejected in review.
- **Tradeoffs are quantified where possible.** "Slower" is not a tradeoff; "adds one network hop, ~1–3ms p50, in exchange for crash isolation" is.
- **Each document names its own falsifiable acceptance criteria** (§5 of this plan defines the general bar; each document restates the specific one).
- **No capability is ever named in core logic.** A document that has the planner, orchestrator, or any core component reference a specific tool, agent, or knowledge source by name is rejected ([ADR-0000 P17]).
- **Every runtime operation shows its `ExecutionContext` obligations** — what it reads, what it derives and how scope narrows, what it propagates across boundaries. An operation specified without them is incomplete ([ADR-0000 P18]).

---

## 4. Sequencing

Documents are produced in waves. **A wave does not begin until every document in the previous wave is approved**, because later documents consume vocabulary and contracts defined earlier. Within a wave, documents are produced one at a time, each awaiting approval, per your instruction.

| Wave | Documents | Why this wave, and what it unblocks |
|---|---|---|
| **W0 — Foundation** | **26 (✅ done: process + template + ADR-0000)**, 00, 01 | Establishes the constitution, purpose, and the plane model. ADR-0000 was pulled to the front at the product owner's direction and now governs everything downstream. |
| **W1 — Model** | 02, 03, 04 | Fixes the ubiquitous language, the layering law, and the deployment-unit boundaries. Every later document is expressed in these terms. |
| **W2 — Extensibility spine** | 05, 09 | The plugin and tool contracts are the platform's reason to exist. They are deliberately placed *before* the execution engine so the engine is designed against them rather than the reverse. |
| **W3 — Execution core** | 06, 07, 08, **27**, 10 | Orchestrator, workflow engine, planner, behavior framework, agents. The largest and most interdependent wave; 06 defines the stage contract that 07/08/10 plug into. **27 follows 08** — the planner must be specified as complete and correct *without* Behaviors before the layer that biases it is designed, or P20's "baseline is a working system" rule becomes unverifiable. |
| **W4 — Knowledge & model plane** | 11, 12, 13, 14, 15 | Memory, RAG, vector abstraction, gateway, provider adapters. Depends on the tool/plugin contracts and the orchestrator stage model. |
| **W5 — Runtime cross-cutting** *(re-scoped 2026-07-23)* | **16, 17, 23, 18** | Streaming, event bus, observability, security. Re-scoped by the product owner: W0–W4 now cover enough components that observability and security can state concrete obligations against real designs, which was the original reason for placing them late. **Every W5 document must remain provider-agnostic and domain-agnostic.** |
| **Architecture review** | — | **Product-owner review of the whole architecture after W5**, before implementation planning begins. |
| **W6a — Pre-implementation (mandatory)** | **A5, A6, A7, A8, 25, 20, 21** | **Blocking deliverables before any code** ([ARCHITECTURE-REVIEW §9]): A5 physical data model · A6 capability descriptor schema · A7 platform error taxonomy · A8 local development guide · 25 implementation conventions · 20/21 proto and API standards. |
| **Capability descriptor spike** | — | **1–2 weeks, two unrelated domains, before any planner code** ([ARCHITECTURE-REVIEW R2]). Validates A6. If it fails, the descriptor model is redesigned — not the planner. |
| **W6b — Remaining** | 19, 22, 24 | Multi-tenancy, deployment, testing strategy. |


**ADRs are written continuously, not in a wave.** Any wave may produce ADRs; the document that triggers a decision links to it.

**Retro-edit rule:** if a later wave invalidates an earlier document, the earlier document is amended and its version bumped in the same change, and the amendment is called out for re-approval. Documents are never left knowingly stale.

### 4.1 Dependency graph

```mermaid
graph TD
  00[00 Vision] --> 01[01 Architecture]
  01 --> 02[02 Domain Model]
  01 --> 03[03 Hexagonal]
  02 --> 04[04 Service Boundaries]
  03 --> 04
  03 --> 05[05 Plugin System]
  02 --> 05
  05 --> 09[09 Tool System]
  05 --> 06[06 Orchestrator]
  09 --> 06
  06 --> 07[07 Workflow]
  06 --> 08[08 Planner]
  07 --> 10[10 Agents]
  08 --> 10
  06 --> 11[11 Memory]
  06 --> 12[12 RAG]
  12 --> 13[13 Vector Layer]
  06 --> 14[14 AI Gateway]
  14 --> 15[15 Providers]
  06 --> 16[16 Streaming]
  04 --> 17[17 Event Bus]
  04 --> 20[20 gRPC]
  20 --> 21[21 Protobuf]
  16 --> 20
  05 --> 18[18 Security]
  02 --> 19[19 Multi-tenancy]
  18 --> 19
  01 --> 23[23 Observability]
  04 --> 22[22 Deployment]
  03 --> 24[24 Testing]
  03 --> 25[25 Standards]
```

---

## 5. Per-document specification

Each entry below is the contract for producing that document: what it must answer, its outline, its required artifacts, and its definition of done. This is the brief an author works from.

---

### 00 — Vision
**Purpose:** The *explanatory* counterpart to [ADR-0000]: why this platform exists, for whom, measured how, and how it relates to prior art.
**Depends on:** ADR-0000 (which governs on any conflict)
**Boundary with ADR-0000:** ADR-0000 is normative, terse, and adjudicative — it states the law. 00-vision is explanatory and persuasive — it states the case. 00 MUST NOT restate ADR-0000's principles, non-goals, or guarantees; it references them and adds what ADR-0000 deliberately omits: consumer analysis, jobs-to-be-done, success criteria and their measurement, prior-art positioning, and adoption strategy.
**Must answer:** What problem does a shared runtime solve that per-product AI code does not, quantified? Who are the consumers (product teams, plugin authors, operators, security reviewers) and what is each one's job-to-be-done? What are the success criteria and how is each measured? Which prior-art systems are we borrowing from, in which specific respect, and where do we diverge? What is the adoption path for the first three products, and what does the platform owe each of them?
**Outline:** 1 Problem statement, with the cost of the status quo · 2 Consumers and jobs-to-be-done · 3 The thesis and its falsification test (elaborating ADR-0000 §3.2) · 4 Prior art: what we take and reject, per system, with the reasoning · 5 Success criteria, metrics, and target dates · 6 Adoption strategy and the platform's obligations to early consumers · 7 Constraints, and which are negotiable · 8 Risks to the vision
**Artifacts:** Consumer/job matrix. Prior-art comparison table. Success-criteria table with metric, baseline, and target.
**DoD:** A product team can decide whether to adopt the platform from this document alone. It contains no normative rule that is not already in ADR-0000.

---

### 01 — Architecture
**Purpose:** The system-level view: planes, components, the lifecycle of a request, and the physical realities that shape everything else.
**Depends on:** 00
**Must answer:** What are the architectural planes (control, data, model, plugin, observability) and what belongs in each? What are the top-level components and their responsibilities in one sentence each — including the **Capability Registry** as a named runtime component, peer to the orchestrator and workflow engine rather than subordinate to either? What is the end-to-end lifecycle of a conversation turn, including the streaming path and the durable path? Where does state live and what is the consistency model of each store? What is synchronous and what is asynchronous, and why? What are the trust boundaries?
**Outline:** 1 Plane model · 2 C4 Level 1 (system context) · 3 C4 Level 2 (containers) · 4 Component catalogue with one-line responsibilities and owning plane · 5 Request lifecycle: synchronous streaming turn · 6 Request lifecycle: durable/long-running workflow turn · 7 State topology: what lives in Postgres / Redis / object store / vector store / broker, and the consistency and durability guarantee of each · 8 Trust boundaries and where authorization is enforced · 9 Cross-cutting concern injection strategy: how tracing, tenancy, budgets, and authorization traverse every hop via `ExecutionContext` ([ADR-0000 P18]) · 10 Tradeoffs
**Artifacts:** C4 L1 and L2 diagrams. Two end-to-end sequence diagrams (streaming turn; durable workflow turn). State-topology table. Trust-boundary diagram.
**DoD:** Every component named in this document is assigned to exactly one owning document in the tree. No component is orphaned; no component appears in two documents as owner.

---

### 02 — Domain Model
**Purpose:** The ubiquitous language and the aggregates of the *platform's own* domain — orchestration, not business.
**Depends on:** 01
**Must answer:** What are the platform's bounded contexts? What are the aggregates, their roots, identities, and invariants? What is the exact meaning of contested terms (Agent vs Workflow vs Plan vs Run vs Turn vs Session vs Conversation vs Task vs Step vs Tool Call vs **Capability**)? What precisely is a Capability as a domain concept, and how does it relate to the nine registration surfaces? What is the lifecycle state machine of each aggregate? Which entities are tenant-scoped and which are global? Which events does each context publish?
**Outline:** 1 Bounded-context map with relationship types (customer/supplier, conformist, ACL) · 2 Ubiquitous language: term, definition, and explicit anti-definition (what it is *not*) — including **Capability** as a first-class domain concept, the generalization over all nine registration surfaces · 3 Aggregate catalogue: root, identity scheme, invariants, transactional boundary · 4 Lifecycle state machines · 5 Domain events per context, with payload semantics and ordering guarantees · 6 Identity and ID strategy (format, sortability, tenant embedding, external exposure) · 7 The plugin/domain seam: how a plugin's business entities are referenced without the platform knowing them (opaque handles, typed references) · 8 Tradeoffs
**Artifacts:** Context map. Aggregate table. State-machine diagrams per aggregate. Term/anti-term glossary (seeds A1).
**DoD:** Every noun used in documents 03–25 appears here or is explicitly declared out of the domain. Two engineers given the aggregate table produce compatible schemas.

---

### 03 — Hexagonal Architecture
**Purpose:** The layering law and its mechanical enforcement.
**Depends on:** 01, 02
**Must answer:** What are the layers, and what is the exact dependency rule between them? What is a port, what is an adapter, and where does each live in the repository? How is dependency injection performed without a DI framework? How are cross-cutting concerns applied without polluting the domain? How is the layering rule enforced automatically rather than by review discipline? How do generated types (proto) stay out of the domain?
**Outline:** 1 Layer definitions (domain, application/use-case, ports, adapters, composition root) · 2 The dependency rule, stated as an enforceable predicate · 3 Repository/package layout with the rationale for each directory · 3a **`ExecutionContext` in the layer model**: which layer owns it, where it is constructed, how it is passed (explicit parameter, never a context value, never a struct field on a long-lived service), and why it does not violate the dependency rule · 4 Port catalogue index: every port in the system, its owning document, and its layer · 5 Adapter conventions: naming, construction, configuration, lifecycle (start/stop/health) · 6 Dependency injection: explicit constructor wiring at the composition root; why no reflection-based container · 7 Cross-cutting via decorators/middleware rather than inheritance or globals · 8 Anti-corruption layers at the plugin and provider seams · 9 Mechanical enforcement: import-boundary linting, package-visibility discipline, CI gates · 10 Tradeoffs (verbosity of explicit wiring vs magic; interface-per-consumer vs shared interfaces)
**Artifacts:** Layer diagram. Full directory tree with per-directory rules. Port catalogue table. Allowed/forbidden import matrix.
**DoD:** The import matrix is directly translatable into a lint configuration. A new engineer can place any new file correctly using only §3.

---

### 04 — Service Boundaries
**Purpose:** How the system is cut into deployable units, now and later.
**Depends on:** 02, 03
**Must answer:** Is the initial topology a modular monolith or a set of services, and on what evidence? What are the criteria that justify extracting a service (independent scaling profile, isolation requirement, failure-domain separation, team ownership)? What are the pre-cut seams, and what makes them cuttable? Which components have fundamentally different scaling profiles (LLM-bound, CPU-bound embedding, IO-bound retrieval, long-lived workflow state)? What communicates over gRPC vs in-process vs the event bus, and by what rule? Where do transactions end and eventual consistency begin?
**Outline:** 1 Topology decision and evidence · 2 Extraction criteria (a checklist, not a feeling) · 3 Candidate service map with scaling profile, state, and failure domain per unit · 4 The seams: module boundaries designed for later extraction and what keeps them honest · 5 Communication rules: in-process call vs gRPC vs event · 6 Transactional boundaries and the consistency model across them · 7 Ownership and change-management model · 8 Tradeoffs (operational cost of N services vs blast radius; latency of hops vs isolation)
**Artifacts:** Service map with scaling/state/failure-domain columns. Communication decision tree. Seam inventory.
**DoD:** For any proposed new component, §2 yields a defensible in-process-or-service answer without further debate.

---

### 05 — Plugin System
**Purpose:** The extension contract that makes the platform domain-agnostic. The single most important document in the set.
**Depends on:** 02, 03
**Must answer:** What exactly can a plugin register (tools, knowledge sources, prompts, agents, event handlers, memory providers, policies, workflow nodes, validators) and what is the contract for each? **What is the Capability descriptor schema, and is it rich enough that a planner can select correctly from it without ever knowing a capability's name?** How does the Capability Registry index, scope, resolve, and govern capabilities? What is the plugin lifecycle (discover → load → validate → register → activate → drain → unload)? What does "hot-pluggable" guarantee precisely, and what does it not (in-flight runs, schema migration, capability removal)? What is the isolation model and its failure semantics? How is a plugin versioned, and what is the compatibility contract with the host? How does a plugin declare capabilities, permissions, and resource limits? How does a plugin fail without taking the platform with it? What can a plugin *not* do?
**Outline:** 1 Plugin model and philosophy · 2 The nine registration surfaces, each with its contract, schema, and identity/namespacing rules · **3 The Capability Registry** — 3.1 the unified Capability descriptor (kind, identity, semantic description, I/O schema, side-effect class, cost/latency hints, required permissions, dependencies, version); 3.2 semantic indexing for discovery at catalogue scale; 3.3 tenant- and principal-scoped resolution, enforced inside the registry rather than filtered afterward; 3.4 the resolution algorithm: requirements in, ranked candidates out, versions pinned; 3.5 conflict resolution, precedence, shadowing — deterministic, never load-order-dependent; 3.6 lifecycle coupling: how capabilities appear and vanish without disturbing in-flight executions; 3.7 authorization-before-selection and why it eliminates a class of injection escalation · 4 Manifest: identity, version, declared capabilities, permissions, resource limits, dependencies · 5 Lifecycle state machine, including drain semantics for in-flight executions · 6 Isolation and transport (see ADR-0002): process model, communication, serialization boundary · 7 `ExecutionContext` at the plugin boundary: what is serialized, what is withheld, how it is re-validated, how privilege narrows on the way in · 8 Versioning and compatibility: Plugin ABI (V2), tool contracts (V6), agent definitions (V5), deprecation windows · 9 Failure containment: crash, hang, resource exhaustion, misbehaviour; circuit breaking per plugin · 10 Resource governance: CPU/memory/time/concurrency budgets · 11 Security posture (forward reference to 18) · 12 Testing and certification requirements for a plugin to be admitted · 13 Reference plugin walkthrough — Commerce, as a *worked example only*, demonstrating that no commerce concept leaks into the core · 14 Tradeoffs
**Artifacts:** Registration-surface table. **Capability descriptor schema.** **Registry resolution sequence diagram.** Lifecycle state machine. Manifest schema. Isolation comparison table (in-process / subprocess-gRPC / WASM) with latency, blast radius, hot-reload, language support, and ops cost columns. Sequence diagram of a plugin tool invocation including failure paths.
**DoD:** A third party can author a conforming plugin from this document alone, and the platform can reject a non-conforming one automatically. §13 contains zero commerce logic in any core interface. **§3's descriptor schema is provably sufficient for [08]'s planner to select correctly across two unrelated domains without a single name literal** — if it is not, the descriptor model is wrong and this document is not done.

---

### 06 — AI Orchestrator
**Purpose:** The pipeline: how a turn is executed, and how the pipeline itself is extended.
**Depends on:** 05, 09
**Must answer:** What is the stage contract (input, output, error, cancellation, side-effect policy)? How is the pipeline composed, and can a plugin insert, replace, or reorder a stage? What is the shared execution context, who may write to it, and how are conflicting writes resolved? What is the difference between a *pipeline* and a *workflow*, and when does the orchestrator delegate to the workflow engine? How are stages made observable, budgeted, and cancellable uniformly? What happens when a stage fails — abort, skip, degrade, retry? How is the pipeline configured per tenant/product?
**Outline:** 1 Pipeline model and the stage abstraction, and the orchestrator's place as **one subsystem of the runtime**, not the runtime itself ([ADR-0000 §0.1]) · 2 The reference pipeline, stage by stage: Conversation Analyzer → Planner → Workflow Builder → Tool Router → Plugin Execution → Context Builder → Retrieval → Memory → Prompt Builder → Provider Router → LLM → Validator → Streaming → Response, each with purpose, inputs, outputs, failure policy, and typical latency budget · **3 `ExecutionContext`** — the canonical specification ([ADR-0000 P18], [ADR-0012]): full field set; construction at the boundary from authenticated input; derivation rules as scope narrows into stages, sub-agents, delegated calls, and child workflows (narrowing privilege and budget, never widening); the strict boundary against `context.Context` and why facilities are explicit parameters rather than context values (P12); the typed metadata map and its ownership rules; size limits; serialization across process boundaries · 4 Composition and configuration: named pipelines, per-tenant overrides, stage enable/disable · 5 Middleware model (tracing, timing, cost, tenancy, retry, circuit-breaking) applied uniformly to all stages · 6 Extension points: pre/post hooks, stage replacement, conditional stages, custom stages from plugins · 7 Cancellation, deadlines, and budget propagation (time, tokens, cost, tool calls) · 8 Error taxonomy and per-stage degradation policy · 9 Orchestrator ↔ workflow engine handoff · 10 Tradeoffs (fixed pipeline vs graph; typed stages vs generic context bag)
**Artifacts:** Pipeline diagram with extension points marked. Stage contract table (14 rows). **`ExecutionContext` schema and derivation diagram.** Failure-policy matrix.
**DoD:** A new stage can be added by a plugin author without modifying any core file, and the document proves it by walking through one example. **§3 is complete enough that [07], [10], [11], [12], and [14] can state their `ExecutionContext` obligations by reference rather than by re-specification.**

---

### 07 — Workflow Engine
**Purpose:** Durable, resumable, long-running execution.
**Depends on:** 06
**Must answer:** What durability guarantee is offered, and against which failures? Is the engine built in-house or is Temporal embedded (ADR-0003)? What is the workflow definition model (graph, nodes, edges, conditions, loops, parallelism, subworkflows)? How is state persisted and replayed? What is the determinism requirement, if any? How are retries, timeouts, compensation, and human-in-the-loop suspension handled? How does a workflow definition evolve while instances are running? How are workflow nodes contributed by plugins? What are the scale limits (instances, history size, fan-out)?
**Outline:** 1 Execution guarantees and the failure model they cover · 2 Build-vs-embed decision, with the port that keeps it reversible · 3 Workflow definition model: nodes, edges, conditions, loops, parallel/fan-out-fan-in, subworkflows, timers · 4 Node catalogue: built-in node types and the plugin-contributed node contract · 5 Persistence model: event-sourced history, snapshots, replay, storage growth and retention · 6 Scheduling and execution: workers, task queues, leasing, heartbeats, at-least-once semantics, idempotency requirements on nodes · 7 Retries, backoff, timeouts, and the retry-policy inheritance chain · 8 Compensation and saga semantics · 9 Suspension and resumption: waiting on human input, external events, timers · 10 Versioning: running-instance migration strategy and the deprecation window · 11 Observability of a workflow (history inspection, replay debugging) · 12 Limits and backpressure · 13 Tradeoffs
**Artifacts:** Workflow state machine. Node-type catalogue. History/replay sequence diagram. Versioning strategy table. Build-vs-Temporal comparison with operational-cost, control, and lock-in columns.
**DoD:** Crash-and-resume semantics are specified precisely enough to write a deterministic conformance test suite from §1 and §5.

---

### 08 — Planner
**Purpose:** Turning intent into an executable plan, and keeping the plan honest.
**Depends on:** 06
**Must answer:** What is the plan intermediate representation, and is it LLM-generated, rule-based, or hybrid? How is a generated plan validated before execution (schema, capability existence, permission, budget, cycle detection)? How does replanning work when a step fails or new information arrives? What prevents runaway planning (depth, breadth, cost, time budgets)? How do plans relate to workflows — is a plan compiled into a workflow, or interpreted? How are planning strategies made pluggable, and how is a domain-specific planner contributed?
**Outline:** 1 Planning problem statement and the modes supported (direct, react-style iterative, plan-then-execute, hierarchical decomposition) · 2 Plan IR: structure, typing, serialization, human-readability requirement · 3 Plan generation strategies and their selection criteria · **4 Capability discovery** — how the planner queries the registry by requirement; how a catalogue too large for a prompt is narrowed (semantic retrieval, grouping, progressive disclosure); how candidates are ranked and presented; how the query is scoped by tenant and principal before anything reaches the model · 5 Plan validation pipeline: structural, semantic, capability existence, permission, budget, safety · 6 Version pinning: resolved capability, prompt, and definition versions are recorded in the plan at build time and are immune to mid-run deployment ([ADR-0000 §9.2 rule 7]) · 7 Plan → workflow compilation · 8 Replanning triggers, state carry-over, and loop prevention · 9 Budgets and termination guarantees (this section MUST prove termination) · 10 Pluggable planner contract and per-tenant/per-domain planner selection · 11 Failure modes: unplannable intent, hallucinated capability, empty catalogue, degenerate plans · 12 Evaluation: how planner quality is measured and regression-tested across unrelated domains · 13 Tradeoffs (LLM planning flexibility vs determinism and cost; discovery generality vs selection accuracy)
**Artifacts:** Plan IR schema. Planning-mode comparison table. Capability query/resolution contract. Validation-pipeline diagram. Replanning state machine.
**DoD:** §9 contains a termination argument that survives adversarial reading. §5 is implementable as a validator with an enumerated rejection-reason list. **The document contains no capability name literal anywhere, and passes all three parts of [ADR-0000 P17]'s test** — including part 3: the planner produces correct plans for a domain the platform team has never heard of.

---

### 09 — Tool System
**Purpose:** How capabilities are described, selected, authorized, invoked, and their results consumed.
**Depends on:** 05
**Must answer:** What is the tool definition contract (name, description, parameter schema, result schema, side-effect class, cost hint, idempotency, timeout)? How are tools namespaced across plugins and tenants? How does the router select tools — model-native function calling, retrieval over a large tool catalogue, or rules — and how does it scale past the point where all tools fit in a prompt? How are arguments validated and coerced before execution? How are results normalized, truncated, and made citable? How is authorization enforced per tool per caller? How are destructive tools gated (confirmation, dry-run, approval)? How are parallel and dependent tool calls handled? How are provider-specific function-calling formats normalized?
**Outline:** 1 Tool contract and metadata model, including side-effect classification (read / write / destructive / external-effect) — expressed as a **specialization of the Capability descriptor** ([05 §3.1]), not a parallel mechanism · 2 Naming, namespacing, and tool contract versioning (V6: per-tool SemVer, concurrent majors, range binding) · 3 Registry integration: tools are capabilities; registration, per-tenant catalogues, and enable/disable are the registry's, not the tool system's · 4 Tool selection and routing, including catalogue-scale strategies (semantic retrieval, hierarchical/grouped tools) · 5 Schema model and cross-provider normalization of function-calling formats · 6 Argument validation, coercion, and rejection semantics · 7 Execution: timeouts, retries (constrained by idempotency), concurrency, dependency ordering · 8 Result handling: normalization, size limits, truncation policy, structured vs textual results, provenance · 9 Authorization: role/scope-based access, per-tenant policy, deny-by-default posture (forward ref to 18) · 10 Human-in-the-loop gating for destructive operations · 11 Failure semantics and what the model is told about a failed tool call · 12 Observability and cost attribution per tool call · 13 Tradeoffs
**Artifacts:** Tool definition schema. Side-effect classification table with required gating per class. Routing decision tree. Provider function-calling normalization matrix. Invocation sequence diagram with failure branches.
**DoD:** A tool defined per §1 is invocable identically across all six providers in 15, and the differences are fully enumerated in §5.

---

### 10 — Agent Framework
**Purpose:** Agents as first-class, composable, delegating actors.
**Depends on:** 07, 08
**Must answer:** What is an agent, precisely, and how does it differ from a workflow and from a pipeline? What is the agent definition contract (identity, instructions, tools, knowledge, memory scope, model policy, guardrails, budgets)? How does the supervisor pattern work — routing, delegation, result aggregation? What is the handoff protocol between agents, and what context transfers? How do multiple agents collaborate (sequential, parallel, debate, blackboard) and how is termination guaranteed? What is agent-scoped memory and how is it isolated from other agents and tenants? How does the registry support discovery and dynamic composition? How are agents contributed by plugins?
**Outline:** 1 Agent definition and the agent/workflow/pipeline distinction, stated as a decision rule · 2 Agent specification schema · 3 Execution loop: perceive → plan → act → observe → decide, with step limits and budgets · 4 Agent registry: registration, discovery, capability advertisement, versioning · 5 Single-agent execution · 6 Supervisor/orchestrator agent: routing strategies, delegation, aggregation, failure handling of a subordinate · 7 Multi-agent collaboration topologies and their termination conditions · 8 Handoff protocol: context transfer, trimming, provenance, loop detection · 9 Agent memory scoping and isolation · 10 Guardrails: input/output validation, tool restrictions, escalation to human · 11 Cost, depth, and recursion budgets across an agent tree · 12 Plugin-contributed agents · 13 Observability: agent traces, delegation trees, per-agent cost attribution · 14 Tradeoffs (autonomy vs predictability; emergent collaboration vs auditability)
**Artifacts:** Agent spec schema. Topology diagrams (single, supervisor, peer, hierarchical). Handoff sequence diagram. Termination-guarantee table per topology.
**DoD:** §7 proves termination for every supported topology. §9 states the isolation guarantee in terms testable by a cross-tenant leakage test.

---

### 11 — Memory
**Purpose:** What the system remembers, for how long, at what cost, and under whose control.
**Depends on:** 06
**Must answer:** What are the memory layers (working, conversation, episodic, semantic, procedural, reference — [ADR-0026]) and what is the read/write/eviction policy of each? How is conversation history compacted — windowing, summarization, hierarchical summaries — and what is the fidelity/cost tradeoff? What is the memory port, and how does a plugin supply a memory provider? How is memory retrieved and injected into context without unbounded growth? How is memory scoped (tenant, user, session, agent) and how is that isolation enforced? What are the retention, deletion, and right-to-erasure semantics? How is PII in memory handled? How is memory kept consistent when writes race?
**Outline:** 1 Memory taxonomy: the six layers, each with lifetime, scope, storage, consistency, and cost profile · 2 The memory port and provider contract · 3 Working memory: the turn-scoped scratchpad, size limits, eviction · 4 Conversation memory: storage model, retrieval, windowing, compaction triggers · 5 Summarization: strategy, hierarchy, when it runs, fidelity loss, cost, and the invariant that summarization never silently drops safety-relevant content · 6 Long-term memory: extraction, salience/scoring, consolidation, decay, contradiction handling · 7 Knowledge memory and its relationship to RAG (12) — the boundary is stated explicitly · 8 External memory providers via plugins · 9 Scoping and isolation model · 10 Retrieval and injection into the prompt: budget allocation across tiers · 11 Retention, deletion, erasure, and export · 12 Consistency and concurrency (racing writes to the same conversation) · 13 Failure modes and degradation (memory store unavailable → what happens) · 14 Tradeoffs
**Artifacts:** Tier comparison table (lifetime/scope/store/consistency/cost). Compaction decision flow. Context-budget allocation model. Memory port contract.
**DoD:** The boundary between 11 and 12 is unambiguous — a reader can classify any given piece of remembered data into exactly one document.

---

### 12 — Knowledge Platform *(titled “RAG” in the spine; retitled per [ADR-0027])*
**Purpose:** A source-agnostic, storage-agnostic knowledge platform. RAG is one consumer, not the identity.
**Depends on:** 06
**Must answer:** What is the ingestion pipeline (source → fetch → parse → chunk → enrich → embed → index) and how is each stage extensible? What is the knowledge-source contract that plugins implement? What chunking strategies are supported and how is one chosen? How are embeddings versioned, and what happens on a model change (reindex strategy)? What retrieval strategies exist (dense, sparse, hybrid, metadata-filtered, graph) and how are they selected? How is reranking applied and when is it worth its cost? How are results deduplicated, budgeted, and cited? How is freshness handled — incremental sync, deletion propagation? How is retrieval quality measured and regression-tested? How is tenant isolation guaranteed in retrieval?
**Outline:** 1 RAG architecture overview and where it plugs into the pipeline · 2 Knowledge-source contract for plugins (pull, push, and streaming sources) · 3 Ingestion pipeline stages, each independently extensible · 4 Document model, metadata schema, and provenance requirements · 5 Chunking strategies, selection criteria, and their measured tradeoffs · 6 Embedding management: model registry, dimensionality, versioning, reindex/migration strategy, cost · 7 Indexing: namespaces, partitions, tenant scoping, metadata indexing · 8 Retrieval strategies and the routing rule between them · 9 Reranking, fusion, deduplication, and diversity · 10 Context assembly: token budgeting, ordering, compression, citation binding · 11 Freshness: incremental sync, change detection, deletion and tombstoning · 12 Quality evaluation: golden sets, retrieval metrics, end-to-end answer metrics, regression gates · 13 Failure modes: empty retrieval, low-confidence retrieval, stale index, and what the LLM is told · 14 Tenant isolation guarantees · 15 Tradeoffs
**Artifacts:** Ingestion pipeline diagram. Chunking strategy comparison. Retrieval strategy decision tree. Reindex/migration runbook. Evaluation metric definitions.
**DoD:** The embedding-model-change runbook in §6 is executable without data loss or cross-tenant contamination, and §12 defines gates concrete enough to block a release.

---

### 13 — Vector Layer
**Purpose:** One port, five backends, zero leakage.
**Depends on:** 12
**Must answer:** What is the `VectorStore` port — the minimal capability set every backend must provide? Which capabilities are optional, and how does a caller discover them without type-switching on the backend? How are namespaces, collections, and tenant partitioning mapped onto each backend's native model? What is the filter expression language and how is it translated per backend? What are the consistency semantics (write visibility delay) and how are they surfaced? How are batch operations, upserts, and deletes specified? What happens when a backend lacks a capability (hybrid search, metadata filtering, sparse vectors)? How is a migration between backends performed?
**Outline:** 1 Port design: required vs optional capabilities, and the capability-negotiation mechanism · 2 Core operations: upsert, query, fetch, delete, list, batch semantics, idempotency · 3 Tenancy and partitioning model, and its mapping to each backend · 4 Filter expression language: grammar, type system, and per-backend translation, including unsupported-predicate handling · 5 Consistency and freshness semantics per backend, surfaced to callers · 6 Adapter specifications: pgvector, Pinecone, Qdrant, Weaviate, Milvus — each with capability support, index types, limits, cost model, and operational notes · 7 Capability gap handling: emulate, degrade, or reject — the rule for choosing · 8 Connection management, pooling, retries, timeouts, circuit breaking · 9 Backend migration procedure · 10 Conformance test suite: the shared contract tests every adapter must pass · 11 Default recommendation and its rationale · 12 Tradeoffs (lowest-common-denominator port vs capability negotiation)
**Artifacts:** Capability matrix (5 backends × ~15 capabilities). Filter grammar. Per-backend translation table. Conformance test checklist.
**DoD:** The conformance suite in §10 is specified precisely enough to be written before any adapter exists, and passing it is sufficient to admit a new backend.

---

### 14 — AI Gateway
**Purpose:** A single, normalized, governed entry point to every model.
**Depends on:** 06
**Must answer:** What is the unified request/response model, and what is deliberately *not* normalized? How does routing work — by capability, cost, latency, quality, availability, tenant policy? What is the fallback chain and how are failures classified as retryable vs terminal? How are rate limits, quotas, and cost budgets enforced per tenant, per product, per user? What caching is offered (exact, semantic, prompt-prefix) and what are its correctness and privacy implications? How are streaming and non-streaming unified? How are token counting and cost calculation done accurately across providers? How are capability differences (tool calling, JSON mode, vision, context length, reasoning effort) advertised and honoured? What is the degradation ladder when the preferred model is unavailable?
**Outline:** 1 Gateway responsibilities and the normalized request/response model · 2 Capability model: how a model advertises what it can do, and how callers express requirements rather than model names · 3 Routing: strategies, policy expression, per-tenant policy **resolved from `ConfigurationProvider` rather than platform state** ([ADR-0000 P19]), credential handling for provider keys that transit configuration, sticky routing for consistency · 4 Fallback and retry: error taxonomy, retryability classification, budget-aware backoff, hedging policy · 5 Rate limiting and quota enforcement (multi-dimensional: RPM, TPM, cost, concurrency) · 6 Cost accounting: token counting per provider, pricing registry, attribution to tenant/product/feature/user · 7 Caching tiers and their correctness/privacy constraints · 8 Streaming normalization (delegates transport to 16) · 9 Structured output and JSON-mode normalization across providers · 10 Observability and prompt logging hooks (delegates to 23) · 11 Failure modes and the degradation ladder · 12 Adding a new provider: the checklist · 13 Tradeoffs (normalization loses provider-specific power; pass-through escape hatch design)
**Artifacts:** Unified request/response schema. Capability matrix. Routing decision tree. Error taxonomy with retryability classification. Cost attribution model.
**DoD:** §12's checklist is complete enough that a new provider is added without touching gateway core logic, and §1 states exactly which provider features are intentionally unreachable through the normalized surface plus how the escape hatch works.

---

### 15 — Provider Adapters
**Purpose:** The per-provider truth, including every inconvenient difference.
**Depends on:** 14
**Must answer:** For each of OpenAI, Anthropic, Gemini, Azure OpenAI, Ollama, OpenRouter: what is the auth model, the request/response mapping, the streaming event mapping, the tool-calling format, the error taxonomy and its mapping to ours, the rate-limit signalling, the token-counting method, and the quirks that break naive abstraction? How are provider-specific features (extended thinking, prompt caching, batch APIs, safety settings, deployment-name indirection) exposed or deliberately hidden? What is the conformance suite every adapter must pass? How are adapters tested without live API calls?
**Outline:** 1 Adapter contract and lifecycle · 2 Common mapping concerns: messages, roles, system prompts, multimodal content, tool definitions, tool results, stop conditions, usage reporting · 3–8 One section per provider: auth, endpoints, request mapping, streaming events, tool calling, errors, rate limits, token counting, quirks, unsupported features, cost model · 9 Capability matrix across all providers · 10 Error-mapping table (provider error → platform error → retryability) · 11 Conformance test suite and recorded-fixture strategy · 12 Adding a provider: step-by-step · 13 Tradeoffs
**Artifacts:** Capability matrix (6 providers × ~20 capabilities). Streaming-event mapping table. Error mapping table. Per-provider quirk list.
**DoD:** Every quirk is documented with the concrete symptom it causes if ignored. All six adapters pass one identical conformance suite.

---

### 16 — Streaming
**Purpose:** Streaming as a first-class architectural concern, not an output mode.
**Depends on:** 06
**Must answer:** What is the platform's stream event model — the full taxonomy of events a client can receive (tokens, tool call start/end, stage transitions, agent handoffs, retrieval events, errors, usage, done)? How does a stream survive a slow consumer (backpressure) and a disconnect (resumability)? How are events ordered and how are they identified for resume? How does streaming interact with the durable workflow path? How is the internal event stream mapped to gRPC server-streaming, SSE, and WebSocket at the edge? How are partial results handled when validation fails mid-stream? How are errors delivered mid-stream? How do streaming and buffering coexist for consumers that want a single response?
**Outline:** 1 Streaming philosophy and the internal event model · 2 Event taxonomy and schema, with the stability guarantee per event type · 3 Ordering, sequencing, and event identity · 4 Producer/consumer model, fan-out to multiple subscribers, and lifecycle · 5 Backpressure: strategy, buffer bounds, and drop/block policy per event class · 6 Resumability: checkpointing, replay from sequence, retention window, and what is *not* resumable · 7 Cancellation propagation from client to provider · 8 Mid-stream errors and partial-output policy · 9 Validation on a stream: streaming-compatible validators, and what happens when output must be retracted · 10 Transport mapping: gRPC server-streaming, SSE, WebSocket — with the tradeoffs of each and the recommended edge protocol · 11 Streaming in the durable/async path (long-running runs, reconnect after hours) · 12 Aggregation into a non-streaming response · 13 Failure modes and client obligations · 14 Tradeoffs
**Artifacts:** Event taxonomy table with stability guarantees. Stream state machine. Backpressure policy matrix. Transport comparison. Reconnect/resume sequence diagram.
**DoD:** A client implementer can build a correct, resumable consumer from §2, §3, and §6 alone, including behaviour on every failure listed in §13.

---

### 17 — Event Bus
**Purpose:** Asynchronous communication with stated delivery guarantees.
**Depends on:** 04
**Must answer:** NATS JetStream or RabbitMQ — decided with evidence (ADR-0004). What is the topic/subject taxonomy and naming convention? What delivery semantics are guaranteed (at-least-once, ordering scope, deduplication) and what are consumers therefore obliged to do? How are events schema'd and versioned? How is the transactional-outbox pattern applied so a database commit and an event publish cannot diverge? How are retries, dead-letter queues, and poison messages handled? How is tenancy represented on the bus, and how is cross-tenant leakage prevented? What is the replay story? How do plugins subscribe and publish safely? What is the internal-event vs integration-event distinction?
**Outline:** 1 Broker decision with evaluation criteria and scoring · 2 Event taxonomy: domain events, integration events, commands, and the rules distinguishing them · 3 Subject/topic naming convention and tenancy encoding · 4 Event envelope schema: id, type, version, tenant, causation, correlation, timestamp, trace context · 5 Delivery semantics and consumer obligations (idempotency, ordering assumptions) · 6 Transactional outbox and the publish-after-commit guarantee · 7 Consumer model: groups, durable subscriptions, concurrency, acknowledgement, lease/redelivery · 8 Retries, backoff, DLQ, poison-message handling, and operator remediation · 9 Schema evolution and compatibility rules · 10 Plugin publish/subscribe contract and its permission model · 11 Replay and audit reconstruction · 12 Operational concerns: persistence, retention, sizing, monitoring, cluster topology, failure and partition behaviour · 13 Tradeoffs and the abstraction that keeps the broker replaceable
**Artifacts:** Broker evaluation matrix (NATS JetStream vs RabbitMQ, ~12 weighted criteria). Subject naming grammar. Event envelope schema. Outbox sequence diagram. DLQ runbook.
**DoD:** §1 is defensible against a reviewer who prefers the rejected option. §5 states consumer obligations concretely enough to review a consumer implementation against.

---

### 18 — Security
**Purpose:** The threat model and the controls that answer it.
**Depends on:** 05
**Must answer:** What is the threat model (STRIDE over the trust boundaries from 01), including AI-specific threats? How are authentication and authorization performed at each boundary (client→gateway, service→service, host→plugin, platform→provider)? How is prompt injection defended — and honestly, what residual risk remains? How are secrets stored, distributed, rotated, and kept out of logs and prompts? How is PII detected, redacted, tokenized, and governed across prompts, logs, memory, and vector stores? How is tool access authorized per role, per tenant, per agent? What is the plugin sandbox and what does it actually prevent? How is output validated for safety before it reaches a user or a destructive tool? What is the audit obligation?
**Outline:** 1 Threat model: assets, actors, trust boundaries, STRIDE analysis, AI-specific threat catalogue (prompt injection direct and indirect, tool misuse, data exfiltration via retrieval, model DoS, training-data leakage, jailbreak, excessive agency) · 2 Identity and authentication at every boundary · 3 Authorization model: RBAC/ABAC, scopes, policy evaluation point, deny-by-default · 4 Prompt injection defense-in-depth: input classification, content provenance and trust labelling, instruction/data separation, tool-permission narrowing, output gating, human confirmation for destructive effects — with an explicit residual-risk statement · 5 Secret management: storage, injection, rotation, scoping to plugins, prohibition on secrets in prompts/logs/memory · 6 PII and data protection: classification, detection, redaction/tokenization, per-store policy, provider data-handling posture, residency · 7 Tool access control: the deny-by-default matrix, capability grants, elevation and confirmation flows · 8 Plugin sandboxing: the isolation guarantee, what it does and does not prevent, network/filesystem/resource policy, supply-chain verification and signing · 9 Output safety validation and content policy enforcement · 10 Audit: what is recorded, immutability, retention, access · 11 Compliance posture and the hooks that make sector-specific compliance (HIPAA, PCI, GDPR) achievable by a plugin without core changes · 12 Security testing obligations · 13 Tradeoffs (security vs latency vs capability), stated honestly
**Artifacts:** Trust-boundary diagram. STRIDE table. AI threat catalogue with controls and residual risk per threat. Tool permission matrix. Secret-flow diagram. Compliance-hook table.
**DoD:** Every control names the component that enforces it and the document that specifies that component. §4 does not overclaim: it states what is not solved.

---

### 19 — Multi-tenancy
**Purpose:** Tenant isolation as an invariant, not a filter someone remembered to apply.
**Depends on:** 02, 18
**Must answer:** What is the tenancy model (pooled with row-level isolation, siloed, or hybrid) and the criteria for placing a tenant in each? **How does every mechanism behave at tenant cardinality one, and how is the absence of any tenancy-conditional code path proven** ([ADR-0000 P21], [ADR-0016])? How does tenant context propagate through every hop — gRPC metadata, Go context, database session, event envelope, vector namespace, cache key, object-storage prefix — and how is a missing tenant made a hard failure rather than a silent global query? How is isolation enforced at each store? How are quotas, rate limits, and cost budgets enforced per tenant? How is the noisy-neighbour problem addressed across shared resources (LLM concurrency, worker pools, connection pools)? How are per-tenant configuration, plugins, prompts, and models managed? What is the tenant lifecycle (provision, suspend, export, delete)? How is cross-tenant leakage tested?
**Outline:** 1 Tenancy model and placement criteria · 2 Tenant identity and the context-propagation contract across every hop · 3 Fail-closed design: how an un-scoped query is made structurally impossible, not merely discouraged · 4 Isolation per store: Postgres (RLS and its cost), Redis (keyspace), object storage (prefix/bucket), vector stores (namespace/collection), event bus (subject), cache (key composition) · **5 Per-tenant configuration** — how it is *fetched, cached, invalidated, and degraded*, never how it is stored ([ADR-0000 P19]): the `ConfigurationProvider` contract, configuration classes and their TTL/stale/failure policy, two-tier cache design, single-flight and stampede control, secret handling (L1 only, never Redis, never disk), turn-level snapshot pinning, and the reference implementation shipped to consumers · 6 Quotas and budgets: dimensions, enforcement points, overage behaviour · 7 Resource fairness: scheduling, concurrency partitioning, connection-pool sharing, priority classes · 8 Tenant lifecycle: provisioning, suspension, data export, hard deletion with verification · 9 Data residency and regional partitioning · 10 Cross-tenant leakage testing strategy · 11 Failure modes and blast radius per model · 12 Tradeoffs (pooled cost efficiency vs siloed assurance)
**Artifacts:** Isolation matrix (every store × mechanism × enforcement point). Context-propagation diagram. Quota dimension table. Tenant lifecycle state machine. **Cardinality-one behaviour table** covering every mechanism.
**DoD:** §4's matrix has no empty cells. §3 describes a mechanism that catches an un-scoped query in CI or at runtime, not in review. **The full conformance and integration suites pass identically at cardinality one and cardinality many** — the only real enforcement of P21.

---

### 20 — gRPC Contracts
**Purpose:** The external and internal API surface.
**Depends on:** 04, 16
**Must answer:** What services exist and what is each one's responsibility? Which RPCs are unary, server-streaming, or bidirectional, and why? What is the error model (status codes, rich error details, domain error mapping)? How are deadlines, cancellation, and retries specified and propagated? What metadata is mandatory (tenant, trace, auth, idempotency key)? How is authentication carried? How is pagination, filtering, and long-running-operation polling modelled? What is the API versioning and deprecation policy? How does the gRPC surface relate to any HTTP/JSON edge (grpc-gateway or a separate BFF)?
**Outline:** 1 Service catalogue with responsibilities and stability tier · 2 RPC design conventions: naming, request/response wrappers, field masks, pagination, idempotency keys · 3 Streaming RPC design and its mapping to 16's event model · 4 Error model: canonical codes, error details, domain error mapping, client guidance per code · 5 Deadlines, cancellation, and propagation across hops · 6 Retry and hedging policy, and which RPCs are safe to retry · 7 Metadata contract: required headers, auth token format, trace context, tenant, idempotency · 8 Authentication and authorization interceptors · 9 Long-running operations pattern · 10 HTTP/JSON edge strategy · 11 Versioning, deprecation, and the compatibility promise per stability tier · 12 Interceptor stack ordering (auth → tenant → trace → log → metric → recover → validate) with the rationale for the order · 13 Tradeoffs
**Artifacts:** Service catalogue table. RPC inventory with streaming type and idempotency. Error code mapping table. Metadata contract table. Interceptor stack diagram.
**DoD:** A client team can implement against §1–§7 without reading any other document, and every error a client can receive is enumerated with prescribed handling.

---

### 21 — Protobuf Standards
**Purpose:** Make the wire format boring, stable, and mechanically governed.
**Depends on:** 20
**Must answer:** What is the proto repository layout and package naming scheme? What are the style rules (naming, enums with zero value, oneof usage, well-known types, timestamps, money, IDs)? What changes are breaking, and how is that enforced in CI? How are packages versioned (v1, v1beta) and how is a version graduated or retired? How is codegen run and where do generated artifacts live? How is the domain kept free of generated types (mapping layer obligation)? What are the rules for optionality, defaults, and unknown-field handling? How are large payloads and binary content handled?
**Outline:** 1 Repository layout, package naming, and ownership · 2 Style guide: files, messages, fields, enums, services, comments (with a required-comment rule) · 3 Type conventions: timestamps, durations, decimals/money, IDs, structured/dynamic data (Struct vs Any vs bytes+schema), nullability · 4 Versioning: package versioning, stability tiers, graduation, deprecation, removal timeline · 5 Compatibility rules: an exhaustive breaking-vs-non-breaking change table · 6 Toolchain: buf configuration, lint rules, breaking-change detection against a baseline, generation targets, CI gates · 7 Generated-code placement and the prohibition on generated types in the domain layer; the mapping layer's obligations · 8 Message-size limits, chunking, and large-payload handling via object storage references · 9 Documentation generation · 10 Tradeoffs
**Artifacts:** Directory layout. Style rule table. Breaking-change reference table. buf lint/breaking configuration specification. CI gate list.
**DoD:** §5's table covers every change class an engineer might attempt, and §6 makes violations fail CI rather than review.

---

### 22 — Deployment
**Purpose:** Running it, scaling it, upgrading it, and recovering it.
**Depends on:** 04
**Must answer:** What is the container strategy (base image, multi-stage build, size, non-root, health endpoints)? What is the Kubernetes topology — Deployments, StatefulSets, HPA/KEDA scaling signals, resource requests/limits per component, PDBs, affinity? How is configuration managed and how are secrets injected? How are database migrations run safely relative to rolling deploys? What is the rollout strategy (rolling, blue/green, canary) and the rollback procedure? How are stateful concerns (workflow workers, streaming connections) drained gracefully? What is the environment topology and promotion path? What are the DR objectives (RPO/RTO) and the backup/restore procedure? What are the operational runbooks for the top failure scenarios?
**Outline:** 1 Build and image strategy · 2 Runtime configuration model: precedence, validation at startup, fail-fast on invalid config · 3 Kubernetes topology per component: workload type, replicas, resources, scaling signal, disruption budget · 4 Autoscaling: which signals actually predict load for LLM-bound work (queue depth and concurrency, not CPU) · 5 Health, readiness, and startup probes, and the semantics of each per component · 6 Graceful shutdown and draining: in-flight streams, workflow leases, consumer acks · 7 Database migration strategy: expand/contract, backwards-compatible deploys, migration/deploy ordering · 8 Rollout and rollback: strategy per component class, canary criteria, automated rollback triggers · 9 Environments and promotion · 10 Dependency topology and startup ordering · 11 Backup, restore, and DR with stated RPO/RTO per store · 12 Capacity planning inputs · 13 Operational runbooks: provider outage, broker outage, vector store outage, database failover, cost spike, plugin misbehaviour, poison message · 14 Tradeoffs
**Artifacts:** Component deployment table (workload/resources/scaling/PDB). Migration ordering diagram. Rollout decision table. RPO/RTO table. Runbook index.
**DoD:** §13's runbooks are executable by an on-call engineer who has never read the other documents.

---

### 23 — Observability
**Purpose:** Knowing what the system did, what it cost, and why it was slow or wrong.
**Depends on:** 01
**Must answer:** What is the tracing model — spans for pipeline stages, tool calls, LLM calls, retrievals, agent delegations — and how does context propagate across gRPC, the event bus, and plugin boundaries? What is the metric catalogue (names, types, labels, cardinality budget)? What is the structured logging schema and what must never be logged? What is prompt logging: what is captured, with what redaction, what retention, and under whose consent? How is cost tracked and attributed per tenant/product/feature/user/request? How is latency decomposed so that "the request was slow" resolves to a specific stage? What is the audit trail and how does it differ from logs? What are the SLIs/SLOs and the alerts derived from them? How is quality (not just liveness) observed?
**Outline:** 1 Observability strategy and the three-plus-two signals (traces, metrics, logs, audit, cost) · 2 Tracing: span taxonomy, naming, required attributes, semantic conventions, sampling strategy (including always-sample-on-error and cost-based sampling), propagation across all transports and into plugins · 3 Metrics: full catalogue with type, labels, and cardinality budget; the RED/USE mapping per component; AI-specific metrics (tokens, cost, TTFT, tokens/sec, tool success rate, retrieval hit rate, validation failure rate, cache hit rate) · 4 Structured logging: schema, levels, required fields, correlation, and the prohibition list · 5 Prompt and completion logging: capture policy, redaction pipeline, storage, retention, access control, tenant opt-out, and its interaction with 18 §6 · 6 Cost tracking: capture point, pricing registry maintenance, attribution dimensions, aggregation, budget alerting, chargeback reporting · 7 Latency tracking: decomposition model, TTFT vs total, per-stage budgets, and how a breach is attributed · 8 Audit trail: events, immutability, schema, retention, query surface · 9 SLIs, SLOs, error budgets, and the alert set derived from them (symptom-based, not cause-based) · 10 Quality observability: output validation rates, retrieval relevance, plan success rate, agent completion rate · 11 Dashboards and the questions each must answer · 12 Compliance matrix: the observability obligations each prior document's component must meet · 13 Tradeoffs (fidelity vs cost vs privacy)
**Artifacts:** Span taxonomy table. Metric catalogue with cardinality budget. Log schema. Cost attribution model. SLO table. Alert catalogue. Per-component obligation matrix.
**DoD:** §12 assigns concrete obligations to every component in 01's catalogue. The metric catalogue's cardinality budget is computed, not asserted.

---

### 24 — Testing Strategy
**Purpose:** How correctness is established for a system whose core dependency is non-deterministic.
**Depends on:** 03
**Must answer:** What is the test pyramid for a hexagonal Go system, and what belongs at each level? How are ports tested against fakes and adapters tested against real backends (contract testing)? How is the LLM's non-determinism handled — recorded fixtures, fakes, or live evals — and where is each appropriate? What is the evaluation harness for quality (planner, retrieval, agent, output) and how does it gate releases? How are plugins tested, and what is the certification suite? How is tenant isolation tested? How are streaming, backpressure, and resumption tested? How are workflow crash/resume semantics tested deterministically? What are the coverage expectations and where is coverage a poor signal? What load and chaos testing is required?
**Outline:** 1 Testing philosophy and the pyramid for this system · 2 Unit testing: domain purity, table-driven conventions, what a fake may and may not do · 3 Contract testing: the shared suites (VectorStore, LLMProvider, MemoryProvider, Plugin, EventConsumer) that every adapter must pass · 4 Integration testing: testcontainers, real Postgres/Redis/NATS, fixture management, isolation between tests · 5 LLM testing: recorded fixtures (capture, redaction, refresh policy), deterministic fakes, and when live calls are permitted · 6 Evaluation harness: golden datasets, metrics per capability (planning, retrieval, tool selection, output quality), regression gates, and how eval sets are maintained without becoming stale · 7 Plugin certification suite · 8 Security testing: injection corpus, tenant-leakage tests, authorization matrix tests, dependency and supply-chain scanning · 9 Streaming and concurrency testing: race detection, backpressure, disconnect/resume, cancellation · 10 Workflow testing: deterministic replay, crash injection, versioned-instance migration · 11 Load and performance testing: scenarios, targets, and the budgets from 23 §7 · 12 Chaos and failure injection: provider outage, broker partition, store unavailability · 13 Coverage policy and its known limits · 14 CI pipeline stages and gates · 15 Tradeoffs
**Artifacts:** Pyramid diagram with per-level ownership. Contract-suite inventory. Fixture management policy. Eval metric definitions and gates. CI gate table.
**DoD:** Every port in 03's catalogue has a named contract suite in §3. §6 defines gates specific enough to block a merge.

---

### 25 — Coding Standards
**Purpose:** Make the codebase read as though one careful engineer wrote it.
**Depends on:** 03
**Must answer:** What Go conventions apply beyond `gofmt` and Effective Go? How are errors defined, wrapped, classified, and inspected — and how does the domain error taxonomy map to gRPC status codes? What are the `context.Context` rules (propagation, values, deadlines, what may never go in a context)? What are the concurrency rules (goroutine ownership, lifetime, cancellation, leak prevention, channel conventions)? How are interfaces defined and where (consumer-side)? What are the naming, package-organization, and file-organization rules? What is the logging discipline? What is the configuration and options pattern? What linters run and which rules are non-negotiable? What is the code review checklist?
**Outline:** 1 Baseline: Go version, gofmt/goimports, Effective Go, Google Go style as the substrate; this document only adds or overrides · 2 Package design: naming, size, cycles, internal, the prohibition on util/common/helpers · 3 Interfaces: consumer-side definition, size, the "accept interfaces, return structs" rule and its exceptions · 4 Errors: sentinel vs typed, wrapping, the domain error taxonomy, mapping to gRPC and to user-facing messages, and the rule that errors never carry secrets or PII · 5 Context: propagation obligation, permitted context values (tenant, trace, auth principal — via typed accessors only), deadline discipline, prohibitions · 6 Concurrency: goroutine ownership and lifetime, errgroup usage, channel direction and closing conventions, leak prevention, mandatory race detection · 7 Configuration: struct-based config, functional options for constructors, validation at construction, no global state, no init() side effects · 8 Logging: structured only, level semantics, required fields, prohibited content · 9 Testing conventions (cross-ref 24) · 10 Documentation: package docs, exported-symbol comments, when a comment is required · 11 Dependency policy: adding a third-party dependency requires justification against stated criteria · 12 Generated code handling · 13 Linter configuration: the enabled rule set and the rationale for each non-default rule · 14 Code review checklist · 15 Tradeoffs
**Artifacts:** Error taxonomy table with gRPC mapping. Context-value whitelist. Linter configuration specification. Review checklist.
**DoD:** Every rule is either machine-enforced (with the linter rule named) or on the review checklist. No rule exists that is neither.

---

### 27 — Conversation Behavior Framework
**Purpose:** The declarative steering layer that lets consumers shape AI conduct without forking the platform or writing a plugin. A core platform capability ([ADR-0000 P20]), not an application feature.
**Depends on:** 06, 08 (must be complete first — see W3 note), 05, 12
**Wave:** W3, immediately after 08
**Must answer:** What is the Behavior definition schema, and how is it kept domain-agnostic while letting tenants express domain-specific steering? What are the five trigger types, and what is each one's evaluation cost, precision, and failure mode? How are conditions and filters expressed over turn context without becoming a general-purpose expression language? What are the exactly-six influence types, and what is each one's composition rule? How is conflict resolution made total, deterministic, and order-independent? How do staged rollout and A/B assignment work with **zero stored state**? How is the P20 boundary — bias, never decide — enforced rather than merely stated? What does the deterministic short-circuit cost us, and should it exist ([01 Q11])? How is a Behavior set evaluated within a 15 ms budget, and what happens when it cannot be?
**Outline:** 1 The framework's premise, and the explicit contrast with intent classification · 2 Behavior definition schema: identity, version, priority, rollout stage, experiment arms, `safety_critical` flag · 3 Trigger types — semantic, keyword, capability, event, workflow-state — each with evaluation semantics, cost, precision/recall characteristics, and failure behaviour · 4 Conditions and filters: the deliberately-restricted predicate language and why it is not Turing-complete · 5 The six influences, each with its target consumer, its constraint, and its composition rule · 6 Composition and conflict resolution: total ordering, narrowing bias, unresolvable-conflict handling · 7 Limits and budgets: definitions per tenant, activations per turn, evaluation latency, and behaviour at each bound · 8 Rollout and experimentation: stages, deterministic stateless assignment, consumer-supplied override, telemetry attribution · 9 Configuration integration: the `behaviors` class, caching, pre-computed trigger embeddings, staleness ([01 §3.12]) · 10 The deterministic short-circuit: contract, audit, stream signalling, metric, and the case against it · 11 Observability: activation distribution, short-circuit rate, experiment analysis, the P20 removal test as a live check · 12 Authoring: published schema, consumer-runnable validator, reference library · 13 Failure modes · 14 Tradeoffs, including the honest assessment that P20's enforcement is behavioural rather than structural
**Artifacts:** Behavior schema. Trigger type comparison (cost/precision/failure). Influence table with composition rules. Conflict-resolution decision table. Rollout state machine. Assignment function specification. Limits table.
**DoD:** **The P20 removal test is expressible as an automated check**: the full integration suite passes with every Behavior disabled. Secondary: two engineers given §6 independently produce identical composition results for an adversarial Behavior set, and §5 contains no influence type capable of widening a grant, scope, or budget.

---

### 26 — ADRs
**Purpose:** The decision log. Produced in W0 as *process + template + backlog + ADR-0000*; individual ADRs are written continuously as their triggering document is authored.
**Status:** ✅ Delivered ahead of W0 — [26-adrs/README.md](26-adrs/README.md), [ADR-TEMPLATE.md](26-adrs/ADR-TEMPLATE.md), and [ADR-0000 Platform Philosophy](26-adrs/ADR-0000-platform-philosophy.md).
**Must answer:** When does a decision warrant an ADR? What is the lifecycle (Proposed → Accepted → Deprecated → Superseded)? Who decides? How are ADRs superseded rather than edited? How do documents reference ADRs and vice versa?
**Contents:** ADR process · template (Context / Decision Drivers / Considered Options / Decision / Consequences: positive, negative, and risks accepted / Alternatives rejected with reasons / Revisit triggers) · index table with status · the initial backlog (§7 below).
**DoD:** The template's "revisit triggers" field is mandatory — every ADR states the observation that would justify reopening it.

---

## 6. Proposed additions

These are gaps I would fill; they are **proposals, not assumptions**. Say which you want and they are inserted into the waves shown. The numbered spine 00–26 stays exactly as you specified regardless.

| ID | Title | Why it is needed | Wave |
|---|---|---|---|
| **A1** | Glossary & Ubiquitous Language | 02 defines the domain language, but a single flat, alphabetical, always-current lookup prevents drift across 27 documents. Cheap to maintain, high leverage. **Strongly recommended.** | W1, then living |
| **A2** | Versioning & Compatibility Policy | **Now clearly required, not optional.** [ADR-0000 §9.1] establishes **ten independently versioned surfaces** — platform release, Plugin ABI, gRPC API, workflow definitions, agent definitions, tool contracts, prompt templates, memory schema, event schema, embedding generation — each specified in a different document. A2 holds the authoritative compatibility matrix across all ten and the rule that no document may unilaterally invent a scheme. Without it, ten documents invent ten incompatible policies. **Strongly recommended; effectively mandatory.** | W5 |
| **A3** | Resilience & Failure Modes | Timeouts, retries, budgets, idempotency, circuit breaking, and backpressure are decided independently in 06/07/09/14/17 today. One document setting the system-wide rules prevents retry storms and budget double-counting. **Recommended.** | W6 |
| **A4** | Performance & Cost Budgets | Latency and cost targets per stage, referenced as gates by 23 and 24. Without it, "fast enough" and "too expensive" are never defined. **Recommended.** | W6 |
| **A5** | **Physical Data Model & Migrations** | Concrete Postgres schema, keys, indexes, RLS policy shape, partitioning, retention, archival, and migration conventions. **MANDATORY, highest priority** — twelve documents assume persistence and none specifies a column ([ARCHITECTURE-REVIEW G1]). | **W6a** |
| **A6** | **Capability Descriptor Schema** | The concrete descriptor schema, especially the `semantics` field. **MANDATORY** — [05] and [08] are both blocked on it, and it is the platform's central unproven mechanism ([ARCHITECTURE-REVIEW G3, R2]). | **W6a** |
| **A7** | **Platform Error Taxonomy** | The canonical error classes, retryability, and gRPC mapping. **MANDATORY** — normative in eight documents, owned by none ([ARCHITECTURE-REVIEW G2]). | **W6a** |
| **A8** | **Local Development Guide** | Running the whole platform locally: stores, broker, fake ConfigurationProvider, stub provider, seed data. **MANDATORY** — a week-one need for every engineer ([ARCHITECTURE-REVIEW R7]). | **W6a** |

---

## 7. Open forks and initial ADR backlog

These are the decisions that most shape everything downstream. Correcting them now is nearly free; correcting them in W4 is not. Each carries **my recommendation**, but the full analysis lands in the named ADR — I am flagging direction, not deciding.

**ADR-0000 — Platform Philosophy** was added at the product owner's direction and written first, ahead of W0. It is the constitution: purpose, non-goals, principles, stability guarantees, extension philosophy, compatibility policy, versioning philosophy, and performance budgets. **Every ADR below MUST cite the ADR-0000 principles constraining it**, and every numbered document is subordinate to it. See [26-adrs/ADR-0000-platform-philosophy.md](26-adrs/ADR-0000-platform-philosophy.md).

**Decided by the product owner, 2026-07-23:** ADR-0003 (own workflow runtime, no Temporal dependency) and ADR-0004 (NATS JetStream). Both are settled inputs; their ADRs will record the full analysis but will not reopen the choice.

| ADR | Decision | Recommendation | Full analysis in |
|---|---|---|---|
| **0000** | Platform philosophy | **Written and awaiting approval.** Constitution — governs everything below | [26-adrs/ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) |
| **0001** | Initial deployment topology | **Modular monolith** — one Go binary, strict internal module boundaries, seams pre-cut for extraction. The scaling profiles genuinely differ (LLM-bound orchestration vs CPU-bound embedding vs stateful workflow workers), but paying N-service operational cost before load patterns are observed buys distribution problems, not scalability. Extract on evidence, per 04's criteria. | 04 |
| **0002** | Plugin isolation mechanism | **Out-of-process gRPC plugins as the primary contract** (HashiCorp go-plugin model), with first-party plugins optionally compiled in-process behind the identical interface, and WASM (wazero) as a later third tier for untrusted code. Go's `plugin` package is rejected outright: Linux-only, exact-toolchain-locked, no unload — it cannot deliver hot-pluggability *or* sandboxing. This is the decision that makes "hot-pluggable" and "sandboxed" simultaneously true. | 05 |
| **0003** | Workflow engine: build vs embed Temporal | **✅ DECIDED — build our own.** A lightweight event-sourced durable executor on Postgres, behind a `WorkflowRuntime` port. **No dependency on Temporal**, and none is to be introduced. The port exists for testability and for a future alternative runtime, not as a hedge toward Temporal. 07 documents the runtime; it does not re-litigate the choice. | 07 |
| **0004** | Message broker: NATS JetStream vs RabbitMQ | **✅ DECIDED — NATS JetStream.** Go-native, one lightweight binary, K8s-native operationally, and JetStream supplies streams, durable consumers, KV, and object store in one system — collapsing several would-be dependencies. RabbitMQ is rejected. 17 §1 records the evaluation for the record and specifies the abstraction that keeps the broker replaceable, per ADR-0000 P2. | 17 |
| **0005** | Multi-tenant isolation strategy | **Pooled with Postgres row-level security**, tenant context propagated as a first-class, fail-closed value on every hop, plus a siloed deployment escape hatch for enterprise/regulated tenants. RLS costs some query planning flexibility; the alternative is trusting every `WHERE tenant_id = ?` forever, which fails eventually and catastrophically. | 19 |
| **0006** | Default vector store | **pgvector as the default**, with the full adapter set behind one port. One fewer datastore to operate at the start; the port makes Pinecone/Qdrant/Weaviate/Milvus a configuration change once scale or capability demands it. | 13 |
| **0007** | Dependency injection approach | **Explicit constructor wiring at a single composition root.** No reflection container, no code-gen DI. Verbose, but it makes the dependency graph readable, compile-time checked, and framework-free — which "no framework lock-in" requires. | 03 |
| **0008** | Edge streaming transport | **gRPC server-streaming internally; SSE at the browser edge; WebSocket only where bidirectional is genuinely needed.** SSE is dramatically simpler to operate, resume, and proxy than WebSocket for the token-streaming case. | 16 |
| **0009** | Pipeline extensibility model | **Typed stages with a shared, scoped execution context and middleware decoration**, rather than a fully dynamic graph. Preserves compile-time safety and observability while allowing plugin-contributed stages; the fully dynamic case is served by the workflow engine instead. | 06 |
| **0010** | Prompt & completion logging default | **Off by default, opt-in per tenant, redacted at capture, short default retention.** Prompt logs are the highest-value debugging artifact and the highest-severity data-breach surface simultaneously; the default must fail safe. | 23 |
| **0011** | Capability Registry design | **Directed by the product owner.** Descriptor schema, semantic indexing, tenant/principal scoping, deterministic conflict resolution, resolution algorithm with version pinning. Implements [ADR-0000 P17]. The central risk is whether descriptors carry enough semantics for accurate selection without name literals — that risk is the reason for the DoD on doc 05. | 05, 08 |
| **0012** | ExecutionContext composition & propagation | **Directed by the product owner.** Field set, boundary construction, derivation and narrowing rules, cross-process serialization and re-validation, and the strict `context.Context` boundary — facilities are explicit parameters, never context values, per P12. Implements [ADR-0000 P18]. | 03, 06 |
| **0014** | ConfigurationProvider contract & caching | **✅ DECIDED — the runtime owns no tenant configuration or secrets.** Providers, models, credentials, prompts, policies, capability grants, and budgets are supplied by the consuming application over gRPC through `ConfigurationProvider`, cached two-tier with TTL plus optional event invalidation, under a per-class staleness contract (safety fails closed, enrichment degrades). The runtime connects to no consumer-owned datastore. Implements [ADR-0000 P19, NG11]. | 01 §3.12, 19 §5 |
| **0013** | Authorization boundary | **✅ DECIDED — the runtime does not own user authorization.** Applications remain the source of truth for users, roles, and permissions. The runtime authenticates the calling application, verifies a signed claim set asserted on the user's behalf, and enforces *capability-level* authorization only — at registry resolution, before anything reaches a model. No user table, no role model, no permission store. Extends [ADR-0000 NG9]. | 01 §3.9, 18 |

---

## 8. Working agreement

1. **One document at a time.** I produce a document, you approve or request changes, then I proceed. No document begins before its predecessor is approved.
2. **Approval is explicit.** "Approved", "approved with changes: …", or "revise: …". Silence is not approval.
3. **Every document ends with an open-questions section.** Items there are either answered by you, deferred to a named later document, or promoted to an ADR. Nothing is left implicitly unresolved.
4. **Amendments are versioned.** If W5 invalidates something in W2, the W2 document is amended, version-bumped, and flagged for re-approval in the same turn.
5. **No code.** Ports appear as non-normative Go-shaped signatures only where prose would be ambiguous, always labelled as illustration.
6. **The status board in `README.md` is updated with every document.** It is the single source of truth for what is approved.

---

## 9. What I need from you to start

**Required:**
1. Approve or amend this plan and the document tree (§2).
2. Approve or amend the wave sequencing (§4) — in particular the decision to place the plugin and tool contracts (W2) *before* the execution core (W3), which is the plan's most consequential ordering choice.
3. Decide on the proposed appendices (§6). A1 and A2 I recommend accepting.

4. Approve [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), which is now written and governs every document in the tree. Review §5 (the 16 principles) and §10.2 (performance budgets) most closely — the principles will be cited to block work, and the budgets will be CI gates.

**Resolved (2026-07-23):** ADR-0003 — own workflow runtime, no Temporal. ADR-0004 — NATS JetStream. Both recorded in §7 as decided.

**Remaining §7 forks** proceed on the stated recommendations as working assumptions unless you say otherwise; each still gets a full ADR when its owning document is authored.

On approval, the next deliverable is **W0: `00-vision.md`**.
