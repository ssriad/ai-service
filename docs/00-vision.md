# 00 — Vision

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W0
> **Depends on:** [ADR-0000 Platform Philosophy](26-adrs/ADR-0000-platform-philosophy.md) — which governs on any conflict
> **Depended on by:** [01], and every document by inheritance
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document makes the **case** for the AI Runtime Platform: the problem it solves, who it serves, how we will know whether it worked, where it sits against existing systems, and how it gets adopted.

[ADR-0000] makes the **law**: principles, non-goals, guarantees, budgets. This document does not restate them.

**In scope:** problem statement and the cost of the status quo · consumers and their jobs-to-be-done · the platform thesis and how it could be proven wrong · prior-art positioning · success criteria with measurement · adoption strategy and the platform's reciprocal obligations · constraints · risks to the vision.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Architectural principles, non-goals, stability and compatibility guarantees, versioning, performance budgets | [ADR-0000] |
| System structure, components, planes, request lifecycle | [01] |
| Ubiquitous language and aggregates | [02] |
| Anything a reader could implement from | [02]–[25] |

> **Naming.** The platform is the **AI Runtime Platform**. The **AI Orchestrator** ([06]) is one subsystem within it. This document uses "the runtime" and "the platform" interchangeably for the whole; never "the orchestrator" ([ADR-0000 §0.1]).

---

## 2. The problem

### 2.1 What is actually happening

Multiple product teams are building AI features simultaneously across unrelated domains. Each one independently discovers that shipping an AI feature requires far more than calling a model API.

The sequence is consistent and predictable. A team calls a provider SDK directly and ships a demo in a week. Then production arrives, and with it: the provider rate-limits and they add retry. Retry storms and they add backoff. The provider has an outage and they add a fallback to a second provider — which has a different tool-calling format, so they write a translation layer. Conversations need history, so they add storage. History exceeds the context window, so they add truncation, then summarization. The model hallucinates facts, so they add retrieval. Retrieval needs embeddings, chunking, and a vector store. The feature needs to *do* things, so they add tool calling — and then argument validation, because the model passes malformed arguments. Then permissions, because a tool that reads any customer record is a data breach with extra steps. Then a bill arrives that nobody can attribute to a tenant. Then Security asks what happens when a user pastes instructions into a document that gets retrieved into a prompt.

**None of that is the product.** All of it is required to ship the product. A team that set out to build a triage assistant has instead built two-thirds of an inferior AI runtime, and it is now on the hook for maintaining it.

### 2.2 The cost of doing this N times

| Cost | Why it compounds |
|---|---|
| **Rebuild cost** | Each team spends an estimated 3–5 engineer-months on substrate before the first production feature. Linear in team count, and repeated on every significant iteration |
| **Divergent quality on invisible concerns** | Retry, streaming, and cost tracking get built well — their failures are visible. Prompt-injection defense, tenant isolation in retrieval, PII handling in prompt logs, and audit get built worst — their failures are invisible until they are catastrophic. **The severity ordering is exactly inverted from the attention ordering** |
| **Per-product migration** | Business logic coupled to a provider SDK and a vector client means a model or vector-store change is N independent projects. In an ecosystem where the frontier moves monthly, this is a permanent tax |
| **No cross-cutting leverage** | No shared cost view, no org-wide rate limiting, no central policy enforcement, no unified audit. Each is impossible when there is no shared substrate to put it in |
| **Compliance repeated per product** | A regulated product's audit, retention, and residency requirements get implemented from scratch, differently, each time — and reviewed from scratch, each time |
| **Improvements don't propagate** | One team solves streaming resumption well. Nobody else gets it. Every genuine advance stays local |

### 2.3 Why now

Three things make this the right moment, and they are the reason this is not premature platform-building:

1. **The pattern has stabilized.** Two years ago, "how do you build an AI feature" had no settled answer. Today the shape — plan, retrieve, remember, call tools, route models, stream, validate, observe — is consistent across products and across the industry's converging frameworks. There is a substrate to extract because there is now a repeated pattern to extract it from.
2. **The volatility is in the layers we would abstract, not the ones we would fix.** Providers, models, and vector stores churn monthly. The orchestration pattern above them does not. That is precisely the condition under which an abstraction pays: stable interface, volatile implementations.
3. **Adoption cost is lowest now.** Fewer products in production means fewer migrations. Every quarter of delay adds one more independently-built substrate to eventually reconcile.

