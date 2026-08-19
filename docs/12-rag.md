# 12 — Knowledge Platform

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W4
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [05](05-plugin-system.md), [06](06-ai-orchestrator.md), [09](09-tool-system.md), [11](11-memory.md)
> **Depended on by:** [13], [14], [18], [19], [23], [24]
> **ADRs:** [ADR-0006] pgvector default · [ADR-0026] memory model · [ADR-0027] knowledge platform and index generations
> **Last reviewed:** 2026-07-23

> **Document renamed.** The spine lists this as "12 RAG". It is retitled **Knowledge Platform** because RAG is one *capability* of the subsystem, not its identity ([ADR-0027]). The number is permanent; the title reflects scope.

---

## 1. Purpose & scope

The Knowledge Platform is how the runtime **ingests, indexes, and retrieves external information**. Retrieval-augmented generation is its most visible consumer, not its purpose: the same platform serves plain search, structured query, workflow lookups, agent grounding, and analytics — none of which involve a model.

**In scope:** the Knowledge Source abstraction · collections · the nine-stage ingestion pipeline · the document and chunk model · incremental updates · embeddings and index generations · the six-stage retrieval pipeline · hybrid strategies · authorization including source ACLs · provenance and citation · storage abstraction · quality measurement · knowledge as a reusable capability.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Execution-produced memory | [11] |
| Vector store adapter internals and capability negotiation | [13] |
| Model invocation, routing, cost | [14] |
| Prompt assembly and token budgeting | [06] stage 9 |
| Plugin lifecycle and sandboxing | [05] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Knowledge ≠ Memory ([11 §3.1.1]) | The provenance discriminator is settled. This document owns *ingested* information only |
| No business domain ([ADR-0000 P1]) | Document content and metadata are opaque. The platform indexes; it never interprets |
| Provider agnosticism ([ADR-0000 P2]) | No embedding model or store appears above the adapter layer |
| Tenant isolation is structural ([ADR-0000 P14]) | Scope enforced in-query, never post-filter — and source ACLs make this genuinely hard (§3.10) |
| Everything bounded ([ADR-0000 P6]) | Corpus size, chunk size, result count, traversal depth, compression ratio, ingestion concurrency |
| Retrieval p95 ≤ 300 ms ([ADR-0000 §10.2]) | The six-stage pipeline must fit, including rerank |
| Long-running work is async ([04 §3.9]) | **All ingestion is asynchronous**, without exception |
| Determinism where possible ([ADR-0000 P9]) | Retrieval is reproducible given a pinned index generation |

---

## 3. Design

### 3.1 Knowledge is external; Memory is produced

Settled in [11 §3.1.1] and not re-argued here. The operative consequences for this document:

- Knowledge originates **outside** the runtime and is ingested. Memory originates **inside** and is extracted.
- A memory may **reference** a knowledge document ([11] Reference layer). Neither copies the other.
- Deleting a knowledge document does not delete memories that cited it — it invalidates their references, which is a different and lesser operation.

### 3.2 The Knowledge Source abstraction

> **Every source is uniform behind one interface**: PDFs, websites, SharePoint, Notion, Confluence, SQL, APIs, object storage, and sources not yet imagined.

