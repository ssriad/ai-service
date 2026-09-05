# A5 — Physical Data Model & Migrations

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [02](../02-domain-model.md), [06](../06-ai-orchestrator.md), [07](../07-workflow-engine.md), [11](../11-memory.md), [12](../12-rag.md), [17](../17-event-bus.md), [19], [23](../23-observability.md)
> **Depended on by:** every component that persists anything
> **ADRs:** [ADR-0005] pooled + RLS · [ADR-0006] pgvector · [ADR-0021] execution graph · [ADR-0032] outbox
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

[02] is deliberately conceptual. This document is its **physical counterpart**: tables, keys, indexes, the RLS policy shape, partitioning, retention, and migration conventions.

It exists because [ARCHITECTURE-REVIEW G1] found that twelve documents assume Postgres persistence and none specifies a column. **Four engineers cannot start without this.**

**In scope:** naming and type conventions · the tenancy mechanism · every table group · indexing · partitioning · the Execution Graph's dual sequence · retention and archival · the outbox · migration tooling and conventions · capacity notes.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Conceptual model, aggregates, invariants | [02] |
| Why tenancy works this way | [19] |
| Backup, restore, DR procedures | [22] |
| Vector adapter internals | [13] |

**Notation.** DDL below is **illustrative and normative in shape** — column names, types, keys, and constraints are binding; exact syntax, storage parameters, and index tuning belong to the implementation.

---

## 2. Conventions

| Convention | Rule |
|---|---|
| **Naming** | `snake_case`, plural table names, singular column names |
| **Primary keys** | `id TEXT PRIMARY KEY` holding the prefixed ULID from [02 §3.6] — e.g. `run_01J8ZQ...` |
| **Why TEXT, not UUID** | IDs are prefixed and self-describing ([02 §3.6]); the prefix is worth its bytes during an incident. ULIDs sort lexicographically by creation time, so B-tree locality is preserved without a UUID type |
| **Tenant column** | `tenant_id TEXT NOT NULL` on **every** tenant-scoped table. Never nullable, never defaulted |
| **Timestamps** | `TIMESTAMPTZ`, always UTC. `created_at` on every table; `updated_at` only where mutation is permitted |
| **Soft delete** | **Not used.** Deletion is real ([11 §3.9]); lifecycle states live in explicit `state` columns |
| **JSON** | `JSONB` for opaque or plugin-defined payloads. **Never** for anything queried in a hot path or constrained by an invariant |
| **Enums** | `TEXT` with a `CHECK` constraint, not Postgres `ENUM` — enum values are additive ([ADR-0000 §8.2]) and altering a PG enum type is a lock-taking migration |
| **Money and cost** | `NUMERIC(20,10)` plus a `currency TEXT`. **Never floating point** ([25 §3]) |
| **Bounded text** | `TEXT` with a `CHECK (length(...) <= n)` where [ADR-0000 P6] requires a bound |
| **Foreign keys** | **Within an aggregate only.** Cross-aggregate references are ID columns without FK constraints ([02 §3.3.3]) |
| **Large payloads** | Above 256 KiB, store an object-storage reference, not the bytes ([09 §3.11]) |

### 2.1 Why no cross-aggregate foreign keys

[02 §3.3.3] makes cross-aggregate relationships eventually consistent by identity reference. Adding FK constraints across them would:

- Reintroduce transactional coupling the aggregate boundaries exist to prevent
- Make [04 §3.5]'s extraction seams unusable — an FK cannot span a service boundary
- Create cascade behaviour nobody designed, in exactly the paths where compensation is the intended mechanism

**Within** an aggregate, FKs are used and enforced.

---

## 3. Tenancy mechanism

[ADR-0005]: pooled with row-level security. This is the physical realization of [ADR-0000 P14] and P21.

### 3.1 The session variable

Every connection sets a tenant scope before any query. The RLS policy reads it. **An unset variable yields zero rows**, which is what makes [11 I6] and [12 I7] — "an unscoped query returns nothing" — structural rather than disciplinary.

```sql
-- set by the repository layer at the start of every unit of work
SET LOCAL app.tenant_id = 'tnt_01J8...';

-- applied to every tenant-scoped table
ALTER TABLE runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE runs FORCE ROW LEVEL SECURITY;   -- applies to the table owner too

CREATE POLICY tenant_isolation ON runs
  USING (tenant_id = current_setting('app.tenant_id', true))
  WITH CHECK (tenant_id = current_setting('app.tenant_id', true));
```

| Detail | Why it matters |
|---|---|
| `SET LOCAL` | Scoped to the transaction. A pooled connection cannot leak a tenant scope to the next borrower — **the single most important detail on this page** |
| `FORCE ROW LEVEL SECURITY` | Without it, the table owner bypasses the policy, which is exactly who the application connects as |
| `current_setting(..., true)` | Returns NULL when unset rather than erroring, so the predicate is false and the query returns nothing |
| `WITH CHECK` | Prevents *writing* a row for another tenant, not just reading one |
| Migration role | Migrations run as a separate role with `BYPASSRLS`; the application role never has it |