Waiting longer does not produce better information; it produces more code to unwind.

---

## 3. The thesis

**The runtime is domain-independent and the domain logic is runtime-independent.**

The machinery required to run an AI feature is identical whether the domain is oncology, freight, or municipal permitting. What differs is entirely expressible as capabilities contributed by plugins: tools, knowledge sources, prompts, agents, event handlers, memory providers, policies, workflow nodes, and validators.

### 3.1 What makes this credible rather than wishful

Domain-agnosticism is claimed by nearly every platform and achieved by few. The usual failure is well understood: the abstraction holds until the second consumer arrives with a requirement the first didn't have, and the core absorbs it "temporarily."

Two mechanisms in [ADR-0000] are designed specifically against that failure, and they are the reason to believe this attempt is different:

**The Capability Registry ([ADR-0000 P17]).** Everything a plugin contributes is a Capability with a machine-readable descriptor. The runtime resolves capabilities **by requirement, never by identity** — "something that can retrieve a record by identifier, is read-only, and this principal may invoke" rather than "the customer lookup tool." The planner discovers what exists at plan time and plans against it.

The consequence is structural: the planner *cannot* be tuned for a specific domain, because it has no way to name anything in one. A new domain becomes a plugin installation rather than a platform release. This is the difference between domain-agnosticism as an architectural property and domain-agnosticism as a policy people are asked to remember.

**`ExecutionContext` ([ADR-0000 P18]).** Every runtime operation takes a mandatory, explicit context carrying tenant, principal, correlation, budgets, facilities, memory, and the tenant-scoped capability resolver. It is constructed once at the boundary and derived — narrowing privilege and budget, never widening — as scope narrows into stages, sub-agents, and delegated calls.

The consequence is again structural: a component cannot forget the tenant when it is impossible to call that component without one. Tenant isolation, cost attribution, and budget enforcement stop being things each author remembers and become things the type system requires.

**Statelessness with respect to tenant configuration ([ADR-0000 P19]).** The runtime holds no durable tenant configuration and no tenant secrets. Everything that varies per tenant is supplied by the consuming application through a single contract, `ConfigurationProvider`, called over gRPC and cached under a defined staleness contract.

| The consuming application is the system of record for | The runtime therefore has no |
|---|---|
| Which **AI providers and models** a tenant may use, and in what order | Provider preference table |
| **Provider credentials** and API keys | Secret store, or any credential at rest |
| **Prompt templates** and their content | Prompt repository |
| **Policies** — content rules, safety thresholds, degradation preferences | Policy store |
| **Capability permissions** and the tenant grant ceiling | Permission table |
| **Budgets, quotas, and limits** | Quota table |
| **Enabled plugins** and per-tenant pipeline composition | Feature store |

The consequence completes the pattern the other two mechanisms started. P17 keeps *domain meaning* out of the core. P18 makes *tenancy* impossible to forget. P19 keeps *tenant operations* out of the core — because a runtime that stores which model a tenant prefers, which prompts they use, and what their API keys are has quietly become the operator of every consumer's admin surface, and a stakeholder in every configuration schema change they ever make. That is [ADR-0000 P1] violated through the back door: not business logic in the core, but business *operations* in the core, with identical coupling consequences.

**The runtime pulls; it never reaches in.** It does not connect to any consumer-owned database — not read-only, not "just for configuration." The only paths to consumer-owned data are `ConfigurationProvider` and plugins. Both are contracts the consumer implements and controls.

**Steering without forking ([ADR-0000 P20]).** The fourth mechanism answers a question the first three leave open: how does a consumer make the AI behave *their* way, in *their* situations, without writing a plugin or asking us to special-case them?

The **Conversation Behavior Framework** is a declarative, tenant-owned layer of **Behaviors** — trigger, condition, and influence definitions supplied through `ConfigurationProvider` and resolved per turn. A Behavior can add instructions, narrow or widen which capabilities the planner considers, scope which knowledge is retrieved, constrain the shape of the output, lower a budget, or escalate to a human.

