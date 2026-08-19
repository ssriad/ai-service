# 13 — Vector Layer

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W4
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [03](03-hexagonal-architecture.md), [11](11-memory.md), [12](12-rag.md)
> **Depended on by:** [22], [23], [24]
> **ADRs:** [ADR-0006] pgvector default · [ADR-0027] index generations · [ADR-0028] vector capability model and conformance
> **Last reviewed:** 2026-07-23

---

> **Implementation scope (P1).** The **capability model, filter language, port set, and conformance suite ship complete** and are written against the full backend set. **P1 implements the pgvector adapter only** ([ADR-0006]). Pinecone, Qdrant, Weaviate, Milvus, Chroma, and Elasticsearch are specified here and added by passing the existing suite ([ADR-0035]).

## 1. Purpose & scope

The Vector Layer is **infrastructure**: it stores, indexes, and searches vectors. Nothing more.

It is deliberately the most boring document in the set. It knows nothing about documents, chunks, memories, conversations, agents, or models — it knows records with vectors and metadata, in namespaces. That ignorance is what makes it reusable by [11], [12], and by capabilities that do not exist yet.

**In scope:** the boundary against retrieval logic · the domain-free data model · the operation set · capability negotiation · gap handling · the filter language · similarity metrics · consistency semantics · simultaneous indexes · background maintenance · zero-downtime migration · adapter specifications · the conformance suite · observability.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Ranking, fusion, reranking, retrieval strategy | [12 §3.8–3.9] |
| Chunking, embedding production, ingestion | [12 §3.4] |
| What a vector *means* | [11], [12] |
| Which index generation a query should use | [12 §3.7] |
| Prompt assembly, model calls | [06], [14] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Capability negotiation over lowest-common-denominator ([ADR-0000 P11]) | The port is a **superset** with declared capabilities, not an intersection (§3.4) |
| Provider agnosticism ([ADR-0000 P2]) | No provider name outside `adapter/vector/*`. Higher layers **never** ask "is this Pinecone?" |
| Consumer-defined ports ([ADR-0000 P10]) | The port is named for the capability, sized to its callers |
| Tenant isolation is structural ([ADR-0000 P14]) | Namespace composition includes tenant; enforced in the adapter, not by convention |
| Everything bounded ([ADR-0000 P6]) | Batch size, result count, filter depth, vector dimension, namespace count, payload size |
| Determinism where possible ([ADR-0000 P9]) | Same query, same index state, same generation ⇒ same results |
| pgvector is the default ([ADR-0006]) | It must pass the same suite as every other adapter — no default-provider privilege |
| Long-running work is async ([04 §3.9]) | All maintenance is background and never blocks online queries |

---

## 3. Design

### 3.1 A storage abstraction, not a retrieval engine

| Vector Layer owns | Higher layers own |
|---|---|
| Storing and indexing vectors | Producing vectors ([12 §3.4]) |
| Approximate and exact nearest-neighbour search | Choosing *which* strategies to run ([12 §3.8]) |
| Metadata filtering during search | Deciding filter semantics from a query ([12 §3.8 stage 2]) |
| Namespace and index management | Deciding what a namespace means |
| Reporting recall and latency | Deciding whether recall is good enough |
| Exposing native hybrid search *where a provider has it* | **Cross-index fusion and reranking** ([12 §3.9]) |

**The last row is the boundary most likely to blur.** Some providers support native sparse-plus-dense search in one call; that is a *storage capability* and the layer exposes it. Fusing results from an independent lexical index with results from a vector index is *retrieval strategy* and belongs to [12]. The test: if it requires knowing what the vectors represent, it is not this layer's.

### 3.2 The data model

Deliberately domain-free.

| Concept | Definition |
|---|---|
| **Index** | A configured store: provider, dimension, metric, index parameters. The unit of provider binding |
| **Namespace** | A partition within an index. **Tenant-composed, always** |
| **Record** | `{ id, vector, sparse_vector?, metadata, generation }` |
| **Generation** | The embedding-model identity binding this vector ([ADR-0027]) |

#### 3.2.1 Required record fields

Every stored vector carries these — the adapter rejects a record missing any:

| Field | Purpose |
|---|---|
| `id` | Caller-supplied, unique within namespace. Opaque |
| `vector` | The dense embedding |
| `embedding_model` | Model identity |
| `embedding_version` | Model version |
| `dimension` | Must match the index's declared dimension |
| `generated_at` | When the embedding was produced |
| `embedding_provider` | Which provider produced it |
| `metadata` | Typed key/values, filterable. **Opaque to this layer** |
| `source_ref` | Caller-supplied reference to whatever produced it — a chunk, a memory, anything |

**`source_ref` is deliberately untyped.** It is a string this layer stores and returns. [12] puts a chunk ID there, [11] puts a memory ID; the layer neither knows nor cares. Typing it would couple infrastructure to its callers.

**Storing model identity on every record is not redundant with the index's generation.** It makes integrity verification possible (§3.10) and makes a mixed-generation index — which should never happen — *detectable* rather than silently wrong.

### 3.3 The operation set

Nine generic operations. **Everything else belongs above this layer.**

| Operation | Semantics |
|---|---|
| `Upsert` | Insert or replace records. Idempotent by `id` |
| `Delete` | By ID, by ID set, or by filter |
| `Search` | k-nearest by vector, with optional filter and score threshold |
| `Fetch` | Exact retrieval by ID — not a search |
| `Batch` | Bulk upsert and delete, with per-record results and partial-failure reporting |
| `Filter` | Metadata predicate evaluation (§3.6), used with Search and Delete |
| `Namespace` | Create, list, describe, delete a namespace |
| `Index` | Create, describe, configure, delete an index |
| `Health` | Liveness, readiness, and degradation state |
| `Stats` | Record count, index size, dimension, generation distribution, performance counters |

**`Batch` reports per-record outcomes.** A batch of a thousand upserts where three fail must report *which three* — a single boolean would force the caller to re-verify everything or lose three records silently.

### 3.4 Capability model

> **Higher layers ask whether a capability exists. They never ask which provider this is.**

Every adapter declares its capabilities; callers express requirements. The port is a **superset** — the union of what providers can meaningfully do — not an intersection ([ADR-0000 P11]).

#### 3.4.1 Required capabilities

Every adapter must provide these, or it is not admissible:

| Capability | Why required |
|---|---|
| Dense vector upsert, delete, fetch | The minimum |
| k-NN search with a similarity metric | The purpose |
| Namespace isolation | Tenant isolation depends on it ([ADR-0000 P14]) |
| Equality metadata filtering | Nearly every real query needs it |
| Idempotent upsert by ID | Retry safety under at-least-once delivery |
| Health and stats reporting | Operability ([ADR-0000 P15]) |
| Declared consistency semantics | §3.8 — callers must know what they get |

#### 3.4.2 Negotiated capabilities

Declared, queried, and handled per §3.5 when absent:

| Capability | Meaning |
|---|---|
| `filter_during_search` | **Pre-filtering** — the filter constrains ANN traversal rather than being applied after (§3.5.1) |
| `range_filters` | Numeric and date comparisons, not just equality |
| `boolean_filters` | AND/OR/NOT composition, and to what depth |
| `array_filters` | Contains, overlaps, any-of over array-valued metadata |
| `native_sparse` | Sparse vectors stored and searched alongside dense |
| `native_hybrid` | Single-call sparse+dense search with provider-side fusion |
| `multi_vector` | Several vectors per record |
| `immediate_consistency` | Read-your-writes without delay (§3.8) |
| `transactional_batch` | All-or-nothing batches |
| `delete_by_filter` | Deletion without enumerating IDs |
| `namespace_limit` | Maximum namespaces, and cost per namespace |
| `index_rebuild` | Online rebuild without downtime |
| `snapshot_restore` | Point-in-time snapshots |
| `quantization` | Compressed vectors, and the recall cost |
| `exact_search` | Brute-force exact k-NN, for verification |
| `metadata_size_limit` | Per-record metadata bound |

**Callers state requirements, never providers.** A request declares "needs `range_filters` and `filter_during_search`"; the layer selects a satisfying index or reports that none is available. Any code path branching on provider identity is a defect caught by the banned-identifier scan ([03 §9.2]).