**At cardinality one** ([ADR-0000 P21]) this is unchanged — the constant tenant is set identically, the policy always matches, and there is no conditional path.

### 3.2 The connection-pool hazard

A pooled connection that retains a session variable across borrowings is a cross-tenant leak. Three controls, all required:

1. `SET LOCAL` inside the transaction — never `SET`
2. Every unit of work begins with an explicit transaction, even for single reads
3. A pool-level `ResetQuery` / on-return hook clearing `app.*` settings, as belt and braces

[24 §8]'s leakage suite exercises this specifically: borrow, set, return, borrow again, query without setting — **must return zero rows**.

---

## 4. Table groups

### 4.1 Conversation

```sql
CREATE TABLE conversations (
  id              TEXT PRIMARY KEY,
  tenant_id       TEXT NOT NULL,
  subject_id      TEXT,                       -- opaque; no user table [ADR-0013]
  state           TEXT NOT NULL CHECK (state IN ('active','closed','deleted')),
  participants    JSONB NOT NULL DEFAULT '[]',
  turn_count      INT  NOT NULL DEFAULT 0,
  metadata        JSONB NOT NULL DEFAULT '{}',
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at      TIMESTAMPTZ
);
CREATE INDEX ON conversations (tenant_id, subject_id, created_at DESC);
CREATE INDEX ON conversations (tenant_id, state, expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE turns (
  id              TEXT PRIMARY KEY,
  tenant_id       TEXT NOT NULL,
  conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  sequence        INT  NOT NULL,              -- gapless within conversation [02 §3.3.2]
  state           TEXT NOT NULL CHECK (state IN ('open','streaming','detached','closed','abandoned')),
  root_run_id     TEXT,                       -- exactly one root Run [ARCHITECTURE-REVIEW F6]
  outcome         TEXT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  closed_at       TIMESTAMPTZ,
  UNIQUE (conversation_id, sequence)
);

CREATE TABLE messages (
  id              TEXT PRIMARY KEY,
  tenant_id       TEXT NOT NULL,
  turn_id         TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
  sequence        INT  NOT NULL,
  role            TEXT NOT NULL CHECK (role IN ('user','assistant','tool','system')),
  content         JSONB NOT NULL,             -- typed content parts [14 §3.4]
  content_ref     TEXT,                       -- object-storage ref when oversized
  token_count     INT,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (turn_id, sequence)
);
```

**`turns.root_run_id` resolves [ARCHITECTURE-REVIEW F6]:** a Turn has exactly one root Run; child Runs reference their parent, and the tree shares one `correlation_id`.

### 4.2 Execution

```sql
CREATE TABLE runs (
  id                TEXT PRIMARY KEY,
  tenant_id         TEXT NOT NULL,
  correlation_id    TEXT NOT NULL,            -- spans a Run tree [23 §3.2]
  parent_run_id     TEXT,                     -- agent delegation [10 §3.6]
  turn_id           TEXT,                     -- NULL for batch/event modes
  conversation_id   TEXT,
  mode              TEXT NOT NULL CHECK (mode IN ('chat','workflow','agent','batch','event')),
  state             TEXT NOT NULL,
  outcome           TEXT,
  outcome_reason    TEXT,
  agent_id          TEXT, agent_version TEXT, -- when agent-configured [10 §3.6]
  workflow_instance_id TEXT,                  -- acquired when durable [07 §3.13]
  last_graph_seq    BIGINT NOT NULL DEFAULT 0, -- allocator for graph_seq [§4.3.1, ADR-0041]
  principal         JSONB NOT NULL,           -- verified claims snapshot [ADR-0013]
  version_set       JSONB,                    -- complete at terminal [ADR-0000 §9.2 r4]
  depth             INT NOT NULL DEFAULT 0,
  started_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended_at          TIMESTAMPTZ
);
CREATE INDEX ON runs (tenant_id, correlation_id);
CREATE INDEX ON runs (tenant_id, conversation_id, started_at DESC);
CREATE INDEX ON runs (tenant_id, state) WHERE ended_at IS NULL;   -- active runs
CREATE INDEX ON runs (parent_run_id) WHERE parent_run_id IS NOT NULL;

CREATE TABLE run_budgets (
  run_id            TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE,
  tenant_id         TEXT NOT NULL,
  tokens_allocated  BIGINT, tokens_consumed  BIGINT NOT NULL DEFAULT 0,
  cost_allocated    NUMERIC(20,10), cost_consumed NUMERIC(20,10) NOT NULL DEFAULT 0,
  currency          TEXT NOT NULL DEFAULT 'USD',
  steps_allocated   INT, steps_consumed INT NOT NULL DEFAULT 0,
  depth_limit       INT, deadline_at TIMESTAMPTZ,
  CHECK (tokens_consumed >= 0 AND cost_consumed >= 0)
);

CREATE TABLE plans (
  id            TEXT PRIMARY KEY,
  tenant_id     TEXT NOT NULL,
  run_id        TEXT NOT NULL,
  version       INT  NOT NULL,                -- increments on replan [08 §3.10]
  superseded_by TEXT,
  supersede_reason TEXT,
  strategy      TEXT NOT NULL,
  ir            JSONB NOT NULL,               -- the Plan IR [08 §3.4]
  reasoning     JSONB NOT NULL,               -- deterministic + model-stated, SEPARATED
  validation    JSONB NOT NULL,               -- immutable validation report
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (run_id, version)
);
```

