# 11 — Memory

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W4
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [06](06-ai-orchestrator.md), [09](09-tool-system.md), [10](10-agent-framework.md), [27](27-behavior-framework.md)
> **Depended on by:** [12], [13], [18], [19], [23], [24]
> **ADRs:** [ADR-0021] execution graph · [ADR-0026] six-layer memory model
> **Last reviewed:** 2026-07-23

---

> **Implementation scope (P1).** All six layers, the eight-stage pipeline, and every port ship as **architecture**. **P1 implements three layers** — conversation, semantic, and reference — behind the full `MemoryLayer` abstraction. Episodic and procedural follow in later phases with no interface change ([ADR-0035]).

## 1. Purpose & scope

Memory is a **first-class subsystem**, not a chat-history table. It is the platform's generic facility for retaining what execution learned — reusable by conversations, agents, workflows, retrieval, and services that do not exist yet.

Its hardest constraint is also its cleanest: **memory is knowledge captured from execution, never application state**. The runtime holds no business data ([ADR-0000 P1]); it holds what its own runs produced.

**In scope:** the boundary against application state and against RAG · six memory layers · the memory object model · scoping and authorization · the write pipeline · policy-driven creation · hybrid contextual retrieval · consolidation and contradiction · lifecycle including forgetting and erasure · storage abstraction · provenance · cross-subsystem reuse.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Ingested external corpora — documents, chunks, corpus retrieval | [12] |
| Vector store adapters and their capability negotiation | [13] |
| Embedding model management and index generations | [12 §6] |
| Prompt assembly and token budgeting | [06] stage 9 |
| Jurisdiction-specific privacy rules | **Tenant configuration and consumer policy — never the platform** |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Runtime owns what it produces ([00 §10.1]) | Memory is produced by execution. **Consumers cannot write it** (§3.1.2) |
| No business domain ([ADR-0000 P1]) | Memory content is opaque; the platform never interprets a fact's meaning |
| No tenant configuration ([ADR-0000 P19]) | Extraction, retention, and classification **policies** come from `ConfigurationProvider`; the platform supplies mechanisms, not rules |
| Tenant isolation is structural ([ADR-0000 P14]) | Scope is enforced in the store, not filtered afterward. Cross-scope leakage is the catastrophic failure |
| Provider agnosticism ([ADR-0000 P2]) | No embedding model or vector store appears above the adapter layer |
| Everything bounded ([ADR-0000 P6]) | Memory count per scope, record size, retrieval result count, extraction cost, consolidation depth |
| Nothing blocking on the stream path ([ADR-0000 §10.3 rule 5]) | Memory **writes** are asynchronous; only reads are on the critical path |
| Traceability ([ADR-0021]) | Every memory links to the Execution Graph node that produced it |

---

## 3. Design

### 3.1 What memory is

#### 3.1.1 Three boundaries

```mermaid
flowchart TB
    subgraph app["Consuming application — NOT memory"]
        A1["Business records, entities,<br/>transactions, documents of record"]
    end
    subgraph know["Knowledge [12] — ingested, not produced"]
        K1["Documents, chunks, embeddings<br/>from an external corpus"]
    end
    subgraph mem["Memory [11] — produced by execution"]
        M1["What a run learned, observed,<br/>concluded, or did successfully"]
    end

    A1 -->|"reached only via plugins"| M1
    K1 -->|"referenced, never copied"| M1
    M1 -->|"provenance links back"| GRAPH[("Execution Graph")]

    style mem fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
    style app fill:#f5f5f5,stroke:#999,stroke-dasharray: 4 4
    style know fill:#e6f4ea,stroke:#137333,stroke-dasharray: 4 4
```

**The discriminator is provenance, and it is decidable:**

| If it | It is |
|---|---|
| Came from a system of record via a plugin | **Application state.** Not memory. Referenced by `ExternalRef` ([02 §3.9]) |
| Was ingested from a corpus | **Knowledge** ([12]). Referenced, never copied into memory |
| Was produced by a run — observed, concluded, summarized, or learned | **Memory** |

**Why the boundary must hold:** memory that mirrors application state becomes a stale second copy the platform is now responsible for reconciling — and reconciliation of business data is business logic in the core. Memory that duplicates ingested knowledge doubles storage and creates two answers to the same question.

#### 3.1.2 Consumers never write memory

> **Memory is produced by the runtime, never supplied by a consumer.**

`MemoryService` exposes query, delete, and export — **no write RPC** ([04 §3.7.3]). Consumers supply business data through plugins and configuration through `ConfigurationProvider`; the runtime decides what becomes memory, under policy.

