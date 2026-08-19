# ADR-0042 — Stream resume buffer and the Redis degradation model

> **Status:** Accepted
> **Date:** 2026-07-24
> **Deciders:** Product owner (rulings D1–D5 on the resume-buffer increment)
> **Triggered by:** [16 §3.6], [16 §3.11], M2 streaming — Redis-backed resume increment
> **Governed by:** [ADR-0000](ADR-0000-platform-philosophy.md) — P5 (streaming-first), P6 (bounded), P7 (durability is explicit), P16 (observability), driver "stateless & horizontally scalable"
> **Affects:** [16], [04 §3.10], [01 §3.8], [20], [21], [ADR-0021], [ADR-0031]

---

## Context

Streaming resume ([16 §3.6]) lets a client reconnect — possibly to a different pod ([04 §3.10]) — and continue a run's stream from `from_sequence` with no gap and no duplication. The buffer is Redis. But three architectural facts must hold simultaneously, and their reconciliation was not written down concretely enough to implement without a ruling:

1. **The Execution Graph is the sole source of truth**; the stream is a projection of it through `stream.Project` ([16 §3.1.2], [ADR-0021]). There must be exactly one projection pipeline.
2. **Redis is an accelerator, never a system of record** — "nothing that must survive lives only in Redis"; an operator may flush it and lose "only performance and stream resumability" ([01 §3.8]).
3. **Live streaming must survive a Redis outage** — [01 §3.8]'s degrade row for Redis is "streams lose resumability," *not* "streams stop." Yet cross-pod live requires a shared medium ([04 §3.10]).

Facts 2 and 3 force a two-path design that this ADR records so the behavior is discoverable without reading code. The rulings below (D1–D5) are the decision.

## Decision drivers

1. **One projection pipeline, no drift** (`P5`, [16 §3.1.2]). Replay, catch-up, resume, and live must all pass through `RunNodeSource` → `stream.Project`. A second projection or a second event store is prohibited.
2. **Redis is disposable** ([01 §3.8]). No correctness invariant may depend on Redis persistence.
3. **Statelessness / any-pod resume** ([04 §3.10]). Resume must work cross-pod, with no session affinity.
4. **Bounded everything** (`P6`). The resume window is bounded; aging out is an explicit typed error, never silent truncation.

## Decision

> **The resume buffer is a per-run Redis Stream of committed Execution Graph nodes (never projected events). `RunNodeSource` unifies replay/catch-up/resume/live and always projects downstream through `stream.Project`. When Redis is available the source serves catch-up and live from the Redis Stream (cross-pod, resumable); when Redis is unavailable it degrades to catch-up from the graph and live from the in-process hub (same-pod, non-resumable). Resume before the retained window returns a typed error; it never re-streams from the graph.**

### D1 — Cache nodes, not events

Redis caches **graph nodes**, not projected events. Projection happens once, downstream, in the single pipeline:

```
Execution Graph → RunNodeSource → stream.Project → transport
```

Redis is therefore a transport optimization, not a second event model or a second projection engine. [16 §3.6]'s "events" wording is a conceptual diagram, not a storage prescription.

### D2 — Redis Streams

The buffer is a **Redis Stream per run**: `XADD` committed nodes only, keyed so `graph_seq` is the ordering key; bounded retention (`MAXLEN` + TTL); blocking reads (`XREAD BLOCK`) for the live tail. Redis stays disposable — no correctness invariant depends on its persistence.

### D3 — Two-path degradation model

| | Redis available (normal) | Redis unavailable (degraded) |
|---|---|---|
| Replay (durable history) | graph | graph |
| Catch-up | Redis Stream | graph |
| Live tail | Redis Stream (**cross-pod**) | in-process hub (**same-pod only**) |
| Resumability | yes | temporarily unavailable |
| Cross-pod live | yes | no |
| Correctness | preserved | **preserved** |

