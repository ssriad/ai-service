# AI Runtime Platform — Architecture Documentation

A domain-agnostic, provider-agnostic, plugin-first **runtime** for AI workloads, written in Go. It owns conversation, planning, memory, retrieval, tool calling, workflow, agents, model routing, and streaming. It owns no business domain — every domain concept enters through a plugin, and every capability enters through the **Capability Registry**.

> **⚠️ [ARCHITECTURE-REVIEW.md](ARCHITECTURE-REVIEW.md) — implementation readiness review.** Verdict: architecture sound; P1 scope reduced by **implementation deferral, not architectural reduction** ([ADR-0000 P23]). F1 and F2 are **fixed**. Remaining blockers are the **W6a pre-implementation deliverables**: A5 data model · A6 capability descriptor schema · A7 error taxonomy · A8 local dev guide · 25 · 20/21 — plus the **capability descriptor spike**, which must complete before any planner code.

**Start here:** [ADR-0000 — Platform Philosophy](26-adrs/ADR-0000-platform-philosophy.md), the constitution every other document is subordinate to. Then [PLAN.md](PLAN.md) — the documentation plan, document tree, sequencing, and per-document briefs.

### Naming

The platform is the **AI Runtime Platform**. The **AI Orchestrator** ([06]) is one subsystem within it — the component that executes a turn through a pipeline. Never use "orchestrator" or "orchestration platform" to mean the whole system; the runtime is strictly larger than the orchestrator, and also contains the workflow engine, capability registry, agent framework, memory subsystem, AI gateway, plugin host, and event bus.

### Settled foundational decisions