### 3.5 Capability gap handling

When a required capability is absent, the adapter does exactly one of three things — **declared per capability, never decided ad hoc**:

| Strategy | When | Cost |
|---|---|---|
| **Emulate** | The layer can produce equivalent semantics | Latency, over-fetch, or memory |
| **Degrade** | Approximate semantics are acceptable *and the caller is told* | Accuracy, explicitly reported |
| **Reject** | Equivalent semantics are impossible | The operation fails with a typed, actionable error |

| Capability | Absent behaviour |
|---|---|
| `range_filters` | **Emulate** by over-fetch and post-filter, with a bounded multiplier; **degrade** to reported partial recall if the bound is hit |
| `boolean_filters` beyond depth N | **Emulate** by decomposition into multiple queries and merging; **reject** past a complexity bound |
| `native_sparse` / `native_hybrid` | **Reject** at this layer. Fusion across separate indexes is [12]'s job — emulating it here would put retrieval logic in storage |
| `delete_by_filter` | **Emulate** by search-then-delete, bounded, resumable, at-least-once |
| `immediate_consistency` | **Degrade**, and the declared visibility delay is surfaced to the caller (§3.8) |
| `transactional_batch` | **Degrade** to per-record results; the caller sees exactly what succeeded |
| `exact_search` | **Emulate** via a high-`ef` approximate search where possible; otherwise **reject** for verification purposes |

**Emulation is never silent.** Every emulated operation is marked in its result and counted in telemetry, so an operator can see that a backend is being carried rather than used.

#### 3.5.1 Pre-filter versus post-filter is a semantic difference, not an implementation detail

The most commonly glossed issue in vector abstractions, and it changes results:

| | Pre-filter | Post-filter |
|---|---|---|
| Where | The filter constrains ANN traversal | Applied to the top-k the index returned |
| Result count | k matching records | **≤ k, often far fewer** |
| Recall | Correct with respect to the filter | **Can be arbitrarily bad** when the filter is selective |

If a filter matches 0.1% of a namespace and the index returns the global top-100, post-filtering may yield **zero** results despite thousands of matching records existing.

**The layer's response:** `filter_during_search` is a declared capability. Adapters lacking it over-fetch by a bounded multiplier and, if still short of k, **report reduced recall in the result** rather than silently returning fewer results. A caller receiving three results instead of ten must be able to distinguish "only three exist" from "the backend could not find the rest."

### 3.6 The filter expression language

A small, typed, total language — the same discipline as [27 §3.4], for the same reason: it must be translatable and boundable.

| Construct | Notes |
|---|---|
| Field reference | Typed metadata keys, declared per index |
| Equality / inequality | All scalar types |
| Comparison | Numeric and temporal; requires `range_filters` |
| Set membership | `in`, `not in` over literal sets |
| Existence | `exists`, `is_null` |
| Array predicates | `contains`, `any_of`, `all_of`; requires `array_filters` |
| Boolean composition | `and`, `or`, `not`, to a declared depth |

**Deliberately absent:** joins, subqueries, arithmetic, regular expressions, user functions, sorting. Each would be either untranslatable across backends or unbounded.

**Translation is per adapter**, and the result is validated at *index-configuration* time where possible: an index whose declared metadata schema includes a range-filterable field on a backend without `range_filters` reports the gap at configuration, not at first query.

### 3.7 Similarity metrics

Configurable per index, never hardcoded.

| Metric | Notes |
|---|---|
| Cosine | The common default for normalized embeddings |
| Dot product | Equivalent to cosine on normalized vectors; cheaper |
| Euclidean (L2) | Some models are trained for it |
| Provider-native others | Exposed via capability declaration |

| Rule | Rationale |
|---|---|
| Metric is fixed at index creation | Changing it invalidates the index structure |
| Metric is part of the generation identity ([ADR-0027]) | Scores from different metrics are incomparable |
| Adapters **must** report the metric they applied | A caller must never assume |
| Scores are **not** normalized across providers | §3.7.1 |

#### 3.7.1 Scores are not comparable across providers