| Without this rule | With it |
|---|---|
| Memory becomes a general-purpose store consumers dump state into | Memory contains only what execution produced |
| Provenance is unknowable — no Execution Graph node created it | Every memory traces to a node ([ADR-0021]) |
| Erasure is unsolvable — no derivation chain to follow | Erasure follows provenance (§3.9.3) |
| The platform inherits responsibility for consumer data correctness | The platform is responsible only for its own conclusions |

**The pressure this will face is real.** A consumer wanting to "just store this fact so the AI knows it" is asking for a write API. The answer is a knowledge source ([12 §2]) or a capability the runtime can call — both of which keep provenance intact.

### 3.2 The six layers

Each layer has independent retention, indexing, retrieval, and consolidation policy ([ADR-0026]).

| # | Layer | Holds | Lifetime | Scope | Primary index | Written by |
|---|---|---|---|---|---|---|
| 1 | **Working** | Scratch state within one execution | The run | Run | None — in-graph | Every stage |
| 2 | **Conversation** | Turn history, summaries, salient turn facts | Conversation retention | Conversation | Recency + structured | Turn completion |
| 3 | **Episodic** | *What happened* — past interactions as events with context | Policy, typically months | Subject or tenant | Time + semantic | Extraction |
| 4 | **Semantic** | *What is true* — durable facts learned, with confidence | Policy, long | Subject or tenant | Semantic + structured | Extraction, consolidation |
| 5 | **Procedural** | *What worked* — successful execution patterns and their outcomes | Policy, long | Tenant | Structured + semantic | Outcome analysis |
| 6 | **Reference** | Pointers to external systems and knowledge, with digests | Until the target changes | Any | Structured | Any layer |

#### 3.2.1 What each layer is for, and its distinct failure mode

| Layer | Answers | If it fails |
|---|---|---|
| **Working** | "What have I computed so far in this run?" | The run loses coherence mid-execution |
| **Conversation** | "What have we been talking about?" | The assistant repeats itself and loses thread |
| **Episodic** | "Have we dealt with something like this before?" | No continuity across sessions |
| **Semantic** | "What do I know to be true about this subject?" | Facts must be re-established every time |
| **Procedural** | "What approach worked last time?" | The system never improves at recurring tasks |
| **Reference** | "Where does this live, and has it changed?" | Stale citations; unnecessary re-fetching |

**Procedural memory is the least conventional and the most valuable long-term.** It records that a particular plan shape, capability sequence, or retrieval strategy produced a good outcome for a class of goal — feeding [08 §3.7]'s strategy selection and giving the planner a way to improve without model changes. It is also the layer most likely to be deferred past P1, and that is an acceptable sequencing choice.

**Working memory is deliberately not a store.** It is **transient state derived from the run's Execution Graph** ([06 §3.3.1]) — held in process for the life of the run, reconstructible by replaying the run's nodes, and discarded when the run ends. Giving it a store would create a second state location competing with the graph. **Whether the graph's write volume warrants a separate store is a measured decision, not an assumed one** ([06 Q1], [ARCHITECTURE-REVIEW F3]).

#### 3.2.2 Amendment to the earlier taxonomy

This supersedes the five-tier model in [02 §3.2.6] and [01]. `long_term` splits into **Episodic**, **Semantic**, and **Procedural** — three genuinely different retention, indexing, and consolidation profiles that one tier obscured. `knowledge` is **removed** from memory entirely and owned by [12]; the Reference layer links to it instead of duplicating it. *[02] is amended and flagged for re-approval.*

### 3.3 The memory object

> **Memory is not synonymous with embeddings.** An embedding is one index over a memory, not the memory itself.

| Facet | Contents | Always present |
|---|---|---|
| **Identity** | `mem_<ULID>`, version | Yes |
| **Layer** | One of six | Yes |
| **Scope** | Tenant + scope kind + scope key (§3.4) | Yes |
| **Content** | The memory itself — structured, textual, or both. **Opaque to the platform** | Yes |
| **Structured attributes** | Typed key/values for exact filtering | Optional |
| **Metadata** | Classification, sensitivity, source layer, tags | Yes |
| **Relationships** | Typed edges to other memories and to `ExternalRef`s | Optional |
| **Vectors** | Zero or more embeddings, each bound to a model and index generation ([ADR-0000 V10]) | Optional |
| **References** | `ExternalRef`s and knowledge-document links with digests | Optional |
| **Confidence** | Extraction confidence, corroboration count | Yes |
| **Salience** | Importance score, decaying over time (§3.7.2) | Yes |
| **Provenance** | Execution Graph node, run, turn, extraction policy version | **Yes — mandatory** (§3.11) |
| **Lifecycle** | State, created, updated, expires, superseded-by | Yes |