- Durable workflow execution is **built in-house** behind a `WorkflowRuntime` port — **no Temporal dependency** ([ADR-0003]).
- The message broker is **NATS JetStream** ([ADR-0004]).
- Capabilities are **discovered, never hardcoded**. The planner queries the Capability Registry; it never references a named tool ([ADR-0000 P17], [ADR-0011]).
- Every runtime operation carries a mandatory **`ExecutionContext`** ([ADR-0000 P18]).
- **The runtime does not own user authorization.** Applications are the source of truth for users, roles, and permissions; the runtime authenticates callers, verifies asserted claims against a tenant grant ceiling, and enforces capability-level authorization only ([ADR-0013], [01 §3.9]).
- **Every convention declares its enforcement gate.** Compiler, linter, test — or a seven-item review checklist that is capped and expected to shrink. When a convention has no gate, add one rather than a checklist item ([25], [ADR-0038]).
- **Errors are structured data with no free-text field** — content leakage is a compile-time impossibility, not a review discipline ([A7], [ADR-0037]).
- **Capabilities are selected by a closed action verb, opaque effect symbols, and natural language — never by name.** The descriptor schema ([A6]) is a **candidate until its validation spike passes**; no planner implementation begins before it ([ADR-0036]).
- **Architecture is completed once; implementation incrementally.** Every port, contract, and extension point ships in P1; implementations follow behind them ([ADR-0000 P23], [ADR-0035]).
- **Injection and jailbreak affect what the model *says*, not what it can *do*.** Capabilities are filtered before presentation and re-authorized at invocation, so a successful injection cannot reach an action the principal could not already take ([18], [ADR-0034]).
- **Correlation is structural, not disciplined.** One Run ID reconstructs an entire execution across traces, metrics, logs, audit, cost, events, and the graph — because `ExecutionContext` makes an uncorrelated signal unconstructible ([23], [ADR-0033]).
- **The platform is not event-sourced.** The Execution Graph is authoritative; the Event Bus is a derived distribution mechanism published via the transactional outbox. Broker loss costs distribution, never state ([17], [ADR-0032]).
- **Streaming is graph-projected, totally ordered per run, and resumable from any pod.** Pattern-class redaction is streaming-compatible at zero added latency; whole-output transforms force a declared buffer/retract/refuse choice ([16], [ADR-0031]).
- **Provider adapters are the compatibility boundary.** Capabilities are declared, verified against real credentials at startup, and demoted at runtime when they fail. Removing a provider means deleting one package ([15], [ADR-0030]).
- **The AI Gateway routes to *models*, not providers** — via a third level, Deployments, so failover within a model is transparent while a fallback to a different model is reported as degradation ([14], [ADR-0029]).
- **The Vector Layer is storage infrastructure, not a retrieval engine.** A superset port with capability negotiation — never provider checks — and one conformance suite every adapter passes, pgvector included ([13], [ADR-0028]).
- **Knowledge is a platform, not a RAG wrapper.** Source-agnostic ingestion, separate vector/lexical/metadata/graph indexes, versioned embedding generations with safe migration, and retrieval usable with no model involved ([12], [ADR-0027]).
- **Memory is knowledge captured from execution, never application state.** Six layers with independent retention and indexing; consumers cannot write it; every memory traces to the Execution Graph node that produced it ([11], [ADR-0026]).
- **An Agent is a runtime persona, not an execution engine.** Agents are configuration over the existing runtime — activation is a Run, delegation is a child Run, selection is capability resolution. **No agent-specific execution path exists** ([10], [ADR-0025]).
- **Planning narrows deterministically, then reasons probabilistically.** Behaviors → policies → capability discovery filter the space *before* the model plans, so an unauthorized or unaffordable capability is never presented and a hallucinated one cannot survive validation ([08], [ADR-0023]).
- **Workflows are durable execution graphs defined as data, not code** — which removes user-code non-determinism from replay by construction, and makes AI-generated workflows possible. The engine is general-purpose infrastructure, reusable by non-AI workloads ([07], [ADR-0022]).
- **The orchestrator is a deterministic execution engine, not an agent.** Sixteen composable stages around a five-component closed core; every run produces an immutable **Execution Graph** for audit, replay, and debugging; five execution modes share one engine ([06], [ADR-0021]).
- **A Capability is what can be achieved; a Tool is one implementation of it.** Two registries: the Capability Registry (planning, *what*) and the Tool Registry (execution, *how*). Capability pinned at planning; tool resolved at execution, enabling fallback without replanning ([ADR-0000 P22], [ADR-0019], [09]).
- **Plugins are extensions, not integrations.** Self-describing, hot-pluggable, sandboxed, version-isolated with per-run pinning. The SDK is the primary developer experience; distribution is marketplace-ready via a `PluginSource` port ([05], [ADR-0002], [ADR-0018]).
- **Conduct is steered by declarative, tenant-owned Behaviors**, not by intent classification. Zero Behaviors is the normal, fully-functional case; a Behavior biases planning and may never decide the answer. Its condition language is **total and non-Turing-complete by construction** ([ADR-0000 P20], [ADR-0015], [ADR-0024], [27]).
- **One tenancy model at any cardinality.** Single-tenant is a deployment with one tenant, not a mode — no tenancy-conditional code path exists, and isolation stays engaged either way ([ADR-0000 P21], [ADR-0016], [01 §3.10.1]).
- **The runtime owns no tenant configuration or secrets.** Providers, models, credentials, prompts, policies, grants, and budgets are supplied by the consuming application over gRPC through `ConfigurationProvider`, cached under a staleness contract. The runtime connects to no consumer-owned datastore ([ADR-0000 P19], [ADR-0014], [01 §3.12]).
- **Every gRPC contract is public or internal**, carried in its proto package path. Public contracts are stable and SDK-generated; internal contracts carry no promise and never appear in an SDK. Internal components are never exposed directly ([ADR-0017], [04 §3.7]).
- Deployment is **one binary in four run modes** — `api`, `workflow`, `consumer`, `ingest` — separately deployed and scaled ([01 §3.11.1]).
- First consumer: **TNT AI CRM**. Second: a deliberately distant domain (HR or Healthcare) — the phase that actually tests domain independence ([00 §7.1]).

---

## Status board

Single source of truth for what is approved. Updated with every document.

Legend: ⬜ Not started · 🟡 Draft · 🔵 In review · ✅ Approved · ♻️ Amended, re-approval pending