Providers return different score ranges and orientations — some higher-is-better, some distance-lower-is-better, some normalized, some not.

**The layer reports scores as the provider produced them, plus the metric and its orientation.** It does **not** normalize them into a common scale, because a fabricated common scale would invite exactly the mistake it appears to prevent: comparing scores across indexes as if they meant the same thing.

**Rank, not score, is the portable signal**, which is why [12 §3.9] fuses by reciprocal rank rather than by score.

### 3.8 Consistency and visibility

Providers differ, and the difference must be surfaced rather than hidden.

| Model | Meaning | Caller obligation |
|---|---|---|
| `immediate` | An upsert is visible to the next search | None |
| `bounded` | Visible within a declared maximum delay | Tolerate the window, or wait |
| `eventual` | Visible eventually, no bound | Never assume read-your-writes |

**Every adapter declares its model and, where bounded, its delay.** Callers needing read-your-writes request it; on an adapter that cannot provide it, the request is **rejected at configuration time** rather than failing intermittently in production.

**This is why [12]'s publish stage is atomic per document** ([12 §3.4]): a document is made visible only after its vectors are confirmed searchable, which turns an eventual-consistency window into an ingestion concern rather than a retrieval bug.

### 3.9 Multiple simultaneous indexes

> **A tenant or collection may use different providers, dimensions, models, or index strategies — with no effect on orchestration.**

| Dimension of variation | Supported |
|---|---|
| Different providers per collection | Yes |
| Different dimensions per index | Yes |
| Multiple generations per collection | Yes ([12 §3.7]) |
| Different metrics per index | Yes |
| Different index parameters | Yes |

**Index selection is a lookup, not a decision.** The caller names a collection and a generation; the layer resolves the bound index. **No routing intelligence lives here** — choosing which generation to query is [12]'s (§3.1).

**Cross-index result merging is not offered.** Two indexes with different models produce incomparable scores (§3.7.1). A caller wanting results from both must query both and fuse by rank, which is [12]'s job.

### 3.10 Background maintenance

All asynchronous. **None may block online queries.**

| Operation | Purpose | Guarantee |
|---|---|---|
| **Bulk ingestion** | High-throughput initial load | Rate-limited to protect query latency; resumable |
| **Reindex** | Rebuild with new parameters | Builds alongside; atomic switch |
| **Compaction** | Reclaim space after deletes | Online where supported; scheduled otherwise |
| **Embedding migration** | Move to a new generation | §3.11 |
| **Integrity verification** | Detect missing, orphaned, or wrong-dimension records | Sampled continuously, full pass scheduled |
| **Garbage collection** | Remove tombstoned and orphaned records | Bounded; never removes a record with a live reference |

**Integrity verification is not optional.** In a system where records arrive through an outbox ([12 §3.12]) and indexes converge asynchronously, divergence *will* happen — a dropped index write, a partial batch, a crashed migration. Verification compares the index against the caller's system of record and reports drift; without it, drift is discovered as inexplicably missing search results.

**Maintenance is budgeted against query latency.** A maintenance job that pushes p95 search latency past its budget is throttled automatically — background work must never be the reason online queries are slow.

### 3.11 Zero-downtime provider migration

> **Moving between providers, or between embedding models, must not affect consumers.**

```mermaid
flowchart LR
    P1["<b>1 Prepare</b><br/><i>create target index,<br/>verify capabilities</i>"] --> P2["<b>2 Dual-write</b><br/><i>every upsert/delete<br/>to both; target lags</i>"]
    P2 --> P3["<b>3 Backfill</b><br/><i>historical records;<br/>resumable, rate-limited</i>"]
    P3 --> P4["<b>4 Validate</b><br/><i>count, integrity,<br/>recall comparison</i>"]
    P4 --> P5["<b>5 Shadow-read</b><br/><i>query both, serve source,<br/>compare results</i>"]
    P5 --> P6["<b>6 Cutover</b><br/><i>atomic per collection</i>"]
    P6 --> P7["<b>7 Dual-write window</b><br/><i>rollback stays possible</i>"]
    P7 --> P8["<b>8 Decommission</b>"]

    P4 -.->|"validation fails"| ABORT["Abort — target discarded,<br/><b>zero consumer impact</b>"]
    P5 -.->|"quality regresses"| ABORT
    P6 -.->|"post-cutover problem"| RB["Rollback — flip back;<br/>source still current<br/>via dual-write"]

    style P5 fill:#fff4e5,stroke:#e8710a
    style ABORT fill:#fce8e6,stroke:#c5221f
    style RB fill:#fce8e6,stroke:#c5221f
```

