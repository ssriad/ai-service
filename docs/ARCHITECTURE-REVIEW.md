# Architecture Review — Implementation Readiness

> **Status:** For decision
> **Date:** 2026-07-23
> **Scope:** All 21 architecture documents, 35 ADRs, W0–W5
> **Purpose:** Determine whether implementation can begin, and on what
> **Posture:** Adversarial. This review looks for what is wrong, not for reasons to proceed.
>
> **⚑ Decisions recorded 2026-07-23.** The product owner accepted the findings with one important reframing: **reduce the implementation, not the architecture** ([ADR-0000 P23], [ADR-0035]). F1 and F2 are **fixed**; F3 is addressed as transient derived state pending measurement; F4 and F5 are fixed. Provider adapters revised to **OpenAI + Anthropic** at P1. §7.2 below is superseded by §7.2a.

---

## 0. Executive summary

**The architecture is sound. The P1 scope is not.**

The documents are internally consistent to an unusual degree, the principles hold under scrutiny, and the load-bearing decisions are defensible. Ten consistency defects were found; **two are genuine design errors** that must be fixed before code (F1, F2), and both are cheap to fix now and expensive later.

Three items are **hard blockers**: there is no data model, no error taxonomy, and no concrete capability descriptor schema. All three are referenced by ten or more documents and owned by none of them.

The dominant finding is not a defect. It is **scope**. The documented platform is, by rough estimate, **60–85 engineer-months of work**. Four engineers have roughly 18–20 productive engineer-months in six months. **The documented P1 is three to four times too large**, and no amount of architectural quality compensates for that. §7 proposes a P1 at roughly 25–30% of the documented surface that preserves every principle and every seam.

**Answer to §8's question: yes — conditionally.** Clear the blockers and fix the design errors.

> **Superseded 2026-07-23 (§7.1a).** Implementation will be generated with Claude Code, so **production capacity is not the binding constraint** — review capacity, integration debugging, and operational surface are. The scope finding is withdrawn as stated; the **blockers stand and become more important**, because generated code follows an underspecified contract confidently rather than asking about it.

---

## 1. Cross-document consistency

21 documents, 35 ADRs, ~2,000 cross-references. Findings below are ordered by severity, each with document, section, and recommended resolution.

### 1.1 Design errors — fix before code

#### F1 — "Streaming" is modelled as a pipeline stage, but streaming is continuous

**Severity: High. Cheap now, expensive after implementation.**

[06 §3.5] lists stage 15 as **Streaming**: *"Emit terminal stream events and finalize the stream."* But [16 §3.1.2] establishes that stream events derive from graph nodes **throughout** the run — `run.started` is emitted at stage 1, `plan.ready` at stage 4, `tool.completed` at stage 13.

**Streaming cannot be a stage.** It is a cross-cutting emission concern that runs from the first graph node to the last, exactly like tracing and metrics — which [06 §3.9] correctly models as *middleware*.

This also makes [06]'s stage 14 → 15 ordering incoherent: "Post-processing then Streaming" implies post-processing precedes emission, but emission started thirteen stages earlier. [16 §3.9] resolves the *redaction* half of [06 Q5] correctly, but the pipeline model was left wrong.

**Recommended resolution:**
- Move stream emission into **middleware** alongside tracing and metrics ([06 §3.9]). A stage never emits; the graph recorder emits, and middleware projects.
- Rename stage 15 to **Response Finalization** — aggregate, attach usage and versions, emit terminal events.
- Post-processing (14) applies to *content deltas as they flow*, via the [16 §3.9.2] gate, not as a batch step before a "streaming stage."

**Why it matters beyond tidiness:** as written, an implementer would build a buffering stage 15, which silently destroys time-to-first-token — the platform's most visible metric ([ADR-0000 §10.2]) — and the mistake would be structural, not a bug.

#### F2 — Sequence-number ownership is contradictory under the unified record

**Severity: High. Blocks the graph schema.**

Three documents make incompatible claims:

| Document | Claim |
|---|---|
| [16 §3.3] | *"`(run_id, sequence)`. Sequence is a monotonic, gapless integer **per run**. Total order per run."* |
| [07 §3.8.1] | *"Insert-only; unique `(instance_id, sequence)`"* — contiguous **per workflow instance** |
| [07 §3.8.3] | Workflow history and Execution Graph are **one record**, distinguished by a `replay_relevant` flag |

If they are one record, sequence cannot be gapless per run **and** contiguous per instance, because:

- A durable run's instance may **outlive its run** and continue via continue-as-new ([07 §3.8.2]), producing instance events with no owning run.
- An agent tree is several runs sharing one correlation ([10 §3.6]); a parent workflow instance spans them.
- [16] requires gaplessness for corruption detection; [07] requires contiguity for deterministic replay. Under one sequence, one of them gets gaps.

**Recommended resolution — two sequences, one record:**

| Sequence | Scope | Used by | Property |
|---|---|---|---|
| `graph_seq` | Per **run** | Streaming ([16]), audit ordering | Gapless per run |
| `history_seq` | Per **workflow instance** | Replay ([07]) | Contiguous per instance, assigned only to `replay_relevant` nodes |

A node may carry both, one, or — for instance events outliving a run — only `history_seq`. This preserves both guarantees and keeps one physical record.

**This must be settled before the graph schema is written.** Retrofitting a second sequence onto a populated append-only table is a migration nobody will enjoy.

### 1.2 Structural concerns — resolve during design of the affected component

#### F3 — The Execution Graph carries four responsibilities

**Severity: Medium-High. Complexity and cost risk.**

[ADR-0021] made the graph authoritative. Subsequent documents then assigned it:

1. **Audit record** ([23 §3.8], [18 §3.12]) — long retention, complete, immutable
2. **Replay log** ([06 §3.14], [07 §3.7]) — deterministic, ordered, complete
3. **Working memory** ([11 §3.2.1]: *"Working memory is deliberately not a store. It lives in the run's Execution Graph"*)
4. **Stream source** ([16 §3.1.2]) — low-latency projection

These have conflicting requirements. Working memory is **hot, high-churn, per-stage** — [06 §3.3.1]'s delta model means every stage contribution is a write. Audit is **cold, long-retained, never sampled**. Streaming needs **sub-50ms** emission. Putting all four in one table means the audit record's write volume is set by the scratchpad's churn.

[06 Q1] already asks whether graph write cost is acceptable, without knowing it was carrying working memory too.

**Recommended resolution:**
- **Remove working memory from the graph.** Stage deltas are applied to an **in-process run state** that is *not* persisted per-stage; only *decisions* become graph nodes. A stage's intermediate scratch is not a decision.
- Amend [11 §3.2.1]: working memory lives in run state, in memory, and dies with the run — with the same conclusion (no separate store) reached without loading the graph.
- Keep audit, replay, and stream projection on the graph. Those three are genuinely compatible: all append-only, all decision-grained.