What it deliberately is **not** is an intent system. There is no classification into N known intents, no catch-all, and no coverage goal. Zero, one, or many Behaviors may match a turn; when none do, the turn proceeds through normal LLM-first planning, which is a complete working system on its own. **Behaviors are exceptions to a working default, not a decision tree that replaces it.**

The rule that keeps it honest, and its test: *a Behavior may constrain what the model is given and what it may do; it may not decide what the answer is.* Remove every Behavior from a tenant — if the system still works, just less specifically, the framework is being used correctly. If something breaks, that Behavior was business logic wearing configuration's clothes, and belongs in a plugin.

This is the mechanism that keeps the third pressure in §2.1 from becoming a platform change. A consumer who needs different conduct configures it; they do not fork us, and they do not ask us to learn their domain.

### 3.2 How we would know we were wrong

The thesis is falsified the first time a **core** component must know a business concept in order to function correctly — not "would be more convenient knowing," but *must know* ([ADR-0000 §3.2]).

That event is a design emergency with exactly two valid responses: the capability descriptor model is inadequate and must be extended, or the thesis is wrong and the platform is the wrong shape. Recording it as an ADR is mandatory in either case. **The response that is not available is the special case.**

We instrument for this deliberately rather than hoping. [ADR-0000 §14] lists eleven observable revisit triggers; three bear directly on the thesis:

- A core component genuinely requires domain knowledge that no extension surface can express.
- Three or more products independently build near-identical plugins — evidence for a shared *optional* plugin library, never for core inclusion.
- Capability descriptors prove insufficient for accurate automated selection, and the fix that would work is special-casing.

If any of these fires, we reopen the premise rather than quietly eroding it.

---

## 4. Consumers and jobs-to-be-done

Five distinct consumers. Each has a different definition of the platform being good, and conflating them produces a platform that satisfies none.

| Consumer | Their job | What they need from us | How they judge us | Their failure mode if we get it wrong |
|---|---|---|---|---|
| **Product engineer** (primary) | Ship an AI feature in their product | A clear integration surface, working defaults, no need to understand orchestration internals. **Must also implement and operate a `ConfigurationProvider` service** ([ADR-0000 P19]) | Time from zero to a working feature in production. Whether they can debug their own problems | Builds their own substrate again, or ships something they cannot operate |
| **Plugin author** (usually the same person, different hat) | Expose their domain's capabilities to the runtime | A contract they can implement without reading platform source; local testing; useful failure messages | Time to a working plugin. Whether the contract fits their domain without contortion | Fights the contract, or bypasses it — [ADR-0000 §7.7] treats this as our defect, not theirs |
| **Platform operator / SRE** | Keep it running, know what it costs | Meaningful health signals, per-tenant cost visibility, executable runbooks, predictable failure behaviour | Time to diagnose. Whether cost is attributable. Whether an incident is contained | Cannot distinguish "provider is slow" from "we are slow," and cannot answer who spent the money |
| **Security & compliance reviewer** | Approve it for regulated data | Documented threat model, provable tenant isolation, audit trail, honest residual-risk statements | Whether they can approve without reading the code. Whether claims survive scrutiny | Blocks adoption — correctly — because assurance is unavailable |
| **Platform team** (us) | Evolve it without breaking consumers | Clear boundaries, compatibility policy, freedom to refactor internals | Whether we can ship improvements without coordinating N teams | Ossification: every change needs everyone's agreement, so nothing changes |

### 4.1 The ranking, and why it matters

When these conflict, they are served in this order: **security reviewer → operator → plugin author → product engineer → platform team.**

This ordering is deliberate and occasionally uncomfortable. It says that a feature which would delight product engineers but cannot be operated safely does not ship. It says our own convenience ranks last. It is the ordering that keeps a platform trustworthy over years, and it derives from [ADR-0000]'s driver ranking — longevity over velocity.

The product engineer is the *primary* consumer by volume and the reason the platform exists; they are fourth in *conflict resolution*. Those are different things, and confusing them is how platforms become either unusable or unsafe.

---

## 5. Prior art

We are not inventing a category. We are assembling known-good ideas with one consistent bias: **take the primitive, reject the framework.**