| # | Document | Wave | Status | Version |
|---|---|---|---|---|
| — | [PLAN.md](PLAN.md) | — | 🔵 In review | 1.1 |
| — | [TEMPLATE.md](TEMPLATE.md) | — | 🔵 In review | 1.0 |
| — | [**ARCHITECTURE-REVIEW.md**](ARCHITECTURE-REVIEW.md) — *implementation readiness* | — | ✅ Decisions recorded | 1.1 |
| — | [**SPIKE-01**](SPIKE-01-capability-descriptor.md) — *descriptor validation* | — | ✅ **Agreed & locked** — blocked on domain authors | 1.0 |
| — | [spike/AUTHORING-PACKET-goals.md](spike/AUTHORING-PACKET-goals.md) | — | 📤 Ready to send | 1.0 |
| — | [spike/AUTHORING-PACKET-descriptors.md](spike/AUTHORING-PACKET-descriptors.md) | — | 📤 Ready to send *(after goals)* | 1.0 |
| — | [**SPIKE-01-RESULTS.md**](SPIKE-01-RESULTS.md) — *auditable results report* | — | 🔲 Template — structure locked pre-data | 1.0 |
| — | [**IMPLEMENTATION-PLAN.md**](IMPLEMENTATION-PLAN.md) — *parallel execution & freeze line* | — | 🔵 For approval | 1.0 |
| 26 | [ADRs](26-adrs/README.md) — process, template, backlog | W0 | 🔵 In review | 1.0 |
| — | [**ADR-0000 Platform Philosophy**](26-adrs/ADR-0000-platform-philosophy.md) — *the constitution* | W0 | 🔵 In review | 1.0 |
| 00 | [Vision](00-vision.md) | W0 | 🔵 In review | 1.0 |
| 01 | [Architecture](01-architecture.md) — *the blueprint* | W0 | 🔵 In review | 1.7 |
| 02 | [Domain Model](02-domain-model.md) | W1 | ♻️ Amended — re-approval | 1.6 |
| 03 | [Hexagonal Architecture](03-hexagonal-architecture.md) | W1 | 🔵 In review | 1.0 |
| 04 | [Service Boundaries](04-service-boundaries.md) | W1 | 🔵 In review | 1.0 |
| 05 | [Plugin System](05-plugin-system.md) | W2 | ♻️ Amended — re-approval | 1.1 |
| 09 | [Tool System](09-tool-system.md) | W2 | 🔵 In review | 1.0 |
| 06 | [AI Orchestrator](06-ai-orchestrator.md) | W3 | 🔵 In review | 1.3 |
| 07 | [Workflow Engine](07-workflow-engine.md) | W3 | 🔵 In review | 1.1 |
| 08 | [Planner](08-planner.md) | W3 | 🔵 In review | 1.0 |
| 27 | [Conversation Behavior Framework](27-behavior-framework.md) | W3 | 🔵 In review | 1.1 |
| 10 | [Agent Framework](10-agent-framework.md) | W3 | 🔵 In review | 1.1 |
| 11 | [Memory](11-memory.md) | W4 | 🔵 In review | 1.1 |
| 12 | [Knowledge Platform](12-rag.md) — *was “RAG”* | W4 | 🔵 In review | 1.0 |
| 13 | [Vector Layer](13-vector-layer.md) | W4 | 🔵 In review | 1.0 |
| 14 | [AI Gateway](14-ai-gateway.md) | W4 | 🔵 In review | 1.1 |
| 15 | [Provider Adapters](15-provider-adapters.md) | W4 | 🔵 In review | 1.2 |
| 16 | [Streaming](16-streaming.md) | W5 | 🔵 In review | 1.1 |
| 17 | [Event Bus](17-event-bus.md) | W5 | 🔵 In review | 1.0 |
| 20 | [gRPC Contracts](20-grpc-contracts.md) | **W6a** | 🔵 In review | 1.0 |
| 21 | [Protobuf Standards](21-protobuf-standards.md) | **W6a** | 🔵 In review | 1.0 |
| 18 | [Security](18-security.md) | **W5** | 🔵 In review | 1.2 |
| 19 | Multi-tenancy | W6 | ⬜ | — |
| 23 | [Observability](23-observability.md) | **W5** | 🔵 In review | 1.0 |
| 22 | Deployment | W6 | ⬜ | — |
| 24 | Testing Strategy | W6 | ⬜ | — |
| 25 | [Implementation Conventions](25-coding-standards.md) | **W6a** | 🔵 In review | 1.0 |

### ✅ W6a complete — architecture is feature-complete

