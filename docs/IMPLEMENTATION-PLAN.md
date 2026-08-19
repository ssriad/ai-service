# Implementation Plan — Parallel Execution

> **Status:** For approval
> **Date:** 2026-07-23
> **Decision:** Implementation proceeds **in parallel** with [SPIKE-01](SPIKE-01-capability-descriptor.md), with an explicit freeze line
> **Governs:** the order work is done in, and what may not be built until the spike returns

---

## 1. The decision

Implementation of the core runtime begins now, in parallel with SPIKE-01. The spike validates **one module's central assumption** — descriptor-based capability selection — not the platform.

**This is correct and the analysis below supports it.** Roughly 85% of the documented surface has no dependency on the spike outcome.

**But "independent" is not quite true in three places** (§3), and one of them would freeze the platform's least-validated artifact as a permanent public contract. Those are the substance of this document.

---

## 2. Dependency analysis

Every item from the proposed list, checked against the documents.

### 2.1 Genuinely independent — build now

| Area | Why the spike cannot affect it |
|---|---|
| Bootstrap, composition roots, DI | [03 §3.7] — wiring, not semantics |
| Configuration system | [01 §3.12], [ADR-0014] — transport and caching |
| `ExecutionContext` | [ADR-0012] — identity, correlation, budgets. No descriptor involvement |
| Database layer, migrations | [A5] — schema is fixed; the descriptor is stored **opaquely** (§3.3) |
| Authentication, authorization | [18 §3.3–3.4] — scopes are opaque strings either way |
| **Execution Graph** | [06 §3.7], [ADR-0021] — records decisions; indifferent to how they were made |
| Event Bus, outbox | [17] — distribution |
| Observability, five signals, zones | [23] |
| Security infrastructure | [18] — secrets, supply chain, policy gate |
| Provider abstractions, AI Gateway | [14] — routing on model requirements, not capabilities |
| Provider adapters | [15] |
| Streaming | [16] |
| **Plugin host** | [05 §3.5] — process isolation, transport, lifecycle |
| Conformance framework | [24 §3] |
| **Verification gates, analyzers** | [25 §18] — and these come **first** (§5) |
| Local dev environment | [A8] |
| CI/CD, test infrastructure | [24] |

### 2.2 Splits — part now, part later

| Area | Build now | Wait |
|---|---|---|
| **Capability Registry** | §3.2's split | §3.2's split |
| **gRPC contracts** | Six of eight services | `CapabilityService` shape (§3.1) |

### 2.3 Frozen until the spike returns

| Area | Why |
|---|---|
| Planner decomposition ([08 §3.5] Decomposer) | The probabilistic component the spike measures |
| Semantic capability discovery ([05 §3.3.3]) | Presentation strategy is a spike output |
| Descriptor **presentation** to a model ([A6 §8]) | Exactly what is under test |
| [A6]'s schema as a **published contract** | §3.1 — the important one |

---

## 3. The three traps

### 3.1 Publishing the descriptor schema before it is validated

**The most damaging of the three, and the least obvious.**

[20 §3.3]'s `CapabilityService.DescribeCapability` is **T1 — stable** ([ADR-0017]). If it returns the full [A6] descriptor, then [A6]'s schema becomes a **permanently versioned public contract** — additive-only, 12-month deprecation, SDK-generated in five languages.

[A6] is explicitly marked ***"candidate until §7's spike passes."*** [SPIKE-01 §13] lists outcomes that **change the schema**: tightening authoring rules, dropping `disambiguation`, simplifying substantially if the free-text ablation matches.

**Publishing it now means the spike could tell us to change something we have already promised not to change.**

| Mitigation | Detail |
|---|---|
| `CapabilityService` returns a **reduced projection** at P1 | `id`, `kind`, `summary`, `side_effect_class`, `input_schema` — enough for a consumer to render a catalogue |
| The projection is **stable regardless of spike outcome** | None of those fields is under test |
| Full descriptors are **not** exposed | No RPC returns `action`, `object`, `effects`, or `disambiguation` |
| Promotion after the spike | If richer exposure is wanted, it is an additive change to a validated schema — the easy direction |

**This resolves [20 Q4]**, which asked exactly this and recommended the conservative answer.

### 3.2 The Capability Registry is two things

[05 §3.3] describes one component. It splits cleanly, and only half is under test.