| System | What we take, specifically | What we reject, and why |
|---|---|---|
| **Temporal** | Durable execution as a first-class concern; event-sourced history with replay-based recovery; explicit versioning of definitions so in-flight instances complete on the version they started ([ADR-0000 V4]) | The dependency itself ([ADR-0003]). Its operational weight is substantial, and adopting it pushes its programming model into every consumer. We build a narrower durable executor behind a `WorkflowRuntime` port |
| **LangGraph** | Graph-shaped control flow for agents; explicit, inspectable state; cycles as a first-class construct rather than an escape hatch | Python-centrism — a language boundary through the hottest path. And framework-shaped application code: LangGraph asks you to write your application *as* a graph. We keep the graph inside the runtime |
| **OpenAI Agents SDK** | Handoff as a named primitive rather than an emergent behaviour; guardrails as a structural part of agent execution; the insight that agent definitions are *artifacts* deserving versioning ([ADR-0000 V5]) | Single-provider assumption, which is disqualifying for a provider-agnostic runtime |
| **LiteLLM** | A normalized surface over many providers; routing, fallback, and cost tracking as gateway concerns rather than caller concerns | Lowest-common-denominator normalization, which makes provider-specific strengths unreachable. We use capability negotiation instead ([ADR-0000 P11]) with a documented escape hatch |
| **Pinecone SDK** | Namespace-based partitioning as the tenancy primitive; metadata filtering combined with vector search | Coupling to any one vector store. It sits behind a port with a conformance suite every backend passes ([13 §10]) |
| **Haystack** | Composable, *inspectable* retrieval pipelines — the ability to see why a document was retrieved is not optional in regulated domains | Heavyweight component abstractions that make simple pipelines verbose |
| **AutoGen** | Multi-agent conversation topologies; the demonstration that agent collaboration is genuinely useful, not just a demo | Unbounded emergent interaction with no termination guarantee. Every topology we support proves termination ([10 §7]) — this is a hard requirement, not a preference |
| **Kubernetes** | Declarative desired state; controllers reconciling toward it; **extension by API rather than by fork** — the single most important idea we are borrowing, and the direct ancestor of the Capability Registry | Its complexity budget. We are building one runtime, not a general control plane |
| **HashiCorp** (go-plugin, Terraform providers) | Out-of-process plugins over a versioned RPC contract; providers as *the* unit of extension; a plugin ABI versioned independently of the host ([ADR-0000 V2]) | — |

### 5.1 Where we deliberately diverge from all of them

**Nobody in this list treats the capability catalogue as dynamically discoverable and access-scoped at resolution time.** In every one of them, the set of tools available to a planner is assembled by the application author. That is workable when one team owns both the orchestration and the domain — and it is exactly what breaks when the platform team owns orchestration and other teams own domains.

The Capability Registry is our answer, and it buys a second thing beyond domain-agnosticism: **authorization happens before selection**. A capability the principal may not invoke is never shown to the model at all. This removes an entire class of prompt-injection escalation, because the model cannot be talked into calling something it was never presented with ([ADR-0000 §7.1.1]).

**The second divergence is the steering layer.** The systems above offer two options for changing AI conduct: write code (LangGraph, AutoGen, Agents SDK — conduct is expressed as application structure) or write prompts (everything else — conduct is expressed as text a developer edits). Neither is operable by the people who actually own conduct decisions, neither is versioned or A/B-testable as a first-class artifact, and both require a deploy.

The Behavior framework makes conduct a **declarative, versioned, staged-rollout, experiment-assignable configuration artifact owned by the consumer** — while keeping the LLM in the loop rather than degrading into the intent trees these systems were built to escape. The design risk is precisely that consumers use it to rebuild those intent trees; [ADR-0000 §14.14] makes that observable and reopens the decision if it happens.

---

## 6. Success criteria

Vague success criteria are how platforms avoid accountability. Each of these has a metric, a baseline, and a date. Where a baseline is unknown, measuring it is itself the first commitment.

### 6.1 Adoption and leverage