**This materially reduces graph write volume** and makes [06 Q1] answerable rather than alarming.

#### F4 — A durable agent activation is both a child Run and a child workflow instance, unresolved

**Severity: Medium.**

[10 §3.6]: an agent activation **is a Run**; delegation creates a **child Run**.
[07 §3.13]: durable composition uses **child workflow instances**.

A durable, delegating agent therefore creates — a child Run, a child instance, or both? Neither document says. Budget partitioning ([10 §3.8]) is defined over runs; lease and history are defined over instances.

**Recommended resolution:** an agent activation is **always a Run**; a Run **may have** an associated workflow instance when durable. Delegation creates a child Run, which acquires its own instance if it needs durability. Instance parentage mirrors run parentage. State this in [10 §3.6] and [07 §3.13].

#### F5 — The vector port has three names

**Severity: Low-Medium. Trivially fixable, embarrassing if it reaches code.**

| Document | Name | Declared in |
|---|---|---|
| [03 §3.5.1] | `VectorStore` | `app/retrieval` |
| [11 §3.10] | `MemoryVectorIndex` | memory |
| [12 §3.12] | `VectorIndex` | knowledge |

[03 §3.5]'s own rule is consumer-defined ports, so **two ports are defensible** — memory and knowledge genuinely have different needs. Three names for what [13] treats as one abstraction is not.

**Recommended resolution:** two consumer-defined ports, `MemoryVectorIndex` and `KnowledgeVectorIndex`, both satisfied by `adapter/vector/*` and both covered by [13]'s single conformance suite. Correct [03 §3.5.1]'s catalogue, which currently lists only `VectorStore`.

#### F6 — Turn : Run cardinality is "usually one"

**Severity: Low-Medium.**

[02 §3.2.2] defines a Run as *"usually one Run per Turn."* "Usually" is not a model. When is it not one? Replanning creates plan versions, not runs. Agent delegation creates child runs — so a Turn maps to a *tree* of runs.

**Recommended resolution:** state it precisely — *a Turn has exactly one root Run; a root Run may have child Runs; the tree shares one `correlation_id`.* This also cleans up [23 §3.2]'s correlation semantics.

#### F7 — Diagnostic surfaces contradict "the internal surface is empty"

**Severity: Low-Medium.**

[04 §3.8]: *"The internal gRPC surface is currently empty, and that is a design statement."*
[23 §3.13]: eight production diagnostic capabilities — live inspection, graph visualization, replay, cost breakdown.
[23 Q3]: unresolved whether these are public API or operator console.

If operator console, it needs a service — which would be the first internal contract, contradicting [04 §3.8], and per [04 §3.4] its appearance signals an extraction that has not occurred.

**Recommended resolution:** make diagnostics **part of the public API** under a distinct, clearly-tiered service (`DiagnosticsService`, T1), authorization-scoped. Reasons: consuming applications legitimately want run inspection for their own support flows; an operator console can consume the same API; and it keeps [04 §3.8]'s statement true. Cost: it becomes a permanent compatibility surface ([ADR-0017]) — acceptable, and better than a second surface nobody governs.

#### F8 — Configuration class list has no owner and has already drifted

**Severity: Low.**

[01 §3.12.2] defines seven classes. [27 §3.13] adds an eighth (`behaviors`). [14] needs `providers` and `secrets` — present. But no document owns the list, and it grew without a versioning story despite being a T1 surface consumers implement ([ADR-0000 §6.1 rule 6]).

**Recommended resolution:** [19] owns the authoritative class list, versioned, with additive-only evolution. [01 §3.12.2] references it.

### 1.3 Terminology

Checked for collisions across all documents. **Findings are minor**, which is a genuine strength of [02]'s anti-definitions.

| Term | Risk | Verdict |
|---|---|---|
| Run / Turn / Activation / Instance | Four execution nouns | Distinct and defined. **F6 is the only gap** |
| Capability / Tool | Close in ordinary usage | Distinguished ([ADR-0000 P22]); will erode in conversation, not in documents |
| Replay (execution) / Replay (event) | Same word, different mechanisms | Explicitly distinguished ([17 §3.10]). **Good** |
| Stream / Event | Adjacent concerns | Distinguished twice, from both sides ([16 §3.1.1], [17 §3.1.2]). **Good** |
| Memory layer / tier | Historical drift | Resolved in [02] v1.6 |
| Degradation | Used by gateway, stages, behaviors, plugins | Consistent semantics throughout |

### 1.4 Circular dependencies

**None found.** The dependency graph in [PLAN §4.1] holds. Spot-checked the highest-risk pairs:

| Pair | Direction | Verdict |
|---|---|---|
| [08] planner ↔ [05] registry | Planner → registry only | Clean; enforced by import lint |
| [06] orchestrator ↔ [07] workflow | Orchestrator → workflow; workflow never calls back | Clean ([07 §3.17]) |
| [09] tools ↔ [05] plugins | Tools consume registry; plugins register | Clean |
| [11] memory ↔ [12] knowledge | Memory *references* knowledge; knowledge does not know memory | Clean ([11 §3.1.1]) |
| [16] streaming ↔ [17] events | Both derive from the graph; neither depends on the other | Clean |

### 1.5 Overlapping responsibilities

| Overlap | Verdict |
|---|---|
| Memory retrieval vs knowledge retrieval | **Resolved** by the provenance discriminator ([11 §3.1.1]). The cleanest boundary in the set |
| Behavior influences vs agent definition | Both constrain planning. **Minor overlap** — an agent's capability scope and a behavior's capability filter compose ([27 §3.6]). Acceptable |
| Policy gate ([09 §3.8]) vs plan validation ([08 §3.9]) | Both check policy. **Deliberate defense in depth** ([18 §3.6] layers 5 and 6). Correct |
| Graph vs traces vs events | Three records of the same facts. **Deliberate**: graph authoritative, others projections. Correct, but see F3 |

### 1.6 Simplification opportunities identified during review

| Opportunity | Where | Recommendation |
|---|---|---|
| Two registries may be ceremony | [09 Q1] | **Measure before building both** (§4.1 C1) |
| Six memory layers | [11 §3.2] | Ship two at P1 (§4.1 C2) |
| Eight behavior trigger types | [27 §3.3] | Ship three at P1 (§4.1 C3) |
| Five agent topologies | [10 §3.8] | Ship one at P1 (§4.1 C4) |
| Second-pass behavior triggers | [27 §3.3 trigger 5] | **Cut.** Complexity exceeds value ([27 Q5]) |
| Sixteen pipeline stages | [06 §3.5] | Nine at P1 (§4.1 C8) |

---

