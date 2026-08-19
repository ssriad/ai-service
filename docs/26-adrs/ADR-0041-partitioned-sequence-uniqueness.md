# ADR-0041 — Execution Graph uniqueness under time partitioning

> **Status:** Accepted
> **Date:** 2026-07-24
> **Deciders:** Platform (implementation-surfaced during M1); accepted by product owner 2026-07-24 after the runtime-guarantee proof
> **Triggered by:** [A5 §4.3], [07 §3.8.1], [07 Q6], M1 Execution Graph implementation
> **Governed by:** [ADR-0000](ADR-0000-platform-philosophy.md) — P9 (determinism/replay), P6 (bounded records), P14 (tenant isolation), driver "operable at scale"
> **Affects:** [A5], [07], [06 §3.7.2.1], [ADR-0021], [ADR-0032]

---

## Context

[A5 §4.3] specifies `execution_graph_nodes` — the platform's dominant, append-only table — as `PARTITION BY RANGE (occurred_at)` (monthly), while simultaneously declaring two partial unique indexes that do **not** include `occurred_at`:

```sql
CREATE UNIQUE INDEX ON execution_graph_nodes (tenant_id, run_id, graph_seq) WHERE run_id IS NOT NULL;
CREATE UNIQUE INDEX ON execution_graph_nodes (tenant_id, workflow_instance_id, history_seq) WHERE ...;
```

[07 §3.8.1] and [07 I2] restate the same enforcement — "Insert-only; unique `(instance_id, history_seq)`".

These two facts are **mutually incompatible in PostgreSQL**. A unique index on a partitioned table must include every partition-key column, because Postgres enforces uniqueness per partition, not globally, and has no cross-partition unique constraint. A `UNIQUE (tenant_id, run_id, graph_seq)` index on a table partitioned by `occurred_at` is rejected at DDL time. The schema as written cannot be created. This surfaced the moment migration 0004 was authored, so it must be resolved before the Execution Graph carries data — retrofitting the partitioning or the key of the dominant hot table later is the painful migration [ARCHITECTURE-REVIEW R4] warned about, and it also resolves the previously-open [07 Q6] ("one history table vs. partition by tenant or time").

A separate, smaller inconsistency travels with this one: [A5 §4.3.1] states `graph_seq` "is allocated by a per-run counter held in the run row", but the [A5 §4.2] `runs` table listing has no such column. It is corrected in the same amendment (add `runs.last_graph_seq`) because the allocator is the mechanism this ADR relies on.

## Decision drivers

1. **Determinism and replay must hold (`P9`, [ADR-0021]).** `graph_seq` gapless per run and `history_seq` contiguous per instance are load-bearing for streaming order and deterministic replay. Whatever we choose must preserve them exactly.
2. **The dominant table must be operable at scale.** [A5 §4.3.2] and [ARCHITECTURE-REVIEW G1] make time-based retention via `DETACH PARTITION` — not mass `DELETE` on a hot append-only table — a primary requirement. This is the reason partitioning exists here at all.
3. **Uniqueness of the sequences must remain guaranteed**, not merely likely. The question is *by which mechanism*, since the live unique index can no longer be the sole one.
4. **Tenant partitioning is rejected upstream (`P14`, [A5 §4.3.2]).** Unbounded tenant count rules out one-partition-per-tenant; query locality is recent-run/single-run, which prunes on time.

## Considered options

1. **Range-partition by `occurred_at`; include `occurred_at` in the unique indexes; guarantee sequence uniqueness through the transactional allocator plus a cross-partition uniqueness property test.**
2. **Do not partition; keep the original unique indexes verbatim.**
3. **Hash-partition by `tenant_id` (fixed bucket count); keep unique indexes without `occurred_at`.**
4. **Composite: hash by `tenant_id`, sub-range by `occurred_at`.**

## Decision

> **We will range-partition `execution_graph_nodes` by `occurred_at`, add `occurred_at` to both partial unique indexes, and make the per-run / per-instance transactional allocator the authoritative guarantor of sequence uniqueness — backed within each partition by the (now `occurred_at`-bearing) unique index and across partitions by a mandatory uniqueness property test.**

Reasoning, driver by driver:

- **Driver 1 (determinism/replay):** The allocator — `UPDATE runs SET last_graph_seq = last_graph_seq + 1 RETURNING`, and the equivalent on `workflow_instances.last_history_seq`, executed in the *same transaction* as the node insert — already produces gapless/contiguous sequences by construction ([A5 §4.3.1]). Allocation and insert commit or roll back together, so no number is consumed without a node and no gap forms. The index change does not touch this mechanism, so both guarantees are preserved unchanged.
- **Driver 2 (retention at scale):** Range-by-`occurred_at` is retained, so retention stays a `DETACH PARTITION`. This is the option's decisive advantage: retention has no cheap alternative mechanism, whereas uniqueness does (the allocator).
- **Driver 3 (uniqueness guaranteed):** [A5 §4.3.1] already designates the allocator as the allocation mechanism, so the live unique index was always a *backstop*, not the primary guarantee. We keep a backstop — the index now on `(tenant_id, run_id, graph_seq, occurred_at)` — which still catches any duplicate sharing an `occurred_at`, and we add a **cross-partition uniqueness property test** (aggregate `HAVING count(*) > 1` over the sequence key) as the enforcement that the index can no longer provide globally. Enforcement relocates; it is not removed.
- **Driver 4:** Consistent with rejecting tenant partitioning.

## Proof: allocator uniqueness is a runtime guarantee, not a convention

**Claim.** Under the allocation algorithm, no two committed nodes of one run can share a `graph_seq` (and, per instance, a `history_seq`) — for any interleaving of concurrent writers and any crash/retry sequence. The same holds for `history_seq` per instance by substituting the instance row.

**Algorithm** (one append = one transaction):

```sql
BEGIN;
SELECT set_config('app.tenant_id', $tenant, true);
UPDATE runs SET last_graph_seq = last_graph_seq + 1
  WHERE id = $run RETURNING last_graph_seq;          -- (A) allocate
INSERT INTO execution_graph_nodes (…, graph_seq, …)
  VALUES (…, $returned, …);                          -- (B) use
COMMIT;
```

**Lemma 1 — mutual exclusion of allocation.** Statement (A) updates the run row, which takes a row-level exclusive lock held until the transaction ends. Any concurrent transaction executing (A) for the *same* run blocks until the holder commits or aborts. Allocations for a given run are therefore totally ordered; they cannot interleave. *(System behaviour: PostgreSQL row locking — not developer discipline.)*

**Lemma 2 — no lost update under READ COMMITTED.** PostgreSQL evaluates `SET last_graph_seq = last_graph_seq + 1` against the *latest committed* row version: when a blocked writer unblocks it re-reads the row (EvalPlanQual) and applies `+1` to the value the prior writer committed, not to a stale snapshot. The counter is thus strictly increasing with no repeats, and SERIALIZABLE isolation is **not** required. *(System behaviour.)*

**Lemma 3 — allocation is atomic with use.** (A) and (B) share one transaction. On COMMIT both persist; on ABORT both revert — the increment is undone together with the (absent) node. So every persisted node carries a distinct counter value, and no value is consumed without a persisted node. *(System behaviour: transactional atomicity.)*

**Corollary — uniqueness.** By Lemma 1 the values (A) returns across all committed transactions for one run form a strictly increasing sequence (Lemma 2) with no repeats; by Lemma 3 each committed node carries exactly one such value. Hence `(tenant_id, run_id, graph_seq)` is unique across all committed nodes. ∎

**Corollary — gaplessness.** Because the counter is a *row* updated inside the transaction (Lemma 3) — not a PostgreSQL `SEQUENCE`, whose `nextval` is non-transactional and would leak gaps on rollback — an aborted append returns its number to the pool and the next append reuses it. The committed sequence is gapless. This is the specific reason [A5 §4.3.1] mandates a row counter, not a sequence.

**Crash / retry.**
- *Abort or crash before COMMIT:* by Lemma 3 the node and the increment both vanish; the retry re-allocates the same next value. One node, no gap, no duplicate.
- *Commit, then the client crashes before the ack and retries:* the retry is a new transaction and by Lemmas 1–2 allocates the **next** value, yielding a distinctly-sequenced node. `graph_seq` uniqueness is preserved (the two nodes differ in `graph_seq`). This is *sequence uniqueness*, **not** *operation idempotency*: a retried append produces a new node with a new number. Suppressing the second node is a separate concern, out of scope here, handled where required by idempotency keys ([A5] `workflow_tasks.idempotency_key`; outbox `event_id` dedup [17 §3.6]).

