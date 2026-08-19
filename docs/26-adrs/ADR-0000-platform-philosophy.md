# ADR-0000 — Platform Philosophy

> **Status:** Proposed
> **Date:** 2026-07-23
> **Deciders:** Platform architecture
> **Triggered by:** Project inception
> **Governed by:** — (this is the root; every other ADR is governed by this one)
> **Affects:** Every document and every subsequent ADR

---

## 0. What this document is, and how to use it

This is the platform's **constitution**. It is deliberately different from every other ADR: it does not decide a technology, it decides the **rules by which technologies are chosen**.

Three obligations follow from it:

1. **Every subsequent ADR MUST cite the principles it is constrained by** in its `Governed by` field, and MUST justify any tension with them explicitly.
2. **Any decision that contradicts a principle here is invalid** until this ADR is amended by a superseding ADR. There is no "just this once".
3. **This document is the tie-breaker.** When two engineers disagree and both positions are defensible, the one better aligned with these principles wins. If neither is, the principle set is incomplete and this document gets amended.

**Relationship to [00 Vision]:** they are not duplicates and their overlap is deliberate. `00-vision.md` is the *explanatory* document — audience, positioning, prior art, success criteria, narrative. It persuades. This ADR is the *normative* document — terse, rule-shaped, adjudicative. It decides. Where they appear to disagree, this ADR governs and 00 is amended.

**Amendment procedure:** by superseding ADR only. An amendment MUST state which principle changed, why, and which existing decisions it invalidates. Principles are stable by design — churn here is a signal that the platform's purpose is unclear.

---

## 0.1 Naming

The system is the **AI Runtime Platform** — a runtime for AI workloads, in the same sense that a container runtime or a JVM is a runtime: it provides execution, isolation, resource governance, and a contract that hosted code is written against.

The **AI Orchestrator** ([06]) is a *subsystem* of it: the component that executes a single turn through a pipeline. It is one of several peers, alongside the workflow engine ([07]), the capability registry ([05]), the agent framework ([10]), the memory subsystem ([11]), the AI gateway ([14]), the plugin host ([05]), and the event bus ([17]).

**Documents MUST NOT use "orchestrator" or "orchestration platform" to mean the whole system.** The distinction is not cosmetic: it is what stops the pipeline model from being mistaken for the platform's architecture and prevents every new capability from being crammed into the pipeline because that is where "the platform" appeared to live.

---

## 1. Context

We are building an AI runtime in Go, intended for reuse across multiple SaaS products spanning unrelated domains — CRM, healthcare, ERP, banking, education, legal, government. Commerce is one plugin among many, not a first-class concern.

Three forces make a philosophy document necessary *before* any architecture is written:

**The gravitational pull of the first consumer.** The first product to adopt the platform will apply enormous pressure to have its domain concepts admitted into the core — "just one field", "just a special case". Every internal platform that has died did so this way. Without a written law and a violation test, that pressure wins by default because it always arrives as a reasonable, urgent, specific request, while the counter-argument is abstract and deferred.

**The pace of the ecosystem.** Model providers, vector databases, and agent frameworks change on a monthly cadence. Anything we couple to tightly becomes a migration project within a year. The question is not whether our dependencies will change but which seams we build so that they can.

**The cost of late correction.** In a system with plugin authors, multiple consuming products, and a wire protocol, the cost of reversing a foundational decision grows superlinearly with adoption. Decisions about what we promise, and for how long, must be made while nothing depends on us.

---

## 2. Decision drivers

Ranked. This ordering is itself a decision — it is what makes later ADRs reproducible rather than a matter of taste.

1. **Longevity over immediate velocity.** This platform is expected to outlive its first three consumers. Where the two conflict, we pay velocity.
2. **Consumer independence.** No product team should be blocked by, or able to block, another.
3. **Substitutability of every external dependency.** Providers, vector stores, brokers, and databases are all replaceable by design.
4. **Auditability.** In regulated domains, "the AI decided" is not an acceptable answer. Every action must be reconstructable.
5. **Operational simplicity.** Fewer moving parts, fewer failure modes, fewer things an on-call engineer must understand at 3am.
6. **Predictable cost.** LLM spend is the dominant operating cost and the easiest to lose control of.

---

## 3. Why this platform exists

### 3.1 The problem

Every product team building AI features independently rebuilds the same substrate: provider clients with retry and fallback, conversation storage, context assembly, tool calling and its validation, retrieval, streaming, cost tracking, prompt injection defense, tenant isolation. Each rebuild is subtly different, subtly wrong in a different place, and independently expensive to maintain.

Worse, each rebuild couples the product's business logic to a specific model provider and a specific vector database. Migration then becomes a per-product project rather than a platform change.

### 3.2 The thesis

**The runtime is domain-independent and the domain logic is runtime-independent.** The set of things needed to run an AI feature — plan, retrieve, remember, call tools, route models, stream, validate, observe — is identical whether the domain is oncology or freight. What differs is entirely expressible as tools, knowledge sources, prompts, agents, policies, and workflow nodes.

If that thesis holds, one substrate serves every product and each product contributes only what is genuinely its own. If it does not hold, this platform is the wrong shape and we should know quickly.

> **The falsification test.** The thesis is disproven the first time a *core* type, port, or pipeline stage must know a business noun in order to work. Not "would be more convenient knowing" — *must know*. That event is a design emergency, not a feature request: it means either the extension surface is inadequate (fix the surface) or the thesis is wrong (change the platform). Record it as an ADR either way.

### 3.3 What we are borrowing, and from where

We are not inventing a new category. We are assembling known-good ideas with a specific bias:

| Source | What we take | What we reject |
|---|---|---|
| **Temporal** | Durable execution, replay-based recovery, explicit versioning of running definitions | The operational weight and the requirement that consumers adopt its programming model |
| **LangGraph** | Graph-shaped agent control flow, explicit state, cyclic execution | Python-centrism, framework-shaped application code |
| **LiteLLM** | A normalized surface over many providers, routing and fallback | The lowest-common-denominator normalization that makes provider strengths unreachable |
| **OpenAI Agents SDK** | Handoff as a first-class primitive, guardrails around agent execution | Single-provider assumption |
| **Haystack** | Composable, inspectable retrieval pipelines | Heavyweight component abstractions |
| **AutoGen** | Multi-agent conversation topologies | Emergent, unbounded agent interaction with no termination guarantee |
| **Kubernetes** | Declarative desired state, controllers, extension by API rather than by fork | Its complexity budget |
| **HashiCorp (go-plugin, Terraform)** | Out-of-process plugins over a versioned RPC contract; providers as the unit of extension | — |

The consistent bias across all of these: **take the primitive, reject the framework.**

---

## 4. Non-goals

Each non-goal is permanent unless superseded here. "Permanent" means a request to add one is a request to amend this ADR — an architecture conversation, not a backlog item.

| # | Non-goal | Why | Where it belongs instead |
|---|---|---|---|
| **NG1** | The platform never models a business domain | It is the entire thesis (§3.2). Admitting one domain noun makes every consuming product a stakeholder in every schema change | A plugin |
| **NG2** | Not a general-purpose workflow engine | Our durable execution exists to serve AI orchestration. Optimizing it for arbitrary business process automation makes it worse at both | A dedicated BPM system, or a plugin-defined workflow |
| **NG3** | Not a model training, fine-tuning, or hosting platform | Entirely different infrastructure, cost model, and expertise. We are a client of models, never a producer | An ML platform |
| **NG4** | Not a data platform, warehouse, or ETL system | We consume knowledge sources; we do not own the pipelines that produce them | The data platform; surfaced via a knowledge-source plugin |
| **NG5** | Not a product-facing API gateway or BFF | Products own their user-facing API shape. We serve products, not end users | Each product's BFF |
| **NG6** | Not an end-user application, UI, or chat product | We ship no interface | Consuming products |
| **NG7** | Not a business rules engine | Deterministic rules that *decide business outcomes* belong with the business logic. **This is distinct from the Behavior framework (P20)**, which biases LLM reasoning rather than substituting for it — see §5 P20 for the boundary | A plugin policy or the product itself |
| **NG8** | Not a general RPC or service mesh | We use the platform's transport; we do not provide one | Infrastructure |
| **NG9** | Not an identity provider | We verify and propagate identity; we never mint or own it | The org's IdP |
| **NG10** | Not a prompt-authoring or evaluation *product* | We provide prompt and eval *primitives* for our own operation, not a tool for prompt engineers to use standalone | A separate product, if wanted |
| **NG11** | **Not a configuration or secrets store** | Tenant configuration — which providers, which prompts, which policies, which credentials, which capability grants — is *the consuming application's* operational reality, not ours. Owning it would make us a stakeholder in every consumer's admin surface, and would put us in the business of storing other people's credentials | The consuming application, surfaced through `ConfigurationProvider` (P19) |