| # | Criterion | Metric | Baseline | Target |
|---|---|---|---|---|
| S1 | Products ship AI features faster than building their own substrate | Engineer-weeks from project start to first production AI feature | 12–20 weeks (estimated from current builds; **to be measured properly on the first adopter**) | ≤ 3 weeks by the second adopter |
| S2 | The platform is genuinely multi-consumer | Independent products in production on the runtime | 0 | 2 within 6 months of GA; 4 within 12 |
| S2a | The platform serves both deployment shapes | Products in production at tenant cardinality one **and** at cardinality many, with zero code-path difference between them | 0 | ≥1 of each within 12 months of GA. **The addressable set includes standalone applications, not only SaaS** ([ADR-0000 P21]) |
| S3 | Domain-agnosticism holds under load | Count of core changes required to onboard a new domain | — | **Zero.** Any non-zero count is a [ADR-0000 §3.2] falsification event, investigated as such |
| S4 | Plugin authorship is self-service | Median time for a team new to the platform to ship a working plugin, without platform-team help | — | ≤ 5 working days |
| S5 | Improvements propagate | Cross-cutting improvements (retry, caching, injection defense) reaching all consumers without per-product work | 0 — nothing propagates today | 100% of platform-layer improvements |

### 6.2 Operational quality

| # | Criterion | Metric | Target |
|---|---|---|---|
| S6 | Platform overhead stays negligible | Platform time per turn, excluding provider and plugin time | p95 ≤ 100ms, p99 ≤ 250ms ([ADR-0000 §10.2]) |
| S7 | Cost is attributable and controlled | Fraction of LLM spend attributable to tenant, product, feature, and request | 100%. Platform's own token overhead ≤ 5% of provider spend |
| S8 | Provider substitution is a config change | Engineering effort to add or switch a model provider | ≤ 3 days for a new provider; zero product-side change to switch |
| S9 | Failures are diagnosable | Fraction of latency incidents attributable to a specific stage from telemetry alone, without adding instrumentation | ≥ 95% |
| S10 | The runtime is available | Availability of the platform's own control path, excluding provider outages, which degrade rather than fail ([ADR-0000 P8]) | 99.9% initial |

### 6.3 Trust

| # | Criterion | Metric | Target |
|---|---|---|---|
| S11 | Tenant isolation holds | Cross-tenant data exposure incidents | **Zero, permanently.** This is the one metric with no acceptable non-zero value |
| S12 | Regulated adoption is possible | Products in regulated domains approved by security review without core changes | ≥ 1 within 12 months of GA |
| S13 | Compatibility promises are kept | Unplanned breaking changes to T0/T1 surfaces | Zero |
| S14 | Every action is reconstructable | Fraction of production actions where the full resolved version set — plugin ABI, tool contracts, agent definition, workflow definition, prompt hash, model — is recoverable from telemetry | 100% ([ADR-0000 §9.2 rule 4]) |

### 6.4 The anti-metrics

Deliberately **not** success criteria, because optimizing them produces the wrong platform:

- **Feature count.** A larger surface is a larger maintenance and compatibility burden. Fewer, better-specified capabilities is the goal.
- **Lines of code, or plugin count.** Both measure activity, not value.
- **Internal adoption mandated by policy.** A platform teams are forced onto is a platform whose problems stay invisible. **If teams would not choose it, it is not good enough yet** — that is signal, not insubordination.
- **Model benchmark scores.** We are a client of models, not a producer ([ADR-0000 NG3]). Their quality is not ours to claim.

---

## 7. Adoption strategy

A platform with one consumer is a product with extra indirection ([ADR-0000 §14 trigger 7]). Adoption is not marketing; it is the mechanism by which the design gets validated or refuted.

### 7.1 Sequence

| Phase | Goal | Exit criteria |
|---|---|---|
| **P0 — Design** (current) | Documented architecture that another engineer can implement | Documents 00–26 approved |
| **P1 — Walking skeleton** | One narrow path end to end: gRPC in → orchestrator → registry resolution → gateway → provider → streamed response, with tenancy, tracing, and cost from day one | A single turn works end to end, with full telemetry, in one tenant. **No feature breadth** |
| **P2 — First consumer** | One real product ships one real feature. We deliberately over-support them and record every friction point | Feature in production. Friction log written up and triaged as platform defects |
| **P3 — Second consumer, unrelated domain** | **The real test of the thesis.** A domain sharing nothing with the first | Feature in production with **zero core changes** (S3). Any core change is a falsification event |
| **P4 — Self-service** | A team onboards without our involvement | A plugin shipped by a team we did not help (S4) |
| **P5 — General availability** | T1 stability commitments become binding | Compatibility policy in force; deprecation tooling live |