**`plans.reasoning` keeps deterministic and model-stated rationale in distinct sub-objects** ([08 §3.12.1], [23 I15]). Merging them in storage would make the separation unenforceable at query time.

### 4.3 The Execution Graph

The platform's highest-volume table and its authoritative record ([ADR-0021]).

```sql
CREATE TABLE execution_graph_nodes (
  id                TEXT NOT NULL,
  tenant_id         TEXT NOT NULL,
  run_id            TEXT,                     -- NULL only for instance events outliving a run
  graph_seq         BIGINT,                   -- gapless per run       [06 §3.7.2.1]
  workflow_instance_id TEXT,
  history_seq       BIGINT,                   -- contiguous per instance
  replay_relevant   BOOLEAN NOT NULL DEFAULT false,
  parent_node_id    TEXT,                     -- causal tree
  node_type         TEXT NOT NULL,            -- 12 types [06 §3.7.1]
  stage             TEXT,
  payload           JSONB NOT NULL,
  payload_ref       TEXT,                     -- object storage when oversized
  trace_id          TEXT, span_id TEXT,
  occurred_at       TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, id, occurred_at),

  CHECK (history_seq IS NULL OR replay_relevant),      -- [07 I2a]
  CHECK (graph_seq   IS NULL OR run_id IS NOT NULL)
) PARTITION BY RANGE (occurred_at);

-- The partition key (occurred_at) MUST appear in every unique index on a
-- partitioned table — Postgres enforces uniqueness per partition, not globally
-- ([ADR-0041]). occurred_at is therefore part of both sequence indexes. This
-- makes the index a within-partition backstop; the AUTHORITATIVE guarantee of
-- gapless/contiguous, globally-unique sequences is the transactional allocator
-- (§4.3.1), enforced additionally by a cross-partition uniqueness property test.
CREATE UNIQUE INDEX ON execution_graph_nodes (tenant_id, run_id, graph_seq, occurred_at)
  WHERE run_id IS NOT NULL AND graph_seq IS NOT NULL;
CREATE UNIQUE INDEX ON execution_graph_nodes (tenant_id, workflow_instance_id, history_seq, occurred_at)
  WHERE workflow_instance_id IS NOT NULL AND history_seq IS NOT NULL;
CREATE INDEX ON execution_graph_nodes (tenant_id, run_id, node_type);
CREATE INDEX ON execution_graph_nodes (parent_node_id) WHERE parent_node_id IS NOT NULL;
```

#### 4.3.1 The dual sequence, physically

[ARCHITECTURE-REVIEW F2] resolved. The three admissible sequence combinations:

| Node | `graph_seq` | `history_seq` | Case |
|---|---|---|---|
| A stage transition in a non-durable run | ✅ | NULL | The common case |
| A node scheduled in a durable run | ✅ | ✅ | Both consumers |
| An instance event after continue-as-new | NULL | ✅ | Outlived its run |

**Sequence allocation is authoritative for uniqueness ([ADR-0041]).** `graph_seq` is allocated by a per-run counter — `runs.last_graph_seq`, incremented via `UPDATE ... RETURNING` in the same transaction as the node insert. This serializes appends per run — which [16 §3.3] already requires for total ordering — makes the sequence gapless (allocation and insert commit or roll back together), and avoids a global sequence. `history_seq` uses the same mechanism on `workflow_instances.last_history_seq`.

Because the table is range-partitioned by `occurred_at`, the partial unique indexes must include `occurred_at` ([ADR-0041]) and are therefore a **within-partition backstop**, not the primary guarantee. Global uniqueness of `(tenant_id, run_id, graph_seq)` and `(tenant_id, workflow_instance_id, history_seq)` is guaranteed by the allocator above and verified by a mandatory cross-partition uniqueness property test (see I5). The logical guarantees in [06 §3.7.2.1] — gapless per run, contiguous per instance — are unchanged.

#### 4.3.2 Partitioning