Both paths yield nodes into the *same* `RunNodeSource` and the *same* `stream.Project`. The graph is always the source of truth; Redis failure degrades **capability**, never correctness. No second projection path exists.

### D4 — Beyond-window resume is a typed error

If `from_sequence` has aged out of the retained window, resume returns an A7 error — **class `FailedPrecondition`, code `STREAM_RESUME_WINDOW_EXCEEDED`** — and the client recovers via `GetRun` and the graph ([16 §3.11]). The source does **not** silently re-stream the run from the graph: bounded streaming-resume is a `P6` commitment, and the graph is a snapshot API (`GetRun`), not a progressive re-stream. The additive stream-lifecycle event types `stream.resumed` / `stream.restarted` ([16 §3.2], T1) may be added to the wire enum as needed — additive, non-breaking ([21 §5]).

### D5 — Verification with miniredis

Automated verification uses **miniredis** (in-process), with two store+source instances sharing it standing in for two pods. `make verify` proves: cross-instance resume, reconnect, crash/restart, window expiration, Redis-outage degradation, no duplicate delivery, no skipped committed node, and the replay→resume→live seam. Full real-Redis integration remains under `make dev-up`.

## Consequences

**Positive**
- One projection pipeline is preserved end to end; the stream can never disagree with the graph.
- Redis stays disposable: an outage costs resumability and cross-pod live, never committed data or correctness.
- Cross-pod resume is native (shared Redis Stream); no session affinity.

**Negative — knowingly paid**
- Two live paths (Redis Stream / in-process hub) exist and must be kept behaviourally equivalent for the same-pod case. The degradation branch is extra code and extra tests.
- Under a Redis outage, a client that reconnects cannot resume and must fall back to `GetRun`; a client on a different pod than the producer sees no live tail. This is the accepted degradation, not a bug.

**Risks accepted**
- A client hand-rolling resume against raw gRPC/SSE may mishandle the window-exceeded error; the SDK resume helper ([04 §3.11]) mitigates for SDK users, raw users remain exposed ([ADR-0031] records the same risk).

**Obligations created**
- **[16]** should cross-reference this ADR from §3.6/§3.11 for the degradation model.
- **Implementation** must document the degradation branch in code comments and cover it in tests (D5).

## Alternatives rejected

### Cache projected events in Redis (replay from Redis without re-projection)
**What it offered:** matches [16 §3.6]'s diagram literally; no re-projection on resume.
**Why rejected:** it makes Redis a second projection output and risks drift from `stream.Project`; it fights the "one pipeline / Redis-not-a-source-of-truth" invariant. Determinism of `Project` means caching nodes loses nothing.

### Redis as the *sole* live transport (drop the in-process hub)
**What it offered:** one live path, simplest code.
**Why rejected:** a Redis outage would then stop *all* live streaming, contradicting [01 §3.8]'s "streams lose resumability, not streaming."

### Graph-streaming fallback beyond the window
**What it offered:** resume from any age.
**Why rejected:** unbounded streaming-resume violates `P6`; [16 §3.11] mandates a typed error and `GetRun` beyond the window.

## Reversibility

Bounded. The resume buffer sits behind `RunNodeSource`; the Redis Stream implementation is one adapter. Switching the primitive or retention policy is a local change. The degradation model is the load-bearing contract and is recorded here.

## Revisit triggers

- If measured resume-window hit rates make the graph-catch-up path hot enough to justify a durable buffer, reconsider Redis disposability (would require amending [01 §3.8]).
- If a cross-pod live medium other than Redis Streams is adopted (e.g. NATS), re-examine D2.

## References

- [16 §3.6, §3.11, §3.2] — resumability, durable path, event taxonomy
- [01 §3.8] — Redis is an accelerator, never a system of record
- [04 §3.10] — statelessness, any-pod resume, no affinity
- [ADR-0021] — the Execution Graph is authoritative
- [ADR-0031] — stream is a projection; bounded resume; hand-rolled-resume risk
- [A7 §3.2] — the error class used for the window-exceeded error