**The same memory may be retrievable four ways simultaneously** — by vector similarity, structured filter, graph traversal, and time window. Committing to embeddings as *the* index would make exact filtering ("facts about subject X, asserted after date Y, confidence above Z") a similarity search, which is both slower and wrong.

### 3.4 Scoping and authorization

#### 3.4.1 Scope

| Scope kind | Key | Visible to |
|---|---|---|
| `tenant` | Tenant | Any principal in the tenant with the required scopes |
| `subject` | Tenant + opaque subject | Runs acting for that subject |
| `conversation` | Tenant + conversation | Runs in that conversation |
| `agent` | Tenant + agent definition | Activations of that agent ([10 §3.11]) |
| `run` | Tenant + run | That run only — working memory |

**Scope never widens after creation** ([02 I10]). There is no promotion operation from `conversation` to `tenant`; a broader memory must be **derived** by consolidation, which creates a new memory with its own provenance recording the narrower sources.

**Tenant is always present**, at any cardinality ([ADR-0000 P21]).

#### 3.4.2 Authorization on retrieval

> **Memory retrieval never bypasses authorization.**

Every query is evaluated against the `ExecutionContext`'s principal and granted scopes, **inside the store**, not filtered afterward:

| Enforcement | Mechanism |
|---|---|
| Tenant isolation | Postgres RLS session variable; vector namespace; cache key composition ([19 §4]) |
| Scope filtering | Scope predicate applied in the query, not post-filter |
| Sensitivity classification | Memories classified above the principal's clearance are **not returned** |
| Behavior constraints | An agent's or behavior's memory strategy narrows further ([27 §3.5 influence 4]) |
| Deny-by-default | An unscoped query returns **nothing** and is an error, never everything |

**Post-filtering is forbidden and is a design defect if found.** A store that returns and then filters has already materialized data the caller may not see — into memory, into logs on error, into a cache. The filter must be in the query.

### 3.5 The memory pipeline

Eight independently replaceable stages ([ADR-0026]). **Writes are asynchronous**, off the critical path.

```mermaid
flowchart LR
    TRIG["Run completes /<br/>turn completes /<br/>outcome recorded"] --> E["<b>1 Extract</b>"]
    E --> C["<b>2 Classify</b>"]
    C --> V["<b>3 Validate</b>"]
    V --> D["<b>4 Deduplicate</b>"]
    D --> EM["<b>5 Embed</b>"]
    EM --> I["<b>6 Index</b>"]
    I --> S["<b>7 Store</b>"]

    S -.-> X["<b>8 Expire /<br/>Archive / Delete</b><br/><i>scheduled, continuous</i>"]

    V -.->|"rejected"| DROP["Dropped,<br/>recorded as such"]
    D -.->|"duplicate"| MERGE["Merged into<br/>existing memory"]

    style TRIG fill:#f5f5f5,stroke:#999
    style X fill:#fff4e5,stroke:#e8710a
```

| Stage | Responsibility | Replaceable | Notes |
|---|---|---|---|
| **1 Extract** | Derive candidate memories from an execution | Yes — rule-based, model-assisted, or plugin | May cost a model call; **budgeted separately** from the run |
| **2 Classify** | Assign layer, sensitivity, tags, PII markers | Yes | Sensitivity drives retrieval clearance and retention |
| **3 Validate** | Schema, size, policy conformance, contradiction check | Yes | **Rejection is recorded**, so "why wasn't this remembered" is answerable |
| **4 Deduplicate** | Detect near-duplicates; merge or increment corroboration | Yes | Raises confidence rather than duplicating |
| **5 Embed** | Produce vectors under the active model and generation | Yes | Skipped for memories needing no semantic index |
| **6 Index** | Structured, metadata, graph, and time indexes | Yes | Independent of embedding |
| **7 Store** | Persist atomically across facets | **No** — atomicity is a platform guarantee | §3.10 |
| **8 Expire / Archive / Delete** | Enforce retention; tier out; erase | Yes | Continuous, scheduled |

**Extraction is asynchronous and separately budgeted.** It commonly needs a model call, and putting that on the turn's critical path would spend the user's latency on the *next* turn's quality. Triggered by `turn.completed` and `run.completed` ([02 §3.5]), it runs in `runtime-consumer` ([01 §3.3.1]) with its own budget — so a memory-extraction cost spike degrades memory quality, never conversation latency.