**P3 is the phase that matters.** P1 and P2 prove the platform works. Only P3 proves it is a *platform* rather than one product's infrastructure with aspirations. The second consumer should be chosen for *maximum* domain distance from the first, not minimum — an easy second adopter tells us nothing.

### 7.2 What we owe early adopters

Adopting an unproven internal platform is a real risk, taken on our behalf. The reciprocal obligations are explicit:

1. **Their timeline is our timeline.** If the platform blocks them, that is our incident, at our priority.
2. **Friction is our defect, not their inexperience** ([ADR-0000 §7.7]). Every workaround they invent is a platform gap logged as such.
3. **An exit path exists.** Their business logic lives in their plugin, which they own. If the platform fails them, they keep their domain code and lose only the substrate — the thing they would otherwise have had to build anyway.
4. **No lock-in through their domain model.** We never require them to adopt our types in their domain layer ([ADR-0000 P13]).
5. **Direct access.** No ticket queue between an early adopter and the platform team.
6. **A reference `ConfigurationProvider` implementation.** P19 puts real work on the consumer before their first turn — implementing and operating a gRPC service. We ship a reference implementation and a conformance test suite so that work is a day, not a sprint. A contract consumers implement *for us* is a contract we are obliged to make easy ([ADR-0000 §7.7]).

### 7.3 What we will not do to drive adoption

- **Mandate it.** See §6.4.
- **Absorb their domain logic to make onboarding easier.** This is the single most tempting shortcut available and the one that kills the platform ([ADR-0000 P1]). It will be requested, sincerely and urgently, and the answer is a better capability descriptor or a better extension surface — never a core change.
- **Promise stability we cannot hold.** Pre-P5, surfaces are explicitly T2/T3 ([ADR-0000 §6]). Early adopters are told plainly that things will move, rather than discovering it.

---

## 8. Constraints

| Constraint | Source | Negotiable? |
|---|---|---|
| **Go 1.24+** | Org standard; ecosystem fit for concurrent, streaming, long-running services; single-binary deployment | **No.** Foundational — it shapes the plugin model, the concurrency model, and the deployment story |
| **gRPC + Protobuf** | Typed contracts, native streaming, cross-language clients, mature tooling | **No** for internal and platform-facing surfaces. An HTTP/JSON edge is a separate question ([20 §10]) |
| **PostgreSQL, Redis, object storage** | Existing operational competence; pgvector makes Postgres serve double duty ([ADR-0006]) | Largely fixed. Additional stores need justification against operational cost |
| **NATS JetStream** | [ADR-0004] | Decided. Kept replaceable behind a port ([ADR-0000 P2]) |
| **Own durable workflow runtime** | [ADR-0003] | Decided. **No Temporal dependency is to be introduced** |
| **Kubernetes-ready** | Target deployment environment | **No** |
| **Provider-agnostic** | [ADR-0000 P2] | **No.** Foundational |
| **Tenant-scoped from day one** | [ADR-0000 P14]. Retrofitting tenancy is not realistically possible | **No** |
| **Identical in single-tenant and multi-tenant deployments** | [ADR-0000 P21]. A standalone application is a deployment with one tenant, not a different product | **No.** Any tenancy-conditional code path is a defect |
| Which providers ship first | Consumer demand | Yes — sequencing only, not the abstraction |
| Which vector backends ship first | Consumer demand; pgvector is the default ([ADR-0006]) | Yes — sequencing only |

---

## 9. Risks to the vision

Distinct from technical risks (owned by [01]–[25]) and from decision risks (owned by individual ADRs). These are the ways the *vision* fails.