```mermaid
flowchart TB
    subgraph now["Build now — spike-independent"]
        A["Descriptor <b>storage</b><br/><i>opaque JSONB [A5 §4.4]</i>"]
        B["<b>Validation</b><br/><i>A6 §6 admission rules</i>"]
        C["<b>Lifecycle</b><br/><i>register · quarantine · version pin</i>"]
        D["<b>Scoping + authorization</b><br/><i>tenant · principal · scopes</i>"]
        E["<b>Structural filtering</b><br/><i>action · side-effect · tags</i>"]
        F["<b>Symbolic chaining</b><br/><i>exact string matching</i>"]
    end
    subgraph later["Frozen — spike-dependent"]
        G["<b>Semantic indexing</b><br/><i>which fields embed, how</i>"]
        H["<b>Ranking + fusion</b>"]
        I["<b>Presentation</b><br/><i>top-N, prompt shape</i>"]
    end
    now -->|"CapabilityResolver port"| later
    style now fill:#e6f4ea,stroke:#137333
    style later fill:#fff4e5,stroke:#e8710a
```

**Structural filtering and symbolic chaining are not under test.** They are deterministic string matching over `action`, `side_effect_class`, and `effects` — mechanisms the spike *measures the contribution of* (ablations A2, A5) but does not decide the existence of. Even the worst outcome keeps them; it changes how much work they do relative to ranking.

**What is frozen is the probabilistic half**: which fields embed, how candidates rank, and what the model is shown.

### 3.3 The descriptor as a stored type versus a contract

**A subtler version of §3.1.** If a strongly-typed `Descriptor` struct propagates through the registry, the store, and the gRPC mapping, then a post-spike schema change touches every layer.

| Mitigation | Detail |
|---|---|
| Storage is **opaque** — `descriptor JSONB` ([A5 §4.4]) | Already specified; a field change is not a migration |
| The typed struct exists **only at the validation boundary** | Parse, validate, extract the structural fields into columns, store the rest opaquely |
| Structural fields are **promoted to columns** | `action`, `side_effect_class`, `required_scopes` — the ones filtering uses. Stable across spike outcomes |
| Nothing downstream depends on the full struct | The resolver reads columns; the plugin host passes the blob through |

**The spike harness already proves this shape works** — `tools/descriptor-spike/internal/descriptor` parses and validates, while `catalogue` operates on the extracted fields.

---

## 4. What "behind an interface" means concretely

[03 §3.5.1] already declares `CapabilityResolver` in `app/planner`. The interface exists. The question is what P1 puts behind it.

**A deterministic stub resolver**, so the entire runtime can be built, wired, and tested end to end without the planner being real:

| Property | Stub behaviour |
|---|---|
| Selection | **Structural filter only** — action, side-effect class, scopes, symbols. No ranking |
| Ambiguity | Returns all survivors, ordered by capability ID. **Deterministic** |
| Multi-candidate | Fails with a typed error naming the ambiguity rather than guessing |
| Chaining | Real — symbolic matching is spike-independent (§3.2) |
| Model calls | **None** |

**This is not a placeholder that gets thrown away.** It is a legitimate `rule-based` planning strategy ([08 §3.7]), useful permanently for deterministic domains and for testing, and it makes every integration test cheap and offline.

**What it lets us build immediately:** the full pipeline ([06]), tool execution ([09]), the policy gate ([18 §3.8]), approvals ([09 §3.9]), the Execution Graph ([06 §3.7]), streaming ([16]), events ([17]), and every conformance suite — all exercised end to end with no model in the loop.

**After the spike**, the LLM-assisted decomposer and semantic discovery land behind the same port, with the stub retained as a strategy.

---

## 5. Sequencing — gates before generation

**The strongest sequencing argument in this plan**, and it follows from the implementation strategy rather than from taste.

Under generated implementation, the verification gates **are** the review mechanism ([A8 §6.1], [ARCHITECTURE-REVIEW §7.1a]). Building them after a large generated codebase exists means retrofitting compliance onto code that already violates it — which is expensive and, in practice, does not happen.

### 5.1 M0 — the gate layer, first

| # | Deliverable | Why first |
|---|---|---|
| 1 | Repository skeleton per [03 §3.3] | Every gate is path-aware |
| 2 | **Import-boundary lint** ([03 §9.1]) | The single most valuable gate for generated code |
| 3 | ~~**Signature analyzer** ([25 §8])~~ | ✅ **Done — [25] Q1 resolved.** `tools/analyzers/internal/execctxsig`, tested against embedding and generics. **[ADR-0000 P18] is machine-enforceable** |
| 4 | ~~Banned-identifier scans~~ | ✅ **Done** — `bannedident`. Known precision limit on `case`/`account`/`order` recorded in [25 §18], not tuned away |
| 5 | ~~Determinism analyzer~~ ([25 §9]) | ✅ **Done** — `determinism`, type-resolved so shadowing is not a false positive |
| 6 | ~~Error-construction analyzer~~ ([A7 §3.1]) | ✅ **Done** — `errconstruct` |
| — | ~~Import-boundary analyzer~~ ([03 §9.1]) | ✅ **Done** — `importboundary`, the single most valuable gate |
| 7 | Local dev environment ([A8]) | Everything after this is developed against it |
| 8 | `make verify` wiring all of the above | The loop every later change passes through |