### 4.1 The specific list

The platform **MUST NOT** contain a type, table, field, enum value, proto message, metric label, or pipeline stage named for or specific to: orders, products, carts, payments, invoices, customers, patients, diagnoses, claims, accounts, transactions, loans, students, courses, cases, citizens, or any comparable business noun in any domain.

This is checkable mechanically, and [24 Testing] will make it a CI gate rather than a review convention.

The platform additionally **MUST NOT** persist tenant configuration or tenant secrets — no provider credentials, no prompt bodies, no policy definitions, no capability grant tables, no per-tenant model preferences (P19, NG11). Configuration is *held* in a bounded cache and *never* written to durable storage.

### 4.2 The seam

The platform refers to business entities only as **opaque, typed references** it cannot interpret: an identifier, a type string it treats as a namespace, and a plugin-owned payload it passes through without inspection. The platform may route it, log its type, count it, and enforce policy on it. The platform may never branch on its contents. [02 Domain Model §7] specifies the mechanism.

---

## 5. Architectural principles

Each principle is stated as a **rule**, with the reason it exists, the **test** that detects a violation, and the **cost we knowingly accept**. A principle without a violation test is decoration; every one below has one.

### Group A — Boundaries

**P1 · The platform owns orchestration; plugins own meaning.**
The core may know that a *tool* exists, that it has a schema, that it costs something and may have side effects. It may never know what the tool *means*.
*Test:* does any core type, function, or config key name a business concept? (§4.1)
*Cost:* the core cannot make domain-smart optimizations. Accepted — those belong in a plugin.

**P2 · Provider agnosticism is a contract, not an aspiration.**
No vendor name — model provider, vector store, broker, database — may appear outside its own adapter package. Not in a port, not in a domain type, not in a config key consumed by core, not in a metric label consumed by core logic.
*Test:* a vendor-name grep over every package except `adapters/` returns nothing.
*Cost:* we must design capability negotiation (P11) rather than exposing native clients. Accepted — it is the whole point.

**P3 · Plugins are the only extension mechanism, and first-party plugins get no privileges.**
Every extension, including ones we write, goes through the published plugin contract. There is no internal back door, no privileged registration path, no "core plugin" tier with extra access.
*Test:* could this plugin have been written by a third party with only the public contract? If no, either publish what it needed or don't ship it.
*Cost:* first-party features are occasionally harder to build. Accepted — this is the only mechanism that keeps the extension surface honest, because we feel its inadequacies first.

**P4 · The dependency rule is absolute.**
Dependencies point inward. Domain depends on nothing. Application depends on domain and ports. Adapters depend on ports. Nothing depends on adapters except the composition root. Generated code (protobuf) never appears in the domain layer.
*Test:* the import-boundary linter, enforced in CI. [03 §9]
*Cost:* mapping layers between wire types and domain types, written by hand. Accepted — that mapping layer is where wire-format churn is absorbed instead of propagating.

### Group B — Execution

**P5 · Streaming is the default; buffering is the special case.**
Every output path is designed as a stream first and aggregated into a complete response as a convenience. Never the reverse.
*Test:* does this component hold a complete result in memory before emitting anything? If it must, is the reason documented and bounded?
*Cost:* streaming makes validation, error handling, and retraction genuinely harder — a validator cannot see output that has not been produced. We take that difficulty on deliberately; time-to-first-token is the single most visible quality of an AI product and it cannot be retrofitted. [16 §9] owns the hard part.

**P6 · Everything is bounded. There is no unbounded anything.**
Every loop has an iteration limit. Every request has a deadline. Every agent tree has a depth and a fan-out limit. Every buffer has a capacity. Every conversation has a token budget. Every run has a cost ceiling. Every retrieval has a result cap. Every plugin call has a timeout.
*Test:* name the bound, its default, and the observable behaviour at the bound. A component whose author cannot state all three is not finished.
*Cost:* some legitimate work gets rejected at the boundary. Accepted, and vastly preferable to the alternative: in an LLM system, unbounded means an unbounded bill and an unbounded incident.

**P7 · Durability is explicit and its boundary is visible.**
Every operation is either *ephemeral* (lost on crash, and the caller knows it) or *durable* (survives crash and resumes, at a stated cost). There is no third category, and no operation may be ambiguous about which it is.
*Test:* for any operation, can you state what happens if the process dies mid-execution? Is that documented in the contract the caller reads?
*Cost:* durable execution costs latency and storage. Accepted where chosen; the point is that it is chosen, not assumed.

**P8 · Fail closed on safety; fail open on enrichment.**
Failures in authentication, authorization, tenancy, or policy MUST deny. Failures in enrichment — memory, retrieval, summarization, reranking — SHOULD degrade to a reduced-quality result rather than fail the request, and MUST be recorded as degradation in the response metadata and traces.
*Test:* for each dependency, is it classified safety or enrichment, and does its failure path match its class?
*Cost:* degraded responses can be silently worse. Mitigated by making degradation an explicit, observable, alertable signal — never invisible.

**P9 · Determinism where we can have it; observability where we cannot.**
The LLM is non-deterministic and no amount of architecture changes that. Everything around it — routing, validation, tool dispatch, workflow replay, context assembly — MUST be deterministic and reproducible given the same inputs.
*Test:* given a recorded run, can every non-LLM decision be reproduced exactly? If not, the non-determinism is a defect, not a fact of life.
*Cost:* rules out convenient sources of ambient non-determinism (wall-clock reads, map iteration order, unseeded randomness) in decision paths. Accepted — this is what makes the system debuggable and auditable (driver 4).

### Group C — Interfaces

**P10 · Everything crossing a boundary is behind an interface, defined by its consumer.**
Ports are declared where they are used, sized to that use, and named for the capability rather than the implementation. `VectorStore`, not `PineconeClient`.
*Test:* is the interface named after a technology? Does it have methods only one caller uses? Both are defects.
*Cost:* several small interfaces instead of one large one, and some duplication. Accepted — narrow consumer-defined interfaces are what make the system testable without mocking frameworks.

**P11 · Capability negotiation over lowest-common-denominator.**
When backends differ in capability, we do not reduce the port to their intersection. Backends *advertise* capabilities; callers *require* them; the platform matches, and degrades or rejects explicitly when a capability is absent.
*Test:* does the port force us to give up a capability that most backends have, merely because one lacks it? Then the port is wrong.
*Cost:* callers must handle capability absence, and the port is more complex than an intersection port. Accepted — the intersection approach is precisely what makes multi-provider abstractions useless in practice.

**P12 · Explicit over implicit. No magic.**
Dependencies are passed to constructors. Configuration is validated at construction and fails fast. No reflection-based dependency injection, no service locators, no global mutable state, no `init()` side effects, no ambient singletons.
*Test:* can you trace where a dependency came from by reading the code, without running it?
*Cost:* a verbose composition root. Accepted, gladly — that file being long and boring is a feature. It is the one place the whole system's shape is visible.

**P13 · No framework lock-in, including ours.**
The platform is a library and a set of services, not a framework that consuming code must be shaped by. Consumers call us; we call plugins through a versioned contract. We do not require consuming products to adopt our types in their domain layer.
*Test:* would a consumer have to restructure their application to adopt us? Would they have to rewrite it to leave?
*Cost:* we cannot make assumptions that a framework could exploit. Accepted.

### Group D — Operations

**P14 · Multi-tenancy is a structural invariant, not a filter.**
Tenant scope is not something a query remembers to apply; it is something the system makes structurally difficult to omit. An operation without tenant context MUST fail, loudly, rather than execute globally.
*Test:* can any data-access path be invoked without a tenant scope and still return rows? If yes, it is a vulnerability, not a bug.
*Cost:* ceremony on every data path and some query-planner flexibility lost to row-level security. Accepted without hesitation — cross-tenant leakage is the one failure from which an internal platform does not recover.

**P15 · Observable by construction.**
No component ships without traces, metrics, structured logs, and cost attribution. Observability is part of the definition of done, not a follow-up ticket.
*Test:* can you answer "why was this request slow, what did it cost, and which tenant paid?" from telemetry alone, without adding instrumentation?
*Cost:* real overhead and real storage spend. Managed by sampling policy, never by omitting instrumentation.