| # | Risk | Why it is credible | Early signal | Mitigation |
|---|---|---|---|---|
| R1 | **Second-system over-engineering.** We build for imagined generality and ship nothing usable | Twenty-seven architecture documents before a line of code is a real exposure, and naming it here is the honest thing to do | P1 slips repeatedly; documents grow while nothing runs | P1 is a deliberately narrow walking skeleton. [ADR-0000 §7.3]: two real use cases before any extension point exists. Documents specify contracts, not implementations |
| R2 | **Domain leakage under deadline pressure.** The first urgent domain-specific request is accommodated "temporarily" | This is how nearly every internal platform has died, and it always arrives as a reasonable, specific, urgent request | Any core change to onboard a domain (S3) | The banned-noun CI gate ([ADR-0000 §4.1]); P17 making names structurally unavailable to the planner; falsification treated as an emergency |
| R3 | **Single-consumer capture.** The platform quietly becomes one product's infrastructure | The first consumer is present, vocal, and has deadlines. The second is hypothetical | 18 months with one consumer ([ADR-0000 §14 trigger 7]) | P3 gated on an unrelated domain with zero core changes. S2 and S3 tracked from the start |
| R4 | **Abstraction that abstracts nothing useful.** Provider-agnosticism yields a surface too weak to build on | The standard failure of multi-provider abstractions, visible across the ecosystem | Consumers routinely need the escape hatch | Capability negotiation over intersection ([ADR-0000 P11]); conformance suites that test abstractions against real backends ([24 §3]); a documented escape hatch rather than a pretence |
| R5 | **Capability descriptors are not expressive enough.** The planner selects badly, and the fix that works is special-casing | This is genuinely hard and is the newest, least-proven idea in the design | Planner accuracy below target; recurring pressure to hardcode | [ADR-0000 §14 trigger 9]: fix the descriptor model, never the planner. If the descriptor model cannot be made to work, the thesis is in question — which is the correct conclusion, not a failure to route around |
| R6 | **The ecosystem obsoletes us.** A provider ships an orchestration layer that does this well enough | Providers are actively moving up the stack, and this is a real possibility rather than a defensive dismissal | A provider offering matches our capabilities *and* is genuinely provider-agnostic | Our differentiators are the ones a provider structurally cannot offer: multi-provider neutrality, org-wide cost and policy governance, tenancy, and audit. If a neutral offering genuinely matches those, adopting it behind our ports is the correct outcome — the ports exist precisely so that is a possible answer rather than an existential one |
| R7 | **Platform team becomes the bottleneck.** Every product change needs us | The classic failure of centralized platforms | Plugin work routinely blocked on platform-team capacity | Self-service is a gated phase (P4) with a metric (S4), not an aspiration. First-party plugins get no privileged path ([ADR-0000 P3]), so we feel the friction first |
| R8 | **Availability coupling through `ConfigurationProvider`.** A consumer's config service degrades and takes their AI features with it | Configuration is on the critical path of every turn, and it now lives outside our failure domain | Runtime incidents traced to consumer config-service availability; cache hit rate below 99% | The staleness contract ([01 §3.12]): serve fresh, then serve stale with a visible degradation signal, then fail closed only for safety-class configuration. **This is a real cost of P19, not a solved problem** — it is bounded, not eliminated, and [ADR-0000 §14 trigger 12] reopens the caching strategy if it bites twice in a quarter |
| R10 | **The Behavior framework becomes the intent tree it was built to avoid.** Consumers add Behaviors until coverage, not exception, is the design goal — and the LLM becomes a formatter for a decision tree | It is the path of least resistance for teams migrating from an existing chatbot, and every individual Behavior will look reasonable | Deterministic short-circuit rate above 10% of turns; Behavior count growing without bound; the P20 removal test failing | [ADR-0000 §14.14–15] make both observable and reopen the design. **The enforcement here is behavioural, not structural — the weakest in the platform**, and it is named as such rather than assumed solved |
| R9 | **Adoption friction from the `ConfigurationProvider` obligation.** Teams balk at implementing a service before writing a single prompt | It is genuine upfront work, imposed before any value is delivered | First-consumer onboarding stalls on config-service work; S4 (5-day plugin authorship) missed | §7.2 obligation 6: a reference implementation and conformance suite shipped before P2. If teams still balk, the contract is too heavy and gets simplified — the obligation is ours to make cheap |

---

## 10. Open questions