## 2. Gap analysis — what is missing to start tomorrow

### 2.1 Hard blockers — no document owns these

#### G1 — There is no data model

**Blocker. Highest priority.**

[02] is deliberately conceptual: *"Physical schema, indexes, partitioning, migrations → [A5]."* **[A5] was proposed in [PLAN §6] and never approved.** It does not exist.

Consequently there is no specification for: table layout, primary and foreign keys, indexes, the RLS policy shape, partitioning strategy for the graph and workflow history, retention and archival mechanics, or **migration tooling and conventions**.

Twelve documents assume Postgres persistence. Not one specifies a column.

**This blocks day one.** Four engineers cannot start without agreeing on the schema, and agreeing on it ad hoc during implementation produces exactly the inconsistency the documentation set exists to prevent.

**Recommendation: write [A5] Data Model & Migrations before W6, not during it.** It is the single highest-value missing document.

#### G2 — There is no error taxonomy

**Blocker.**

Referenced as normative by [09 §3.11], [14 §3.8], [15 §3.5], [16 §3.8], [20 §4], [25 §4], [03 §3.6.1], [07 §3.10], and others. [15 §3.5] specifies the *provider* error classes — the only concrete taxonomy anywhere — but the **platform-wide** taxonomy those map into is owned by [25], which is unwritten and scheduled last.

Every adapter, every port, and every gRPC status mapping depends on it. Writing it after ten components have invented their own error types is a rewrite.

**Recommendation: extract the error taxonomy from [25] into a small standalone specification, written before implementation.** It is perhaps 800 words and unblocks everything.

#### G3 — The capability descriptor schema is not specified

**Blocker for the planner; the platform's central risk.**

[05 §3.2.2] lists descriptor *fields* and names `semantics` as *"the field the platform lives or dies by."* [05 Q1] then asks whether `semantics` is structured or free-text — **unresolved**, marked *"the question this entire document rests on."*

[08]'s planner consumes it. [09]'s tool resolution consumes it. Without the schema, neither can be built.

**Recommendation:** resolve [05 Q1] **empirically before implementation** — author 20–30 real capability descriptors across two unrelated domains, and measure whether a model selects correctly from them. This is a one-to-two-week spike, and it de-risks the platform's core thesis. Do it before writing planner code, not after.

### 2.2 Lifecycle gaps

| Lifecycle | Status | Gap |
|---|---|---|
| **Runtime lifecycle** | Partial — [03 §3.7] composition roots, [22] unwritten | Startup ordering, readiness semantics per run mode, graceful drain of in-flight streams and leases, and **what "ready" means when `ConfigurationProvider` is unreachable** are unspecified. That last one is not obvious: a runtime that cannot resolve configuration is arguably not ready, but failing readiness for *all* tenants because *one* consumer's provider is down would be wrong |
| **Deployment lifecycle** | [22] unwritten (W6) | Covered by plan |
| **Plugin lifecycle** | **Complete** — [05 §3.4] | Best-specified lifecycle in the set |
| **Provider lifecycle** | Good — [15 §3.3] declared/verified/observed | **Gap:** provider *deprecation* — a model retiring mid-flight for pinned runs ([15 §5] names it, no procedure) |
| **Model lifecycle** | Good — [14 §3.16] | **Gap:** who owns the catalog and its refresh cadence ([14 Q1], unresolved) |
| **Configuration lifecycle** | Good — [01 §3.12] | **Gap:** F8; and no specification of how a consumer *bootstraps* their provider (chicken-and-egg at first deployment) |
| **Schema migration** | **Missing entirely** | G1 |
| **Upgrade strategy** | Partial | [ADR-0000 §8] policy exists; [22] will cover mechanics. **Gap:** upgrading with in-flight durable workflows on old definitions is stated ([07 §3.15]) but the *platform* upgrade path alongside it is not |
| **Disaster recovery** | [22] unwritten | Covered by plan. **Note:** [17 §3.15] and [01 §3.8] already establish the key property — graph intact ⇒ recoverable |
| **Backup/restore** | [22] unwritten | Covered. **Gap:** per-tenant crypto-shredding ([11 §3.9.3]) complicates restore and nobody has said how |
| **Runbooks** | [22] unwritten, index promised | Covered by plan |

### 2.3 Developer and delivery gaps

| Area | Status | Gap |
|---|---|---|
| **SDK strategy** | Thin — [04 §3.11] | Five languages listed with priorities; **no SDK design**: error surfacing, retry defaults, resume helper semantics, versioning against API. For a platform whose adoption depends on SDK quality ([00 §4]), one section is not enough. **Recommend a short SDK design note before P2** |
| **Local development** | **Missing for the platform itself** | [05 §3.11.1] specifies `plugin dev` — excellent. Nothing specifies how a *platform engineer* runs the platform locally: Postgres, NATS, Redis, a fake `ConfigurationProvider`, a stub provider. **For a four-person team this is a week-one need and nobody owns it** |
| **Testing strategy** | [24] unwritten (W6) | Covered — but **five conformance suites are already promised** ([13 §3.13], [14 §3.15], [15 §3.13], [05 §3.13], [24 §3]) and are load-bearing for "supported." They need to exist early, not last |
| **CI/CD architecture** | [24]/[22] unwritten | **Gap:** [15 Q1] — live-provider conformance runs need real credentials and cost money in CI, unresolved and blocking the adapter definition of done |
| **Evaluation harness** | Promised [24 §6] | Depends on consumer-maintained golden sets ([12 Q2]). **The dependency is outside our control and nobody has confirmed the first consumer will provide them** |

### 2.4 Specification gaps within written documents

| Gap | Document | Severity |
|---|---|---|
| Plan IR has elements listed, no schema | [08 §3.4] | Medium — blocks planner implementation |
| Behavior condition grammar described, not specified | [27 §3.4.1] | Medium — blocks the parser |
| Capability descriptor schema | [05 §3.2.2] | **Blocker** (G3) |
| Stream event payload schemas | [16 §3.2] | Medium — blocks SDK |
| Graph node payload schemas | [06 §3.7.1] | Medium — blocks G1 |
| Proto package layout | [04 §3.7] fixed names; [21] unwritten | Low — [21] is scheduled |
| Filter expression grammar | [13 §3.6] described, not formalized | Low-Medium |

---

## 3. Implementation readiness by document

**Legend:** ✅ ready · ⚠️ ready with named assumptions · ⛔ blocked