**P16 · Cost is a first-class resource, ranked with latency and correctness.**
Token spend is budgeted, attributed, limited, and alerted on with the same rigour as latency. Every LLM call is attributable to a tenant, product, feature, and request.
*Test:* can a runaway agent loop exceed its budget without being stopped? Can any spend be un-attributable?
*Cost:* budget checks on hot paths. Trivially accepted.

### Group E — Runtime contracts

These two are the mechanisms by which the preceding principles become structural rather than aspirational. P17 is how P1 is actually achieved; P18 is how P14 and P15 are actually enforced. Both are first-class architectural concepts, not implementation details.

**P17 · Capabilities are declared and discovered, never named.**
Everything a plugin contributes — a tool, an agent, a knowledge source, a workflow node, a memory provider, a validator, a policy, a prompt — is a **Capability** with a machine-readable descriptor, published to the **Capability Registry**. The runtime resolves capabilities by *requirement* ("something that can look up a record by identifier, is read-only, and the caller is permitted to invoke") — **never by identity** ("the `crm.lookup_customer` tool").

The planner ([08]) queries the registry at plan time and plans against whatever is available in that tenant, at that moment, for that principal. It has no compiled-in knowledge of any capability, and its behaviour changes when a plugin is installed without any core change.

*Test, three parts, all of which must pass:*
1. Does any core or planner code path contain a capability name, ID, or namespace literal?
2. Does installing, removing, or disabling a plugin require any change to core code or configuration outside the registry?
3. Can the planner produce a correct plan for a domain nobody on the platform team has heard of?

*Cost:* the planner cannot be hand-optimized for known capabilities, so we lose the accuracy that special-casing would buy. Capability descriptors must carry enough semantics for automated selection to work, which is genuinely hard and is the central design problem of [05] and [08]. Resolution adds a step on the planning path. **Accepted without reservation** — this is the load-bearing mechanism of the entire platform thesis (§3.2). A core that knows capability names is a core that knows domains, whatever its type signatures claim.

**P18 · Every runtime operation carries an `ExecutionContext`. It is mandatory, explicit, and derived — never global, never reconstructed.**

`ExecutionContext` is the single value threaded through every operation in the runtime — orchestrator stages, workflow nodes, agent steps, tool invocations, retrieval calls, memory operations, gateway calls, and plugin dispatch. It carries at minimum:

| Concern | Carries |
|---|---|
| **Identity** | Tenant ID, principal, granted scopes, product/feature attribution |
| **Correlation** | Request ID, run ID, turn ID, trace and span context, causation and correlation IDs |
| **Governance** | Deadline, remaining time budget, remaining token/cost budget, recursion depth, step count |
| **Facilities** | Logger (pre-bound to all correlation fields), tracer, metrics recorder, cost recorder |
| **Runtime access** | Memory handle scoped to this execution, capability resolver ([P17]) scoped to this tenant and principal |
| **Extensibility** | Typed metadata map for plugin- and stage-contributed values, with declared ownership |

*Rules:*
- It is **constructed exactly once**, at the system boundary (gRPC interceptor or event consumer), from authenticated input. It is never constructed mid-flight.
- It is **derived, never mutated in place**, when scope narrows — a sub-agent, a delegated tool call, a child workflow. Derivation narrows privilege and budget; it may never widen either.
- It is an **explicit parameter, not a bag of `context.Context` values.** `context.Context` carries cancellation and the deadline, as Go intends. `ExecutionContext` is passed alongside it and carries the facilities. Hiding a logger, a memory handle, or a capability resolver inside context values is untraceable action-at-a-distance and directly violates P12.
- Crossing a process boundary **serializes it** — gRPC metadata, event envelope, plugin call — and it is reconstituted and re-validated on the far side, never trusted blindly.

*Test:* can any runtime function be invoked without an `ExecutionContext`? Does any component reach for a package-level logger, a global tracer, or an ambient tenant? Does anything construct a fresh `ExecutionContext` rather than deriving one? Any "yes" is a defect.

*Cost:* every runtime signature carries two context parameters, which is more verbose than Go's usual single `ctx`. **Accepted** — it is what makes tenant isolation (P14), observability (P15), cost attribution (P16), and budget enforcement (P6) structurally guaranteed rather than individually remembered by each author. A component *cannot* forget the tenant when it is impossible to call the component without one.

**P19 · The runtime is configuration-driven and owns no tenant configuration.**

The runtime holds **no durable tenant configuration and no tenant secrets**. The consuming application is the system of record for everything that varies per tenant:

| The consuming application owns | The runtime does not have |
|---|---|
| Which AI providers and models a tenant may use, and in what preference order | A provider preference table |
| Provider credentials and API keys | A secret store, or any credential at rest |
| Prompt templates and their content | A prompt repository |
| Policies: content rules, safety thresholds, degradation preferences | A policy store |
| Capability grants and the tenant's grant ceiling ([ADR-0013]) | A permission table |
| Budgets, quotas, and limits per tenant | A quota table |
| Enabled plugins and pipeline composition per tenant | A per-tenant feature store |

All of it arrives through a single port — **`ConfigurationProvider`** — implemented by an adapter that calls the consuming application over gRPC. The runtime **pulls** configuration; it never reaches into a consumer's database, and it never asks a consumer to write into ours.

*Rules:*
- **The runtime MUST NOT connect to any consumer-owned datastore.** Not read-only, not "just for config", not ever. The only permitted paths to consumer-owned data are `ConfigurationProvider` and plugins.
- **Configuration is cached, never persisted.** A bounded, TTL'd, invalidatable cache in memory and Redis. It is not written to Postgres and does not survive a full cache flush — flushing it must cost latency and nothing else.
- **Secrets are memory-resident only**, never logged, never traced, never included in an error, never written to disk, and held for the shortest TTL of any configuration class.
- **Configuration has a defined staleness contract** ([01 §3.12]): fresh → stale-but-serving with a visible degradation signal → hard expiry. What happens at hard expiry depends on the configuration's class, per P8: **safety configuration fails closed** (grants, ceilings, policies); **enrichment configuration falls back to platform defaults** (model preference, retrieval tuning).
- **The runtime defines the contract; the consumer implements it.** A consuming application that cannot serve `ConfigurationProvider` cannot use the runtime. This is a real adoption cost, stated up front rather than discovered.

*Test:* does the runtime have a table, a config file, or an admin surface holding anything that varies per tenant? Does any connection string in the runtime point at a consumer-owned database? Either is a violation.

*Cost:* real and worth naming. Configuration moves onto the critical path of every turn, which forces a cache and its invalidation problem. It couples runtime availability to consumer availability in a way that a local config store would not — bounded by the staleness contract, but not eliminated. And it raises the bar to adopt the runtime: a consumer must implement and operate a service before their first turn.

**Accepted** — because the alternative is worse in a way that is easy to underestimate. A runtime-owned tenant config store makes us the operator of every consumer's admin surface, the custodian of their provider credentials, and a stakeholder in every one of their configuration schema changes. It is [ADR-0000 P1] violated through the back door: not business *logic* in the core, but business *operations* in the core, with the same coupling consequences.

**P20 · Behaviors bias reasoning. They never replace it.**

Consuming applications need to steer AI conduct without forking the platform or writing a plugin — "in this situation, prefer these capabilities, follow these instructions, restrict to this knowledge, escalate on this condition." The **Conversation Behavior Framework** is how they do it: declarative, tenant-owned **Behaviors** that are resolved per turn and fed into planning as *inputs and constraints*.

The framework is deliberately **not** an intent-classification system, and the distinction is the whole point:

| An intent system | The Behavior framework |
|---|---|
| Classifies input into one of N known intents | Evaluates triggers that may match zero, one, or many Behaviors |
| A matched intent *determines* the response | A matched Behavior *conditions* the planner's inputs |
| Unmatched input falls to a catch-all | Unmatched input proceeds to normal LLM-first planning — **the baseline is a complete, working system** |
| Coverage is the design goal | Coverage is irrelevant; Behaviors are exceptions to a working default |
| Adding a case means adding a branch | Adding a Behavior means adding a bias |

*The boundary against NG7, stated as a rule:* **a Behavior may constrain what the model is given and what it is allowed to do. It may not decide what the answer is.** Concretely, a Behavior may add instructions, narrow or widen the capability candidate set, scope knowledge, shape the required output structure, lower a budget, or escalate to a human. It may not compute a business outcome, branch on business data, or encode a domain decision — that is a plugin's job ([P1]).