**The single assumption, and why it is not discipline.** The proof assumes every append goes through statement (A). That is upheld structurally, not by convention: the store adapter exposes exactly one node-writing path (`GraphAppender.Append`), the import-boundary analyzer forbids any other layer from issuing SQL, and the cross-partition uniqueness property test is **source-agnostic** — it aggregates over *all* rows and fails on a duplicate from *any* path. A hypothetical future bypass is therefore not a silent risk but a caught defect. No step of the uniqueness argument rests on a developer remembering to do something.

## Enforcement responsibility by layer

Every invariant below names the layer that is *primarily* responsible, so a reader knows immediately where each guarantee lives.

| Invariant | Runtime (PostgreSQL behaviour) | Database (constraint) | Verification (test) |
|---|---|---|---|
| `graph_seq` unique per run | **PRIMARY** — row-lock-serialized atomic counter (proof above) | Partition-local partial unique index `(tenant, run, graph_seq, occurred_at)` — catches same-`occurred_at` duplicates | Cross-partition aggregate property test — catches any duplicate, any source |
| `history_seq` unique per instance | **PRIMARY** — same, on `workflow_instances.last_history_seq` | Partition-local index `(tenant, instance, history_seq, occurred_at)` | Same property test |
| `history_seq` contiguous per instance | **PRIMARY** — transactional counter (no gaps on abort) | — | Replay load rejects a gap as corruption |
| `graph_seq` gapless per run | **PRIMARY** — transactional counter, not a `SEQUENCE` | — (gaplessness is inherently a write-protocol property, not expressible as a constraint) | Streaming/audit gap check |
| append-only | — | **PRIMARY** — `INSERT`+`SELECT` grants only; no `UPDATE`/`DELETE` | Grant review; immutability/leakage suite |
| deterministic replay | **PRIMARY** — pure reducer, no ambient nondeterminism | — | Replay-equivalence test |

**Reading:** uniqueness, gaplessness/contiguity, and determinism are **runtime** guarantees (the allocation protocol and pure code); the unique index is a **database** within-partition backstop; the property test is a **verification** source-agnostic safety net; append-only is a **database** guarantee (grants). No row's *primary* column is "convention."

## Consequences

**Positive**
- The schema is creatable and internally consistent; [07 Q6] and [ARCHITECTURE-REVIEW G1] are resolved.
- Retention remains `DETACH PARTITION` on the dominant table.
- The authoritative uniqueness mechanism (allocator) is now stated as such, removing the illusion that a unique index was the primary guarantee.

**Negative — costs we are knowingly paying**
- The live unique index degrades from an *unconditional* global guarantor to a *within-`occurred_at`* backstop. It no longer, by itself, catches a duplicate whose two rows carry different timestamps.
- The primary uniqueness guarantee moves from a declarative DDL constraint to an *operational protocol* (the allocation algorithm). This is proven correct above, but it is a protocol a reader must understand rather than a one-line constraint they can eyeball — hence the proof and the layer table are part of this ADR, not an appendix.

**Risks accepted**
- The uniqueness *invariant* is a runtime guarantee (proven above from PostgreSQL row-locking and transactional atomicity), not a convention. The residual exposure is therefore not "a duplicate slips through" but "a future write path bypasses statement (A)". That exposure is bounded to a caught defect by three independent facts: the adapter's single node-writing path, the import-boundary analyzer forbidding SQL elsewhere, and the source-agnostic property test. We accept that this residual is defended by structure + test rather than by a live global DDL constraint (which PostgreSQL cannot provide on this partitioned table).

**Obligations created**
- **[A5]** absorbs: `runs.last_graph_seq` column; `occurred_at` in both unique indexes; §4.3.1 restated to name the allocator authoritative; invariant I5 restated to name allocator + property test as the enforcement.
- **[07]** absorbs: §3.8.1 and I2 restated so "unique `(instance, history_seq)`" reads as allocator-guaranteed with a within-partition index backstop; Q6 marked resolved by this ADR.
- **Implementation** absorbs: a uniqueness property test over the sequence keys, in the integration suite; the allocator's gapless/contiguous behaviour asserted at unit level.

## Alternatives rejected