| Step | Property |
|---|---|
| **Dual-write** | Begins before backfill so no write is missed. Target-write failures are queued and retried, **never fail the caller** |
| **Backfill** | A durable workflow ([07]); resumable; rate-limited against live query latency |
| **Validate** | Record counts, dimension integrity, sampled exact-match, and **recall comparison on a held-out query set** |
| **Shadow-read** | Both queried; **source served**; results compared and divergence measured. Consumers see nothing |
| **Cutover** | A configuration flip, atomic per collection |
| **Rollback window** | Dual-write continues, so the source stays current and rollback is another flip |
| **Decommission** | Only after the window passes cleanly |

**Rollback is cheap because dual-write outlives cutover.** Stopping dual-write at cutover would make rollback a re-backfill — turning a five-second recovery into an hours-long one, at exactly the moment something is already wrong.

**Migration between *embedding models* uses the same machinery** ([12 §3.7.1]) with one difference: the vectors themselves must be recomputed, so backfill involves the embedding provider and costs real money. The mechanics of dual-write, validate, shadow, cutover, rollback are identical.

### 3.12 Adapter specifications

| Adapter | Deployment | Notes |
|---|---|---|
| **pgvector** | In our Postgres | Default ([ADR-0006]). Immediate consistency; SQL filtering; no extra datastore |
| **Pinecone** | Managed SaaS | Namespaces; managed scaling; eventual write visibility |
| **Qdrant** | Self-hosted or managed | Rich filtering; payload indexes |
| **Weaviate** | Self-hosted or managed | Schema-oriented; native hybrid |
| **Milvus** | Self-hosted | High scale; multiple index types |
| **Chroma** | Embedded or server | Development and small deployments |
| **Elasticsearch / OpenSearch** | Self-hosted or managed | Vector alongside strong lexical ([12 §3.12]) |

#### 3.12.1 The capability matrix

Each adapter's entry must state, per §3.4.2 capability: **supported / emulated / degraded / rejected**, plus limits — max dimension, max namespaces, max metadata size, max batch size, filter depth — and its consistency model, cost model, and operational notes.

> **The matrix is populated at implementation time against verified, current provider versions, and is re-verified each release.** Vector-provider capabilities change on a monthly cadence; a matrix asserting specifics from a document written today would be confidently wrong within two quarters. **What this document fixes is the matrix's *shape* and the requirement that no adapter ships with an unverified cell** — the values themselves live with the adapters and are checked by the conformance suite, which is the only trustworthy source.

### 3.13 The conformance suite

> **A provider is supported only if it passes the same suite as every other provider** — including pgvector, which gets no default-provider privilege.

| Category | Tests |
|---|---|
| **Functional** | All nine operations; idempotent upsert; every filter construct the adapter declares; namespace isolation; ID semantics; boundary conditions — empty namespace, k > record count, zero vector, dimension mismatch |
| **Capability honesty** | **Every declared capability is exercised and verified.** A capability declared but absent is a conformance failure, not a runtime surprise |
| **Consistency** | Declared model verified: immediate adapters serve read-your-writes; bounded adapters respect their stated delay; eventual adapters are not assumed |
| **Semantic correctness** | Pre-filter versus post-filter recall (§3.5.1); score orientation; metric application; **filtered recall against brute-force ground truth** |
| **Performance** | Latency at declared scale; throughput; recall@k against exact search; index size; degradation under concurrency |
| **Failure recovery** | Behaviour under connection loss, timeout, partial batch failure, provider restart, and disk pressure; **resumption after interruption mid-batch** |
| **Isolation** | **Cross-namespace leakage under every operation** — the test with no acceptable failure |
| **Migration** | Full §3.11 cycle, including rollback, against a live query load |