*Rules:*
- **Behaviors are tenant configuration** ([P19]). The runtime stores none of them. They arrive through `ConfigurationProvider` and are resolved per turn.
- **Behaviors are domain-agnostic in the platform's model.** The platform's Behavior schema knows about triggers, conditions, instructions, capability filters, knowledge scopes, output contracts, escalation, and priority. It knows nothing about what any of them *mean*. A tenant may name their own capabilities in their own Behaviors; the platform may never name one ([P17] §3.7 of [02]).
- **Composition is deterministic and narrowing-biased.** Multiple Behaviors may activate. Conflict resolution is total and reproducible; denials always beat allowances; budget modifiers may only lower, never raise — the same one-directional rule as [P18].
- **The LLM remains in the loop by default.** A Behavior that short-circuits generation entirely is possible, but it is an explicitly-declared, separately-audited, non-default mode, and its usage rate is a tracked metric. **If that rate grows large, the platform has been turned back into a decision tree and the framework has failed** — recorded as a revisit trigger (§14.14).
- **Behavior evaluation is bounded** ([P6]): a cap on Behaviors per tenant, a cap on active Behaviors per turn, and a latency budget (§10.2). Trigger evaluation that cannot complete in budget yields the baseline rather than delaying the turn.
- **Behaviors are versioned artifacts with staged rollout and experiment assignment** (§9.1 V11). Assignment is **deterministic and stateless** — a hash of subject and experiment identity — so the runtime holds no bucket state, and assignment is reproducible from telemetry alone.

*Test:* remove every Behavior from a tenant. Does the system still work correctly, just less specifically? If no — if some Behavior was load-bearing for correctness rather than for steering — that Behavior is business logic in configuration, and belongs in a plugin.

*Cost:* a real one. The framework adds a resolution stage on the critical path, a configuration class, a composition semantics that must be specified exhaustively enough to be reproducible, and a genuine risk that consumers use it to rebuild the intent-tree chatbot we are explicitly not building. The test above and the short-circuit metric are the defences, and they are behavioural rather than structural — which makes this the weakest enforcement in this document, and worth watching.

**Accepted** — because the alternative is worse: without it, every consumer who needs conduct steering either forks behaviour into a plugin (turning a configuration concern into code) or pushes the platform to special-case their domain (falsifying §3.2). A declarative, domain-agnostic steering layer is the mechanism that lets the platform stay generic while consumers stay specific.

**P23 · Architecture is completed once; implementation is completed incrementally.**

The platform distinguishes two kinds of "done", and conflating them is how a phased delivery becomes a rewrite.

| | **Architecture Complete** | **Implementation Complete** |
|---|---|---|
| Covers | Ports, contracts, schemas, protocols, extension points, ADRs, invariants, versioning surfaces | Features actually delivered in a phase |
| Cadence | **Once, up front.** Amended only by superseding ADR | **Incrementally**, phase by phase |
| Test | Can a deferred feature be added **behind an existing interface**, with no contract change? | Does it work today? |
| Consequence of getting it wrong | **Redesign** — every consumer breaks | A feature ships later |

*The rule:* **a phase may leave an implementation behind an interface; it may never leave the interface itself unspecified.** Deferring `SupervisorTopology` is a scheduling decision. Deferring the *agent contract* is an architectural gap that will be filled ad hoc under deadline pressure.

*Rules:*
- **Every deferred capability is named in its owning document with an `Implementation scope` note** stating what ships now and what follows. A capability specified but silently unimplemented is worse than one honestly deferred, because consumers cannot tell which is which.
- **Ports, schemas, and wire contracts ship complete in P1** even when only one implementation exists behind them. A port with one implementation costs an interface; a port added later costs every caller.
- **Conformance suites are written against the full contract**, not the P1 subset — so a later implementation is admitted by passing an existing suite rather than by extending one.
- **Deferral is recorded, not assumed.** [ARCHITECTURE-REVIEW §7.2] holds the current phase scope; the owning document holds the contract.

*Test:* take any deferred feature. Can it be implemented without changing a published contract, a schema, a proto, or another component? If no, the architecture is not complete and the deferral is hiding a gap.

*Cost:* real. Interfaces with one implementation look like over-abstraction, and reviewers will say so. Conformance suites test behaviour nothing yet exhibits. Some ports will prove imperfect and need amending anyway.

**Accepted** — because the alternative is the failure mode this platform exists to avoid. A runtime whose extension points arrive after its first three consumers is a runtime whose extension points are shaped by those three consumers, which is [ADR-0000 §3.2]'s thesis lost by increments rather than by decision.

---

**P22 · A Capability is what can be achieved. A Tool is one way to achieve it.**

The two are separate concepts with separate registries, separate lifecycles, and separate binding times.

| | **Capability** | **Tool** |
|---|---|---|
| Answers | *What can be done* | *How it is done* |
| Nature | Declarative intent, semantically described | Concrete, strongly-typed, executable |
| Registry | Capability Registry ([05 §3.3]) — control plane | **Tool Registry** ([09 §3.2]) — execution plane |
| Consumer | **Planner** reasons over these | **Execution engine** resolves and invokes these |
| Cardinality | One capability | **Zero, one, or many tools** may fulfil it |
| Bound at | **Planning time**, and pinned ([§9.2 rule 7]) | **Execution time**, recorded on the invocation |
| Sourced from | Plugins and the platform | Plugins, platform built-ins, and compositions of other tools |

*Rules:*
- **The planner never selects a tool.** It produces capability-level intent. Choosing among implementations is an execution concern that depends on conditions the planner cannot know — which implementation is currently healthy, cheapest, or has a warm cache.
- **The execution engine never reasons about intent.** It receives a pinned capability requirement and resolves it to a concrete tool. It does not decide *whether* something should be done.
- **Tools are the platform's universal execution abstraction.** A model call, a vector search, an HTTP request, a plugin action, a workflow node, and a composed chain are all tools under one contract. There is no second execution mechanism.
- **Late tool binding is a feature, not an accident.** Because the capability is pinned but the tool is not, a failing implementation can fall back to an alternative implementation of the *same* capability without replanning ([09 §3.6.2]). This is the primary practical benefit of the separation.
- **Every resolved tool is recorded** on the invocation and in the run's `VersionSet`, so late binding never costs reconstructability ([§9.2 rule 4]).

*Test:* can the planner's output be executed by a different set of tool implementations tomorrow, with the same meaning? If no — if a plan encodes *how* rather than *what* — the separation has collapsed and the planner has become an execution engine.

*Cost:* two registries, two resolution paths, and a genuine conceptual burden — "capability" and "tool" are close enough in ordinary usage that people will conflate them, and every document must be disciplined about which it means. Anti-definitions in [02 §3.2] are the defence, and they are weaker than a compiler.

**Accepted** — because collapsing them costs more. A planner that selects concrete implementations cannot fall back without replanning, cannot be reasoned about independently of what is currently deployed, and produces plans whose meaning changes when a plugin is upgraded.

---

**P21 · There is exactly one tenancy model. Single-tenant is a cardinality of it, not a variant of it.**

The runtime must serve enterprise SaaS products with thousands of tenants and standalone single-tenant applications **with no architectural difference between them**. The mechanism is not a mode, a flag, or a compatibility layer — it is the absence of all three.

*The rule:* **the runtime has no concept of "single-tenant" or "multi-tenant."** It has tenants. A deployment where the tenant set has cardinality one is not a special case; it is the ordinary case with one member. Every operation carries a `TenantId` ([P14], [P18]); in a single-tenant deployment that value is a fixed constant, and nothing downstream can tell the difference — or is permitted to try.

*Rules:*
- **No component may branch on tenancy model.** No `if multiTenant`, no `SingleTenantMode`, no tenancy-conditional code path anywhere. A second code path is a second thing to test, and it is always the less-tested one that breaks.
- **`TenantId` is always present and never optional.** Not nullable, not empty, not "default" as a sentinel the code checks for. In single-tenant deployments it is a configured constant that flows through the identical path.
- **Tenancy model is expressed exactly once, in the composition root**, as the choice of `TenantResolver` adapter — claims-derived or fixed. That single wiring line is the whole of it. Nothing else in the system knows ([03 §6]).
- **Isolation mechanisms stay engaged regardless.** Row-level security, tenant-composed cache keys, tenant-scoped subjects, and registry scoping all remain active in single-tenant deployments. Disabling them "because there is only one tenant" would create the second code path this principle exists to prevent — and would make a later migration to multi-tenant a rewrite rather than a configuration change.
- **`ConfigurationProvider` serves both transparently.** The contract is identical; a single-tenant consumer's implementation may ignore the tenant argument entirely. The runtime never asks which kind of consumer it is talking to, and there is no capability negotiation on this axis.
- **Every feature works identically in both** — planner, behaviors, memory, capability registry, workflow, gateway, streaming, observability. A feature that requires multiple tenants to be meaningful, or that degrades when there is only one, is a design defect.