| # | Question | Impact if wrong | Resolved in |
|---|---|---|---|
| ~~Q1~~ | ~~Which product is the first consumer (P2), and which is the deliberately-distant second (P3)?~~ | — | ✅ **Resolved 2026-07-23.** First consumer: **TNT AI CRM**. Second: a deliberately different domain — **HR or Healthcare** — chosen for maximum domain distance to make P3 a real test. Final selection of the second is due before P2 completes |
| Q2 | What is the *actual* baseline for S1? The 12–20 week figure is an estimate | Success is unmeasurable against an invented baseline | Measure on TNT AI CRM; correct S1 then |
| ~~Q3~~ | ~~Is there an existing org-wide policy/authorization service the runtime should integrate with?~~ | — | ✅ **Resolved 2026-07-23.** The runtime **does not own user authorization**. Applications remain the source of truth for users, roles, and permissions. The runtime authenticates the *calling application* and enforces *capability-level* authorization from trusted claims it verifies but does not compute. See §3.9 of [01] and [ADR-0013] |
| Q4 | Are there hard data-residency requirements from any near-term consumer? | Regional partitioning is architectural, not configurable, and is very expensive to retrofit | [19 §9], but flagged now because it affects [01] and [04] |
| Q5 | What is the expected scale envelope — tenants, concurrent conversations, knowledge corpus size — within 12 months? | Order-of-magnitude errors change the topology decision in [ADR-0001] and the vector default in [ADR-0006] | [04], [22 §12]; a rough envelope is needed by W1 |

Q1 and Q3 are resolved. Q2, Q4, and Q5 remain open and do not block [01]; Q4 and Q5 should be answered during W1, since both affect [04] and [22].

### 10.1 The ownership boundary, consolidated

Three decisions now define one coherent boundary. The runtime is the *execution* substrate; the consuming application remains the *system of record* for everything about its own tenants.

| Concern | System of record | Runtime's role |
|---|---|---|
| Users, roles, permissions | Consuming application | Verifies signed claims; enforces capability-level authorization ([ADR-0013]) |
| Providers, models, credentials | Consuming application | Resolves per request via `ConfigurationProvider`; caches; never persists ([ADR-0000 P19]) |
| Prompts, policies, budgets, grants | Consuming application | Same |
| **Behavior definitions** — triggers, conditions, instructions, capability filters, knowledge scopes, escalation rules, rollout stage, experiment arms | Consuming application | Resolves and pins them per turn; composes them deterministically; feeds them to the planner as input ([ADR-0000 P20]). Stores none of them |
| Business domain data | Consuming application | Never touches it, except through plugins the consumer authors ([ADR-0000 P1]) |
| Conversations, runs, workflow history, memory, embeddings | **Runtime** | These are execution state — the runtime's own domain, not the consumer's |

The dividing line is clean and worth stating as a rule: **the runtime owns what it produces; the consumer owns what it configures.**

### 10.2 Consequences of the Q3 resolution

The authorization boundary is now fixed, and it is a significant simplification with a real obligation attached:

- The runtime has **no user table, no role model, and no permission store**. It never resolves what a user is allowed to do. [ADR-0000 NG9] already excluded identity provision; this extends the exclusion to authorization.
- The runtime authenticates the **calling application** and verifies a **signed claim set** the application asserts on behalf of its user. It trusts those claims within a ceiling it enforces itself.
- Capability-level authorization — may *this caller* invoke *this capability* — remains the runtime's responsibility and is enforced at registry resolution, before a capability is ever offered to a model ([ADR-0000 §7.1.1]).
- The obligation this creates: **the runtime's security posture is bounded by the correctness of its consumers' claim assertions.** That is an honest, stated limit, not a gap to paper over. [01 §3.9] specifies the grant ceiling that bounds the damage, and [18] owns the full residual-risk analysis.

---

## 11. References

- [ADR-0000 Platform Philosophy](26-adrs/ADR-0000-platform-philosophy.md) — the normative counterpart; governs on any conflict
- [ADR-0003] Own workflow runtime, no Temporal · [ADR-0004] NATS JetStream · [ADR-0006] pgvector default · [ADR-0011] Capability Registry · [ADR-0012] ExecutionContext
- [PLAN.md](PLAN.md) — documentation plan and sequencing
- [01 Architecture] — the structural counterpart to this document
- External: Temporal · LangGraph · OpenAI Agents SDK · LiteLLM · Haystack · AutoGen · Kubernetes API extension model · HashiCorp go-plugin

---

## Definition of done

**A product team can decide whether to adopt the platform from this document alone** — they can see the problem it solves, what it will and will not do for them, what adopting it costs and obligates, and how its success is measured.

Secondary bar: **this document contains no normative rule not already in [ADR-0000]**. Any rule found here that is not there is either a duplicate to delete or a gap in the constitution to fix.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Scoped as the explanatory counterpart to ADR-0000 | Pending |
