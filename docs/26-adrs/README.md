# 26 — Architecture Decision Records

The decision log. Every significant architectural decision is recorded here as an immutable record of *what* was decided, *why*, *what was rejected*, and *what would justify reopening it*.

**Start with [ADR-0000 — Platform Philosophy](ADR-0000-platform-philosophy.md).** It is the constitution: every other ADR is governed by it and MUST cite the principles constraining it.

---

## Index

Legend: 🟡 Proposed · ✅ Accepted · ⚠️ Deprecated · ⛔ Superseded

| ADR | Title | Status | Governs / Owned by | Decision |
|---|---|---|---|---|
| [0000](ADR-0000-platform-philosophy.md) | Platform Philosophy | 🟡 Proposed | All | The constitution: naming, purpose, non-goals, **23 principles**, stability tiers, **API surface classification**, compatibility, **eleven independent version surfaces**, performance budgets |
| 0001 | Initial deployment topology | ⬜ Backlog | [04] | Modular monolith, one binary, seams pre-cut for extraction on evidence |
| 0002 | Plugin isolation mechanism | ⬜ Backlog | [05] | Out-of-process gRPC plugins as the primary contract; in-process for first-party behind the identical interface; WASM as a later third tier. Go's `plugin` package rejected outright |
| 0003 | Workflow runtime: own vs Temporal | ⬜ Backlog | [07] | **Decided by product owner:** build our own durable runtime behind a `WorkflowRuntime` port. No Temporal dependency |
| 0004 | Message broker | ⬜ Backlog | [17] | **Decided by product owner:** NATS JetStream. RabbitMQ rejected |
| 0005 | Multi-tenant isolation strategy | ⬜ Backlog | [19] | Pooled with Postgres RLS, fail-closed tenant context, siloed escape hatch for regulated tenants |
| 0006 | Default vector store | ⬜ Backlog | [13] | pgvector as default; full adapter set behind one port |
| 0007 | Dependency injection approach | ⬜ Backlog | [03] | Explicit constructor wiring at a single composition root. No container, no codegen DI |
| 0008 | Edge streaming transport | ⬜ Backlog | [16] | gRPC server-streaming internally; SSE at the browser edge; WebSocket only where bidirectional is required |
| 0009 | Pipeline extensibility model | ⬜ Backlog | [06] | Typed stages, scoped execution context, middleware decoration. Fully dynamic graphs are served by the workflow engine instead |
| 0010 | Prompt & completion logging default | ⬜ Backlog | [23] | Off by default, opt-in per tenant, redacted at capture, short default retention |
| 0011 | Capability Registry design | ⬜ Backlog | [05], [08] | Descriptor schema, semantic indexing, tenant/principal scoping, conflict resolution, resolution algorithm. Implements [ADR-0000 P17] |
| 0012 | ExecutionContext composition & propagation | ⬜ Backlog | [03], [06] | Field set, construction at the boundary, derivation and narrowing rules, cross-process serialization, the `context.Context` boundary. Implements [ADR-0000 P18] |
| 0013 | Authorization boundary | ⬜ Backlog | [18], [01 §3.9] | **Decided by product owner:** the runtime does not own user authorization. Applications are the source of truth for users, roles, and permissions. The runtime authenticates callers, verifies asserted claims, and enforces capability-level authorization only. Extends [ADR-0000 NG9] |
| 0014 | ConfigurationProvider contract & caching | ⬜ Backlog | [01 §3.12], [19] | **Decided by product owner:** the runtime owns no tenant configuration. Providers, prompts, policies, secrets, grants, and budgets are supplied by the consuming application over gRPC through the `ConfigurationProvider` contract, cached with TTL + event invalidation, with a defined staleness contract. Implements [ADR-0000 P19, NG11] |
| 0015 | Conversation Behavior Framework | ⬜ Backlog | [27], [08] | **Directed by product owner:** declarative, tenant-owned Behaviors that bias LLM-first planning rather than replacing it. Behavior schema, five trigger types, six influence types, deterministic composition, stateless rollout and A/B assignment, and the boundary against NG7. Implements [ADR-0000 P20] |
| 0016 | Single-tenant / multi-tenant compatibility | ⬜ Backlog | [19], [03 §6] | **Directed by product owner:** the runtime has exactly one tenancy model; single-tenant is cardinality one, not a variant. No tenancy-conditional code path; isolation mechanisms stay engaged at any cardinality; the model is expressed only as a `TenantResolver` adapter choice at the composition root. Implements [ADR-0000 P21] |
| [0042](ADR-0042-stream-resume-redis-degradation.md) | Stream resume buffer & the Redis degradation model | ✅ Accepted | [16], [01 §3.8], [04 §3.10], [ADR-0021] | The resume buffer is a per-run **Redis Stream of committed graph nodes** (not projected events); `RunNodeSource` unifies replay/catch-up/resume/live through the one `stream.Project`. **Two-path degradation:** Redis up → catch-up+live from Redis (cross-pod, resumable); Redis down → catch-up from graph + live from in-process hub (same-pod, non-resumable). Redis failure degrades capability, never correctness. Beyond-window resume → typed `FailedPrecondition` / `STREAM_RESUME_WINDOW_EXCEEDED`, client uses `GetRun` |
| [0041](ADR-0041-partitioned-sequence-uniqueness.md) | Execution Graph uniqueness under time partitioning | ✅ Accepted | [A5], [07], [ADR-0021] | The `execution_graph_nodes` unique indexes cannot omit the `occurred_at` partition key (Postgres enforces uniqueness per partition). Range-partition by `occurred_at`, include it in the indexes, and make the **transactional allocator** (`runs.last_graph_seq`, `workflow_instances.last_history_seq`) the authoritative guarantor of gapless/contiguous, globally-unique sequences — index as within-partition backstop, plus a cross-partition uniqueness property test. Adds `runs.last_graph_seq`. Resolves [07 Q6] and an impossible-as-written schema found in M1 |
| 0040 | Proto conventions & mechanical compatibility | ⬜ Backlog | [21], [20] | Classification by package path with a **transitive** import gate; `google.protobuf.Any` banned because it implies the platform can resolve plugin types it deliberately cannot; exhaustive breaking-change table; hand-written wire↔domain mapping preserved as the anti-corruption seam |
| 0039 | Typed job handles over `google.longrunning` | ⬜ Backlog | [20 §11] | Long-running operations return typed job handles with a `Get<X>Job` RPC and events, not `google.longrunning.Operation`. Its polling model duplicates streaming and events, and its `Any` result conflicts with [ADR-0040]. A stated deviation from the Google API Design Guide |
| 0038 | Enforcement-first conventions | ⬜ Backlog | [25], [24], [A8] | **Every convention declares its enforcement gate** — compiler, linter, test, or review. A rule with no gate is promoted or deleted. Six custom analyzers are a P1 deliverable. The review checklist is capped at ten items and expected to shrink; when a convention is found that no gate covers, **add a gate, not a checklist item** |
| 0037 | Structured errors, no free-text message | ⬜ Backlog | [A7], [18], [25] | The error type has **no free-text message field**. Fourteen closed classes, enumerated codes, typed attributes with declared disclosure levels; text is rendered per audience from a catalogue. **Converts [18 §3.13.2]'s "errors must not carry content" from disciplinary to structural** — leakage becomes a compile-time impossibility. Adds `UnknownEffect` as a first-class class with a promotion rule |
| 0036 | Capability descriptor schema | ⬜ Backlog | [A6], [05], [08] | Three-layer hybrid: a **closed 20-verb action vocabulary** (platform-defined, domain-agnostic), **opaque namespaced effect symbols** enabling symbolic chaining without domain knowledge, opaque domain terms, and targeted NL fields including mandatory `disambiguation`. **Candidate until the validation spike passes** ([A6 §7]) |
| 0035 | Architecture vs implementation completeness | ⬜ Backlog | All | **Directed by product owner:** the architecture ships complete — every port, contract, schema, and extension point. Implementation is incremental. A phase may leave an implementation behind an interface; it may never leave the interface unspecified. Implements [ADR-0000 P23] |
| 0034 | Capability-based security | ⬜ Backlog | [18 §3.8], [09], [05] | **Filter before presentation** — the model never sees a capability it may not use — plus **two-phase authorization**: at resolution (planning) and again at invocation, with arguments and current state. Human approval is an additional gate, never a substitute for authorization |
| 0033 | Telemetry privacy zones | ⬜ Backlog | [23 §3.14], [18] | Three zones: **Operator** (aggregates, no tenant identity), **Tenant-scoped** (metadata, authorization-scoped), **Content** (off by default, redacted at capture, short retention, separately authorized and audited). **`tenant_id` is not a metric label** — solving the cardinality explosion and the shared-backend leakage risk with one decision |
| 0032 | Event Bus is distribution, not an event store | ⬜ Backlog | [17 §3.1] | The platform is **not** event-sourced. The Execution Graph is authoritative; the bus carries a derived projection published via the transactional outbox. Broker loss costs distribution, never state. Bus events never mutate runtime state |
| 0031 | Streaming-compatible validation | ⬜ Backlog | [16 §3.9], [18] | Transforms split into three classes. Pattern-class redaction uses **speculative emission with suspend-on-partial-match**: zero added latency while no pattern is partially matched, correct across token boundaries. Whole-output semantic transforms are **not** streaming-compatible and force a declared choice — buffer, retract, or refuse. Retraction is explicitly **not** a security control |
| 0030 | Capability declaration, verification & demotion | ⬜ Backlog | [15 §3.3] | Three stages: **declared** (static, what the API offers) → **verified** (at startup, against these credentials and this account) → **observed** (runtime demotion of capabilities that fail in practice). Capabilities are a property of deployment-plus-credentials, not of the provider |
| 0029 | Provider / Model / Deployment separation | ⬜ Backlog | [14], [15] | Three levels, not two: Providers are infrastructure, Models are logical resources callers reason about, Deployments are concrete endpoints serving a model via a provider. Routing selects deployments, so failover between deployments of the same model is semantically transparent while a fallback to a different model is reported as degradation |
| 0028 | Vector capability model & conformance | ⬜ Backlog | [13] | The vector port is a **superset** with declared capability negotiation, not a lowest-common-denominator intersection. Capability gaps are handled by declared emulate/degrade/reject. Scores are never normalized across providers. Every adapter — including pgvector — passes one conformance suite that is the definition of the port |
| 0027 | Knowledge Platform & index generations | ⬜ Backlog | [12], [13] | Doc 12 is a Knowledge Platform, not a RAG subsystem — RAG is one consumer alongside search, workflow lookups, and analytics. Separate vector/lexical/metadata/graph indexes enable cheap ACL and metadata updates. Embedding changes are new **index generations** with parallel backfill, shadow evaluation, and atomic per-collection switch |
| 0026 | Six-layer memory model | ⬜ Backlog | [11] | Working, Conversation, Episodic, Semantic, Procedural, Reference — each with independent retention, indexing, and consolidation. Supersedes the five-tier taxonomy: `long-term` splits into three; `knowledge` moves entirely to [12]. Memory is execution-produced only; consumers cannot write it |
| 0025 | Agents as configuration, not an engine | ⬜ Backlog | [10] | An agent is a declarative configuration bundle parameterizing the existing runtime — a capability, a config bundle, and a graph node type. **No agent-specific execution path exists.** Activation is a Run; delegation is a child Run; selection is capability resolution |
| 0024 | Bounded behavior condition language | ⬜ Backlog | [27 §3.4] | The behavior condition language is total and non-Turing-complete by construction: no loops, recursion, variables, state, side effects, or external calls. Evaluation cost is statically computable. Makes it structurally impossible for a single behavior to be a program |
| 0023 | Plan IR & planning strategy abstraction | ⬜ Backlog | [08] | Plans are immutable, human-readable data with a five-level hierarchy. Several decomposition strategies (rule-based, LLM-assisted, hybrid, direct) sit behind one interface, all producing the same IR and passing the same mandatory validation. Only the Decomposer may be probabilistic |
| 0022 | Workflow definitions are data, not code | ⬜ Backlog | [07 §3.2] | A definition is a declarative graph the engine interprets, never a program it executes. Removes user-code non-determinism from the replay path by construction; enables AI-generated and inspectable definitions. Cost: less expressive — complex logic must become a capability |
| 0021 | Execution Graph | ⬜ Backlog | [06 §3.7], [07], [23] | Every run produces an immutable, append-only, causal DAG recording stage transitions, behavior activations, capability decisions, tool selections, retries, fallbacks, substitutions, approvals, generations, and outcome. It is the run's authoritative record and the basis for audit, replay, debugging, and observability |
| 0020 | Human-in-the-loop tool protocol | ⬜ Backlog | [09 §3.9], [07] | Pause/approve/reject/timeout/resume. Approval bound to an argument digest so it cannot be replayed against altered arguments; approval-gated plans compile to durable workflows; the consumer asserts approver identity, the runtime never resolves it |
| 0019 | Capability/Tool separation & Tool Registry | ⬜ Backlog | [09], [08] | **Directed by product owner:** a Capability is what can be achieved; a Tool is one implementation. Separate registries: Capability Registry (planning, what) and Tool Registry (execution, how). Capability pinned at planning; tool resolved at execution with fallback across implementations. Implements [ADR-0000 P22] |
| 0018 | Plugin distribution & marketplace | ⬜ Backlog | [05 §3.12] | **Directed by product owner:** `PluginSource` port with local/OCI/marketplace adapters funnelling into one admission path; signing and provenance verified by the runtime, never delegated to the source; tenant enablement stays in `ConfigurationProvider`. Marketplace is additive — no runtime re-architecture |
| 0017 | API surface classification | ⬜ Backlog | [04 §3.7], [20], [21] | **Directed by product owner:** every gRPC contract is public (stable, SDK-generated, tier T1/T0) or internal (unstable, never in an SDK, tier T2), carried in the proto package path. Internal components are never exposed; the internal surface is empty at P1, and its first entry is evidence of an extraction |