*Test:* set the tenant count to one. Does any code path change, any feature degrade, any isolation mechanism disengage, or any configuration key become meaningless? Then P21 is violated. Conversely: take a single-tenant deployment and add a second tenant. If that requires anything beyond configuration, P21 is violated in the other direction.

*Cost:* a single-tenant deployment pays for machinery it does not strictly need — RLS predicates that always match, tenant-composed cache keys, a tenant label on every metric that never varies, quota accounting for a tenant that cannot contend with anyone. The overhead is small but non-zero, and it is paid forever.

**Accepted, and the cost is worth naming precisely because it is tempting to avoid.** The obvious optimization — skip RLS when there is one tenant, drop the tenant predicate for a better query plan — buys a few percent and costs a permanently bifurcated codebase in which the single-tenant path is exercised by half the tests and the multi-tenant path by the other half. Worse, it makes "this customer now needs multi-tenancy" a migration project instead of a configuration change, which is exactly the flexibility this principle exists to preserve. One path, always exercised, is worth more than the overhead it costs.

---

## 6. Stability guarantees

We promise different things about different surfaces. Conflating them is how platforms become unchangeable. Every exported surface MUST be assigned a tier, and the tier MUST be discoverable from the surface itself (package path, proto package version, or manifest field).

| Tier | Surface | Promise | Breaking change policy |
|---|---|---|---|
| **T0 — Frozen** | Plugin contract wire format; proto wire encoding of `v1` packages | Never broken within a major version. A T0 break is a platform major version | New major version, shipped alongside, both supported through the deprecation window |
| **T1 — Stable** | Public gRPC API (`v1`); **the `ConfigurationProvider` contract**; plugin registration surfaces; event envelope schema; tool definition schema | Backward compatible within a major version. Additive change only | 12-month deprecation window, announced, with a migration path and telemetry showing remaining usage |
| **T2 — Evolving** | Internal ports between platform modules; internal event payloads; runtime *deployment* configuration schema (the operator-facing config of the runtime itself, not tenant configuration) | May change between minor versions with migration notes | 1 minor version of notice; automated migration where feasible |
| **T3 — Experimental** | Anything in an `alpha`/`beta` package or behind a feature flag | No guarantee. May change or vanish in any release | None. Use implies acceptance |
| **T4 — Internal** | Unexported code, private packages, generated artifacts | No guarantee, no notice, no support | None |

### 6.1 API surface classification

Every gRPC contract is **public** or **internal**, and the classification is carried in the proto package path itself ([04 §3.7], [ADR-0017]). It maps onto the tiers above rather than forming a parallel scheme.

| Class | Package shape | Tier | SDK generated | Compatibility |
|---|---|---|---|---|
| Public — inbound | `airuntime.v1` | T1 | Yes | Backward compatible for the life of `v1` |
| Public — outbound (consumer implements) | `airuntime.config.v1` | T1 | Yes, server stubs | **Additive only** |
| Public — plugin | `airuntime.plugin.v1` | T0 wire, T1 surface | Yes, plugin SDK | Frozen wire format; ABI range |
| Internal | `airuntime.internal.<module>.v1` | T2 | **Never** | None |

Two rules make this real rather than advisory: **internal packages are never code-generated into any SDK**, and **a public contract may not expose an internal type, transitively**. Both are machine-checked ([21 §6]).

### 6.2 Rules

1. **A surface's tier MUST be declared where a consumer can see it.** An undeclared surface defaults to T4 — no guarantee. Silence never implies stability.
2. **Promotion is one-way and deliberate.** T3 → T1 requires evidence: at least two independent consumers and one full release cycle without a breaking change. Nothing is promoted because it "seems settled".
3. **T1 and above break only through addition.** New optional field, new method on a new interface, new enum value with a defined unknown-value behaviour, new endpoint. Never a changed meaning, never a removed field, never a tightened constraint.
4. **Deprecation is observable.** A deprecated surface emits a metric identifying the caller. We do not remove anything while telemetry shows real usage, and we do not guess at usage.
5. **We break ourselves freely.** T2 and T4 churn is healthy and expected. Internal refactoring is not a compatibility event, and treating it as one is how systems ossify.
6. **`ConfigurationProvider` is the most expensive surface we own, and is treated accordingly.** It is the only contract *consumers implement for us* rather than call on us — so a break forces work on every consuming team simultaneously, on our schedule. It is additive-only in practice, not just in policy: new configuration classes arrive as new optional fields with defined absent-behaviour, never as new required methods.

---

## 7. Extension philosophy

**The rule: extend by contract, never by fork, never by special case.**

### 7.1 What extension means here

The platform ships with a fixed set of **extension surfaces** — points where behaviour is contributed rather than configured. Nine are planned ([05 §2]): tools, knowledge sources, prompts, agents, event handlers, memory providers, policies, workflow nodes, validators.

Adding a *new kind* of extension surface is an architectural decision requiring an ADR. Adding an *instance* of an existing surface is ordinary plugin work requiring nothing.

### 7.1.1 The Capability Registry

Every contribution across all nine surfaces is a **Capability**, and the **Capability Registry** is the single index of them. It is a first-class runtime component, not a plugin-loader implementation detail, and it is what makes P17 operational.

Its responsibilities:

| Responsibility | What it means |
|---|---|
| **Declaration** | Plugins publish capability descriptors at registration: kind, identity, semantic description, input/output schema, side-effect class, cost and latency hints, required permissions, dependencies, version |
| **Indexing** | Capabilities are indexed for *semantic* discovery, not just lookup by name — this is what lets the planner find "something that can do X" in a catalogue too large to fit in a prompt ([09 §4]) |
| **Scoping** | Every query is resolved against a tenant, a principal, and its granted scopes. Two callers querying the same registry see different catalogues, and this is enforced in the registry rather than filtered afterward (P14) |
| **Resolution** | Requirements in, ranked candidates out, with the versions pinned at resolution time (§9.2 rule 7) |
| **Lifecycle** | Capabilities appear and disappear as plugins load, drain, and unload. In-flight executions keep their resolved capabilities; new executions see the new catalogue ([05 §4]) |
| **Governance** | Permission checks, deny-by-default, and per-tenant enable/disable happen at resolution — before a capability is ever offered to a planner or a model, not after it is chosen |

Two consequences worth stating plainly, because they are what the concept buys:

- **The planner is domain-blind by construction.** It cannot reference a capability that does not come from the registry, so a new domain is a plugin installation rather than a platform release.
- **Authorization happens before selection, not after.** A capability the principal may not invoke is never presented to the model at all. This removes an entire class of prompt-injection escalation: the model cannot be talked into calling something it was never shown ([18 §4], [18 §7]).

The registry's full specification — descriptor schema, semantic indexing, conflict resolution, scoping, and the resolution algorithm — is owned by [05], with the planner-side query contract in [08 §4] and the tool-specific view in [09 §3–4]. If W2 shows it exceeds [05]'s scope, it graduates to its own numbered document; the concept's status does not depend on where it is written down.

### 7.2 Rules

1. **The core never knows which plugins are loaded.** No conditional logic anywhere in the core may depend on a specific plugin's presence, name, or version. Plugins are discovered, validated, and invoked uniformly.
2. **The extension contract is the same for everyone (P3).** If a first-party feature needs something the contract does not offer, we extend the contract — publicly — or we do not build the feature that way.
3. **Two real use cases before an extension point exists.** Speculative extensibility is a cost with no benefit: it is surface area we must support forever, designed against imagined requirements. One use case is a feature; two are a pattern.
4. **Extension points are additive and composable.** Registering a plugin never changes the behaviour of another plugin. Where two plugins contribute conflicting capabilities, resolution is explicit and deterministic ([05 §6]) — never load-order-dependent.
5. **A plugin's blast radius is bounded by construction (P6).** A plugin that crashes, hangs, leaks, or floods degrades its own capabilities and nothing else. This is why the isolation model is a foundational decision ([ADR-0002]) rather than an implementation detail.
6. **Configuration is not extension.** If behaviour varies by tenant, that is configuration. If it varies by domain, that is a plugin. Conflating them produces a config schema that slowly becomes a programming language.
7. **We are our own first plugin author, and we listen to that experience.** Friction we feel building a first-party plugin is friction every third party will feel, multiplied. It is a platform defect, not a thing to work around.