**The suite is written before any adapter exists** and is the definition of the port. An operation whose semantics the suite does not pin is under-specified, and two adapters will implement it differently.

**Emulated capabilities are tested against the semantics they emulate**, not against a weaker standard. An adapter emulating `range_filters` by over-fetch must produce the same results a native implementation would, or declare degraded recall — and the suite checks which.

### 3.14 Observability

Reported **independently from [12]**, so a retrieval-quality problem can be attributed to the store or exonerated.

| Metric | Why |
|---|---|
| Search latency, p50/p95/p99, per index | The store's contribution to [12]'s 300 ms budget |
| Upsert and delete latency, throughput | Ingestion capacity |
| **Recall@k against exact search**, sampled | The only direct measure of ANN quality |
| Result-count shortfall rate | Detects post-filter recall collapse (§3.5.1) |
| Emulated-operation rate, per capability | How hard the layer is working to carry a backend |
| Index size, record count, generation distribution | Capacity and integrity |
| Cache hit rate | Where a cache exists |
| Synchronization lag | Write-to-visible delay for bounded and eventual adapters |
| Integrity drift count | §3.10 — **always a bug** |
| Provider health, error rate by class | Availability |
| Cost per operation, where metered | Attribution ([14 §6]) |

**Sampled recall against exact search is the metric that matters most and is easiest to omit.** ANN parameters silently trade recall for speed; without measuring against ground truth, a misconfigured index looks fast and healthy while quietly returning worse results.

### 3.15 Connection management and resilience

| Concern | Approach |
|---|---|
| Pooling | Per index, bounded, with declared limits |
| Timeouts | Per operation, derived from the caller's remaining deadline ([ADR-0000 P18]) |
| Retries | Only for idempotent operations; `Upsert` is idempotent by ID, `Search` is safe, `Delete`-by-filter is not blindly retryable |
| Circuit breaking | Per index; an open breaker makes the index unavailable, which [12] degrades around ([12 §5]) |
| Backpressure | Bounded queues; **rejection with retry-after**, never unbounded buffering |
| Bulkheads | Ingestion and query use separate pools, so a bulk load cannot starve online search |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | No code outside `adapter/vector/*` **MAY** reference a provider | Import lint + banned-identifier scan | CI, blocking ([03 §9.2]) |
| I2 | Higher layers **MUST** express requirements as capabilities, never provider identity | Port API accepts capability requirements only | API shape; review |
| I3 | Every namespace **MUST** be tenant-composed | Namespace construction in the adapter | **Cross-namespace leakage suite** |
| I4 | Every record **MUST** carry all §3.2.1 fields | Adapter rejects incomplete records | Conformance: functional |
| I5 | A record's dimension **MUST** match its index's declared dimension | Validation at upsert | Conformance: functional |
| I6 | Every adapter **MUST** declare its consistency model, and honour it | Declaration + verification | Conformance: consistency |
| I7 | An emulated operation **MUST** be marked in its result and counted | Emulation path sets the flag | Conformance: capability honesty |
| I8 | A declared capability **MUST** actually work | Suite exercises every declaration | **Conformance: capability honesty** |
| I9 | Result-count shortfall from post-filtering **MUST** be reported, never silent | Adapter compares returned count to k | Conformance: semantic correctness |
| I10 | Scores **MUST NOT** be normalized across providers; metric and orientation **MUST** be reported | Result carries both | Conformance: semantic correctness |
| I11 | Background maintenance **MUST NOT** block online queries | Separate pools; latency-budgeted throttling | Performance test under maintenance load |
| I12 | Migration **MUST** be reversible until decommission | Dual-write outlives cutover | Conformance: migration, including rollback |
| I13 | `Upsert` **MUST** be idempotent by ID | Adapter semantics | Conformance: functional |
| I14 | `Batch` **MUST** report per-record outcomes | Result type | Conformance: functional |
| I15 | pgvector **MUST** pass the identical suite | No default-provider exemption | CI runs the suite against every adapter |
| I16 | Integrity verification **MUST** run continuously | Sampled sweep + scheduled full pass | Drift-detection test with injected divergence |
| I17 | The filter language **MUST** be total and translatable | Bounded grammar (§3.6) | Grammar test; per-adapter translation test |
| I18 | Timeouts **MUST** derive from the caller's deadline, never exceed it | Deadline propagation | Contract test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Provider unavailable | Connection failure, health check | Breaker opens; index unavailable; [12] degrades to other strategies | Semantic retrieval on that index | Provider health, breaker state |
| Provider slow | Latency budget | Timeout at the caller's deadline; counted toward the breaker | One query | p95 latency per index |
| Post-filter recall collapse | Returned count < k with a selective filter | **Reported as reduced recall**, not silently returned | Quality of one query | Shortfall rate — **a config signal** |
| Dimension mismatch on upsert | Validation | Record rejected with a typed error | One record | Rejection rate — **always a bug upstream** |
| Mixed generations in one index | Integrity verification | Flagged; queries pinned to a generation remain correct | Detectable inconsistency | Generation-distribution anomaly |
| Index drift versus system of record | Integrity sweep | Reported; repair via re-upsert from the caller's record | Retrieval completeness | Drift count — **always a bug** |
| Partial batch failure | Per-record results | Caller sees exactly which failed; retries those | Those records | Batch partial-failure rate |
| Bulk ingestion starves queries | Latency budget | **Ingestion throttled automatically** | Freshness, not latency | Throttle events |
| Namespace limit reached | Capacity check | Upsert rejected with a typed error; operator alerted | That index | Namespace count versus limit |
| Migration validation fails | Step 4 or 5 | **Aborted; target discarded; zero consumer impact** | None | Validation report |
| Post-cutover regression | Shadow comparison or live metrics | Rollback by configuration flip | Brief | Cutover monitoring |
| ANN parameters degrade recall silently | **Sampled recall versus exact** | Detected only by this metric; otherwise invisible | Retrieval quality everywhere on that index | Recall@k trend |
| Cross-namespace leakage | Isolation suite | **Must never occur** | **Catastrophic** | Would page; no acceptable non-zero value |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a superset port with declared capabilities, three-way gap handling, and a shared conformance suite