**Extraction failure is an enrichment failure** ([ADR-0000 P8]): the turn already succeeded; the memory is simply not created, and that is recorded.

### 3.6 Policy-driven creation

> **Not every interaction should become memory.**

The platform supplies **mechanisms**; the consumer supplies **policy** via `ConfigurationProvider` ([ADR-0000 P19]).

| Policy dimension | Consumer decides | Platform enforces |
|---|---|---|
| What is extracted | Which layers are active; extraction prompts or rules | Extraction runs within budget |
| What qualifies | Confidence thresholds, salience minimums | Below-threshold candidates dropped and recorded |
| Sensitivity | Classification taxonomy, clearance mapping | Classified memories are retrieval-gated |
| Retention | Per layer, per classification, per scope | Expiry executed; never exceeded |
| Deduplication | Similarity threshold, merge or keep-both | Deduplication applied |
| Consolidation | Whether, how often, at what depth | Bounded depth and cost |
| PII handling | Detect-and-redact, detect-and-reject, or retain | Applied at classification |

**Jurisdiction-specific rules are never hardcoded.** The platform has no notion of GDPR, HIPAA, or any regime. It provides retention windows, classification, scoped deletion, export, and audit — the *mechanisms* those regimes require — and the consumer configures them to their obligations ([ADR-0000 P1]). A platform that encoded "GDPR mode" would be encoding a jurisdiction's business rules into a domain-agnostic runtime, and would be wrong the moment the regulation changed.

### 3.7 Retrieval

#### 3.7.1 Hybrid by default

> **No single retrieval strategy is mandatory.**

| Strategy | Answers | Cost |
|---|---|---|
| **Semantic similarity** | "What is related to this?" | Embedding + ANN query |
| **Structured filtering** | "Facts about X with attribute Y" | Index scan |
| **Metadata filtering** | "Classification, tags, source layer" | Index scan |
| **Graph traversal** | "What is connected to this, and how?" | Bounded-depth traversal |
| **Time relevance** | "What was true during this period?" | Range scan |
| **Recency** | "What happened most recently?" | Ordered scan |
| **Importance scoring** | "What matters most about this subject?" | Salience ordering |

A query composes several, and results are **fused with a declared strategy** — reciprocal rank fusion by default, configurable per tenant. Fusion is deterministic given the same candidate sets ([ADR-0000 P9]).

#### 3.7.2 Contextual retrieval

Retrieval is a function of context, not just a query string:

| Input | Effect |
|---|---|
| Tenant, principal, scopes | Hard authorization filter (§3.4.2) |
| Conversation | Conversation-scoped memories prioritized |
| Current goal | Semantic query derived from the goal, not the raw input |
| Active behaviors | Memory strategy influence ([27 §3.5 #4]) |
| Agent definition | Agent memory strategy and scope ([10 §3.2]) |
| Available capabilities | Procedural memories for those capabilities weighted up |
| **Budget** | Result count and strategy count bounded by remaining budget |

**Salience decays with time and rises with corroboration and use.** A fact asserted once a year ago ranks below one corroborated five times last week. Decay is a declared function, deterministic and recomputable — not a stored mutable score that drifts.

#### 3.7.3 Budget allocation across layers

Memory competes with knowledge retrieval ([12]) for the prompt's context budget ([06] stage 9). Allocation is declared per tenant with a platform default, and **unused allocation is returned** rather than filled with lower-value content — a smaller, sharper context beats a full one.

### 3.8 Consolidation and contradiction

The hardest part of the subsystem, and the part most likely to disappoint at first.

| Operation | What it does |
|---|---|
| **Consolidate** | Derive a broader memory from several narrower ones, recording all sources |
| **Corroborate** | Raise confidence when an independent extraction agrees |
| **Supersede** | Mark a memory replaced by a newer one; the old is retained, not deleted |
| **Contradict** | Record that two memories conflict, without silently choosing |

**Contradictions are recorded, not resolved.** When a new memory conflicts with an existing one, the platform does **not** decide which is true — that is a domain judgement it cannot make ([ADR-0000 P1]). It records the conflict, adjusts confidence on both, and surfaces both at retrieval with the conflict marked, so the model can reason about it.

| Resolution the platform *will* do | Resolution it will not |
|---|---|
| Prefer higher confidence, all else equal | Decide which fact is true |
| Prefer more recent when the policy declares recency-wins | Silently drop the older |
| Prefer more corroborated | Merge conflicting content into a compromise |

**Why this restraint matters:** an incorrect automatic resolution produces a confidently wrong memory that then corroborates itself over time. Recording the conflict is less satisfying and much safer.

**Consolidation is bounded** — depth, frequency, and cost — and every consolidated memory records its complete source set, which is what makes §3.9.3's erasure tractable.

### 3.9 Lifecycle

```mermaid
stateDiagram-v2
    [*] --> Active: extraction pipeline
    Active --> Active: corroborated / updated
    Active --> Superseded: newer memory replaces it
    Active --> Consolidated: absorbed into a broader memory
    Active --> Expired: retention window elapsed
    Superseded --> Archived
    Consolidated --> Archived
    Expired --> Archived: archival policy
    Expired --> Deleted: no archival policy
    Archived --> Deleted: archive retention elapsed
    Active --> Forgotten: explicit forget
    Archived --> Forgotten: explicit forget
    Forgotten --> [*]
    Deleted --> [*]
```

| State | Retrievable | Notes |
|---|---|---|
| **Active** | Yes | Normal |
| **Superseded** | On request | Retained for audit; not in default retrieval |
| **Consolidated** | On request | Sources retained so consolidation is auditable and reversible |
| **Expired** | No | Awaiting archive or delete |
| **Archived** | On explicit request | Cold storage; slower |
| **Forgotten** | **No — irrecoverably** | Content destroyed; a tombstone with provenance remains |
| **Deleted** | No | Fully removed |

#### 3.9.1 Forget versus delete

| | **Forget** | **Delete** |
|---|---|---|
| Trigger | Explicit erasure request | Retention expiry |
| Content | **Destroyed**, including from indexes and vectors | Removed |
| Tombstone | **Retained** — that a memory existed and was forgotten is itself auditable | None needed |
| Derived memories | **Followed transitively** (§3.9.3) | Not applicable |
| Reversible | **No** | No |

#### 3.9.2 Erasure across derivations — the hard case

A consolidated semantic memory derived from fifty conversations, one of which must be erased.

| Option | Assessment |
|---|---|
| Delete the consolidated memory | Loses forty-nine legitimate contributions |
| Leave it | **Unacceptable** — the erased content survives in derived form |
| **Re-derive from remaining sources** | **Chosen when possible.** Requires sources still exist |
| Delete if re-derivation impossible | **Chosen otherwise.** Fail safe |

The complete source set on every consolidated memory (§3.8) is what makes this decidable. **Erasure propagates transitively through the derivation graph**, and where re-derivation is not possible the derived memory is deleted rather than retained.

**This is expensive and it is the correct cost.** The cheap alternative — treating consolidated memories as independent of their sources — means an erasure request cannot be honestly fulfilled, and the platform would be claiming a guarantee it does not provide.

#### 3.9.3 Scope-level and tenant-level erasure

`DeleteMemoryScope` and `DeleteTenant` ([04 §3.7.3]) erase everything within a scope, transitively through derivations, with a verification pass and an audit record of what was destroyed. For tenants requiring crypto-shredding, per-tenant encryption keys make destruction a key deletion — offered as a deployment option ([18 §5]), not a default, because it complicates backup and restore.

### 3.10 Storage abstraction

**Several narrow ports, not one wide interface** ([ADR-0000 P10]) — because a single memory's facets have genuinely different storage characteristics.

| Port | Responsibility | Default | Alternatives |
|---|---|---|---|
| `MemoryStore` | Records, attributes, lifecycle, scope. **The system of record** | Postgres | Any transactional store |
| `MemoryVectorIndex` | Vector upsert and similarity query. **A consumer-defined port**, distinct from `KnowledgeVectorIndex` ([12 §3.12]); both satisfied by `adapter/vector/*` and covered by one conformance suite ([13 §3.13]) | pgvector ([ADR-0006]) | Pinecone, Qdrant, Weaviate, Milvus ([13]) |
| `MemoryGraphIndex` | Typed relationships and bounded traversal | Postgres recursive CTE | A graph database |
| `MemoryCache` | Hot-path read acceleration | Redis | Any cache |
| `MemoryArchive` | Cold storage | Object storage | Any blob store |

**Atomicity across facets is a platform guarantee, not an adapter's.** A memory whose record committed but whose vector did not would be invisible to semantic retrieval while appearing in structured queries. The Store stage (§3.5 stage 7) commits the record transactionally and dispatches index updates through the outbox ([17 §6]), so indexes converge and a failed index update retries rather than silently diverging. **Indexes are eventually consistent with the record; the record is the truth.**

**Plugin-contributed memory providers** ([05 §3.1 #6]) implement `MemoryStore` for an external system — the Reference layer's natural home when a consumer's memory genuinely lives elsewhere.

### 3.11 Provenance

> **Every memory traces to the Execution Graph node that created it.**

| Recorded | Enables |
|---|---|
| Execution Graph node ID, run, turn | "Why does the system believe this?" answered exactly |
| Extraction policy ID and version | Re-extraction after a policy change; blast-radius analysis of a bad policy |
| Source memories, for consolidated memories | Transitive erasure (§3.9.2); audit of derivation |
| Model and prompt hash, if model-extracted | Attribution of a bad memory to a bad extraction prompt |
| Confidence and corroboration history | Trust assessment over time |

**Provenance is mandatory, not optional.** A memory without it cannot be audited, cannot be erased correctly, and cannot be re-derived. The write pipeline rejects a candidate lacking provenance — which is structurally guaranteed, since only the pipeline creates memories and it always knows its trigger.

**A bad extraction policy is recoverable** because of this: identify the policy version, find every memory it produced, and re-extract or delete. Without provenance, a bad policy would silently poison memory permanently.

### 3.12 Reuse across the platform

Memory is a platform capability, not a chat feature.

| Consumer | Uses |
|---|---|
| **Conversations** | Conversation layer for history and summaries; Semantic for subject facts |
| **Agents** ([10]) | Agent-scoped Semantic and Procedural memory; Episodic for prior activations |
| **Workflows** ([07]) | Reference memory for external state digests; Episodic for prior instances of a process |
| **Planner** ([08]) | **Procedural memory for strategy selection** — what worked for this goal shape |
| **Knowledge retrieval** ([12]) | Reference memory linking conclusions to source documents |
| **Behaviors** ([27]) | Memory strategy influence; Episodic for trigger context |
| **Future services** | The same ports, the same scoping, the same authorization |

**The planner's use of Procedural memory is the most interesting**, and the one that makes memory more than storage: a platform that records which plan shapes succeeded can improve its planning without a model change, without training, and with full auditability ([08 §3.7]).

### 3.13 Provider and store independence

| Change | Impact above the adapter layer |
|---|---|
| Swap embedding model | **None.** A new index generation is created; old and new coexist during reindex ([12 §6]) |
| Swap vector store | **None.** `MemoryVectorIndex` is satisfied by any adapter passing the conformance suite ([13 §10]) |
| Add a graph database | **None.** `MemoryGraphIndex` adapter change only |
| Swap the record store | Adapter change; the port is unchanged |
| Change LLM provider | **None.** Extraction is a capability invocation ([09 §3.5]) |

Enforced by import lint and the banned-identifier scan ([03 §9.2]). **No memory port mentions a vendor, a model, or a distance metric.**

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Consumers **MUST NOT** be able to write memory directly | No write RPC exists ([04 §3.7.3]) | API surface test |
| I2 | Every memory **MUST** carry provenance to an Execution Graph node | Pipeline rejects candidates without it | Schema constraint; pipeline test |
| I3 | Every memory **MUST** carry a non-null tenant and scope | Schema constraint | Migration lint; leakage suite |
| I4 | Scope **MUST NEVER** widen after creation | No widening operation exists | Property test |
| I5 | Retrieval **MUST** filter by scope and clearance **inside the query**, never after | Store API composes predicates | **Post-filter audit; leakage suite ([24 §8])** |
| I6 | An unscoped query **MUST** return nothing and error | Store requires scope | Contract test |
| I7 | Memory writes **MUST NOT** be on the turn's critical path | Extraction is event-triggered and async | Latency test: extraction spike does not affect TTFT |
| I8 | The memory record **MUST** commit atomically; indexes converge via outbox | Transactional write + outbox | Crash-injection between commit and index |
| I9 | Contradictions **MUST** be recorded, never silently resolved | Contradiction path has no auto-resolve branch | Contract test with conflicting facts |
| I10 | Erasure **MUST** propagate transitively through derivations | Source sets on consolidated memories | **Erasure test: forget a source, assert derived memories re-derived or deleted** |
| I11 | Forgotten content **MUST** be irrecoverable, including from indexes and vectors | Forget removes from every facet | Verification pass; index scan after forget |
| I12 | Retention **MUST NOT** be exceeded for any layer or classification | Expiry job with verification | Retention audit test |
| I13 | No memory port **MAY** name a vendor, model, or distance metric | Banned-identifier scan | CI, blocking |
| I14 | Salience decay **MUST** be deterministic and recomputable | Declared function over stored inputs | Determinism test |
| I15 | Retrieval fusion **MUST** be deterministic given the same candidates | Declared fusion strategy | Property test |
| I16 | The platform **MUST NOT** encode jurisdiction-specific privacy rules | Policy comes from configuration | Banned-term scan for regime names |
| I17 | Working memory **MUST NOT** have a separate store | It lives in the Execution Graph | Schema review |
| I18 | Extraction failure **MUST NOT** fail the run | Enrichment-class failure | Contract test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Extraction fails | Pipeline error | Turn already succeeded; memory not created; recorded | Future quality only | `memory.extraction_failed` rate |
| Extraction produces low-quality memories | Validation thresholds, downstream retrieval metrics | Below-threshold candidates dropped and recorded | Future quality | Drop rate; **a bad policy is recoverable via provenance** (§3.11) |
| Memory store unavailable | Connection failure | **Reads degrade** to empty with an explicit low-confidence signal; **writes queue** | Quality; no data loss | Availability alert |
| Vector index unavailable | Query error | Semantic retrieval unavailable; structured, metadata, graph, and time strategies still work | Reduced retrieval quality | `memory.vector_unavailable` |
| Index diverges from record | Reconciliation sweep | Outbox retry converges; sweep detects and repairs persistent divergence | Retrieval completeness | Divergence count — **always a bug** |
| Cross-scope leakage | Leakage test suite | **Must never occur.** Structural enforcement in-query | **Catastrophic** | Would page; the one metric with no acceptable non-zero value |
| Contradiction accumulation | Contradiction count per subject | Surfaced at retrieval with the conflict marked | Answer quality | Contradiction rate per subject — a data-quality signal |
| Consolidation loop | Depth bound | Terminates at the bound | One consolidation job | Depth-exhaustion rate |
| Erasure cannot re-derive | Source availability check | Derived memory **deleted** — fail safe | Some legitimate memory lost | `memory.erasure_cascade` volume |
| Retention job falls behind | Backlog depth | Expired memories remain retrievable past their window | **Compliance exposure** | Backlog alert — **pages** |
| Memory volume exceeds scope bound | Count check | Lowest-salience memories consolidated or expired first | Quality | Per-scope volume distribution |
| Embedding model changed | Generation mismatch | Old and new generations coexist; queries pinned to a generation during reindex | None if managed | Reindex progress |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: six layers, execution-produced only, multi-faceted objects, several narrow ports, recorded contradictions

**Gains:** each layer's retention and indexing suits its purpose; provenance makes erasure, audit, and bad-policy recovery tractable; the multi-facet object supports exact filtering that embeddings alone cannot; storage and provider swaps are adapter changes.

**Costs:** six layers is more machinery than a conversation table plus a vector index; multi-facet atomicity requires the outbox; the write pipeline adds asynchronous complexity; transitive erasure is genuinely expensive.

**Accepted risks:** memory quality depends on extraction quality, which is model-dependent and hard to evaluate. Bad memories are worse than no memories — they mislead confidently and corroborate themselves over time. Validation thresholds and contradiction recording are the defence, and neither is strong. **This is the subsystem most likely to underperform initially**, and provenance-based re-extraction is the recovery path rather than a preventative.

### Rejected: memory as a consumer-writable store

**What it offered:** consumers store facts directly, no extraction cost or quality risk, immediate control over what the AI knows. It is the most-requested feature this design refuses.

**Why rejected:** it destroys provenance, and with it auditability, erasure correctness, and bad-policy recovery. Memory would become a general-purpose store the platform is responsible for but did not produce — [ADR-0000 P1] violated by accretion.

**What would change our mind:** nothing about direct writes. The legitimate need is served by a knowledge source ([12 §2]) or a capability the runtime invokes, both preserving provenance.

### Rejected: one memory tier with tags

**What it offered:** far simpler — one table, one index, tags for classification, one retrieval path.

**Why rejected:** the layers have genuinely different retention (a conversation summary and a learned fact do not expire together), different indexing (procedural patterns are matched structurally, not semantically), and different consolidation. Tags would encode the distinction without letting the system act on it, and every query would carry tag predicates that a layer makes implicit.

**What would change our mind:** if Episodic and Semantic prove indistinguishable in practice, merging them is reasonable. Procedural and Conversation are clearly distinct.

### Rejected: automatic contradiction resolution

**What it offered:** clean memory. No conflicts surfaced to the model, no ambiguity for the reader, simpler retrieval.

**Why rejected:** deciding which of two conflicting facts is true is a domain judgement. Getting it wrong produces a confidently incorrect memory that corroborates itself over time and is very hard to detect. Recording the conflict is less satisfying and much safer.

**What would change our mind:** consumers may configure recency-wins or confidence-wins policies. That is *their* domain judgement, expressed as configuration, which is the correct home.

### Rejected: embeddings as the primary index

**What it offered:** one index, one query path, and the conventional AI-memory design.

**Why rejected:** many memory queries are exact — "facts about this subject, asserted after this date, above this confidence." Similarity search answers those poorly and slowly. Embeddings are one facet among several.

**What would change our mind:** nothing. Hybrid retrieval consistently outperforms pure semantic, and the structured facets cost little to maintain.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New extraction strategy** | Replace the Extract stage; rule-based, model-assisted, or plugin | Must produce provenance; budget-bounded |
| **New classification taxonomy** | Consumer configuration | Platform enforces clearance, never interprets labels |
| **New retrieval strategy** | Add to the hybrid set | Must be deterministic and bounded |
| **New fusion strategy** | Declared per tenant | Must be deterministic |
| **Plugin memory provider** | `memory_provider` capability ([05 §3.1 #6]) | Implements `MemoryStore`; same scoping and authorization |
| **New storage adapter** | Implement a port | Must pass the conformance suite ([24 §3]) |
| **New memory layer** | Extend the taxonomy | **ADR required.** Must have distinct retention, indexing, and consolidation |

**Deliberately not extensible:** the no-consumer-write rule, mandatory provenance, in-query scope enforcement, transitive erasure, and the prohibition on encoding jurisdiction rules.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | How is extraction quality measured? Bad memories are worse than none, and there is no obvious ground truth | **The subsystem's central risk** (§6). Without a metric, a degrading extraction policy is invisible | Platform + [24] | [24 §6], before P2 |
| Q2 | Should Procedural memory ship at P1, or after Episodic and Semantic are proven? It is the most novel and the least urgent | Shipping early risks an unused subsystem; deferring delays the planner's improvement loop | Platform | Settle before P1 |
| Q3 | Is `subject`-scoped memory right, given the runtime has no user model ([ADR-0013])? The subject is an opaque claim from the consumer | If a consumer reuses subject identifiers across contexts, memories would cross-contaminate | Platform + TNT AI CRM | Before P2 |
| Q4 | Should agent-scoped memory be readable by sibling agents in a tree? (inherited [10 Q4]) | Sharing enables collaboration; it also creates implicit coupling and a leakage surface | Platform | Before P2 |
| Q5 | What is the right salience decay function, and should it be tenant-configurable? | Too fast loses durable facts; too slow lets stale facts dominate | Platform | Measured in P2 |
| Q6 | Does the Reference layer's `digest`-based staleness detection scale? It implies re-checking digests for referenced entities | Frequent re-checking is expensive; infrequent means stale references | Platform | [12 §11] |

**Q1 is the one that decides whether this subsystem helps or harms.** Everything else is design; Q1 is about knowing whether it works.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.6), P2 (§3.13), P6, P8 (§3.5), P9 (§3.7.1), P10 (§3.10), P14 (§3.4), P19 (§3.6), P21
- [ADR-0006] pgvector default · [ADR-0021] execution graph · [ADR-0026] six-layer memory model
- [02 §3.2.6] memory vocabulary (**amended by §3.2.2**) · [04 §3.7.3] MemoryService · [06 §3.7] execution graph · [09 §3.5] extraction as capability · [10 §3.11] agent statelessness · [27 §3.5] memory strategy influence
- Forward: [12] knowledge and the RAG boundary · [13] vector adapters · [18 §6] PII and erasure · [19 §8] tenant deletion · [24 §6] extraction evaluation
- External: cognitive memory taxonomies (episodic/semantic/procedural) · reciprocal rank fusion · event-sourced provenance

---

## Definition of done

**The boundary between [11] and [12] is unambiguous** — a reader can classify any remembered datum into exactly one document using §3.1.1's provenance discriminator.

Secondary bars:
1. §3.9.2's erasure cascade is executable without data loss beyond what erasure requires, and without leaving erased content in derived form.
2. §3.4.2's authorization is specified so that post-filtering is detectably a defect, not a permissible implementation.
3. §3.5's pipeline stages are independently replaceable, and the document names what each replacement must preserve.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.1 | 2026-07-23 | **F3 addressed** — working memory is transient derived state, not graph-persisted scratch (§3.2.1). **F5 fixed** — `MemoryVectorIndex` named as a consumer-defined port distinct from `KnowledgeVectorIndex`. P1 implementation scope recorded | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the six-layer model ([ADR-0026], superseding the five-tier taxonomy), execution-produced-only memory, the multi-facet object, the eight-stage async pipeline, hybrid contextual retrieval, recorded contradictions, and transitive erasure | Pending |