**Analyzer status (2026-07-23):** **all five custom analyzers built and passing** — `tools/analyzers`, one binary via `multichecker`. Each has a fixture covering its violations and its false positives. What remains in M0 is infrastructure, not risk: the dev environment ([A8]), migrations against [A5], and `make verify` wiring.

**[25] Q1 is resolved — favourably.** The analyzer is built and handles both doubted cases (embedding, generics), so [ADR-0000 P18] is confirmed machine-enforceable. This was the one M0 risk that could have changed an architectural claim; it did not. The remaining M0 analyzers (import boundary, banned identifiers, determinism, error construction) are lower-risk — the hardest one is done.

### 5.2 M1 onward

| Milestone | Contents | Spike-dependent? |
|---|---|---|
| **M1 — foundation** | `ExecutionContext`, config, Postgres + [A5] schema + RLS, tenancy, error taxonomy, telemetry ports | No |
| **M2 — edge and record** | gRPC server, interceptor stack, Execution Graph, streaming, events + outbox | No |
| **M3 — model plane** | Gateway, two adapters, conformance suite, cost and budgets | No |
| **M4 — extensibility** | Plugin host, registry (§3.2's *now* half), tool system, policy gate, approvals | Partially — split per §3.2 |
| **M5 — knowledge and memory** | Ingestion, retrieval, pgvector, conversation + semantic + reference layers | No |
| **M6 — hardening** | Security tests, chaos, eval harness, runbooks | No |
| **M7 — planner** | **Gated on SPIKE-01.** Decomposer, semantic discovery, presentation | **Yes** |

**M1–M6 is the great majority of the platform** and none of it waits.

---

## 6. The freeze line

Recorded so it cannot erode by increments.

| Frozen until SPIKE-01 returns | Why |
|---|---|
| LLM-assisted decomposition ([08 §3.7]) | The component under test |
| Semantic capability indexing ([05 §3.3.3]) | Which fields embed is a spike output |
| Candidate ranking and fusion | Ditto |
| Presentation prompt and top-N shape ([A6 §8]) | Exactly what is measured |
| **Any RPC exposing the full descriptor** | §3.1 |
| **[A6] approved as v1.0** | It is a candidate by its own status line |

**Non-negotiable regardless of outcome** ([SPIKE-01 §13.1]): capability names never reach the planner. If the spike disappoints, the descriptor model and authoring guidance change — thresholds and the architectural boundary do not.

---

## 7. Risks introduced by parallelism

Stated because parallel execution is not free.

| # | Risk | Mitigation |
|---|---|---|
| P1 | **The stub resolver becomes permanent by inertia** — everything works, so the real planner is deferred indefinitely | M7 is a named milestone with an owner, not a backlog item. And the stub is a *legitimate strategy*, so its survival is not a failure — only its being the *only* one is |
| P2 | **Spike results demand a change to something already built** | §3's mitigations confine the blast radius to `app/planner` and the registry's ranking half. Storage, transport, and the public API are untouched by any outcome |
| P3 | **Integration tests bake in stub behaviour**, so the real planner breaks them | Tests assert *outcomes*, not resolver internals. The stub returning a typed ambiguity error is a legitimate outcome to assert |
| P4 | **Gate-first sequencing feels slow** — a week of analyzers before a feature | It is one week, and it is what makes the following weeks reviewable. The alternative is retrofitting |
| ~~P5~~ | ~~[25] Q1 fails~~ | ✅ **Retired — the analyzer is built and passing.** [ADR-0000 P18] is machine-enforced |

**P5 is retired** — it was the only risk that could have changed an architectural claim, and building the analyzer first settled it favourably. The remaining risks are all schedule or discipline, not architecture.

---

## 8. What this plan does not change

| Unchanged |
|---|
| SPIKE-01's methodology, thresholds, and decision table |
| The architecture, which is feature-complete and frozen except by ADR ([ADR-0000 P23]) |
| [SPIKE-01 §13.1]'s non-negotiable boundary |
| The requirement that domain authors are not the platform team |
| Every gate in [25 §18] applying identically to generated code ([25 §16.1]) |

---

## 9. Approval

| Item | Decision |
|---|---|
| Parallel implementation begins | ☐ Approved |
| §3.1 — `CapabilityService` returns a reduced projection at P1 (resolves [20 Q4]) | ☐ Approved |
| §3.2 — registry split, structural half now | ☐ Approved |
| §4 — stub resolver as a legitimate `rule-based` strategy | ☐ Approved |
| §5.1 — gates and analyzers before feature generation | ☐ Approved |
| §6 — the freeze line | ☐ Approved |