---

## 8. Backward compatibility policy

**Compatibility is a promise to a specific audience about a specific surface for a specific duration.** Anything less precise is not a promise.

### 8.1 Per-audience commitments

| Audience | Surface | Commitment |
|---|---|---|
| **Consuming products** | gRPC API `v1` (T1) | Compatible for the life of `v1`. `v2` ships alongside `v1`; both are supported for 12 months minimum after `v2` is generally available |
| **Consuming products** | `ConfigurationProvider` contract (T1) | **Additive only.** A consumer's existing implementation keeps working across every platform minor version. New configuration classes are optional fields with defined behaviour when absent, so a consumer may adopt them on their own schedule — never ours |
| **Plugin authors** | Plugin contract (T0/T1) | A plugin built against host API `N` runs unmodified on host `N` and `N+1`. Two minor versions of compatibility, minimum |
| **Operators** | Configuration schema (T2) | Config valid in `N` is valid in `N+1`, possibly with a deprecation warning. Removal requires two minor versions |
| **Data** | Persisted state — conversations, workflow histories, embeddings, event streams | Readable across all versions within a major. Migrations are online, reversible, and never require downtime |
| **Wire** | Event envelope, proto encoding (T0) | Forward and backward compatible within a major version. Old consumers tolerate new producers |

### 8.2 What counts as breaking

A change is **breaking** if a conforming consumer that worked before stops working, *or* continues to work with different semantics. The second is worse than the first: a loud break is a bug report, a silent semantic change is a production incident weeks later.

Explicitly breaking, and therefore requiring the full policy:
- Removing or renaming anything; changing a type; tightening validation; changing a default that alters behaviour; changing an error code or its retryability; changing ordering or delivery guarantees; changing the meaning of an existing field; making an optional field required.

Explicitly **not** breaking:
- Adding an optional field; adding a method to a new interface; adding an enum value where unknown-value handling is already specified; adding an endpoint; loosening validation; performance changes that preserve semantics; T2/T4 internal refactoring.

The exhaustive, mechanically-checkable table lives in [21 §5] and is enforced by breaking-change detection in CI. This section states the philosophy; that one states the rules.

### 8.3 The deprecation contract

Every deprecation MUST ship with, at announcement time: the replacement, a migration path, the removal date, and a metric identifying remaining callers. **A deprecation without a named replacement is a removal, and removals follow the removal policy.**

We do not remove a T1 surface while telemetry shows real usage, even past the window. The window is our commitment, not a countdown we enforce against consumers who are still migrating. We reach out instead.

### 8.4 The escape valve

Security vulnerabilities may break compatibility immediately, with disclosure. This is the only exception, and it MUST be documented as an ADR after the fact, including what the compatibility promise cost us in response time.

---

## 9. Versioning philosophy

**Independent surfaces version independently.** Lockstep versioning couples unrelated release cadences and forces meaningless version bumps, which teaches everyone to ignore version numbers.

### 9.1 The version surfaces

Eleven surfaces version independently. Each row states its scheme, what forces a bump, its compatibility obligation, and the document that owns it.

| # | Surface | Scheme | Bumped when | Compatibility obligation | Owner |
|---|---|---|---|---|---|
| V1 | **Platform release** | SemVer `MAJOR.MINOR.PATCH` | Any T0/T1 break (major); additive features (minor); fixes (patch) | Per §8 | Platform |
| V2 | **Plugin ABI** | Integer, monotonic (`abi=7`) | Any change to the host↔plugin contract: transport, handshake, envelope, lifecycle, or registration surface | Host supports a **range** `[N-1, N]` minimum; a plugin built for `N` runs unmodified on `N` and `N+1` | [05 §7] |
| V3 | **gRPC API** | Package version `v1`, `v2` | Incompatible API surface | Versions served **concurrently** from one deployment; `v1` supported ≥12 months after `v2` GA | [20 §11], [21 §4] |
| V4 | **Workflow definitions** | Per-definition integer, per tenant | Any change affecting in-flight instances: node graph, node semantics, input/output shape | In-flight instances **complete on the version they started**. Multiple versions execute side by side. Never a flag-day migration | [07 §10] |
| V5 | **Agent definitions** | Per-agent integer + content hash | Change to instructions, tool grants, model policy, guardrails, memory scope, or delegation rules | Running agent trees pin their version for the life of the run. Traces record the exact version that produced each action | [10 §4] |
| V6 | **Tool contracts** | Per-tool SemVer (`crm.lookup@2.1.0`) | Major: parameter/result schema break or semantic change. Minor: additive optional parameter. Patch: description, examples, cost hint | Multiple major versions may be registered simultaneously; callers bind to a **range**. A plan pins resolved versions at plan time | [09 §2] |
| V7 | **Prompt templates** | Content-addressed hash + mutable label (`support-triage@v4` → `sha256:…`) | **Every change, automatically.** Prompts are versioned artifacts, not configuration strings | **Authored and stored by the consuming application** (P19), supplied through `ConfigurationProvider`. The runtime hashes what it receives, pins the hash for the run, and records it on every completion. Rollout and rollback are the consumer's label moves; the runtime's obligation is that the hash is always recoverable from telemetry | [06], [ADR-0014] |
| V8 | **Memory schema** | Per-tier integer + migration chain | Change to the stored shape of working, conversation, long-term, knowledge, or summary memory | Readers tolerate **N-2**. Migration is online, lazy-on-read where possible, and reversible. Existing memory is never orphaned by a platform upgrade | [11 §11] |
| V11 | **Behavior definitions** | Per-behavior SemVer + content hash, with rollout stage and experiment arm | Any change to triggers, conditions, instructions, filters, output contract, or escalation | **Authored and stored by the consuming application** (P19, P20), supplied through `ConfigurationProvider`. Resolved and **pinned per turn**; a mid-turn config refresh never changes an in-flight turn's active Behavior set. Staged rollout and A/B arms are expressed in the definition; assignment is deterministic and stateless. Every turn records the resolved Behavior IDs, versions, hashes, and arms | [27], [ADR-0015] |
| V9 | **Event schema** | Per-type integer in the envelope | Payload change | Producers and consumers negotiate; old consumers tolerate new producers | [17 §9] |
| V10 | **Embedding model + index generation** | Provider model ID + generation counter | Model change requiring reindex | Old and new generations coexist during reindex; queries are pinned to a generation | [12 §6] |

### 9.2 Rules

1. **SemVer means what it says.** A major bump is a real break. We do not use major versions for marketing, and we do not smuggle breaks into minors.
2. **Version numbers are not a substitute for compatibility.** "It's a major version" does not license a gratuitous break; §8 still governs.
3. **Multiple versions run concurrently.** API `v1` and `v2` are served by the same deployment. Plugin host `N` and `N+1` are both accepted. Workflow definition `3` and `4` execute side by side. This is what makes migration incremental rather than a flag day.
4. **Every versioned artifact is identifiable at runtime.** Any trace MUST reveal the exact resolved version of **every** surface that contributed to a result — API version, plugin ABI and plugin version, tool contract versions, agent definition version, workflow definition version, prompt hash, memory schema version, and model ID. Without this, debugging an AI system is guesswork and auditing it is impossible (driver 4). This is a hard requirement on [23 §2], not an aspiration.
5. **Prompts are versioned artifacts, not configuration.** A prompt change alters model behaviour as surely as a code change. It is versioned, reviewed, evaluated against a golden set, and rolled out with the same discipline as code. This is one of the highest-leverage rules in this document and one of the most commonly ignored in the industry.
6. **We never require a synchronized upgrade** of platform, plugins, and consumers. Any such requirement is a design defect to be fixed, not a release note to be written.
7. **Resolution is pinned at decision time, not at execution time.** When a plan is built, an agent starts, or a workflow instance begins, the versions of every capability, prompt, and definition it will use are **resolved and recorded then**. A deployment mid-run never changes the artifacts a run is executing against. This is what makes long-running work reproducible and auditable (P9), and it is why V4–V7 all version per-instance rather than globally.
8. **The version matrix is owned, not emergent.** [A2 Versioning & Compatibility Policy] holds the authoritative compatibility matrix across all ten surfaces. Individual documents specify their own surface; none may unilaterally invent a scheme.

---

## 10. Performance philosophy

### 10.1 The governing observation

**In almost every request, the LLM dominates.** A provider call takes hundreds of milliseconds to tens of seconds. Everything the platform does around it — routing, retrieval, assembly, validation — should be a rounding error against that.