Backlog entries are written when their owning document is authored, not before. The decision column records the current working assumption so downstream documents are not blocked — but the working assumption is not the decision until the ADR is accepted.

---

## When to write an ADR

Write one when a decision meets **any** of these:

- It is **expensive to reverse** later — a wire format, a persistence model, a public contract.
- It **constrains other decisions** — later work must respect it.
- It was **contested**, or a reasonable engineer would choose differently.
- It **rejects an obvious option** and the reason will otherwise be forgotten.
- It **crosses a boundary** between documents or teams.

Do **not** write one for: implementation details reversible in an afternoon, decisions already governed by an existing ADR (cite it instead), or anything fully specified in a numbered document with no alternatives worth recording.

**The test:** if someone joining in a year would ask "why on earth is it done this way?", it needs an ADR.

---

## Lifecycle

```
Proposed ──accepted──> Accepted ──replaced──> Superseded by ADR-NNNN
    │                      │
    └──rejected──> (kept)  └──no longer relevant──> Deprecated
```

| Status | Meaning |
|---|---|
| **Proposed** | Written, under review. Not yet binding |
| **Accepted** | Binding. Implementation may proceed |
| **Deprecated** | No longer applies, but nothing replaced it (the need went away) |
| **Superseded by ADR-NNNN** | Replaced. The record stays; the successor links back |
| **Rejected** | Considered and declined. **Kept in place** — knowing what we rejected and why is as valuable as knowing what we chose |

---

## Rules

1. **ADRs are immutable once accepted.** Never edit the decision or its reasoning. To change a decision, write a new ADR that supersedes it. Only status fields and forward links to successors may be edited.
2. **One decision per ADR.** An ADR that decides three things cannot be superseded cleanly.
3. **Numbers are permanent** and never reused, including for rejected ADRs. Four digits, zero-padded. `ADR-NNNN-kebab-case-slug.md`.
4. **`Governed by` is mandatory** and must cite specific [ADR-0000](ADR-0000-platform-philosophy.md) principles (`P7`, `NG3`, driver 5, …) — not just the document.
5. **`Revisit triggers` is mandatory**, and must be observable. "If requirements change" is not a trigger; "if platform overhead exceeds budget by 2× for two consecutive releases" is.
6. **Rejected alternatives must state what they offered** before stating why they lost. An alternative dismissed without acknowledging its merits was not seriously considered, and the ADR is incomplete.
7. **Documents cite ADRs; ADRs cite documents.** Both directions are kept current. A decision that no document references is either dead or undiscoverable.

---

## Template

[ADR-TEMPLATE.md](ADR-TEMPLATE.md)