A Knowledge Source is a **capability** of kind `knowledge_source` ([05 §3.1 #2]), contributed by a plugin. The platform knows a source has documents, versions, and change signals; it knows nothing about what any source *is*.

| Contract element | Purpose |
|---|---|
| `mode` | `pull` (platform polls), `push` (source notifies), or `stream` (continuous) |
| `discover` | Enumerate available documents with identity, version, and digest |
| `fetch` | Retrieve one document's content and metadata |
| `change_signal` | How change is detected: digest, timestamp, cursor, webhook, or changelog |
| `acl_model` | Whether the source carries access control, and how it is expressed (§3.10) |
| `rate_limits` | Declared, so ingestion does not overwhelm the source |
| `content_types` | What it emits, so the right parser is selected |
| `incremental` | Whether it supports delta enumeration, or only full listing |

**Sources authenticate with their own credentials**, never a user's ([05 §3.5]). A SharePoint source connects as a service principal the consumer configured; the runtime never forwards end-user credentials to a source.

**Sources declaring `incremental: false` are supported but flagged.** Full enumeration on every sync is expensive and scales badly; the platform handles it with digest comparison to avoid re-parsing unchanged documents, but the cost is real and the operator sees it.

### 3.3 Knowledge Collections

> **Reusable logical groups.** Behaviors, agents, capabilities, and tenants reference a collection instead of enumerating sources.

| Property | Semantics |
|---|---|
| Membership | One or more sources, optionally with a filter over document metadata |
| Scope | Tenant-scoped; a collection never spans tenants |
| Versioning | Membership is versioned; a retrieval records which collection version it queried |
| Composition | A collection may include other collections — **depth one**, matching [27 §3.7.1] |
| Permissions | A principal's access to a collection is a grant; access to its documents is separately enforced (§3.10) |
| Index affinity | A collection may declare a preferred index generation or store |

**Collections are the unit of reference everywhere else.** An agent's knowledge scope ([10 §3.2]), a behavior's knowledge influence ([27 §3.5 #3]), and a capability's declared corpus all name collections, never individual sources. Adding a source to a collection changes what every referrer retrieves — **with no configuration change at any referrer**, which is the point.

**Collection membership is configuration** ([ADR-0000 P19]), supplied by the consumer. The platform stores the resolved membership as part of an ingestion run's provenance, so a past retrieval remains explicable after membership changes.

### 3.4 The ingestion pipeline

Nine independently replaceable stages. **Always asynchronous** ([04 §3.9]), running in `runtime-ingest` ([01 §3.3.1]).

```mermaid
flowchart LR
    S1["<b>1 Discover</b><br/><i>enumerate, detect change</i>"] --> S2["<b>2 Parse</b><br/><i>bytes → structured content</i>"]
    S2 --> S3["<b>3 Normalize</b><br/><i>canonical form, encoding,<br/>boilerplate removal</i>"]
    S3 --> S4["<b>4 Chunk</b><br/><i>strategy-dependent</i>"]
    S4 --> S5["<b>5 Enrich</b><br/><i>metadata, entities,<br/>classification, ACLs</i>"]
    S5 --> S6["<b>6 Embed</b><br/><i>per active generation</i>"]
    S6 --> S7["<b>7 Index</b><br/><i>vector · lexical · metadata · graph</i>"]
    S7 --> S8["<b>8 Version</b><br/><i>build a new document version<br/>alongside the current</i>"]
    S8 --> S9["<b>9 Publish</b><br/><i>atomic switch to visible</i>"]

    style S8 fill:#fff4e5,stroke:#e8710a
    style S9 fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Stage | Responsibility | Replaceable | Notes |
|---|---|---|---|
| **1 Discover** | Enumerate documents; detect what changed | Yes | Uses the source's change signal; falls back to digest comparison |
| **2 Parse** | Bytes → structured content with layout where available | Yes — per content type | PDF, HTML, Office, Markdown, structured rows |
| **3 Normalize** | Canonical encoding, whitespace, boilerplate removal, language detection | Yes | **Deterministic** — the same input always normalizes identically |
| **4 Chunk** | Split into retrievable units | Yes — the most-replaced stage | §3.5.1 |
| **5 Enrich** | Metadata extraction, entity tagging, classification, **ACL capture** | Yes | May invoke a capability; budgeted; failures degrade rather than block |
| **6 Embed** | Vectors, per active index generation | Yes | §3.7. Skipped for lexical-only collections |
| **7 Index** | Write to vector, lexical, metadata, and graph indexes | Yes — per index type | Indexes are separate ports (§3.12) |
| **8 Version** | Assemble a complete new document version **alongside** the current one | **No** — atomicity is a platform guarantee | §3.6 |
| **9 Publish** | Atomically make the new version visible and retire the old | **No** | §3.6 |

**Stages 8 and 9 are why ingestion is safe.** A document being re-ingested remains fully retrievable at its previous version until the new version is complete and published. There is no window in which a document is half-indexed — no chunks missing, no vectors stale relative to content. **Publish is the only visibility transition**, and it is atomic per document.

**Enrich may invoke a model** and is therefore budgeted, bounded, and degradable: if entity extraction fails, the document is still ingested with less metadata, and the degradation is recorded.

### 3.5 The document and chunk model

| Level | Identity | Carries |
|---|---|---|
| **Document** | `doc_<ULID>` + source document ID + version | Source reference, content version, digest, metadata, ACL tokens, classification, ingestion provenance |
| **Chunk** | `chk_<ULID>` | Position, content, inherited document metadata, per-generation vectors, lexical index entry, relationships |

**Chunks inherit document-level ACLs and classification.** A chunk is never more permissive than its document — enforced structurally by inheritance at index time, not by a join at query time.

#### 3.5.1 Chunking is a decision, not a fact

| Strategy | Fits | Cost |
|---|---|---|
| Fixed-size with overlap | Homogeneous prose | Cheapest; ignores structure |
| Structural | Documents with headings, sections, tables | Requires layout-aware parsing |
| Semantic | Prose where topic shifts matter | Embedding cost during ingestion |
| Row or record | Structured sources | Natural; usually one row per chunk |
| Hierarchical (parent-child) | Long documents needing both precision and context | Highest storage; best retrieval quality |

**Strategy is declared per source or per collection**, and **recorded on every chunk**. Re-chunking is a re-ingestion producing a new document version — never an in-place mutation, because chunk identity and its vectors are bound to the strategy that produced them.

### 3.6 Incremental updates

> **Re-indexing an entire corpus for every change is never required.**

```mermaid
flowchart TB
    D["Discover reports change"] --> Q{"What changed?"}
    Q -->|"document content"| DOC["Re-ingest <b>that document</b><br/>→ new version → publish → retire old"]
    Q -->|"document deleted"| DEL["<b>Tombstone</b> — remove from indexes,<br/>retain the record for citation resolution"]
    Q -->|"metadata / ACL only"| META["Update metadata and ACL indexes<br/><b>without re-parsing or re-embedding</b>"]
    Q -->|"chunking strategy"| RECH["Re-ingest affected documents"]
    Q -->|"embedding model"| GEN["<b>New index generation</b> (§3.7)<br/>— not a re-ingestion"]
    Q -->|"nothing (digest match)"| SKIP["Skip — no work"]

    style META fill:#e6f4ea,stroke:#137333
    style SKIP fill:#e6f4ea,stroke:#137333
```

**The metadata-only path matters more than it looks.** ACL changes are frequent in sources like SharePoint, and re-embedding a corpus because someone changed a permission would be absurd. Separating the metadata and ACL indexes from the vector index makes this a cheap update (§3.12).

**Deletion is a tombstone, not an erasure.** The document is removed from all retrieval indexes immediately, and its record is retained so existing citations resolve to "this source has been removed" rather than dangling. Full erasure is a separate, explicit operation with the same transitive semantics as memory erasure ([11 §3.9.2]).

**Sync is resumable and idempotent.** A sync run is a durable workflow ([07]); interruption resumes from its cursor, and re-processing a document already at the current version is a no-op by digest.

### 3.7 Embeddings and index generations

> **Embeddings are provider-independent, and multiple versions coexist.**

An **index generation** is a complete embedding index produced by one model at one configuration. Generations are first-class and versioned ([ADR-0000 V10]).

| Property | Rule |
|---|---|
| Identity | Model ID + dimensionality + normalization + chunking strategy |
| Coexistence | Multiple generations may be live simultaneously |
| Query pinning | Every query names a generation; results never mix generations |
| Default | A collection declares its active generation |
| Comparability | **Vectors from different generations are never comparable** and are never mixed in one result set |

#### 3.7.1 Migrating to a new embedding model

The runbook [PLAN] required, and the most operationally dangerous routine procedure this subsystem has:

```mermaid
flowchart LR
    A["<b>1</b> Register new<br/>generation"] --> B["<b>2</b> Backfill<br/><i>embed all chunks;<br/>durable, resumable,<br/>bounded concurrency</i>"]
    B --> C["<b>3</b> Shadow query<br/><i>both generations;<br/>compare quality</i>"]
    C --> D["<b>4</b> Switch default<br/><i>atomic, per collection</i>"]
    D --> E["<b>5</b> Retain old<br/><i>rollback window</i>"]
    E --> F["<b>6</b> Retire old"]
    C -.->|"quality regresses"| STOP["Abort — no switch,<br/>no user impact"]

    style C fill:#fff4e5,stroke:#e8710a
    style STOP fill:#fce8e6,stroke:#c5221f
```

**No data is lost and no query is degraded at any step.** Backfill writes a parallel index; the old generation continues serving. The switch is atomic per collection. The rollback window means a regression discovered after switching is a configuration change, not a re-backfill.

**Step 3 is not optional.** Switching without shadow comparison means discovering a quality regression from user complaints. §3.13's metrics make the comparison quantitative rather than impressionistic.

**Cost is stated honestly:** backfilling a large corpus costs real money in embedding calls and real time. The platform makes it safe and resumable; it does not make it cheap.

### 3.8 The retrieval pipeline

Six stages, each observable and independently replaceable, within a 300 ms p95 budget.

```mermaid
flowchart TB
    IN["Query + ExecutionContext +<br/>behavior scope + planner requirement +<br/>budget"] --> R1

    R1["<b>1 Source Selection</b><br/><i>which collections and sources,<br/>scoped by permission and behavior</i>"]
    R1 --> R2["<b>2 Query Planning</b><br/><i>which strategies, what parameters,<br/>how the budget splits</i>"]
    R2 --> R3["<b>3 Candidate Retrieval</b><br/><i>parallel across strategies</i>"]
    R3 --> R4["<b>4 Reranking</b><br/><i>cross-encoder or model-assisted,<br/>cost-gated</i>"]
    R4 --> R5["<b>5 Context Compression</b><br/><i>fit the token budget<br/>without losing anchors</i>"]
    R5 --> R6["<b>6 Citation Generation</b><br/><i>bind claims to chunks</i>"]
    R6 --> OUT["Cited context +<br/>retrieval provenance"]

    style R2 fill:#e8f0fe,stroke:#1a73e8
    style R4 fill:#fff4e5,stroke:#e8710a
```

| Stage | Responsibility | Budget | Degradation |
|---|---|---|---|
| **1 Source Selection** | Resolve collections to sources; apply permission and behavior scope | ~5 ms | Empty selection → typed low-confidence result |
| **2 Query Planning** | Choose strategies and parameters; split the budget | ~5 ms | Falls back to the default strategy set |
| **3 Candidate Retrieval** | Execute strategies **in parallel**; collect candidates | ~120 ms | A failed strategy is dropped; others proceed |
| **4 Reranking** | Reorder by relevance | ~100 ms | **Skipped when budget is tight** — results still ordered by fusion |
| **5 Context Compression** | Fit the token budget | ~50 ms | Falls back to truncation with explicit markers |
| **6 Citation Generation** | Bind returned content to chunk provenance | ~10 ms | **Never skipped** — uncited context is not returned |

**Query Planning is where the intelligence is.** A query for an exact identifier should not run semantic search; a conceptual question should not run only keyword search. Planning inspects the query shape, the planner's requirement, and the available index types, then allocates the budget across strategies.

**Reranking is cost-gated and skippable; citation is neither.** Reranking improves quality; citation is a correctness property. Returning context whose provenance is unknown would break every downstream claim about traceability, so stage 6 has no skip path.

### 3.9 Hybrid strategies

> **No single retrieval strategy is mandatory.**

| Strategy | Answers | Index |
|---|---|---|
| **Semantic** | Conceptual similarity | Vector |
| **Keyword / lexical** | Exact terms, identifiers, rare words | Lexical (BM25-class) |
| **Metadata filtering** | Attribute constraints | Metadata |
| **Structured query** | Precise field predicates over structured sources | Metadata / relational |
| **Graph traversal** | Related documents, citations, hierarchy | Graph |
| **Hybrid ranking** | Fusion of the above | — |

**Fusion is deterministic** given the same candidate sets — reciprocal rank fusion by default, configurable per collection. Determinism matters because a non-reproducible retrieval makes a non-reproducible answer, which breaks [ADR-0000 P9]'s reproducibility for non-LLM decisions.

**Lexical search is not a legacy fallback.** Identifiers, error codes, proper nouns, and rare terms are retrieved far better lexically than semantically, and pure-vector systems fail on exactly these — the queries users are most confident should work.

### 3.10 Authorization, and the source ACL problem

#### 3.10.1 The layers

| Layer | Enforced |
|---|---|
| Tenant | RLS, namespace, and key composition ([19 §4]) |
| Collection grant | Principal must hold the collection's required scopes |
| Document ACL | Source-carried access control, captured at ingestion (§3.10.2) |
| Classification | Sensitivity above the principal's clearance is excluded |
| Behavior scope | Further narrowing ([27 §3.5 #3]) |

**All applied in-query, never post-filter** — same rule and same reasoning as [11 §3.4.2].

#### 3.10.2 Source ACLs — the hard part, stated honestly

Sources like SharePoint, Confluence, and Notion carry their own per-document permissions. The platform must honour them without knowing what they mean.

**The mechanism:** ACLs are captured at ingestion as **opaque principal tokens** in the document's metadata index. At retrieval, the `ExecutionContext`'s principal carries its token set (asserted by the consumer, [ADR-0013]), and the query filters on intersection. The platform never interprets a token; it compares sets.

| Property | Value |
|---|---|
| Refresh | ACL-only sync path (§3.6), on a per-source schedule |
| Default staleness window | 15 minutes |
| Cost | Cheap — no re-parse, no re-embed |
| Sensitive collections | May declare `acl_check: at_retrieval`, adding a source round-trip for correctness at latency cost |

**The residual risk, stated plainly:** a permission revoked in the source is honoured only after the next ACL sync. Within that window, a principal who lost access can still retrieve the document. This is inherent to any system that indexes permissions rather than querying them per request, and it is **not** solved by the design — it is bounded by the refresh interval and escapable per collection via `at_retrieval` checking, at a real latency cost.

**Documented rather than hidden**, because the alternative — implying that indexed ACLs are equivalent to live ACLs — would give consumers a false assurance about their most sensitive corpora. [18] owns whether the window is acceptable for a given classification.

### 3.11 Provenance and citation

> **Every retrieved item retains complete provenance.**

| Recorded | Purpose |
|---|---|
| Source ID and type | Where it came from |
| Document ID, source document ID, **content version** | Exactly which version was retrieved |
| Chunk ID and position | Precisely which fragment |
| Retrieval score, per strategy | Why it was a candidate |
| **Ranking reason** | Which strategy surfaced it; what rerank changed |
| Index generation | Which embedding produced the match |
| Collection and collection version | The scope it was found in |
| Citation metadata | Title, locator, URL, page or section — for display |
| Retrieval timestamp | Freshness |

**Citations survive compression.** Stage 5 may summarize or drop content, but citation anchors are preserved for every retained claim — compression that broke citation binding would trade a correctness property for a token saving.

**Citation coverage is measured** (§3.13). A response containing claims traceable to no retrieved chunk is a quality signal, and often an indicator that the model is answering from parametric knowledge rather than the corpus — which is exactly what a knowledge platform exists to prevent.

### 3.12 Storage abstraction

**Several narrow ports**, because index types have genuinely different characteristics — the same reasoning as [11 §3.10].

| Port | Responsibility | Default | Alternatives |
|---|---|---|---|
| `DocumentStore` | Documents, chunks, versions, metadata. **System of record** | Postgres | Any transactional store |
| `KnowledgeVectorIndex` | Vector upsert and similarity search. **A consumer-defined port**, distinct from `MemoryVectorIndex` ([11 §3.10]); both satisfied by `adapter/vector/*` and covered by one conformance suite ([13 §3.13]) | pgvector ([ADR-0006]) | Pinecone, Qdrant, Weaviate, Milvus ([13]) |
| `LexicalIndex` | Full-text and BM25-class search | Postgres FTS | Elasticsearch, OpenSearch |
| `MetadataIndex` | Structured attribute and ACL filtering | Postgres | Any indexed store |
| `GraphIndex` | Document relationships, bounded traversal | Postgres recursive CTE | A graph database |
| `BlobStore` | Original document bytes | Object storage | Any blob store |

**Separating vector from lexical and metadata is what makes §3.6's cheap paths possible.** A combined index would force a full re-index for an ACL change. It also means a store that excels at one — Elasticsearch lexically, pgvector semantically — can be used for what it is good at without compromise.

**The `DocumentStore` is the truth; indexes converge.** Index writes go through the outbox ([17 §6]); a failed index update retries rather than silently diverging, and a reconciliation sweep repairs persistent drift.

### 3.13 Quality measurement

> **RAG becomes an observable subsystem rather than a black box.**

| Metric | Measures | Gate |
|---|---|---|
| **Recall@k** | Fraction of relevant chunks retrieved, against a golden set | Regression gate ([24 §6]) |
| **Precision@k** | Fraction of retrieved chunks that are relevant | Regression gate |
| **Rerank effectiveness** | Ranking improvement from stage 4 versus its cost | Justifies reranking per collection |
| **Citation coverage** | Fraction of response claims traceable to a retrieved chunk | Quality alert |
| **Zero-result rate** | Queries returning nothing | Often a scoping or collection-membership problem |
| **Low-confidence rate** | Queries whose best score is below threshold | Corpus-gap signal |
| **Latency, per stage** | Where the 300 ms goes | SLO |
| **Token usage** | Context consumed per retrieval | Cost attribution |
| **Retrieval cost** | Embedding + rerank + store cost per query | Cost attribution |
| **Freshness lag** | Source change → retrievable | Ingestion SLO |

**Golden sets are per collection and consumer-maintained**, because relevance is domain judgement the platform cannot make ([ADR-0000 P1]). The platform supplies the harness, the metrics, and the gates; the consumer supplies what "relevant" means.

**Shadow evaluation is a first-class mode.** A configuration change — new chunking, new embedding generation, new fusion weights — is evaluated against the golden set before switching (§3.7.1 step 3), so quality regressions are caught before users see them.

### 3.14 Knowledge as a platform capability

> **RAG is one consumer, not the identity.**

| Consumer | Uses knowledge for |
|---|---|
| **Conversations** | Grounding a model response — the RAG case |
| **Agents** ([10]) | Scoped grounding per agent definition |
| **Workflows** ([07]) | Document lookups within a durable process, no model involved |
| **Planner** ([08]) | Checking whether a corpus can answer a goal before planning around it |
| **Search** | **Direct retrieval with no model at all** — exposed as a capability |
| **Analytics** | Corpus statistics, coverage, gap analysis |
| **Memory** ([11]) | Reference layer targets |
| **Future services** | The same ports, scoping, and authorization |

**Retrieval is exposed as capabilities** ([05 §3.1 #2], [09 §3.5]), so anything that can invoke a capability can use knowledge — including a plain search request that never touches a model. Building it as "RAG" would have made a model call an implicit dependency of every knowledge operation, which is both wasteful and wrong.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | A document **MUST NOT** be partially visible; publish is atomic per document | Stages 8–9 build then switch | Crash-injection during ingestion |
| I2 | Vectors from different index generations **MUST NOT** be compared or mixed | Generation pinned per query | Contract test |
| I3 | Every retrieved item **MUST** carry complete provenance | Retrieval constructs it; no bypass | Schema constraint; retrieval test |
| I4 | Citation generation **MUST NOT** be skipped | No skip path in stage 6 | Contract test under budget pressure |
| I5 | Authorization **MUST** be applied in-query, never post-filter | Store API composes predicates | **Post-filter audit; leakage suite ([24 §8])** |
| I6 | A chunk **MUST NOT** be more permissive than its document | ACL inheritance at index time | Property test |
| I7 | Every query **MUST** carry a tenant scope; unscoped queries return nothing and error | Store requires scope | Contract test |
| I8 | A metadata or ACL change **MUST NOT** require re-embedding | Separate indexes | Ingestion path test |
| I9 | Deletion **MUST** tombstone, removing from indexes while retaining the record | Tombstone path | Citation-resolution test after deletion |
| I10 | Sync **MUST** be resumable and idempotent | Durable workflow + digest comparison | Interruption test |
| I11 | Retrieval fusion **MUST** be deterministic given the same candidates | Declared fusion strategy | Property test |
| I12 | An embedding-model migration **MUST NOT** lose data or degrade live queries | Parallel generation + atomic switch | **Migration runbook test** |
| I13 | No knowledge port **MAY** name a vendor, model, or distance metric | Banned-identifier scan | CI, blocking |
| I14 | Chunking strategy **MUST** be recorded on every chunk | Required field | Schema constraint |
| I15 | Ingestion **MUST NOT** run on the request path | Async, in `runtime-ingest` | Latency test |
| I16 | The `DocumentStore` **MUST** be the system of record; indexes converge via outbox | Transactional write + outbox | Divergence-repair test |
| I17 | Source credentials **MUST NOT** be user credentials | Sources authenticate independently | Security test |
| I18 | Collection composition depth **MUST NOT** exceed one | Validation | Validation test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Source unavailable during sync | Fetch error | Sync retries with backoff; **existing index unaffected** | Freshness only | Freshness lag per source |
| Source rate-limits ingestion | 429 responses | Concurrency reduced; sync extends | Freshness | Rate-limit rate |
| Parse fails for a document | Parser error | That document skipped and recorded; others proceed | One document | Parse-failure rate per content type |
| Enrichment fails | Capability error | Document ingested with less metadata; degradation recorded | Retrieval precision | Enrichment-failure rate |
| Embedding provider unavailable | Gateway error | Ingestion pauses and resumes; **retrieval unaffected on existing generations** | Freshness | Embedding-failure rate |
| Vector index unavailable | Query error | Semantic strategy dropped; **lexical, metadata, graph still work** | Reduced quality | `knowledge.vector_unavailable` |
| All strategies fail | Empty candidates | Typed low-confidence result; the model is told the corpus returned nothing | One retrieval | Zero-result rate |
| Rerank exceeds budget | Stage deadline | Skipped; fusion ordering used | Modest quality loss | Rerank-skip rate |
| Compression loses a citation anchor | Citation validation | **Uncompressed chunk retained instead** | Token cost | Anchor-loss rate — **always a bug** |
| Index diverges from `DocumentStore` | Reconciliation sweep | Outbox retry converges; sweep repairs persistent drift | Retrieval completeness | Divergence count |
| ACL staleness within the refresh window | **Not detectable at retrieval** | Revoked principal may still retrieve until next sync (§3.10.2) | **Confidentiality exposure, bounded** | ACL sync lag — **alerts if beyond window** |
| Migration backfill stalls | Progress monitor | Old generation continues serving; backfill resumes | None to users | Backfill progress |
| Golden-set regression | Shadow evaluation | Switch aborted | None to users | Quality gate failure |
| Corpus grows past bounds | Size check | Ingestion admission rejected with retry-after | That collection | Corpus-size distribution |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a source-agnostic knowledge platform with separate indexes, versioned generations, and six-stage retrieval

**Gains:** any source behind one interface; cheap metadata and ACL updates; safe, reversible embedding migrations; hybrid retrieval that handles both conceptual and exact queries; retrieval usable without a model.

**Costs:** four index types to keep converged rather than one; the outbox and reconciliation machinery; a six-stage pipeline that must fit 300 ms; per-collection golden sets that consumers must maintain.

**Accepted risks:** retrieval quality depends on chunking and embedding choices that are hard to get right and expensive to change. §3.7.1 makes changing them *safe*, not cheap. And the ACL staleness window (§3.10.2) is a genuine confidentiality exposure that the design bounds rather than eliminates.

### Rejected: a single combined index

**What it offered:** far simpler — one store, one write path, no convergence problem, no reconciliation sweep.

**Why rejected:** it forces a full re-index for a metadata or ACL change, which in sources like SharePoint happens constantly. It also prevents using the best store for each access pattern, and couples the availability of lexical search to the availability of the vector store.

**What would change our mind:** if a single store emerges that is genuinely excellent at vector, lexical, metadata, and graph simultaneously, collapsing to it behind the same ports would be a straightforward adapter change — which is precisely what the port separation preserves.

### Rejected: querying source ACLs at retrieval time by default

**What it offered:** **correct** authorization with no staleness window — the honest answer to §3.10.2's residual risk.

**Why rejected:** a round-trip to the source per retrieval, multiplied by candidate count, would blow the 300 ms budget and make retrieval dependent on source availability. A knowledge platform that fails when SharePoint is slow is not usable.

**What would change our mind:** nothing for the default. It is offered per collection (`acl_check: at_retrieval`) for corpora where the exposure is unacceptable — which puts the choice with the consumer who understands the sensitivity.

### Rejected: RAG as the subsystem's identity

**What it offered:** a narrower, simpler subsystem focused on the dominant use case, with a retrieval interface shaped entirely around prompt augmentation.

**Why rejected:** it would make a model call an implicit dependency of every knowledge operation. A workflow looking up a document, a search request, and a corpus-coverage analysis need none. Shaping the API around RAG would have forced those through a prompt-oriented interface or spawned a second retrieval path.

**What would change our mind:** nothing. The RAG case is served identically by the general design.

### Rejected: in-place re-chunking

**What it offered:** cheaper strategy changes — rewrite chunks without a full document re-ingestion.

**Why rejected:** chunk identity and its vectors are bound to the strategy that produced them. In-place rewriting would leave vectors describing content that no longer exists at that chunk, and citations pointing at moved text. Versioned re-ingestion is more expensive and correct.

**What would change our mind:** nothing. The atomicity property in I1 depends on it.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New knowledge source** | `knowledge_source` capability ([05 §3.1 #2]) | Implements the source contract; own credentials |
| **New parser** | Replace stage 2 for a content type | Deterministic output for identical input |
| **New chunking strategy** | Replace stage 4 | Recorded on every chunk; changing it is a re-ingestion |
| **New enrichment** | Replace or extend stage 5 | Budget-bounded; failure degrades, never blocks |
| **New retrieval strategy** | Add to §3.9 | Must be deterministic and bounded |
| **New fusion strategy** | Declared per collection | Must be deterministic |
| **New index type** | New port + adapter | Must converge via outbox |
| **New store adapter** | Implement a port | Must pass the conformance suite ([13 §10], [24 §3]) |
| **New quality metric** | Add to §3.13 | Additive |

**Deliberately not extensible:** atomic publish, generation pinning, mandatory citation, in-query authorization, and ACL inheritance. These are the correctness properties.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Is a 15-minute ACL staleness window acceptable, and for which classifications? (§3.10.2) | **The subsystem's clearest confidentiality exposure.** Too long is a real leak; too short overwhelms sources | Platform + [18] + TNT AI CRM | [18], before P2 |
| Q2 | Who maintains golden sets, and how do they stay current as corpora evolve? A stale golden set silently stops gating | Without maintained golden sets, §3.13's gates decay into theatre | Platform + consumers | [24 §6], before P2 |
| Q3 | Should hierarchical (parent-child) chunking be the default? It gives the best retrieval quality at the highest storage cost | Wrong default affects every corpus's quality and cost | Platform | Measured in P2 |
| Q4 | Is reranking worth its cost at P1, given it consumes a third of the retrieval budget? | Skipping it simplifies and speeds; including it materially improves precision | Platform | Measured with real corpora in P2 |
| Q5 | Should the platform support cross-collection retrieval with per-collection generations, or require one generation per query? | Cross-collection is useful and makes score comparability genuinely hard | Platform | [13 §5] |
| Q6 | How is corpus *coverage* surfaced — knowing what the corpus cannot answer is as valuable as retrieving what it can | Without it, low-confidence results look like retrieval failures rather than corpus gaps | Platform + [23] | [23 §10] |

**Q1 is the one with a security consequence.** Q2 is the one that decides whether quality measurement is real or ceremonial.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.13), P2 (§3.12), P6, P9 (§3.9), P10 (§3.12), P14 (§3.10), P19 (§3.3), §10.2 budget
- [ADR-0006] pgvector default · [ADR-0026] memory model · [ADR-0027] knowledge platform and index generations
- [02 §3.2.6] knowledge vocabulary · [05 §3.1 #2] knowledge_source capability · [06] stage 7 · [09 §3.5] retrieval tools · [10 §3.2] agent knowledge scope · [11 §3.1.1] the boundary · [27 §3.5 #3] knowledge influence
- Forward: [13] vector adapters and conformance · [18] ACL exposure assessment · [23 §10] coverage observability · [24 §6] evaluation harness
- External: reciprocal rank fusion · BM25 · hierarchical chunking · SharePoint/Confluence permission models

---

## Definition of done

**The embedding-model-change runbook in §3.7.1 is executable without data loss or cross-tenant contamination**, and §3.13 defines gates concrete enough to block a release.

Secondary bars:
1. §3.10.2 states the ACL staleness exposure plainly enough that a security reviewer can assess it, and offers a per-collection escape hatch.
2. §3.6's incremental paths mean no routine change requires full re-ingestion, and the document names which changes do.
3. Retrieval is usable with no model involved (§3.14), proving RAG is a consumer rather than the identity.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Reframes the subsystem as a Knowledge Platform with RAG as one capability ([ADR-0027]); establishes the source abstraction, collections, nine-stage ingestion with atomic publish, incremental update paths, index generations with a safe migration runbook, six-stage retrieval, hybrid strategies, in-query authorization with the ACL staleness exposure stated, and quality gates | Pending |