This has a liberating consequence and a dangerous one. Liberating: we can afford clean abstractions, extra hops, and defensive validation, because microseconds do not matter next to seconds. Dangerous: it is very easy to accumulate hundreds of milliseconds of sloppiness and never notice, because the LLM hides it.

So we set an explicit budget rather than trusting the noise floor.

### 10.2 The budget

| Metric | Target | Rationale |
|---|---|---|
| **Platform overhead per turn** (everything excluding provider and plugin time) | **p95 ≤ 100ms, p99 ≤ 250ms** | Must stay negligible against provider latency, and must be *measured* rather than assumed |
| **Configuration resolution** (P19) | p95 ≤ 5ms, and **≥ 99% cache hit rate** | Configuration is on the critical path of every turn. A cache miss costs a network round trip to the consumer; at scale that must be rare enough to be invisible in the overhead budget above |
| **Behavior resolution** (P20) | p95 ≤ 15ms including semantic trigger evaluation | Runs before planning on every turn. Over budget, the resolver yields the baseline rather than delaying the turn — a slow Behavior set degrades specificity, never latency |
| **Time to first token** | p95 ≤ provider TTFT + 150ms | TTFT is the dominant perceived-quality metric. Pre-LLM stages are the entire budget |
| **Retrieval (query → assembled context)** | p95 ≤ 300ms | On the critical path before the LLM call |
| **Tool dispatch overhead** (excluding tool execution) | p95 ≤ 20ms | Pure platform cost, repeated many times per agentic turn |
| **Stream event delivery** (produced → client) | p95 ≤ 50ms | Perceptible jitter destroys the feel of streaming |
| **Cost overhead** | ≤ 5% above raw provider spend | Retries, fallbacks, summarization, and reranking are the platform's own token spend and must be attributed and capped |

These are budgets, not aspirations. [23 §7] makes them SLIs; [24 §11] makes them regression gates. **A change that breaches a budget fails CI**, and the response is either to fix it or to amend the budget with a documented rationale — never to quietly accept it.

### 10.3 Rules

1. **Measure before optimizing; budget before building.** Both. A budget stated up front is what makes a later measurement actionable.
2. **Latency is decomposed, always.** "The request was slow" must resolve to a specific stage without adding instrumentation (P15). An unattributable millisecond is a hole in the design.
3. **p99 matters more than p50 here.** An agentic turn makes many sequential calls; tail latency compounds multiplicatively. Optimizing the median while ignoring the tail makes agents feel broken.
4. **Backpressure, never unbounded buffering.** A slow consumer slows its producer. It never causes unbounded memory growth (P6).
5. **Nothing blocking on the stream path.** Any work that can happen off the critical path — logging, cost accounting, memory extraction, audit, summarization, eval capture — happens asynchronously. The stream path does the minimum required for correctness.
6. **Caching is a correctness decision before it is a performance one.** Every cache must state its key composition (including tenant — P14), its invalidation rule, and its privacy implications. A cache that cannot state all three does not ship.
7. **Cost optimization is performance optimization.** Model selection, context trimming, prompt caching, and reranking economics belong in the same conversation as latency, ranked by driver 6.
8. **Concurrency is bounded and fair.** Shared resources — provider concurrency, worker pools, connection pools — are partitioned so no tenant can starve another (P14, [19 §7]).

### 10.4 What we deliberately do not optimize

- **Cold start** beyond a reasonable bound. This is long-lived server-side infrastructure, not a serverless function.
- **Memory footprint** at the expense of clarity. RAM is cheaper than debugging time.
- **Microsecond-level allocation tuning** in non-hot paths. It buys nothing against a 2-second LLM call and costs readability permanently.
- **Throughput at the expense of tail latency.** Batching that improves aggregate throughput while worsening p99 is the wrong trade for interactive AI (rule 3).

---

## 11. Consequences

**Positive**
- Scope disputes have a written answer, resolvable by any engineer without escalation (§4, §5).
- Every subsequent ADR starts from a ranked driver list, making decisions reproducible rather than personality-dependent.
- Compatibility promises are precise per surface and per audience, so we can move fast internally (T2/T4) while being genuinely trustworthy externally (T0/T1).
- Performance budgets exist before any code, so regressions are caught as breaches rather than discovered as complaints.
- The falsification test (§3.2) means we will find out early if the platform's core thesis is wrong.

**Negative — costs we are knowingly paying**
- The first consuming product will be slower to ship than if it built AI features directly. P1 and P3 will feel like bureaucracy precisely when velocity matters most, and the payoff arrives with the second and third products.
- Explicit wiring (P12), consumer-defined interfaces (P10), and hand-written mapping layers (P4) mean meaningfully more code than a reflective, convention-driven design.
- Capability negotiation (P11) is harder to design and harder to consume than a lowest-common-denominator interface.
- Streaming-first (P5) makes validation and error handling genuinely harder throughout, not just at the edge.
- Independent versioning (§9) means more version surfaces to track and a compatibility matrix to maintain.

**Risks accepted**
- **Over-abstraction.** Provider-agnosticism can produce interfaces so general they are useless. Mitigated by P11 and by the conformance suites in [24 §3], which make each abstraction prove it against real backends rather than against imagination.
- **Principle rigidity.** A principle set can outlive its correctness. Mitigated by §12 revisit triggers and a real amendment path — but we accept that some future decision will be harder than it needed to be because of a rule written today, before we knew better.
- **Thesis failure.** If the domain-agnosticism thesis (§3.2) is wrong, this is the wrong architecture. We accept that risk and instrument for it explicitly rather than hoping.

**Obligations created**
- [00 Vision] — must align with §3 and §4; this ADR governs on conflict.
- [03 Hexagonal §9] — must make P2 and P4 mechanically enforceable in CI, not review-enforced; must place `ExecutionContext` (P18) in the layer model and state its construction and derivation rules.
- [05 Plugin System] — must satisfy P3 and §7 in full; the extension surfaces in §7.1 are its scope, and the **Capability Registry (§7.1.1)** is its central specification.
- [08 Planner] — must query the registry and MUST NOT reference any capability by name (P17). Its DoD is now falsifiable against test 3 of P17.
- [09 Tool System] — tools are one capability kind, not a parallel mechanism. Tool discovery is registry discovery.
- [06], [07], [10], [11], [12], [14] — every operation signature must carry `ExecutionContext` and state what it reads, derives, and propagates (P18).
- [19 Multi-tenancy] — tenant isolation is enforced *through* `ExecutionContext` derivation and registry scoping, not by per-query discipline. Its "per-tenant configuration" section becomes **how configuration is fetched, cached, invalidated, and degraded** — never how it is stored (P19). It must additionally specify single-tenant deployment as cardinality one with no code-path difference (P21), and prove it with a test matrix run at both cardinalities.
- [03 Hexagonal §6] — must place the `TenantResolver` adapter choice at the composition root as the single expression of tenancy model (P21).
- [24 Testing] — must run the conformance and integration suites at **both tenant cardinalities** with identical expected results, which is the only real enforcement of P21.
- [01 §3.12], [ADR-0014] — own the `ConfigurationProvider` contract, its configuration classes, the caching and invalidation strategy, and the staleness contract.
- [18 Security] — must cover credential handling for secrets that transit `ConfigurationProvider`: memory-only residency, redaction, TTL, and the blast radius of a cache compromise.
- [14 AI Gateway] — provider selection and credentials are configuration, not platform state. Its routing policy is resolved per tenant, per request, from the provider.
- [27 Conversation Behavior Framework], [ADR-0015] — own the Behavior schema, trigger types, composition and conflict semantics, rollout and experiment assignment, and the enforcement of the P20 boundary.
- [08 Planner] — must consume the resolved Behavior set as *input*, and must remain correct and complete when that set is empty. A planner that requires Behaviors has violated P20.
- [23 Observability] — must expose the deterministic-short-circuit rate and Behavior activation distribution per tenant, which are the only detectors for §14.14.
- [20 gRPC §7], [17 §4] — must specify `ExecutionContext` serialization across process boundaries and its re-validation on receipt.
- [21 Protobuf §5] — must turn §8.2 into an exhaustive, machine-checked table.
- [23 Observability §2] — must make §9.2 rule 4 real: every trace reveals all ten resolved version surfaces.
- [23 Observability §7] — must make §10.2 into SLIs with alerts.
- [24 Testing] — must make §4.1 a CI gate, §10.2 a regression gate, and P17's three-part test an automated check.
- [A2 Versioning Policy] — owns the authoritative matrix across the ten surfaces in §9.1.
- **Every subsequent ADR** — must populate its `Governed by` field with the specific principles it is constrained by.