| # | Document | Ready? | Blocking decisions | Safe to defer past P1 |
|---|---|---|---|---|
| 00 | Vision | ✅ | — | Q2 baseline measurement |
| 01 | Architecture | ⚠️ | F1, F2, F7 | Q5 scale envelope, Q8 config granularity |
| 02 | Domain Model | ⚠️ | **G1 (no physical model)**, F6 | Q3 CQRS read path, Q4 `ExternalRef` version |
| 03 | Hexagonal | ⚠️ | Q2 (can lint enforce signatures?), F5 | Q3 config-provider repo location |
| 04 | Service Boundaries | ✅ | F7 | Q3 run-mode merge, extraction sequencing |
| 05 | Plugin System | ⛔ | **Q1 descriptor schema (G3)**, Q5 bidirectional streaming | Q3 version retention tuning, Q6 per-version deployment cost |
| 06 | AI Orchestrator | ⚠️ | **F1**, F3 | Q2 parallel stages, Q4 stage replay |
| 07 | Workflow Engine | ⚠️ | **F2**, F4 | Q3 snapshot strategy, Q5 content-based correlation, Q6 partitioning (→ G1) |
| 08 | Planner | ⛔ | **G3**, Q6 transitive invalidation (**correctness-critical**) | Q4 plan caching, Q2 strategy default |
| 09 | Tool System | ⚠️ | Q1 (measure impls/capability — see C1) | Q4 composed tools, Q6 lock enforcement |
| 10 | Agent Framework | ⚠️ | F4, Q2 budget allocation (**affects the termination proof**) | Q6 handoff (recommend cutting), Q3 failure detail |
| 11 | Memory | ⚠️ | Q1 extraction quality measurement | Q2 procedural memory, Q4 sibling visibility, Q5 decay |
| 12 | Knowledge Platform | ⚠️ | Q1 ACL staleness acceptability (**security**) | Q3 chunking default, Q4 rerank, Q5 cross-collection |
| 13 | Vector Layer | ✅ | Q2 `wait_for_visible` | Q1 over-fetch tuning, Q5 multi-vector |
| 14 | AI Gateway | ⚠️ | **Q1 catalog ownership** | Q4 hedging, Q6 batch API |
| 15 | Provider Adapters | ⚠️ | **Q1 live conformance in CI** | Q3 OpenAI-compatible shared adapter, Q6 in-place model updates |
| 16 | Streaming | ⚠️ | F1, Q2 filtered subscriptions | Q1 retention tuning, Q5 per-type filtering |
| 17 | Event Bus | ⚠️ | **Q2 public bus exposure** | Q1 retention, Q3 stage-event default |
| 18 | Security | ⚠️ | Q1 hash salting, Q2 middleware audit, Q3 derived egress | Q6 default PII set, Q7 external review |
| 23 | Observability | ⚠️ | Q3 diagnostic surface (F7) | Q1 sampling rate, Q2 analytics store |
| 27 | Behavior Framework | ⚠️ | Q2 short-circuit existence | Q1 complexity bounds, Q5 second-pass (recommend cutting) |

**Two documents are blocked** ([05], [08]) and both block on the same thing: **G3, the capability descriptor schema.**

---

## 4. Complexity review — the critical part

### 4.1 Over-engineering for P1

Each item: what is specified, what P1 actually needs, and what is preserved.

#### C1 — Two registries (Capability + Tool)

**Specified:** [ADR-0019], [09 §3.2] — separate registries, separate binding times, late tool binding with fallback.

**The doubt is already in the documents.** [09 Q1]: *"What is the real mean implementations-per-capability? If it is ~1.0, the two-registry separation is ceremony."*

**Assessment:** at P1, with one plugin and a handful of capabilities, it will be **exactly 1.0**. The separation buys fallback-without-replanning, which cannot occur when there is one implementation.

**Recommendation:** build **one registry with two query paths** — resolve-by-requirement (planning) and resolve-implementation (execution). Keep the *conceptual* separation, the two binding times, and the `ToolBinding` record. Defer the second physical registry until a capability genuinely has two implementations.

**Preserved:** [ADR-0000 P22]'s semantics, the late-binding property, and the ability to split later. **Saved:** perhaps 1.5 engineer-months and a permanent conceptual tax on every new engineer.

#### C2 — Six memory layers

**Specified:** [11 §3.2] — working, conversation, episodic, semantic, procedural, reference; each with independent retention, indexing, consolidation.

**Assessment:** **procedural memory is speculative.** [11 §3.12] positions it as feeding planner strategy selection — genuinely interesting, entirely unproven, and useless until there is enough execution history to learn from. [11 Q2] already asks whether it ships at P1. Episodic and semantic are also hard to distinguish before real usage ([11 §6] concedes this).

**Recommendation for P1:** **conversation** and **semantic**, plus **reference** (cheap, needed by [12]). Working memory moves to run state (F3). Episodic and procedural after P2.

**Preserved:** the layer abstraction, so adding three later is additive.

#### C3 — Behavior framework, full scope

**Specified:** [27] — 8 trigger types, 8 influence types, bounded condition language, groups with parameters, 6-state lifecycle, stateless A/B, automatic suppression, non-activation telemetry.

**Assessment:** this is a **product in its own right**, roughly 3–4 engineer-months. It is also the platform's most speculative feature — no consumer has yet asked for it, and [ADR-0000 §14.14–15] exist because we are unsure it will be used correctly.

**Recommendation for P1:** three triggers (**keyword, event, conversation context** — all deterministic and cheap), four influences (**instructions, capability filter, knowledge scope, escalation**), no groups, no A/B, no lifecycle beyond active/inactive, **no second-pass triggers** ([27 Q5] — cut), **and no deterministic short-circuit** ([27 Q2] — cut, which also gives P20 a structural guarantee rather than an observational one).

**Preserved:** the schema shape, the composition rules, and the removal test.

#### C4 — Five agent topologies with handoff

**Specified:** [10 §3.8] — single, supervisor, sequential handoff, parallel, hierarchical; delegation and handoff as separate primitives with independent bounds.

**Assessment:** handoff adds a bound, a loop detector, a whole topology to prove, and a context-transfer protocol — for a pattern no consumer has requested. [10 Q6] asks whether it should ship at P1.

**Recommendation for P1:** **single and supervisor topologies, delegation only.** Cut handoff. Parallel and hierarchical follow from supervisor + delegation and need no new machinery.

**Preserved:** the termination proof (simpler without handoff), the agent-as-configuration model.

#### C5 — Six provider adapters

**Specified and locked** by the product owner.