**Gains:** provider strengths remain reachable; capability gaps are explicit rather than surprising; a new provider is admissible when it passes an existing suite; migration is reversible; recall problems are measurable rather than inferred.

**Costs:** callers must handle capability absence rather than assuming a uniform backend; the capability matrix needs maintenance as providers evolve; emulation adds latency and complexity; the conformance suite is substantial work before the first adapter ships.

**Accepted risks:** the capability set may prove incomplete, and adding one is a port change touching every adapter. The mitigation — starting from the union of what providers actually do rather than from imagination — reduces but does not remove this.

### Rejected: a lowest-common-denominator port

**What it offered:** radical simplicity. One interface every provider satisfies trivially, no negotiation, no gap handling, no capability matrix.

**Why rejected:** it makes provider strengths unreachable. Native hybrid search, pre-filtering, and transactional batches would all be unavailable because one provider lacks them — the standard failure of multi-provider abstractions, and exactly what [ADR-0000 P11] exists to prevent. The intersection also shrinks over time as providers diverge.

**What would change our mind:** nothing. The intersection approach is what makes most vector abstractions not worth using.

### Rejected: normalizing scores across providers

**What it offered:** a comparable score, letting callers merge results from different indexes and apply consistent thresholds.

**Why rejected:** the normalization would be a fiction. Provider scores have different distributions, orientations, and semantics; mapping them onto a common range would produce numbers that *look* comparable and are not — inviting precisely the mistake it appears to prevent. Rank is the portable signal, which is why [12] fuses by rank.

**What would change our mind:** nothing. Callers needing a threshold should calibrate it per index, which the observability in §3.14 supports.

### Rejected: hiding consistency differences

**What it offered:** a uniform "write then read" contract, with the layer waiting or polling to make eventual backends look immediate.

**Why rejected:** it would add unbounded latency to every write on eventual backends, or silently fail when the wait was insufficient. Callers have different needs — ingestion tolerates delay, verification does not — and hiding the difference removes their ability to choose. [12]'s atomic publish already handles the case that matters.