**Monthly range partitions on `occurred_at`.** This is the table that will dominate storage, and partitioning is what makes retention a `DETACH PARTITION` rather than a mass `DELETE`.

| Concern | Resolution |
|---|---|
| Retention | Detach and archive whole partitions |
| Query locality | Nearly all queries are recent-run or single-run; both prune well |
| Index bloat | Bounded per partition |
| Why not partition by tenant | Tenant count is unbounded ([23 §3.6.2]'s reasoning applies here too); hash sub-partitioning is available later if a single tenant dominates |
| **Uniqueness interaction** | Range-by-`occurred_at` forces `occurred_at` into every unique index ([ADR-0041]); this is why sequence uniqueness is guaranteed by the allocator, not the index. The alternatives (no partitioning; hash-by-tenant) were rejected there for forfeiting `DETACH` retention |
| **Volume note** | [F3] removed working-memory churn from this table, so nodes are **decision-grained**. [06 Q1] should be re-measured against that |

### 4.4 Capability and plugin

Global, not tenant-scoped ([02 §3.3.1]) — availability is computed at resolution.

```sql
CREATE TABLE plugins (
  id             TEXT PRIMARY KEY,           -- plg_<name>@<version>
  name           TEXT NOT NULL, version TEXT NOT NULL,
  publisher      TEXT NOT NULL,
  abi_version    INT  NOT NULL,
  state          TEXT NOT NULL CHECK (state IN
                   ('discovered','validating','rejected','registered','active',
                    'degraded','quarantined','probation','superseded','draining','retired')),
  manifest       JSONB NOT NULL,
  signature      JSONB NOT NULL,             -- provenance, SBOM ref, attestation [18 §3.10.2]
  refcount       INT  NOT NULL DEFAULT 0,    -- pinned executions [05 §3.7.3]
  registered_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  retired_at     TIMESTAMPTZ,
  UNIQUE (name, version)
);

CREATE TABLE capabilities (
  id             TEXT PRIMARY KEY,           -- cap_<plugin>.<name>@<semver>
  plugin_id      TEXT NOT NULL REFERENCES plugins(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL,              -- one of nine [05 §3.1]
  version        TEXT NOT NULL,
  descriptor     JSONB NOT NULL,             -- schema owned by [A6]
  side_effect_class TEXT NOT NULL CHECK (side_effect_class IN
                   ('read','write','destructive','external_effect')),
  required_scopes TEXT[] NOT NULL DEFAULT '{}',
  embedding      vector(1536),               -- semantic discovery [05 §3.3.3]
  embedding_generation TEXT,
  state          TEXT NOT NULL
);
CREATE INDEX ON capabilities (kind, state);
CREATE INDEX ON capabilities USING hnsw (embedding vector_cosine_ops);
CREATE INDEX ON capabilities USING gin (required_scopes);

CREATE TABLE tools (
  id             TEXT PRIMARY KEY,
  capability_id  TEXT NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
  version        TEXT NOT NULL,
  contract       JSONB NOT NULL,             -- 12 declarations [09 §3.3]
  execution_characteristics JSONB NOT NULL,  -- [09 §3.4]
  state          TEXT NOT NULL
);
```

**`tools` is a separate table even though P1 collapses the two registries** ([ARCHITECTURE-REVIEW C1]). Splitting later is a query change; merging a conflated table later is a migration. **The schema keeps [ADR-0000 P22] true even where the P1 code does not yet exploit it.**

### 4.5 Workflow

```sql
CREATE TABLE workflow_definitions (
  id             TEXT PRIMARY KEY,           -- wfd_<name>@<version> | wfd_gen_<sha256>
  tenant_id      TEXT NOT NULL,
  name           TEXT, version INT,
  source         TEXT NOT NULL CHECK (source IN ('static','generated','hybrid')),
  content_hash   TEXT NOT NULL,
  graph          JSONB NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, name, version)
);

CREATE TABLE workflow_instances (
  id             TEXT PRIMARY KEY,
  tenant_id      TEXT NOT NULL,
  definition_id  TEXT NOT NULL REFERENCES workflow_definitions(id),
  definition_version INT,                     -- pinned for life [ADR-0000 V4]
  parent_instance_id TEXT,
  originating_run_id TEXT,
  continued_from_id  TEXT,                    -- continue-as-new chain [07 §3.8.2]
  state          TEXT NOT NULL,
  last_history_seq BIGINT NOT NULL DEFAULT 0, -- allocator for history_seq
  snapshot       JSONB, snapshot_at_seq BIGINT,  -- cache, never truth [07 §3.8.2]
  deadline_at    TIMESTAMPTZ,
  started_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended_at       TIMESTAMPTZ
);
CREATE INDEX ON workflow_instances (tenant_id, state) WHERE ended_at IS NULL;

CREATE TABLE workflow_tasks (
  id             TEXT PRIMARY KEY,
  tenant_id      TEXT NOT NULL,
  instance_id    TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
  node_id        TEXT NOT NULL,
  state          TEXT NOT NULL CHECK (state IN ('ready','scheduled','running','completed','failed')),
  attempt        INT  NOT NULL DEFAULT 0,
  lease_owner    TEXT, lease_expires_at TIMESTAMPTZ,
  idempotency_key TEXT,
  visible_at     TIMESTAMPTZ NOT NULL DEFAULT now(),   -- timers [07 §3.12]
  UNIQUE (instance_id, node_id, attempt)
);
CREATE INDEX ON workflow_tasks (state, visible_at) WHERE state IN ('ready','scheduled');
CREATE INDEX ON workflow_tasks (lease_expires_at) WHERE lease_owner IS NOT NULL;
```

**Workflow history is not a separate table** — it is `execution_graph_nodes` filtered by `workflow_instance_id` with `replay_relevant = true` ([07 §3.8.3]). One record, two views.

### 4.6 Memory

```sql
CREATE TABLE memory_records (
  id             TEXT PRIMARY KEY,
  tenant_id      TEXT NOT NULL,
  layer          TEXT NOT NULL CHECK (layer IN
                   ('conversation','episodic','semantic','procedural','reference')),
  scope_kind     TEXT NOT NULL CHECK (scope_kind IN
                   ('tenant','subject','conversation','agent','run')),
  scope_key      TEXT NOT NULL,
  content        JSONB NOT NULL,
  attributes     JSONB NOT NULL DEFAULT '{}',
  classification TEXT, sensitivity INT NOT NULL DEFAULT 0,
  confidence     REAL NOT NULL DEFAULT 1.0,
  corroborations INT  NOT NULL DEFAULT 1,
  salience       REAL NOT NULL DEFAULT 1.0,
  -- provenance is MANDATORY [11 I2]
  origin_node_id TEXT NOT NULL,
  origin_run_id  TEXT NOT NULL,
  extraction_policy_version TEXT NOT NULL,
  source_memory_ids TEXT[] NOT NULL DEFAULT '{}',   -- consolidation sources [11 §3.9.2]
  state          TEXT NOT NULL,
  superseded_by  TEXT,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at     TIMESTAMPTZ
);
CREATE INDEX ON memory_records (tenant_id, layer, scope_kind, scope_key, salience DESC);
CREATE INDEX ON memory_records (tenant_id, state, expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX ON memory_records USING gin (source_memory_ids);   -- transitive erasure
CREATE INDEX ON memory_records (origin_run_id);

CREATE TABLE memory_vectors (
  memory_id      TEXT NOT NULL REFERENCES memory_records(id) ON DELETE CASCADE,
  tenant_id      TEXT NOT NULL,
  generation     TEXT NOT NULL,
  embedding      vector(1536) NOT NULL,
  PRIMARY KEY (memory_id, generation)
);
CREATE INDEX ON memory_vectors USING hnsw (embedding vector_cosine_ops);
```

**`memory_records.mandatory provenance` and the GIN index on `source_memory_ids` are what make [11 §3.9.2]'s transitive erasure a query rather than a graph walk in application code.** Note there is **no `working` layer** — it is transient run state ([ARCHITECTURE-REVIEW F3]).

### 4.7 Knowledge

```sql
CREATE TABLE knowledge_sources (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  capability_id TEXT NOT NULL, mode TEXT NOT NULL,
  sync_cursor JSONB, last_sync_at TIMESTAMPTZ, state TEXT NOT NULL
);

CREATE TABLE knowledge_collections (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  name TEXT NOT NULL, version INT NOT NULL,
  membership JSONB NOT NULL, active_generation TEXT NOT NULL,
  UNIQUE (tenant_id, name, version)
);

CREATE TABLE documents (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  source_id TEXT NOT NULL REFERENCES knowledge_sources(id) ON DELETE CASCADE,
  source_document_id TEXT NOT NULL,
  content_version TEXT NOT NULL, digest TEXT NOT NULL,
  metadata JSONB NOT NULL DEFAULT '{}',
  acl_tokens TEXT[] NOT NULL DEFAULT '{}',   -- opaque principal tokens [12 §3.10.2]
  classification TEXT,
  chunking_strategy TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('building','published','tombstoned')),
  blob_ref TEXT,
  published_at TIMESTAMPTZ,
  UNIQUE (tenant_id, source_id, source_document_id, content_version)
);
CREATE INDEX ON documents USING gin (acl_tokens);
CREATE INDEX ON documents (tenant_id, source_id, state);

CREATE TABLE chunks (
  id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  document_id TEXT NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
  position INT NOT NULL,
  content TEXT NOT NULL,
  content_tsv TSVECTOR,                       -- lexical index [12 §3.9]
  acl_tokens TEXT[] NOT NULL,                 -- inherited, never widened [12 I6]
  metadata JSONB NOT NULL DEFAULT '{}',
  UNIQUE (document_id, position)
);
CREATE INDEX ON chunks USING gin (content_tsv);
CREATE INDEX ON chunks USING gin (acl_tokens);

CREATE TABLE chunk_vectors (
  chunk_id TEXT NOT NULL REFERENCES chunks(id) ON DELETE CASCADE,
  tenant_id TEXT NOT NULL, generation TEXT NOT NULL,
  embedding vector(1536) NOT NULL,
  PRIMARY KEY (chunk_id, generation)
);
CREATE INDEX ON chunk_vectors USING hnsw (embedding vector_cosine_ops);
```

**Vectors are in separate tables keyed by generation** — this is what makes [12 §3.7.1]'s parallel backfill and atomic switch possible: a new generation is a new set of rows, and cutover is a configuration change, not a data migration.

**`documents.state = 'building'` before `'published'`** implements [12 I1]'s atomic publish: a rebuilding document stays fully retrievable at its previous version until the new one is complete.

### 4.8 Outbox, audit, cost

```sql
CREATE TABLE outbox (
  id            BIGSERIAL PRIMARY KEY,
  tenant_id     TEXT NOT NULL,
  event_id      TEXT NOT NULL UNIQUE,        -- broker dedup key [17 §3.6]
  subject       TEXT NOT NULL,
  envelope      JSONB NOT NULL,
  published_at  TIMESTAMPTZ,
  attempts      INT NOT NULL DEFAULT 0,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ON outbox (created_at) WHERE published_at IS NULL;

CREATE TABLE audit_records (
  id           TEXT NOT NULL, tenant_id TEXT NOT NULL,
  event_type   TEXT NOT NULL,
  actor        JSONB NOT NULL,               -- principal or operator identity
  decision     TEXT NOT NULL,                -- allow | deny — BOTH recorded [18 §3.12]
  resource     JSONB NOT NULL,
  detail       JSONB NOT NULL,
  run_id       TEXT, correlation_id TEXT, trace_id TEXT,
  occurred_at  TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON audit_records (tenant_id, event_type, occurred_at DESC);
CREATE INDEX ON audit_records (tenant_id, run_id);

CREATE TABLE cost_ledger (
  id            TEXT NOT NULL, tenant_id TEXT NOT NULL,
  run_id        TEXT, activation_id TEXT, invocation_id TEXT,
  product       TEXT, feature TEXT,
  cost_class    TEXT NOT NULL,               -- inference|embedding|retrieval|plugin|storage
  overhead_class TEXT,                       -- retry|fallback|shadow|hedge|extraction
  model_id      TEXT, deployment_id TEXT,
  tokens_input  BIGINT, tokens_output BIGINT, tokens_cached BIGINT,
  usage_source  TEXT NOT NULL CHECK (usage_source IN ('measured','estimated')),  -- [14 I8]
  amount        NUMERIC(20,10) NOT NULL, currency TEXT NOT NULL,
  pricing_version TEXT NOT NULL,
  occurred_at   TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON cost_ledger (tenant_id, occurred_at DESC);
CREATE INDEX ON cost_ledger (tenant_id, run_id);
```

**`audit_records` and `cost_ledger` are append-only and never sampled** ([23 §3.3]). No `UPDATE` grant is issued on either; the application role has `INSERT` and `SELECT` only, which makes immutability a **permission**, not a convention.

### 4.8b Platform audit records (tenant-less)

`audit_records` above is tenant-scoped and RLS-bound — every row belongs to exactly one tenant. Two audit sources are not tenant-scoped by nature and cannot supply a `tenant_id`: plugin admission ([05 §3.4.1]'s Lifecycle Manager, run under `execctx.System`, mirroring §4.7's "Global, not tenant-scoped" plugins/capabilities/tools), and a gRPC request whose auth fails before any tenant claim resolves (`execctx.Root` refuses to construct a context at all when the tenant is empty — [01 I31] — so there is no tenant-bound `ExecutionContext` to attach the denial to). [ADR-0043] records why these need a second table rather than a nullable `tenant_id` or a sentinel tenant value.

```sql
CREATE TABLE platform_audit_records (
  id           TEXT NOT NULL,
  event_type   TEXT NOT NULL,
  actor        JSONB NOT NULL,
  decision     TEXT NOT NULL,                -- allow | deny
  resource     JSONB NOT NULL,
  detail       JSONB NOT NULL,
  run_id       TEXT, correlation_id TEXT, trace_id TEXT,
  occurred_at  TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON platform_audit_records (event_type, occurred_at DESC);
```

Same columns as `audit_records` minus `tenant_id`, and **no RLS policy** — there is no tenant to isolate from, so a policy would be vacuous. Same immutability posture: the application role has `INSERT` and `SELECT` only, no `UPDATE`. Application code never chooses between the two tables directly; it holds either `ports.Tx.Audit()` (tenant-bound, inside a `Root`-derived transaction) or `ports.PlatformAuditWriter` (used with `execctx.System` contexts and pre-tenant-resolution denials) — the port in hand determines the table.

**`cost_ledger.overhead_class` is what makes [ADR-0000 §10.2]'s 5% budget enforceable** — without it, "spend went up" cannot be attributed to more work versus more retrying.

### 4.9 Approvals

```sql
CREATE TABLE approvals (
  id             TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
  run_id         TEXT NOT NULL, step_id TEXT NOT NULL,
  capability_id  TEXT NOT NULL, tool_id TEXT NOT NULL, tool_version TEXT NOT NULL,
  arguments_digest TEXT NOT NULL,             -- SHA-256, binds the decision [09 §3.9.1]
  summary        TEXT NOT NULL,
  side_effect_class TEXT NOT NULL,
  state          TEXT NOT NULL CHECK (state IN
                   ('awaiting','approved','rejected','timed_out','cancelled','invalidated')),
  approver       JSONB,                       -- asserted by the consumer [ADR-0013]
  decided_at     TIMESTAMPTZ,
  deadline_at    TIMESTAMPTZ NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX ON approvals (tenant_id, state, deadline_at) WHERE state = 'awaiting';
```

**`arguments_digest` is `NOT NULL` and re-checked at execution** — [09 I9]'s replay protection is a column constraint plus a comparison, not a procedure someone follows.

---

## 5. Retention and archival

| Table | Retention | Mechanism |
|---|---|---|
| `execution_graph_nodes` | Tenant policy; default 90 days hot | Partition detach → object storage |
| `audit_records` | **Long, tenant policy** | Partition detach → cold storage; **never deleted before policy** |
| `cost_ledger` | Long | Partition detach; aggregates retained longer than detail |
| `conversations`, `turns`, `messages` | Tenant policy | Scoped delete ([04 §3.7.3]) |
| `memory_records` | Per layer, per classification ([11 §3.6]) | Expiry job; transitive erasure on forget |
| `workflow_instances` + history | Instance lifetime + grace | Detach with graph partitions |
| `documents`, `chunks` | Until tombstoned + grace | Tombstone then purge |
| `outbox` | Until published + 7 days | Delete published rows |
| `approvals` | With their run | Cascade |

**Retention is enforced by a job with a verification pass** ([23 §5]: *"retention job falls behind"* pages, because a retention breach is a compliance exposure, not a cleanup backlog).

---

## 6. Migrations

| Convention | Rule |
|---|---|
| Tool | A plain SQL migration runner with ordered, immutable, forward-only files. **No ORM-generated migrations** — [03 §3.9] forbids generated types in the domain, and generated schema has the same coupling problem |
| Naming | `NNNN_description.up.sql` / `.down.sql`, zero-padded, never renumbered |
| Immutability | An applied migration is **never edited**. Corrections are new migrations |
| Transactionality | Each migration in one transaction, except `CREATE INDEX CONCURRENTLY` which cannot be |
| **Expand/contract** | Mandatory for anything breaking ([22 §7]): expand → deploy → backfill → switch → contract, across **three** releases |
| Locking | No migration may hold an `ACCESS EXCLUSIVE` lock on a hot table for more than a bounded window; long backfills are batched jobs, not migrations |
| RLS | Migrations run as a `BYPASSRLS` role the application never uses |
| Verification | Every migration has a test asserting the resulting schema and that RLS still applies |

### 6.1 The expand/contract sequence

```mermaid
flowchart LR
    E["<b>Expand</b><br/><i>add nullable column /<br/>new table; old code unaffected</i>"]
    D1["<b>Deploy N+1</b><br/><i>writes both, reads old</i>"]
    B["<b>Backfill</b><br/><i>batched, resumable,<br/>rate-limited</i>"]
    D2["<b>Deploy N+2</b><br/><i>reads new</i>"]
    C["<b>Contract</b><br/><i>drop old column</i>"]
    E --> D1 --> B --> D2 --> C
```

**Rollback is possible at every step until contract**, which is why contract is a separate, later release rather than the tail of the same one.

---

## 7. Capacity notes

Order-of-magnitude, to inform partitioning and [00 Q5].

| Table | Rows per 1,000 runs/day | Note |
|---|---|---|
| `execution_graph_nodes` | **~30k–60k/day** | 30–60 decision nodes per run after [F3]. **Dominant table** |
| `audit_records` | ~10k–20k/day | Every authz decision, allow and deny |
| `cost_ledger` | ~3k–8k/day | Per model call and per invocation |
| `messages` | ~4k/day | |
| `outbox` | ~5k–10k/day | Transient; deleted after publish |
| `memory_records` | ~500–2k/day | Policy-gated |
| `chunk_vectors` | Corpus-driven | Multiplied by live generations |

**The graph is roughly 3–6× the audit table and 10× the message table.** Partitioning it correctly is the single most consequential physical decision in this document.

---

## 8. Contracts & invariants

| # | Invariant | Enforced by |
|---|---|---|
| I1 | Every tenant-scoped table has `tenant_id NOT NULL` with RLS `ENABLE` + `FORCE` | Migration lint; schema test |
| I2 | The application role does **not** have `BYPASSRLS` | Role grant review; test |
| I3 | Tenant scope is set with `SET LOCAL` inside a transaction | Repository layer; pool-reset hook; **leakage suite** |
| I4 | `history_seq` implies `replay_relevant`; `graph_seq` implies `run_id` | `CHECK` constraints |
| I5 | `(tenant_id, run_id, graph_seq)` and `(tenant_id, instance_id, history_seq)` are globally unique | Transactional allocator (`runs.last_graph_seq`, `workflow_instances.last_history_seq`) as authoritative guarantor; `occurred_at`-bearing partial unique index as within-partition backstop; cross-partition uniqueness property test ([ADR-0041]) |
| I6 | `audit_records` and `cost_ledger` grant `INSERT`/`SELECT` only | Role grants |
| I7 | Every `memory_records` row has non-null provenance | `NOT NULL` on three columns |
| I8 | Chunk ACL tokens are a subset of their document's | Application invariant + property test ([12 I6]) |
| I9 | No cross-aggregate foreign keys exist | Schema lint |
| I10 | `approvals.arguments_digest` is `NOT NULL` | Column constraint |
| I11 | Every payload above 256 KiB uses `*_ref`, not inline JSONB | Application check; size test |
| I12 | Applied migrations are never edited | CI checksum verification |

---

## 9. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| Q1 | Monthly or weekly graph partitions? Weekly gives finer retention and smaller indexes; monthly means fewer partitions to manage | Retention granularity and planner overhead | Measure in P1 |
| Q2 | Should `capabilities.embedding` share pgvector with knowledge, or use a separate index? (inherited [05 Q2]) | Couples registry availability to knowledge index operations | Before M2 |
| Q3 | Is `NUMERIC(20,10)` sufficient precision for per-token costs at scale? | Rounding drift in cost aggregates | Before M1 — cheap to widen now |
| Q4 | Does the per-run `graph_seq` counter on the run row become a contention point for highly parallel runs? | Write throughput on the dominant table | Load test in M1 |
| Q5 | Should `chunks.content` live in Postgres or object storage with only `content_tsv` indexed? | Corpus size dominates storage | Measure with the first real corpus |

**Q4 is the one to test early.** The per-run counter is the mechanism that gives [16 §3.3]'s total ordering; if it contends badly under parallel stages, the alternative is a per-run advisory lock or a batched allocator — both cheap to adopt in M1, both awkward later.

---

## 10. References

- [02](../02-domain-model.md) — the conceptual model this realizes
- [06 §3.7](../06-ai-orchestrator.md) — Execution Graph and the dual sequence
- [07 §3.8](../07-workflow-engine.md) — history unified with the graph
- [11 §3.9](../11-memory.md), [12 §3.4](../12-rag.md), [17 §3.6](../17-event-bus.md), [23 §3.8](../23-observability.md)
- [ARCHITECTURE-REVIEW](../ARCHITECTURE-REVIEW.md) — G1, F2, F3, F6
- [ADR-0041](../26-adrs/ADR-0041-partitioned-sequence-uniqueness.md) — sequence uniqueness under time partitioning
- External: PostgreSQL RLS · pgvector · expand/contract migration pattern

---

## Definition of done

**Four engineers can create the schema and write repositories without further design discussion**, and the RLS mechanism in §3 makes an unscoped query return zero rows rather than every row.

Secondary bars:
1. §4.3.1's dual sequence is enforced by the transactional allocator and a uniqueness property test ([ADR-0041]), not convention.
2. §5's retention is executable by partition detach rather than mass delete.
3. §6's expand/contract sequence is the only path for a breaking change.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Physical schema for all table groups, RLS mechanism with the pooling hazard called out, dual-sequence enforcement, partitioning, retention, and migration conventions | Pending |
| 1.1 | 2026-07-24 | **[ADR-0041] applied.** Added `runs.last_graph_seq` (§4.2) to match the §4.3.1 allocator; `execution_graph_nodes` unique indexes now include `occurred_at` (partition-key requirement); §4.3.1 restated so the transactional allocator is the authoritative uniqueness guarantor and the index a within-partition backstop; I5 enforcement restated (allocator + backstop + property test); §4.3.2 notes the uniqueness/partitioning interaction. Resolves an impossible-as-written schema found during M1 | Accepted 2026-07-24 |