---

## 12. Alternatives rejected

### Alternative A — Batteries-included domain platform
Ship the platform with common domain models (customer, ticket, document, transaction) so products start faster.
**What it offered:** dramatically faster time-to-value for the first two or three products, and a genuinely nicer developer experience for the common case.
**Why rejected:** it makes the platform a stakeholder in every product's schema. Every domain model becomes a compatibility surface owned by a team that does not own the domain. The healthcare product's notion of "document" and the legal product's will diverge within a quarter, and the platform then owns both, forever, plus the divergence. It also directly falsifies §3.2 by construction.
**What would change our mind:** if after three consuming products, every one of them independently implements a near-identical plugin, that shared shape is evidence for a *shared plugin library* — never for core inclusion. The line is that the shared library is optional and versioned separately.

### Alternative B — Thin wrapper library, no platform
Publish a Go library of helpers — provider clients, retrieval utilities — and let each product compose its own orchestration.
**What it offered:** minimal ceremony, no runtime coupling, no platform team as a bottleneck, and no compatibility obligations at all.
**Why rejected:** it does not solve the actual problem. Tenant isolation, cost governance, audit, injection defense, and observability would each be reimplemented per product, inconsistently, with the security-critical ones done worst because they are least visible. Nothing operationally cross-cutting is possible: no shared rate limiting, no shared cost view, no centralized policy enforcement.
**What would change our mind:** if the consuming products turn out to have almost no shared operational requirements — different tenancy models, no shared cost governance, no shared compliance posture — then a library genuinely is the right shape and the platform is over-engineering.

### Alternative C — Adopt an existing framework (LangGraph, Temporal, or a commercial gateway) as the foundation
Build on an existing orchestration framework rather than assembling primitives.
**What it offered:** enormous head start, a battle-tested execution engine, and an existing community.
**Why rejected:** every candidate forces a decision we want to keep open. Python frameworks contradict the Go requirement outright and put a language boundary through the hottest path in the system. Temporal imports a heavy operational dependency and its programming model into every consumer ([ADR-0003]). Commercial gateways couple our cost governance and routing policy — both core platform responsibilities — to a vendor's roadmap. All of them contradict P13.
**What would change our mind:** where a framework can sit *behind* one of our ports rather than *above* our architecture, it is not a competitor but an adapter, and we should use it. That is exactly the shape [ADR-0003] preserves for Temporal.

### Alternative D — No philosophy document; decide as we go
Skip this ADR; let architecture emerge from decisions in context.
**What it offered:** no upfront cost, no risk of premature constraints, maximum flexibility while requirements are still unclear.
**Why rejected:** the decisions this document makes will be made regardless — implicitly, inconsistently, by whoever is in the room, under deadline pressure, and without a record. The specific failure is predictable: the first urgent domain-specific request gets accommodated because refusing it requires an argument nobody has time to construct, and P1 dies quietly in a sprint.
**What would change our mind:** nothing at this stage. The cost of writing it is one document; the cost of not having it compounds.

---

## 13. Reversibility

**This ADR is deliberately expensive to reverse, and that is its function.** A constitution that is cheap to change is not a constitution.

Reversal cost is not uniform, though:
- **§4 non-goals and P1** — effectively one-way. Reversing means every consuming product becomes a stakeholder in the core schema. Treat as permanent.
- **§6 stability tiers and §8 compatibility** — reversible only downward (promising less is a break; promising more is free). Promote carefully.
- **§5 principles** — individually amendable by superseding ADR, but each has downstream decisions built on it. Assume an amendment invalidates work.
- **§10 budgets** — cheaply adjustable with documented rationale. They are calibration, not law.

---

## 14. Revisit triggers

Concrete, observable conditions that justify reopening this ADR. Not "if requirements change".

1. **A core component genuinely requires business-domain knowledge** to function correctly, and no extension surface can express it (§3.2 falsification). — Revisit P1 and §4.
2. **Three or more consuming products independently build a near-identical plugin.** — Revisit §4 boundary and Alternative A, in favour of a shared optional plugin library.
3. **Plugin authors consistently bypass the contract** or request privileged access for legitimate reasons. — Revisit P3 and §7; the extension surface is inadequate.
4. **Platform overhead exceeds the §10.2 budget by 2× for two consecutive releases** without an identified fix. — Revisit either the architecture or the budget, explicitly.
5. **A T1 compatibility promise blocks a security fix or a necessary architectural change** more than once. — Revisit §6 tiering.
6. **Provider abstraction (P2/P11) demonstrably prevents using a capability that a majority of consumers need.** — Revisit the escape-hatch design in [14 §13].
7. **The platform has one consumer for more than 18 months.** — Revisit the entire premise. A platform with one consumer is a product with extra indirection, and Alternative B becomes correct.
8. **Cost overhead (§10.2) exceeds 10% of provider spend.** — Revisit the retry, fallback, and enrichment economics.
9. **Capability descriptors prove insufficient for automated selection** — the planner picks wrong capabilities at a rate that special-casing would fix. — Revisit P17's descriptor model in [05], *not* by admitting names into the planner. If the descriptor model cannot be made to work, the platform thesis is in question (trigger 1).
10. **`ExecutionContext` accumulates more than ~15 fields, or components routinely ignore most of it.** — Revisit P18's composition; it is becoming a god object and should be decomposed into narrower scoped views.
11. **Any two of the ten version surfaces (§9.1) must be upgraded in lockstep in practice**, despite being nominally independent. — The independence is fictional; revisit §9 and collapse them honestly rather than maintaining the pretence.
12. **`ConfigurationProvider` unavailability causes a runtime incident more than twice in a quarter**, or configuration cache hit rate falls below 99%. — Revisit P19's staleness contract and caching strategy, *not* P19 itself. Owning tenant configuration remains the wrong answer; a longer stale-serving window or a push-based refresh is the right one.
13. **Consumers consistently implement `ConfigurationProvider` incorrectly** — wrong staleness behaviour, leaked secrets, inconsistent grant ceilings. — The contract is too subtle. Revisit its shape and ship a reference implementation, per §7.7.
14. **Deterministic Behavior short-circuits exceed 10% of turns for any consumer**, or a consumer's Behavior count grows past the point where coverage rather than exception is evidently the design goal. — P20 has failed in practice: the framework is being used to rebuild an intent-tree chatbot. Revisit whether the short-circuit mode should exist at all, and whether Behavior count needs a hard cap rather than a soft one.
15. **Removing all Behaviors from a tenant breaks correctness** rather than reducing specificity (the P20 test). — Business logic has migrated into configuration. Revisit the Behavior schema to make the load-bearing construct inexpressible, and move it to a plugin.
16. **A tenancy-conditional code path is proposed and genuinely cannot be avoided** — most likely for a query-plan or storage-cost reason at scale. — Revisit P21's absolutism, but only with a measurement showing the cost is material, and only by making the difference an *adapter* choice rather than a branch in shared code.
17. **A single-tenant deployment's overhead from P21 exceeds 10% of platform overhead** (§10.2). — The uniform-path argument no longer pays for itself; revisit which isolation mechanisms must stay engaged at cardinality one.

---

## 15. References

- [PLAN.md](../PLAN.md) — documentation plan and the full ADR backlog
- [00 Vision](../00-vision.md) — the explanatory counterpart to this document (§0)
- [ADR-0002] Plugin isolation mechanism — implements P3, §7.5
- [ADR-0003] Own workflow runtime, not Temporal — implements P13, Alternative C
- [ADR-0004] NATS JetStream — implements driver 5, P2
- [ADR-0011] Capability Registry design — implements P17, §7.1.1
- [ADR-0012] ExecutionContext composition and propagation — implements P18
- [ADR-0013] Authorization boundary — the runtime does not own user authorization
- [ADR-0014] ConfigurationProvider contract and caching strategy — implements P19, NG11
- [ADR-0015] Conversation Behavior Framework design — implements P20; reconciles with NG7
- [ADR-0016] Single-tenant and multi-tenant compatibility — implements P21
- [ADR-0017] API surface classification — public vs internal contracts; extends §6.1
- [ADR-0018] Plugin distribution and marketplace
- [ADR-0019] Capability/Tool separation and the Tool Registry — implements P22
- External: *Documenting Architecture Decisions*, Michael Nygard · Kubernetes API change and deprecation policy · Go 1 compatibility promise · Temporal versioning model · RFC 2119