**What would change our mind:** nothing. An explicit `wait_for_visible` operation on adapters that can support it is the honest version, and is a capability rather than a hidden default.

### Rejected: routing intelligence in the Vector Layer

**What it offered:** the layer choosing the best index per query — cheapest, fastest, warmest — which sounds like a natural place for it.

**Why rejected:** choosing an index requires knowing what the vectors mean and what the query is for, which is retrieval strategy ([12 §3.8]). A layer that routes has opinions about retrieval, and those opinions would then need to be configured, observed, and reasoned about in two places.

**What would change our mind:** nothing. Index selection is a lookup here and a decision above.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New provider adapter** | Implement the port; declare capabilities | **Must pass the full conformance suite**, including migration and isolation |
| **New negotiated capability** | Add to §3.4.2 with a declared absent-behaviour | ADR required — every adapter must declare it |
| **New similarity metric** | Add to §3.7 | Must be expressible per index; incomparable across metrics |
| **New filter construct** | Extend §3.6 | Must be translatable to at least the required-capability set, or negotiated |
| **New maintenance operation** | Add to §3.10 | Must be async, resumable, and latency-budgeted |
| **New conformance test** | Add to §3.13 | **Breaking for existing adapters** — deprecation window required |

**Deliberately not extensible:** the required capability set, namespace tenant composition, score non-normalization, and the rule that every adapter passes the same suite.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What is the right over-fetch multiplier when emulating pre-filtering? Too low collapses recall; too high wastes latency and may still fail | Directly determines retrieval quality on backends without `filter_during_search` | Platform | Measured per adapter in P2 |
| Q2 | Should the layer offer `wait_for_visible` on capable adapters, or leave visibility entirely to callers? | Without it, every caller needing read-your-writes reimplements polling | Platform | Before P1 |
| Q3 | How often should sampled recall verification run, and at what sample size? It costs exact searches, which are expensive | Too infrequent misses silent degradation; too frequent is a real cost | Platform | Measured in P2 |
| Q4 | Which adapters ship at P1 beyond pgvector? Each costs a full conformance implementation | Shipping too many dilutes quality; too few limits adoption | Product owner | Before P1 |
| Q5 | Should multi-vector records be a required or negotiated capability? Late-interaction retrieval models depend on it, and adoption is rising | Making it required now excludes providers; adding it later is a port change | Platform | After P2 |
| Q6 | Is a per-index breaker the right granularity, or should it be per-namespace? A single hot namespace can trip a breaker for an entire index | Too coarse causes unnecessary unavailability | Platform | [12 §5] |

**Q4 is the product decision.** Every adapter is a real, ongoing cost — conformance implementation, capability verification each release, and operational knowledge. **Two well-tested adapters are worth more than six partly-verified ones**, and [ADR-0006] means pgvector alone is a coherent P1.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.4), P6, P9, P10, P11 (§3.4, §6), P14 (§3.2), P15 (§3.14), P18 (§3.15)
- [ADR-0006] pgvector default · [ADR-0027] index generations · [ADR-0028] vector capability model and conformance
- [11 §3.10] memory's vector index port · [12 §3.7] index generations · [12 §3.12] storage abstraction · [03 §3.6] adapter conventions
- Forward: [22] deployment and capacity · [23] telemetry · [24 §3] contract suites
- External: HNSW and IVF index families · ANN-Benchmarks recall methodology · reciprocal rank fusion

---

## Definition of done

**The conformance suite in §3.13 is specified precisely enough to be written before any adapter exists, and passing it is sufficient to admit a new backend.**

Secondary bars:
1. §3.12.1's matrix has no empty cells for any shipped adapter, and every cell is verified rather than assumed.
2. §3.5.1's pre/post-filter distinction is specified so that a caller can always distinguish "few results exist" from "the backend could not find them."
3. §3.11's migration is executable against live traffic with rollback, and the conformance suite proves it per adapter.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Establishes the superset capability port with negotiation ([ADR-0028]), three-way gap handling, the pre/post-filter semantic distinction, non-normalized scores, declared consistency models, the eight-step zero-downtime migration, and the conformance suite as the definition of the port | Pending |