**Assessment — respectful pushback:** each adapter is roughly 0.7–1.0 engineer-months including conformance, live verification, catalog entries, and quirk documentation ([15 §3.15]'s 14 steps). Six is **4–6 engineer-months, 25–30% of the entire P1 budget**, spent on breadth rather than depth. And [15 Q1] — how live conformance runs work in CI — is unresolved, so the definition of done is currently unachievable for any of them.

**Recommendation:** ship **two at P1** (one hosted, one local — Ollama is valuable precisely because it makes local development free and offline). Add the rest in P2 once the adapter contract has survived two implementations. **This is the single largest scope saving available.**

**If the six-adapter decision stands**, that is legitimate — but it should be a conscious trade against roughly one third of the memory, knowledge, or workflow scope, not an addition to them.

#### C6 — Seven vector backends

**Specified:** [13 §3.12].

**Assessment:** [13 Q4] already asks which ship at P1, and [13 §8] already recommends restraint: *"Two well-tested adapters are worth more than six partly-verified ones."*

**Recommendation:** **pgvector only** at P1. [ADR-0006] makes it the default; the conformance suite is what matters, and it is written against one adapter as easily as seven.

#### C7 — The workflow engine

**Specified:** [07] — durable execution, event-sourced history, replay, leasing, timers, compensation, versioning, child workflows, 16 node types.

**Assessment:** this is **the single largest component in the platform**, roughly 4–6 engineer-months, and it is being built from scratch ([ADR-0003]). [07 §6] already concedes Temporal *"remains the strongest rejected alternative."*

**The honest observation:** the P1 use case for durability is **approval-gated tools** ([09 §3.9]) and long-running ingestion ([12 §3.4]). Both are narrow. The full engine — compensation sagas, child workflows, dynamic hybrid definitions, forced migration — serves use cases nobody has yet.

**Recommendation for P1:** build a **suspend-and-resume executor**, not a workflow engine. Durable state, leases, timers, one linear node sequence, resume after suspension. That is perhaps 1.5–2 engineer-months and covers approvals and ingestion completely. The full graph engine, compensation, and child workflows come in P2 behind the same `WorkflowRuntime` port ([ADR-0003]), which exists precisely to allow this.

**Preserved:** the port, the durability boundary, the version-pinning rule.

#### C8 — Sixteen pipeline stages

**Specified:** [06 §3.5].

**Assessment:** several stages are trivial at P1 or serve deferred features. With C2, C3, C4 applied, Behavior Resolution shrinks, Memory Operations serves two layers, and Tool Planning has nothing to plan when chains are not yet supported.

**Recommendation for P1 — nine stages:** Request Normalization · Context Loading · Behavior Resolution · Planning · Capability Resolution · Knowledge Retrieval · Prompt Construction · Provider Routing → LLM Execution → Response Validation → Tool Execution *(the loop)* · Response Finalization · Persistence.

Memory Operations folds into Context Loading; Tool Planning folds into Planning; Post-processing folds into the [16 §3.9.2] emission gate; Streaming becomes middleware (F1).

**Preserved:** the stage contract, the composition mechanism, the loop, and the ability to add the rest without touching the core ([06 §3.2]'s closure test).

### 4.2 Maintenance burden

| Concern | Assessment |
|---|---|
| **Provider capability matrices** ([15 §3.12]) | Requires re-verification each release, across six providers. **Real recurring cost.** [15 Q4] asks if it can be automated — it must be, or it will rot |
| **Model catalog** ([14 §3.3]) | Pricing and availability change on provider schedules. [14 Q1] unresolved. **Every cost figure depends on it and nothing detects staleness** |
| **Five conformance suites** | Vector, provider, plugin, memory-store, event-consumer. Substantial, and all are the definition of "supported." Correct, but front-loaded work |
| **Golden sets** ([12 §3.13], [24 §6]) | Consumer-maintained. **Outside our control**, and quality gates decay silently if they go stale ([12 Q2]) |
| **Ten version surfaces** ([ADR-0000 §9.1]) | Independently versioned by design. [A2] would own the matrix — **not yet approved** |

### 4.3 Bottleneck candidates

| Candidate | Risk | Mitigation status |
|---|---|---|
| **Per-run event sequencer** ([16 §3.3]) | Serializes concurrent stages and parallel tool calls | Per-run, not global — bounded. **Acceptable** |
| **Execution Graph writes** | Every decision, every run | **F3 materially reduces this.** [06 Q1] should be re-asked after F3 |
| **Configuration resolution** | On the critical path, external dependency | Two-tier cache, ≥99% hit target ([ADR-0000 §10.2]). **Acceptable, monitored** |
| **Capability registry semantic index** | Every planning cycle | Descriptor embeddings precomputed ([05 §3.3.3]). **Acceptable** |
| **Outbox relay** | Every event-producing transaction | Single relay per deployment is a throughput ceiling. **Not analyzed anywhere.** Should be partitionable by tenant — worth stating in [A5] |
| **Postgres as the everything-store** | Graph, history, memory, documents, vectors, outbox, audit | **The most likely first bottleneck.** [A5] must address partitioning, and [04 §3.5]'s extraction candidates exist for this reason |

---

## 5. Long-term scalability

Evaluated against the five deployment shapes, asking specifically: **does supporting this require architectural redesign?**

| Shape | Verdict | Basis | Residual concern |
|---|---|---|---|
| **Single-tenant** | ✅ **Strong** | [ADR-0000 P21] — cardinality one, no mode, no conditional path. `TenantResolver` adapter is the only difference | Overhead of engaged isolation at cardinality one is accepted and bounded ([ADR-0000 §14.17]) |
| **SaaS multi-tenant** | ✅ **Strong** | Pooled + RLS ([ADR-0005]); tenant-composed keys, namespaces, subjects; **tenant excluded from metrics** ([23 §3.6.2]) | Postgres RLS at high tenant count and graph volume — **[A5] must address partitioning** |
| **Self-hosted enterprise** | ✅ **Strong** | Ollama + pgvector + in-cluster NATS + local `ConfigurationProvider` = **no external dependency required** | The consumer must still implement `ConfigurationProvider` — a real adoption cost ([00 §9 R9]) |
| **Kubernetes** | ✅ **Strong** | One image, four run modes, stateless, no affinity, KEDA-friendly signals ([01 §3.11]) | [22] unwritten but the design constraints are already established |
| **On-premise / air-gapped** | ⚠️ **Good with a caveat** | Ollama, pgvector, NATS all run locally | **Model catalog refresh** ([14 §3.3]) assumes external updates. Air-gapped needs an offline catalog bundle — **not specified anywhere** |
| **Cloud-native** | ✅ **Strong** | Managed Postgres, managed vector, hosted providers all supported behind ports | — |
| **Future microservices** | ✅ **Strong** | [04 §3.4] extraction criteria; [04 §3.5] ranked seams; **empty internal surface makes extraction visible** ([04 §3.8]) | Module boundaries are lint-enforced but eroded by legal function calls — [04 §6] concedes this honestly |

**Overall: the architecture scales across all target shapes without redesign.** The two genuine gaps are **Postgres partitioning** (G1) and an **air-gapped catalog story** — both specification gaps, not architectural ones.

---

## 6. Risk register

Ranked by **impact × probability**, with implementation complexity and architectural consequence.

### 6.1 Must resolve before implementation

| # | Risk | Impact | Prob | Complexity | Consequence if unresolved |
|---|---|---|---|---|---|
| R1 | **No data model** (G1) | Critical | Certain | Medium | Four engineers invent incompatible schemas in week one |
| R2 | **Capability descriptor unproven** (G3, [05 Q1]) | Critical | High | Low (a spike) | The platform thesis is untested; planner may be unbuildable as designed |
| R3 | **No error taxonomy** (G2) | High | Certain | Low | Every component invents its own; retry and gRPC mapping become inconsistent |
| R4 | **Sequence ownership contradiction** (F2) | High | Certain | Low | Graph schema cannot be written; retrofitting is a painful migration |
| R5 | **Streaming modelled as a stage** (F1) | High | Certain | Low | An implementer builds a buffering stage and destroys TTFT structurally |
| R6 | **P1 scope 3–4× capacity** (§7) | Critical | Certain | — | Six months produces a half-built platform with no working path |
| R7 | **No local development story** (G3/2.3) | High | Certain | Low | Week-one friction for every engineer, permanently |

### 6.2 Should resolve during P1

| # | Risk | Impact | Prob | Complexity |
|---|---|---|---|---|
| R8 | Live-provider conformance in CI unresolved ([15 Q1]) | High | High | Medium |
| R9 | Model catalog ownership and staleness ([14 Q1]) | High | High | Low |
| R10 | Transitive invalidation on partial replanning ([08 Q6]) — **correctness** | High | Medium | Medium |
| R11 | Agent budget allocation eager vs lazy ([10 Q2]) — affects the termination proof | Medium | Medium | Low |
| R12 | Audit from call sites, not middleware ([18 Q2]) | High | Medium | Low |
| R13 | Plugin egress allowlists operator-authored ([18 Q3]) | Medium | Medium | Low |
| R14 | Content hashes unsalted ([18 Q1]) | Medium | Medium | **Very low** |
| R15 | Bus exposure decision ([17 Q2]) — permanent contract if wrong | High | Medium | Low |
| R16 | Extraction quality unmeasurable ([11 Q1]) | High | High | Medium |
| R17 | Golden sets depend on consumer ([12 Q2]) | High | Medium | Low (organizational) |
| R18 | Outbox relay throughput ceiling (§4.3) | Medium | Medium | Medium |

### 6.3 Can defer

| # | Risk | Why deferrable |
|---|---|---|
| R19 | ACL staleness window ([12 Q1]) | Only matters when a consumer has ACL-bearing sources; not at P1 |
| R20 | Procedural memory value unproven ([11 Q2]) | Cut from P1 (C2) |
| R21 | Behavior framework misuse ([ADR-0000 §14.14]) | Cut to a subset (C3); observational detectors already designed |
| R22 | Two-registry ceremony ([09 Q1]) | Deferred by C1's single-registry-two-paths approach |
| R23 | Vector adapter breadth ([13 Q4]) | Cut to pgvector (C6) |
| R24 | Air-gapped catalog | No air-gapped consumer identified |
| R25 | External security review ([18 Q7]) | Before GA, not before P1 |
| R26 | In-place provider model updates ([15 Q6]) | No mitigation exists; accept and monitor |

---

## 7. Implementation roadmap

### 7.1 The scope problem, quantified

Rough order-of-magnitude, based on the specified surface. **Treat as ±40%.**

| Area | Engineer-months |
|---|---|
| Foundation: binary, run modes, config, `ExecutionContext`, tenancy, Postgres, telemetry, gRPC edge | 2–3 |
| Orchestrator + stages + Execution Graph | 3–4 |
| Capability registry + semantic discovery | 2–3 |
| Plugin host + SDK + sandbox + conformance | 3–4 |
| Tool system + policy gate + HITL | 2–3 |
| Planner (4 strategies, validation, replanning) | 3–4 |
| **Workflow engine (full)** | **4–6** |
| Agent framework | 2–3 |
| Behavior framework (full) | 3–4 |
| Memory (6 layers, pipeline, hybrid retrieval, erasure) | 3–4 |
| Knowledge platform (9-stage ingestion, 6-stage retrieval, generations) | 4–5 |
| Vector layer + conformance + 7 adapters | 4–5 |
| Gateway (routing, modalities, caching, budgets) | 3–4 |
| **6 provider adapters + conformance** | **4–6** |
| Streaming (events, resume, backpressure, transports) | 2–3 |
| Event bus (outbox, taxonomy, replay, DLQ) | 2 |
| Observability (5 signals, zones, diagnostics) | 3–4 |
| Security (two-phase, secrets, supply chain, testing) | 2–3 |
| SDKs + reference `ConfigurationProvider` | 2–3 |
| Test infrastructure, 5 conformance suites, eval harness | 3–4 |
| CI/CD, deployment, migrations, runbooks | 2–3 |
| **Total** | **60–85** |

**Four engineers over six months ≈ 24 engineer-months gross, ~18–20 net** after ramp, review, and operational overhead.

**The documented P1 is 3–4× capacity.** This is the review's most important finding. Everything else is fixable in days; this is not fixable by working harder.

### 7.1a The scope estimate is superseded — and what does *not* change

> **Recorded 2026-07-23.** Implementation will be produced almost entirely with Claude Code. **§7.1's engineer-month estimate is therefore not the binding constraint**, and the "3–4× too large" conclusion in §0 does not hold as stated. This section replaces it honestly rather than deleting it.

**What genuinely changes:**

| Cost that collapses | Why |
|---|---|
| Breadth of near-identical implementations | Six provider adapters, seven vector adapters, five conformance suites — these are specification-following work, and specification-following is what generation is best at |
| Boilerplate: mapping layers, repositories, DTO translation, wiring | Mechanical given a schema |
| Test volume | Conformance and property tests are cheap to produce once the contract is precise |
| **Therefore C5 and C6 are withdrawn as scope arguments** | Adapter breadth is no longer a meaningful cost |

**What does not change, and becomes the real constraint:**

| Constraint | Why generation does not help |
|---|---|
| **Review capacity** | Someone must read, understand, and approve. This is human-bound and is now the bottleneck |
| **Integration and emergent behaviour** | Twenty-one interacting subsystems do not get simpler because the code was generated. Debugging a replay divergence or a budget leak across the agent tree is human work |
| **Operational surface** | Six provider adapters means six sets of quirks, six live-credential conformance runs, six things that fail at 3am. **Ops burden is unchanged by authorship** |
| **Correctness judgement** | Whether the descriptor spike succeeded, whether recall is good enough, whether a leakage test is complete — all require judgement about *results*, not code |
| **Recurring verification** | Capability matrices and the model catalog need re-verification every release ([15 Q4], [14 Q1]). Perpetual human attention |
| **Wrong decisions** | Cost identically regardless of who typed the code, and are cheaper to generate more of |

**Two consequences worth stating:**

1. **Architecture completeness matters *more*, not less.** Generated code follows the specification closely — which means an underspecified contract produces *confidently wrong code at volume*. Ambiguity that a human implementer would surface as a question becomes a plausible-looking implementation instead. **This strengthens [ADR-0000 P23] rather than relaxing it.**

2. **Reviewability becomes an architectural requirement.** The controls already in the architecture — banned-noun and banned-identifier gates, import-boundary lint, conformance suites as the definition of "supported", structural rather than disciplinary security controls ([18 §3.13]) — are precisely the mechanisms that make generated code reviewable at scale. **They were designed for discipline; they turn out to be load-bearing for verification.** [18 Q2] and [18 Q3] — converting the two remaining disciplinary controls to structural — rise in priority for exactly this reason.

**Which §4 recommendations survive, and why:**

| Recommendation | Status under generated implementation |
|---|---|
| C5 six adapters, C6 seven vector backends | **Withdrawn.** Breadth is cheap now |
| C2 memory layers, C3 behaviors, C4 agent topologies | **Deferred by P23, not cut.** Architecture stays whole; implementation is phased |
| **C7 workflow engine** | **Stands, for a different reason.** Not cost — *correctness risk*. A from-scratch durable executor with replay determinism is the component where a subtle bug is hardest to detect and most damaging, and generation speed does not reduce that. Ship suspend-and-resume first because it is *verifiable*, not because it is cheaper |
| **C1 two registries** | **Stands, weakly.** The cost was never mainly code; it is the conceptual tax on every reviewer. [09 Q1] should still be measured |
| C8 nine stages | **Withdrawn as scope; retained as sequencing.** Build stages in dependency order; there is no reason to omit any |

### 7.2a Accepted approach — architecture complete, implementation incremental

**The scope problem is solved by deferring implementations, not by cutting architecture** ([ADR-0000 P23]). Every port, contract, schema, and extension point ships in P1. What varies is how many implementations sit behind them.

| Subsystem | Architecture in P1 | Implementation in P1 |
|---|---|---|
| Workflow | **Full `WorkflowRuntime` port**, definition model, node contract, versioning | Suspend-and-resume executor only |
| Agents | **Full contract**, `agent` capability kind, registry integration, API | Single-agent activation only |
| Behaviors | **Full schema**, 8 triggers and 8 influences in contract, bounded language | 3 deterministic triggers, 4 influences, active/inactive |
| Memory | **All six layers** in the abstraction, full pipeline contract | Conversation, semantic, reference |
| Providers | **Full adapter contract**, capability model, conformance suite against all six | **OpenAI + Anthropic** |
| Vector | **Full capability model**, filter language, conformance suite | pgvector |
| Knowledge | Full ingestion and retrieval contracts | Core path, one index generation |

**The test applied to every deferral** ([ADR-0000 P23]): can it be implemented later without changing a published contract, schema, proto, or another component? Where the answer was no, the contract ships now.

### 7.2 *(superseded by §7.2a)* Original recommendation — ~25–30% of documented scope

**Goal: one complete, correct, observable path through the platform, end to end**, with every seam preserved.

**In:**
- Foundation, all four run modes, tenancy at both cardinalities
- Orchestrator with **nine stages** (C8), Execution Graph, streaming as middleware (F1)
- Single capability registry with two query paths (C1)
- Plugin host, plugin SDK, **one reference plugin**, out-of-process gRPC, conformance suite
- Tool system with policy gate and approval gating
- Planner: **direct and LLM-assisted** strategies only, full six-check validation
- **Suspend-and-resume executor** (C7), not the full workflow engine
- Memory: **conversation + semantic + reference** (C2)
- Knowledge: ingestion and hybrid retrieval, **pgvector only** (C6), one index generation
- Gateway with **two provider adapters** (C5)
- Streaming with resume; event bus with outbox
- Observability: all five signals, zones, **audit from middleware** (R12)
- Security: two-phase authorization, secret non-serializability, supply chain
- Go SDK + reference `ConfigurationProvider`

**Out, deferred to P2+:** full workflow graph engine, compensation, child workflows · agent framework · behavior framework beyond a minimal subset · episodic and procedural memory · four more provider adapters · six more vector adapters · composed tools and chains · rule-based and hybrid planners · multi-modality beyond chat and embeddings · TS/Python/Java/.NET SDKs.

### 7.3 Critical path and milestones

```mermaid
flowchart LR
    M0["<b>M0 · Foundation</b><br/>4–6 wks<br/><i>binary · config · ExecutionContext<br/>tenancy · Postgres · telemetry · gRPC</i>"]
    M1["<b>M1 · Walking skeleton</b><br/>4 wks<br/><i>gateway + 1 adapter · 5 stages<br/>graph · streaming</i>"]
    M2["<b>M2 · Capabilities</b><br/>5–6 wks<br/><i>registry · plugin host + SDK<br/>tool system · policy gate</i>"]
    M3["<b>M3 · Knowledge + memory</b><br/>4–5 wks<br/><i>ingestion · retrieval · pgvector<br/>conversation + semantic memory</i>"]
    M4["<b>M4 · Planning + durability</b><br/>4–5 wks<br/><i>planner · validation<br/>suspend/resume · approvals</i>"]
    M5["<b>M5 · Hardening</b><br/>3–4 wks<br/><i>2nd adapter · security tests<br/>eval harness · runbooks</i>"]

    M0 --> M1 --> M2 --> M3 --> M4 --> M5

    style M1 fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style M2 fill:#e8f0fe,stroke:#1a73e8,stroke-width:2px
```

**M1 is the most important milestone.** A single turn executing end to end — authenticated, tenant-scoped, planned trivially, routed to a model, streamed, recorded in the graph, observable — proves the foundation. **Nothing else should start before M1 works.**

### 7.4 Parallelization for four engineers

| Engineer | M0–M1 | M2 | M3 | M4 | M5 |
|---|---|---|---|---|---|
| **A — Runtime core** | Binary, run modes, `ExecutionContext`, composition roots | Orchestrator, stages, graph | Stage integration | **Suspend/resume executor** | Hardening |
| **B — Data & config** | Postgres, **[A5] schema**, migrations, RLS, `ConfigurationProvider` adapter + cache | Registry persistence | **Knowledge ingestion + retrieval, pgvector** | Memory | Backup/restore |
| **C — Model & edge** | Gateway skeleton, **adapter #1**, streaming, gRPC edge, SDK | Stream resume, event bus + outbox | Prompt construction | Routing, budgets | **Adapter #2**, conformance |
| **D — Extensibility & quality** | Telemetry, observability ports, **local dev environment** | **Plugin host + SDK + reference plugin**, tool system, policy gate | Conformance suites | **Planner**, validation | Security tests, eval harness |

**Genuinely parallel:** provider adapters, vector adapters, SDK, conformance suites, telemetry.
**Serialized by dependency:** `ExecutionContext` → everything · graph schema → orchestrator and workflow · registry → planner and tools · gateway → orchestrator.

**Cross-cutting ownership** — assign explicitly or it will not happen: error taxonomy (A), data model (B), conformance-suite conventions (D), local dev (D).

### 7.5 Pre-implementation work — two to three weeks, before M0

| Task | Owner | Duration | Unblocks |
|---|---|---|---|
| **Capability descriptor spike** — 20–30 real descriptors across two domains, measure selection accuracy | D + product | 1–2 wks | R2, [05], [08] |
| **[A5] Data Model & Migrations** | B | 1 wk | R1, everything |
| **Error taxonomy specification** | A | 2 days | R3, every component |
| **Fix F1 and F2** in [06], [07], [16] | A | 1 day | R4, R5 |
| **Local dev environment** | D | 3 days | R7 |
| Decide R14 (hash salting), R15 (bus exposure), [23 Q3] (diagnostics surface) | Platform + product | 1 day | Permanent contracts |

**This is the highest-leverage three weeks available.** Every item is cheap now and expensive after code exists.

---

## 8. Final recommendation

> **"If a team of four senior Go engineers started implementation tomorrow, is this architecture complete enough to build from with confidence?"**

## **Yes — after the W6a deliverables and the descriptor spike.**

> **Updated 2026-07-23 following decisions.** F1, F2, F4, F5 are fixed. F3 is addressed by measurement rather than a split. Scope is resolved by [ADR-0000 P23]'s deferral model. **The remaining gate is W6a: A5, A6, A7, A8, 25, 20/21 — plus the capability descriptor spike.**

### What makes the answer yes

The architecture is **unusually well-specified**. Twenty-one documents, thirty-five ADRs, and no circular dependencies. The boundaries that matter — domain-agnosticism, capability/tool, memory/knowledge, graph/bus, planning/execution — are drawn precisely and hold under adversarial reading. The principles are enforceable rather than aspirational: most are machine-checked, and where they are not, [18 §3.13] says so explicitly rather than implying otherwise.

Three properties stand out as genuinely strong:

1. **[18 §3.7.3]** — injection and jailbreak affect what the model says, not what it can do. Architectural rather than model-dependent, and testable.
2. **[ADR-0000 P18]** — `ExecutionContext` makes tenancy, correlation, and budget structurally unforgettable, which is why five other documents get their guarantees nearly free.
3. **Consistent honesty about limits.** [15 Q6], [12 §3.10.2], [01 §3.9.3], [11 §6], [18 §5.1] all name what is *not* solved. That is rarer than good design and worth more during an incident.

### What must happen first — three weeks

1. **Write [A5] Data Model & Migrations** (R1). Nothing can start without it.
2. **Run the capability descriptor spike** (R2). It tests the platform's central thesis for one to two weeks of work. **If it fails, the planner design changes and it is far better to know now.**
3. **Specify the error taxonomy** (R3). Roughly 800 words, unblocks ten documents.
4. **Fix F1 and F2** — one day, and both become migrations if deferred.
5. **Build the local dev environment** (R7).
6. **Decide the three permanent-contract questions**: hash salting, bus exposure, diagnostics surface.

### What must change — scope

**The documented P1 is three to four times what four engineers can deliver in six months.** §7.2's reduced P1 preserves every principle, every port, and every extraction seam, while cutting to roughly 25–30% of the surface. The cuts I would defend most strongly:

- **Suspend-and-resume instead of the full workflow engine** (C7) — saves 3–4 engineer-months, covers every P1 use case, and the `WorkflowRuntime` port exists precisely to allow it.
- **Two provider adapters instead of six** (C5) — saves 3–4 engineer-months. This contradicts a locked decision, and I am raising it deliberately: six adapters is a quarter of the P1 budget spent on breadth before depth is proven.
- **Defer the agent and behavior frameworks entirely** — saves 5–7 engineer-months on two features no consumer has yet asked for.

### What can safely be deferred

Everything in §6.3, plus: multi-language SDKs, additional vector backends, composed tool chains, rule-based and hybrid planners, episodic and procedural memory, non-chat modalities, cross-collection retrieval, and the full behavior lifecycle. **None of these require architectural change to add** — that is the strongest evidence the architecture is right.

### The uncomfortable finding

If I were to name one thing that could still be wrong at a fundamental level, it is this:

**The platform's entire domain-agnosticism thesis rests on one unproven mechanism — that a capability descriptor can carry enough semantics for a model to select correctly without knowing names** ([05 §3.2.2], [ADR-0000 P17]). Every document assumes it works. [05 Q1] and [00 §9 R5] both flag it. **Nobody has tried it.**

If descriptors prove inadequate, the natural fix is to let the planner see names — which would falsify [ADR-0000 §3.2] and make this a well-architected single-domain platform rather than a domain-agnostic one. That would not be a disaster, but it would be a different product than the one these documents describe.

**Do the spike first.** Everything else in this review is engineering. That one is the thesis.

---

## 9. Recommended immediate actions

| # | Action | Owner | Before |
|---|---|---|---|
| 1 | Capability descriptor spike | Platform + product | M0 |
| 2 | Write [A5] Data Model & Migrations | Platform | M0 |
| 3 | Extract and specify the error taxonomy | Platform | M0 |
| 4 | Fix F1 (streaming as middleware) in [06], [16] | Platform | M0 |
| 5 | Fix F2 (dual sequence) in [07], [16], and [A5] | Platform | M0 |
| 6 | Resolve F5 (port naming), F6 (Turn:Run), F7 (diagnostics), F8 (config classes) | Platform | M0 |
| 7 | Apply F3 — working memory out of the graph — to [06], [11] | Platform | M0 |
| 8 | Decide P1 scope against §7.2 | **Product owner** | M0 |
| 9 | Reconsider the six-adapter decision against §7.1's budget | **Product owner** | M0 |
| 10 | Decide R14, R15, [23 Q3] — permanent contracts | Product owner | M0 |
| 11 | Build the local development environment | Platform | M0 |
| 12 | Write W6 in the order [A5] → 25 (errors) → 24 → 22 → 19 → 20 → 21 | Platform | During P1 |

**Note on W6 sequencing:** the plan has W6 as 19, 20, 21, 22, 24, 25. I recommend reordering — **[A5] and the error taxonomy from [25] are needed before implementation**, while [20] and [21] can be written alongside M1 since [04 §3.7] already fixed the package structure and the public surface.