All seven pre-implementation deliverables are drafted: **A5 · A6 · A7 · A8 · 25 · 20 · 21**.

**The remaining gate is [SPIKE-01](SPIKE-01-capability-descriptor.md)** — ✅ **agreed and locked 2026-07-23.** Domains: CRM/Sales and Healthcare/Clinical Operations. 100 goals per domain, 40 dev / 60 holdout.

**Execution is blocked on domain authors**, who by design cannot be the platform team ([SPIKE-01 §18.1]). Both authoring packets are ready to send — **goals first**, then descriptors. The harness can be built in parallel and calibrated on a throwaway third domain without contaminating the result ([SPIKE-01 §18.3]).

On a pass, the architecture freezes and further change goes through the ADR process.

### Wave re-scope (2026-07-23)

W5 is now **16 Streaming · 17 Event Bus · 23 Observability · 18 Security**, followed by a **product-owner architecture review** before implementation planning. W6 is **19 · 20 · 21 · 22 · 24 · 25**.

### Proposed appendices (awaiting decision — see [PLAN.md §6](PLAN.md))

| ID | Title | Recommendation | Status |
|---|---|---|---|
| A1 | Glossary & Ubiquitous Language | Strongly recommended | ⬜ Proposed |
| A2 | Versioning & Compatibility Policy | Strongly recommended | ⬜ Proposed |
| A3 | Resilience & Failure Modes | Recommended | ⬜ Proposed |
| A4 | Performance & Cost Budgets | Recommended | ⬜ Proposed |
| **A5** | [**Physical Data Model & Migrations**](appendices/A5-data-model.md) | **MANDATORY — highest priority** | 🔵 In review |
| **A6** | [**Capability Descriptor Schema**](appendices/A6-capability-descriptor.md) | **MANDATORY** | 🔵 In review — *candidate until spike passes* |
| **A7** | [**Platform Error Taxonomy**](appendices/A7-error-taxonomy.md) | **MANDATORY** | 🔵 In review |
| **A8** | [**Local Development Guide**](appendices/A8-local-development.md) | **MANDATORY** | 🔵 In review — v1.1 |

---

## Reading paths

Different readers need different subsets. Each path is ordered.

| Reader | Path |
|---|---|
| **New platform engineer** | 00 → 01 → 02 → 03 → 25 → then the component you own |
| **Plugin author** | 00 → 02 → 05 → 09 → 18 → 24 |
| **Product team integrating** | 00 → 01 → 20 → 16 → 19 |
| **Operator / SRE** | 01 → 04 → 22 → 23 → 17 |
| **Security reviewer** | 01 → 18 → 19 → 05 → 23 |
| **Reviewing a decision** | 26-adrs/ index, then the document that triggered it |

---

## Conventions

- **Cross-references** use `[NN §x.y]`, stable across title changes.
- **Numbering is permanent.** Numbers are never reused or renumbered. Retired documents are marked superseded and kept.
- **Normative language** is RFC 2119: `MUST`, `SHOULD`, `MAY`. Unmarked text is descriptive.
- **Diagrams** are Mermaid sources under [diagrams/src/](diagrams/src/). No binary images.
- **No vendor name may appear in a core contract.** A port that mentions a specific provider, broker, or vector database is a design defect and blocks approval.
- **Every document carries tradeoffs and rejected alternatives.** A document with none is incomplete.
- **Every ADR cites the [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) principles constraining it** in its `Governed by` field, and states observable revisit triggers. Both fields are mandatory.
- **A decision contradicting an ADR-0000 principle is invalid** until ADR-0000 is amended by a superseding ADR. There is no "just this once".
- **"AI Runtime Platform" names the whole; "AI Orchestrator" names one subsystem.** Reviewers reject documents that conflate them.
- **Every document that specifies a runtime operation MUST show its `ExecutionContext` obligations** — what it reads, what it derives, what it must propagate. A signature without one is incomplete ([ADR-0000 P18]).
- **No document may name a specific tool, agent, or knowledge source in core logic.** Capabilities are resolved through the registry by requirement, never by name ([ADR-0000 P17]).
- **Every gRPC contract a document introduces MUST be classified public or internal** ([04 §3.7]). An unclassified contract defaults to internal — no promise, no SDK.