### Option 2 — Do not partition; keep the original unique indexes
**What it offered:** the exact indexes as written enforce global uniqueness live, with no allocator dependence and the simplest possible reasoning.
**Why rejected:** it forfeits `DETACH PARTITION` retention on the platform's dominant, highest-volume table ([A5 §4.3.2]: ~30–60k nodes/day). Retention becomes mass `DELETE` on a hot append-only table, index bloat is unbounded, and retrofitting partitioning later is the exact painful migration [ARCHITECTURE-REVIEW R4] flags. Retention has no cheap substitute; uniqueness does.
**What would change our mind:** if node volume proved low enough that time-based retention were unnecessary (contradicting the [A5 §4.3.2] and [06 Q1] volume analysis).

### Option 3 — Hash-partition by `tenant_id`, unique indexes without `occurred_at`
**What it offered:** both unique indexes already contain `tenant_id`, so a fixed-bucket hash partition on `tenant_id` (not one-per-tenant, so `P14`'s unbounded-count objection does not apply) would permit the *original* unique indexes — full live global uniqueness — with no allocator dependence.
**Why rejected:** it trades away the retention benefit that is the whole reason for partitioning. Hash-by-tenant partitions are not time-aligned, so dropping data older than N days returns to per-row `DELETE` within every bucket. It also worsens locality for the recent-run/single-run access pattern, which prunes well on time and not at all on a tenant hash.
**What would change our mind:** if per-tenant retention with time-DETACH were achievable by composing hash and range without reintroducing `occurred_at` into the unique key — which Option 4 shows it is not.

### Option 4 — Composite hash(`tenant_id`) + sub-range(`occurred_at`)
**What it offered:** time-aligned sub-partitions for retention *and* tenant-bucket top level.
**Why rejected:** a unique index on a multi-level partitioned table must include *all* partition-key columns across every level — here `tenant_id` **and** `occurred_at`. That is strictly more constrained than Option 1 (it still forces `occurred_at` into the key) while adding two-level partition operational complexity. No uniqueness advantage over Option 1.
**What would change our mind:** nothing; it is dominated by Option 1.

## Reversibility

Moderately expensive but bounded. The seam is the allocator: sequence generation lives behind the `GraphAppender` port and the `runs`/`workflow_instances` counter rows, so the physical partitioning and index shape can change under a forward migration without touching application code or the logical contract ([06 §3.7.2.1] guarantees are physical-layout-independent). Moving off time-partitioning later would be a data-migration of the dominant table — the cost this ADR is paid now to avoid incurring on populated data.

### Extraction confirmation

Extracting the Execution Graph into its own service ([04 §3.5] candidate) **neither invalidates the allocator guarantee nor requires a different sequencing strategy**, under one preserved condition: *the per-run / per-instance counter and the node insert it sequences must remain within a single transactional boundary* (Lemma 3 depends only on this, not on co-location with any other aggregate). The natural extraction satisfies it — a Graph service that owns `execution_graph_nodes` owns the counters that sequence them, so `last_graph_seq` / `last_history_seq` move with the writer. The counters are on the `runs` / `workflow_instances` rows today for convenience, but the guarantee binds them to the *node writer*, not to those aggregates; an extraction may carry a per-run/per-instance counter into the Graph service unchanged.

Only an extraction that split the counter and the nodes across *two* transactional stores would break Lemma 3 — and that is a design error the extraction must avoid, not a property of this design. No distributed sequencing (consensus counter, per-run single-writer sharding, Lamport clocks) is needed while one store holds both. This co-location requirement is hereby a **stated extraction invariant** for [04 §3.5].

## Revisit triggers

- If the `graph_seq` allocator becomes a write-contention bottleneck under parallel stages ([A5 Q4]) such that a batched or advisory-lock allocator is adopted — re-examine whether that allocator still guarantees uniqueness as strongly.
- If PostgreSQL gains cross-partition unique constraints (removing the limitation entirely), reconsider restoring a live global unique index and retiring the property test.
- If measured node volume falls below the threshold where time-based retention is needed (Option 2 becomes viable).

## References

- [A5 §4.3, §4.3.1, §4.3.2, I5] — the schema, allocator, partitioning, and invariant amended here
- [07 §3.8.1, I2, Q6] — workflow history's identical enforcement claim, reconciled and resolved
- [06 §3.7.2.1] — the two-sequence logical guarantees (unchanged)
- [ADR-0021] — Execution Graph (the authoritative record this table implements)
- [ADR-0032] — Event bus derived from the authoritative graph
- [ARCHITECTURE-REVIEW G1, R4] — the partitioning specification gap and sequence-ownership risk
- External: PostgreSQL partitioned-table unique-constraint limitation (partition key must be a subset of every unique index)
