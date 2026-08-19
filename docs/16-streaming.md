# 16 — Streaming

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W5
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [06](06-ai-orchestrator.md), [09](09-tool-system.md), [14](14-ai-gateway.md), [15](15-provider-adapters.md)
> **Depended on by:** [17], [18], [20], [23], [24]
> **ADRs:** [ADR-0008] edge streaming transport · [ADR-0021] execution graph · [ADR-0031] streaming-compatible validation
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Streaming is a **first-class architectural concern, not an output mode** ([ADR-0000 P5]). Every run produces a stream; a buffered response is that stream aggregated.

This document also resolves the conflict left open in [06 Q5]: **how output transformation and redaction coexist with streaming-first**, when you cannot redact what you have not yet seen.

**In scope:** the internal event model · the event taxonomy and stability guarantees · ordering and identity · producer/consumer lifecycle and fan-out · backpressure · resumability · cancellation · mid-stream errors and partial output · **streaming-compatible validation and redaction** · transport mapping · durable-path streaming · aggregation · client obligations.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| What the stream carries semantically | [06], [09], [10] |
| Provider stream protocols | [15 §3.6] |
| Routing and fallback policy | [14 §3.8] |
| gRPC service definitions | [20] |
| Event *bus* semantics — a different thing (§3.1.1) | [17] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Streaming-first ([ADR-0000 P5]) | Every path streams; buffering is derived, never primary |
| TTFT ≤ provider + 150 ms ([ADR-0000 §10.2]) | Anything added before the first token is measured against the platform's most visible metric |
| Stream event delivery p95 ≤ 50 ms | Perceptible jitter destroys the feel of streaming |
| Everything bounded ([ADR-0000 P6]) | Buffer size, resume retention, subscriber count, event size, stream lifetime |
| Statelessness ([04 §3.10]) | Resume buffers live in Redis; **no request may require a specific pod** |
| Restart-with-signal is the default ([14 §3.8.2], locked) | Mid-stream fallback restarts and signals; it never silently continues |
| gRPC internal, SSE at the edge ([ADR-0008]) | Transport mapping is a boundary concern, not a core one |
| Execution Graph is authoritative ([ADR-0021]) | The stream is a **projection**, not a second record (§3.1.2) |

---

## 3. Design

### 3.1 The internal event model

One internal stream model; transports map onto it (§3.10).

#### 3.1.1 A stream is not the event bus

| | **Stream** ([16]) | **Event bus** ([17]) |
|---|---|---|
| Scope | One run | The platform |
| Lifetime | Seconds to hours | Durable, retained |
| Ordering | **Total, per run** | Per subject |
| Delivery | At-most-once to a live subscriber, with **resume** | At-least-once, durable |
| Purpose | Progressive delivery of *this run's* output | Integration between components |
| Consumer | The caller, and stream-attached observers | Subscribers anywhere |

Conflating them is a common design error: a stream is a *presentation* concern with a resume mechanism; the bus is an *integration* concern with durability. They have different guarantees and different failure modes.

#### 3.1.2 The stream is a projection of the Execution Graph

Stream events are **derived from graph nodes** ([ADR-0021]), not written independently. A stage that records a graph node and separately emits a stream event could produce a stream that disagrees with the record — and the record is what audit trusts.

**The rule:** an event is emitted *because* a node was recorded — by **StreamMiddleware** ([06 §3.9]), never by a stage ([06 §3.4.0]). The graph is the truth; the stream is what a client sees of it, filtered by what that client is entitled to see (§3.4.2).

**Not every node becomes an event.** Internal decisions — policy evaluations, budget arithmetic — are recorded and not streamed. The mapping is explicit per node type, never "emit everything."

### 3.2 Event taxonomy

Every event carries: `run_id`, `sequence`, `type`, `timestamp`, `trace_context`, and a typed payload.

| Category | Event | Stability |
|---|---|---|
| **Lifecycle** | `run.started`, `run.completed`, `run.failed`, `run.cancelled`, `run.degraded` | **T1 — stable** |
| **Stage** | `stage.started`, `stage.completed`, `stage.degraded` | T2 — evolving |
| **Content** | `content.delta`, `content.complete` | **T1** |
| **Reasoning** | `reasoning.delta` | T2 — provider-dependent |
| **Tool** | `tool.selected`, `tool.started`, `tool.progress`, `tool.completed`, `tool.failed` | **T1** |
| **Approval** | `approval.requested`, `approval.resolved` | **T1** |
| **Retrieval** | `retrieval.started`, `retrieval.completed` | T2 |
| **Plan** | `plan.ready`, `plan.revised` | T2 |
| **Agent** | `agent.activated`, `agent.delegated`, `agent.handed_off`, `agent.completed` | T2 |
| **Stream control** | `stream.restarted`, `stream.retracted`, `stream.resumed` | **T1** |
| **Usage** | `usage.updated` | **T1** |
| **Error** | `error` | **T1** |

**Stability tiers are the ones from [ADR-0000 §6].** T1 events are part of the public contract and change only additively; T2 events may change between minor versions. **Clients must tolerate unknown event types** — that obligation is what makes T2 evolution possible without breaking anyone.

#### 3.2.1 Event payload discipline

| Rule | Rationale |
|---|---|
| Payloads are bounded | A large tool result is referenced, not inlined ([09 §3.11]) |
| No payload contains a secret or a credential | Structural: they never enter the graph either |
| Content is emitted as **deltas**, not cumulative text | Cumulative resend is O(n²) bandwidth for a long response |
| Every event is independently interpretable | A client joining at sequence *n* must not need events it missed to parse event *n* — resume depends on this |

### 3.3 Ordering and identity

| Property | Guarantee |
|---|---|
| **Identity** | `(run_id, graph_seq)`. `graph_seq` is monotonic and **gapless per run** ([06 §3.7.2.1]) |
| **Ordering** | **Total order per run**, by `graph_seq`. No cross-run ordering is offered or implied |
| **Gaplessness** | A gap is corruption, detectable by the client |
| **Assignment** | Assigned at graph-record time, so stream order matches record order exactly |
| **Relationship to replay** | Replay-relevant nodes additionally carry `history_seq`, contiguous per workflow instance ([07 §3.8.1]). **Streaming never reads `history_seq`**, and a workflow instance outliving its run produces `history_seq` without `graph_seq` — invisible to the stream |
| **Concurrency** | Parallel stages produce events serialized through one sequencer per run |

**Total ordering per run is worth its cost.** Parallel stages ([06 §3.6]) and parallel tool calls ([09 §3.7]) genuinely execute concurrently, and their events must still be totally ordered — otherwise a client cannot resume deterministically, and two clients replaying the same run could see different orders. The sequencer is a per-run serialization point, not a global one, so it does not become a platform bottleneck.

### 3.4 Producers, consumers, and fan-out

#### 3.4.1 Lifecycle

```mermaid
stateDiagram-v2
    [*] --> Open: run starts
    Open --> Streaming: first event
    Streaming --> Streaming: events
    Streaming --> Paused: backpressure
    Paused --> Streaming: consumer catches up
    Streaming --> Detached: all subscribers gone,<br/>run is durable
    Detached --> Streaming: subscriber reattaches
    Streaming --> Closed: terminal event
    Detached --> Closed: run completes
    Open --> Abandoned: subscriber gone,<br/>run NOT durable
    Streaming --> Abandoned: same
    Closed --> Expired: resume retention elapsed
    Abandoned --> [*]
    Expired --> [*]
```

**`Detached` versus `Abandoned` is the distinction that makes durability honest.** A non-durable run whose client disappears is cancelled — nobody is waiting and nothing survives ([02 §3.4.2]). A durable run continues without a subscriber, and its events accumulate in the resume buffer for whoever reattaches.

#### 3.4.2 Fan-out and per-subscriber filtering

One run's stream may have several subscribers: the caller, an operator debugging session, a recorder. Each receives the **same sequence**, filtered by entitlement.

| Subscriber | Sees |
|---|---|
| Caller | Events their principal is entitled to |
| Operator (debug) | More detail, subject to prompt-logging policy ([ADR-0010]) |
| Recorder | Everything, for the graph — though it reads the graph directly, not the stream |

**Filtering never renumbers.** A filtered subscriber sees gaps in sequence, and that is correct — resume uses "last sequence I saw," and renumbering per subscriber would make sequences ambiguous across subscribers of the same run. **Clients must therefore tolerate sequence gaps from filtering while treating gaps as corruption is only valid for unfiltered subscriptions** — a subtlety the client contract must state explicitly (§3.13).

### 3.5 Backpressure

> **A slow consumer slows its producer. It never causes unbounded memory growth** ([ADR-0000 P6]).

| Mechanism | Behaviour |
|---|---|
| Bounded per-subscriber buffer | Fixed capacity, configured |
| Producer pause | When any subscriber's buffer is full, production pauses |
| Slow-subscriber eviction | A subscriber below a minimum drain rate for a bounded period is **disconnected**, not allowed to stall the run |
| Provider backpressure | Pausing propagates to the provider read ([15 §3.6]) |

**Eviction over indefinite stalling is the important choice.** One pathologically slow client must not hold a run — and its provider connection, and its budget — hostage. An evicted subscriber may resume (§3.6), so eviction costs continuity, not correctness.

| Event class | On sustained pressure |
|---|---|
| `content.delta` | Buffered; producer pauses |
| Lifecycle, error, approval | **Never dropped.** These are correctness-bearing |
| `stage.*`, `retrieval.*` | May be coalesced — several progress updates collapse to the latest |

**Coalescing applies only to progress-shaped events**, never to content or lifecycle. Dropping a `content.delta` would silently corrupt output.

### 3.6 Resumability

> **Physical model & degradation: [ADR-0042].** The resume buffer is a per-run Redis Stream of committed *graph nodes* (the "events" below are the edge-level view; projection stays single via `stream.Project`). Redis is an accelerator: when it is unavailable, catch-up falls back to the graph and live to the in-process hub (same-pod, non-resumable) — capability degrades, correctness does not.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant E as Edge
    participant R as Resume buffer (Redis)
    participant P as Run producer

    C->>E: subscribe(run_id, from_sequence=142)
    E->>R: read from 142
    R-->>E: events 143..190 (retained)
    E-->>C: replay 143..190
    E->>P: attach live
    P-->>E: 191, 192, …
    E-->>C: live tail

    Note over C,E: The seam between replay and live<br/>is invisible — same sequence, same order
```

| Property | Value |
|---|---|
| Resume point | `from_sequence` — the last sequence the client processed |
| Retention | Bounded window after run completion, and a bounded size cap |
| Storage | Redis ([01 §3.8]) — a run may resume on **any** pod ([04 §3.10]) |
| Ordering | Replay then live, with no duplication and no gap |
| Idempotency | Resuming from the same sequence twice yields identical events |

**What is not resumable, stated plainly:**

| Not resumable | Why |
|---|---|
| Events older than the retention window | Bounded by design ([ADR-0000 P6]). A client resuming too late gets a typed error, not silent truncation |
| A run whose resume buffer was flushed | Redis is an accelerator ([01 §3.8]); flushing costs resumability, never correctness |
| The **provider's** stream | If the upstream generation failed, we cannot re-request those exact tokens — that is [14 §3.8.2]'s restart case |
| A non-durable run whose process died | It was `Abandoned`. Durability is opt-in ([ADR-0000 P7]) |

**Resumption is not a durability guarantee.** It is a continuity convenience over a bounded window. Durability is the workflow engine's ([07]), and a client needing the work to survive must start a durable run.

### 3.7 Cancellation

| Property | Behaviour |
|---|---|
| Origin | Client disconnect, explicit cancel, deadline, or budget exhaustion |
| Propagation | **All the way to the provider** ([15 §3.6]) — cancellation must stop the bill, not just the display |
| Effect on durable runs | A client disconnect does **not** cancel a durable run; it detaches ([02 §3.4.2]) |
| Effect on non-durable runs | Cancels; partial work is recorded and discarded |
| In-flight tools | Signalled; a dispatched non-idempotent tool completes or times out ([09 §3.10.3]) |
| Terminal event | `run.cancelled` is always emitted, even if no subscriber remains |

**Cancellation propagating to the provider is a cost control, not a tidiness measure.** A user closing a tab during a long generation should stop paying for it. [15]'s conformance suite tests that cancellation actually reduces provider-reported usage.

### 3.8 Mid-stream errors and partial output

| Situation | Behaviour |
|---|---|
| Recoverable, before first content | Handled internally; the client sees nothing |
| Recoverable, after first content | `stream.restarted` with reason; client discards and restarts ([14 §3.8.2]) |
| Unrecoverable | `error` event with a typed class, then `run.failed` |
| **Partial output already emitted** | **Retained, never retracted for failure** |

**Partial output is retained on failure.** A client that received half an answer keeps it, with a terminal error explaining that it is incomplete. Retracting it would discard work the user may find useful and would make failure feel like data loss rather than interruption.

**The exception is retraction for correctness** (§3.9.3), which is a different thing: emitted content that should not have been emitted, as opposed to content that is merely incomplete.

### 3.9 Streaming-compatible validation and redaction

> **Resolves [06 Q5].** The conflict: [ADR-0000 P5] wants tokens emitted as they arrive; [18 §6] wants sensitive content redacted before disclosure. You cannot redact what you have not seen.

#### 3.9.1 The three classes of transform

The resolution is that **not all transforms have the same streaming compatibility**, and treating them uniformly is what made the conflict look intractable.

| Class | Example | Streaming-compatible? |
|---|---|---|
| **Structural / pattern** | Formats detectable by pattern — identifiers, card-shaped numbers, key-shaped strings, configured regex classes | **Yes** — via §3.9.2 |
| **Bounded-context semantic** | Transforms needing a bounded window — a sentence, a code block | **Yes, with bounded delay** |
| **Whole-output semantic** | Classification requiring the complete response — tone, overall claim safety, model-based judgement | **No.** Requires buffering |

#### 3.9.2 Speculative emission with suspend-on-partial-match

The mechanism that makes pattern-class transforms streaming-compatible with **near-zero added latency** ([ADR-0031]):

```mermaid
flowchart LR
    T["Token arrives"] --> M{"Does the tail match<br/>a pattern <b>prefix</b>?"}
    M -->|"No partial match"| E["<b>Emit immediately</b><br/><i>zero added delay —<br/>the common case</i>"]
    M -->|"Partial match pending"| H["<b>Suspend emission</b><br/><i>hold from the match start</i>"]
    H --> N["Next token"]
    N --> R{"Resolve"}
    R -->|"Match completes"| RD["<b>Redact</b> the held span,<br/>emit the replacement"]
    R -->|"Match fails"| RE["<b>Emit</b> the held span<br/>unchanged"]
    R -->|"Still partial"| H
    H -.->|"exceeds max pattern length"| FL["Flush — no pattern<br/>can still match"]

    style E fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style H fill:#fff4e5,stroke:#e8710a
```

| Property | Value |
|---|---|
| Delay in the common case | **Zero.** Tokens flow with no buffering while no pattern is partially matched |
| Delay when suspended | Bounded by the longest configured pattern |
| Worst case | A response densely triggering partial matches; bounded by pattern length, not response length |
| Correctness | A pattern spanning any number of tokens is caught, because emission is held from the match's start |
| TTFT impact | **None**, unless the response opens with a partial match |

**This is why Post-processing can precede Streaming in [06]'s pipeline** for pattern-class transforms: the transform is not a buffering stage, it is a *gate* on the emission path that is open almost always.

#### 3.9.3 Whole-output transforms force a declared choice

For transforms that genuinely need the complete response, there is no free answer, and the platform makes the tradeoff explicit rather than picking silently:

| Mode | Behaviour | Cost |
|---|---|---|
| **Buffer** | The response is generated fully, transformed, then delivered as one message | **Streaming is lost** for those responses. TTFT becomes total generation time |
| **Emit-then-retract** | Content streams; on detection, `stream.retracted` names the affected sequence range | The client may have already displayed it. **Retraction is advisory, not a security control** |
| **Refuse** | The transform class is not permitted with streaming enabled | Explicit, safe, restrictive |

**Selection is per tenant and per classification, declared in configuration** ([ADR-0000 P19]), because the right answer depends on what the content is and what regime governs it — a judgement the platform cannot make ([ADR-0000 P1]).

**Retraction is explicitly not a security control**, and this must not be soft-pedalled: once bytes reach a client, they may have been rendered, cached, logged, or screenshotted. For content whose disclosure is genuinely unacceptable, **buffer or refuse are the only honest options**, and the documentation says so rather than letting a consumer believe retraction protects them.

#### 3.9.4 Structural validators

Validators that check *shape* rather than content — JSON well-formedness, schema conformance, required fields — run incrementally against the partial output and can fail fast, before the full response exists. A malformed structured response is detectable at the first token that makes the schema unsatisfiable, which saves both latency and tokens.

### 3.10 Transport mapping

One internal model; three transports ([ADR-0008]).

| Transport | Used for | Why |
|---|---|---|
| **gRPC server-streaming** | Service-to-service and SDK clients | Typed, deadline-propagating, multiplexed, native to the platform's contracts |
| **SSE** | Browser edge | **Simpler to operate, proxy, and resume than WebSocket.** Native reconnection with `Last-Event-ID` maps directly onto `from_sequence` |
| **WebSocket** | Only where the client must *send* mid-stream | Bidirectional need only — mid-stream input, interactive approval |

| Transport concern | Mapping |
|---|---|
| Event identity | gRPC: a field. SSE: the `id:` field, consumed by `Last-Event-ID` |
| Resume | gRPC: `from_sequence` in the request. SSE: `Last-Event-ID` header |
| Errors | gRPC: typed error event, then status. SSE: an error event, then close |
| Heartbeat | Both: periodic keepalive so proxies do not idle-close a quiet stream |
| Backpressure | gRPC: flow control. SSE: TCP backpressure plus buffer bounds |

**SSE's reconnection semantics map onto our resume model almost exactly**, which is the practical reason for [ADR-0008] beyond operational simplicity: browsers reconnect automatically with `Last-Event-ID`, and the platform's resume mechanism receives it directly.

### 3.11 Streaming on the durable path

A durable run may outlive many client connections. Reconnect beyond the retained resume window returns a typed error (`FailedPrecondition` / `STREAM_RESUME_WINDOW_EXCEEDED`) and the client reads the graph via `GetRun` — the source never re-streams from the graph ([ADR-0042]).

| Situation | Behaviour |
|---|---|
| Client holds the stream throughout | Identical to a synchronous run |
| Client disconnects | Run **detaches** and continues ([02 §3.4.2]) |
| Client reconnects within the retention window | Resumes from its last sequence, sees everything it missed |
| Client reconnects after the window | Typed error; the client reads the run's **outcome and graph** instead ([04 §3.7.3]) |
| Client never reconnects | Run completes; the outcome is retrievable; the stream expires |
| Run suspends for approval | `approval.requested` is emitted; the stream stays open or detaches; resumption emits `approval.resolved` |

**The graph is the fallback when the stream is gone.** A client that missed the window has not lost the result — it has lost the *progressive* view of it. `GetRun` returns the outcome, and the Execution Graph holds the detail ([ADR-0021]). This is why the stream can afford bounded retention.

### 3.12 Aggregation into a non-streaming response

A caller may request a buffered response. It is **the same stream, aggregated** — never a second code path.

| Aggregated | From |
|---|---|
| Final content | Concatenated `content.delta` + `content.complete` |
| Tool calls and results | `tool.*` events |
| Usage and cost | `usage.updated` |
| Degradation flags | `run.degraded`, `stage.degraded` |
| Outcome | Terminal lifecycle event |

**One path means buffered and streamed responses cannot disagree** — which they inevitably would if buffering were implemented separately, and the divergence would appear only under load or failure.

### 3.13 Client obligations

The stream contract requires things of clients, and stating them is part of the contract.

| Obligation | Why |
|---|---|
| **Tolerate unknown event types** | Enables additive evolution of T2 events (§3.2) |
| **Track the last processed sequence** | Required for resume |
| **Treat gaps as corruption on unfiltered subscriptions; expect them on filtered ones** | §3.4.2 |
| **Handle `stream.restarted` by discarding prior content** | Otherwise a restarted response is displayed twice |
| **Do not rely on retraction for security** | §3.9.3 |
| **Reconnect with backoff** | A reconnect storm after a deployment is self-inflicted denial of service |
| **Treat a terminal event as final** | No events follow it |
| **Handle heartbeats** | Silence is not failure |

**Every SDK ships the resume helper** ([04 §3.11]) precisely because these obligations are correct-but-fiddly, and hand-implementing them means most clients will get resume subtly wrong.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every stream event **MUST** derive from a recorded graph node | Emission follows recording | Contract test: no event without a node |
| I2 | Sequence **MUST** be monotonic and gapless per run, on unfiltered subscriptions | Single sequencer per run | Property test under parallel stages |
| I3 | Events **MUST** be totally ordered per run | Sequencer serialization | Concurrency test |
| I4 | Every event **MUST** be independently interpretable | Payload discipline (§3.2.1) | Contract test: parse from arbitrary sequence |
| I5 | Content **MUST** be emitted as deltas, never cumulatively | Event schema | Schema validation |
| I6 | Correctness-bearing events **MUST NOT** be dropped or coalesced | Backpressure policy per class | Backpressure test |
| I7 | A slow subscriber **MUST NOT** stall a run indefinitely | Eviction after a bounded period | Load test with a pathological consumer |
| I8 | Buffers **MUST** be bounded | Configured capacity | Memory test under sustained pressure |
| I9 | Resume **MUST** produce no duplicates and no gaps at the replay/live seam | Sequence-based handoff | Resume test at the seam under load |
| I10 | Resume **MUST** work from any pod | Buffer in Redis; no affinity | Chaos test: resume against a different pod |
| I11 | Cancellation **MUST** propagate to the provider | Propagation chain ([15 §3.6]) | Conformance: cancellation reduces provider usage |
| I12 | A client disconnect **MUST NOT** cancel a durable run | Detach path | Integration test |
| I13 | Partial output **MUST** be retained on failure | No retraction-for-failure path | Contract test |
| I14 | Pattern-class transforms **MUST NOT** add latency when no partial match is pending | Speculative emission (§3.9.2) | Latency test with and without patterns |
| I15 | A pattern spanning token boundaries **MUST** be caught | Suspend-from-match-start | Property test over split points |
| I16 | Whole-output transforms **MUST** declare buffer, retract, or refuse | Configuration requires a mode | Configuration validation |
| I17 | Retraction **MUST NOT** be presented as a security control | Documentation and API naming | Review |
| I18 | Buffered responses **MUST** be produced by aggregating the stream | One code path | Contract test: buffered equals aggregated stream |
| I19 | A terminal event **MUST** always be emitted, including with no subscribers | Terminal path | Test with all subscribers gone |
| I20 | Event payloads **MUST NOT** contain secrets | Structural — they are not in the graph either | Secret-scanning test on streams |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Client disconnects, non-durable run | Connection close | Run cancelled; provider cancelled | One run | Abandonment rate |
| Client disconnects, durable run | Connection close | **Detaches**; run continues; events buffered | None | Detach rate |
| Client reconnects within window | `from_sequence` | Replay then live, seamless | None | Resume rate |
| Client reconnects after window | Sequence unavailable | **Typed error**; client falls back to `GetRun` | Progressive view only | Late-resume rate |
| Slow consumer | Drain rate below minimum | Producer pauses; then subscriber evicted | That subscriber | Eviction rate |
| Redis unavailable | Connection failure | **Resumability lost**; live streaming unaffected; degradation signalled | Resume capability | `stream.resume_unavailable` |
| Pod loss mid-stream | Readiness failure | Live subscribers drop; resume from Redis on another pod | Momentary interruption | Pod restart; resume spike |
| Provider stream fails mid-generation | Stream error | `stream.restarted` per [14 §3.8.2], or terminal error | One response, visibly | Mid-stream failure rate |
| Sequence gap on an unfiltered subscription | Client-side check | **Client treats as corruption** and re-subscribes from its last good sequence | One subscription | Gap-report rate — **always a bug** |
| Whole-output transform in buffer mode | Configuration | TTFT becomes total generation time for those responses | Perceived latency | TTFT distribution by transform mode |
| Retraction issued | Detection after emission | `stream.retracted` with range; **client may have displayed it** | Confidentiality, not fully controllable | Retraction rate — **a policy-review signal** |
| Reconnect storm after deployment | Connection rate spike | Backoff enforced at the edge; excess rejected with retry-after | Availability | Reconnect-rate alert |
| Heartbeat missed through a proxy | Client timeout | Client reconnects and resumes | Momentary | Idle-close rate per deployment |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a stream projected from the graph, total per-run ordering, bounded resume, speculative emission for pattern transforms

**Gains:** the stream can never disagree with the audit record; resume works from any pod; pattern-class redaction costs nothing in the common case; buffered and streamed responses are provably identical; the transform tradeoff is explicit rather than accidental.

**Costs:** a per-run sequencer serializing concurrent stages; a Redis dependency for resumability; per-subscriber filtering that produces legitimate sequence gaps and therefore a subtler client contract; whole-output transforms that genuinely lose streaming.

**Accepted risks:** clients will implement the resume contract incorrectly if they hand-roll it, which is why every SDK ships the helper — but consumers using raw gRPC or SSE remain exposed. And §3.9.3's retraction mode will be mistaken for a security control by someone, no matter how clearly it is labelled.

### Rejected: emitting events independently of the Execution Graph

**What it offered:** simpler and faster — stages emit directly, no recording dependency, lower latency to first event.

**Why rejected:** the stream and the record could diverge, and the divergence would surface exactly when it matters most — during an incident, when a client swears it saw something the audit log does not contain. Deriving the stream from the record makes disagreement impossible.

**What would change our mind:** nothing. The cost is a small ordering constraint; the benefit is that two sources of truth never exist.

### Rejected: buffering all output to make redaction simple

**What it offered:** every transform class works uniformly, no speculative emission machinery, no partial-match state, no per-class configuration.

**Why rejected:** it sacrifices TTFT — the platform's most visible quality metric ([ADR-0000 §10.2]) — on **every** response, to handle a transform class most tenants will not configure. Paying a certain, universal cost for an occasional need is the wrong trade.

**What would change our mind:** if whole-output transforms turn out to be the norm rather than the exception, buffering becomes the sensible default and streaming the opt-in. Measurable in P2.

### Rejected: per-subscriber sequence renumbering

**What it offered:** every subscriber sees a gapless sequence, so "gap means corruption" would be universally true and the client contract simpler.

**Why rejected:** a sequence would then mean different things to different subscribers of the same run, making resume ambiguous when a client's entitlement changes mid-stream and making cross-subscriber debugging much harder. One sequence per run, with filtering producing visible gaps, is less convenient and unambiguous.

**What would change our mind:** if filtered subscriptions prove rare, renumbering for the common case would be tempting — but the ambiguity cost is permanent while the convenience is small.

### Rejected: WebSocket as the default browser transport

**What it offered:** bidirectional by default, one transport for every browser case, no separate handling for interactive approval.

**Why rejected:** WebSocket is materially harder to operate — proxy handling, load-balancer configuration, connection draining during deployment, and manual reconnection with no standard resume semantics. SSE's `Last-Event-ID` maps directly onto our resume model, and the overwhelming majority of streams are unidirectional ([ADR-0008]).

**What would change our mind:** if mid-stream client input becomes common rather than exceptional, WebSocket as the default would be reasonable. Today it serves the exception.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New event type** | Add to the taxonomy with a stability tier | Additive; clients tolerate unknown types |
| **New transport** | Map the internal model onto it | Must support resume-by-sequence, or declare no resumability |
| **New pattern class for redaction** | Tenant configuration | Must be expressible as a bounded pattern (§3.9.2) |
| **New transform class** | Extend §3.9.1 | **ADR required.** Must declare its streaming compatibility |
| **New backpressure policy per event class** | Extend §3.5 | Correctness-bearing events remain undroppable |

**Deliberately not extensible:** graph-derived emission, total per-run ordering, bounded buffers, the undroppable event classes, and retraction's non-security status.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What is the right resume retention window? Too short frustrates reconnection; too long costs Redis memory per run | Directly affects reconnection success and infrastructure cost | Platform | Measured in P2 |
| Q2 | Should filtered subscriptions be supported at P1, given §3.4.2's client-contract complexity? | Deferring simplifies the contract; it also means operator debug streams see everything or nothing | Platform | Before P1 |
| Q3 | How is the pattern set for §3.9.2 configured and validated, given a pathological pattern could suspend emission indefinitely? | A bad pattern is a latency denial-of-service on that tenant's streams | Platform + [18] | Before P2 |
| Q4 | Should `reasoning.delta` be streamed to callers by default? It is valuable and may expose more of the model's process than a tenant wants | Wrong default either withholds useful signal or over-discloses | Platform + [18] | Before P2 |
| Q5 | Do we need per-event-type subscription filtering, so a client can request only content and lifecycle events? | Without it, bandwidth is wasted on clients that ignore stage events | Platform | After P2 |

**Q3 has a security consequence.** A pattern with pathological matching behaviour could hold emission open, and since patterns are tenant configuration, that is a self-inflicted but supported foot-gun. Bounding it belongs with [18].

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P5 (§3.1), P6 (§3.5), P7 (§3.6), P9, §6 stability tiers (§3.2), §10.2 budgets
- [ADR-0008] edge transport · [ADR-0010] prompt logging · [ADR-0021] execution graph · [ADR-0031] streaming-compatible validation
- [02 §3.4.2] Turn states · [04 §3.10] statelessness · [06] pipeline stages 12–15, **Q5 resolved in §3.9** · [09 §3.12] streaming tools · [14 §3.8.2] restart-with-signal · [15 §3.6] provider stream normalization
- Forward: [17] event bus (the distinct concern) · [18 §6] redaction policy · [20] gRPC streaming RPCs · [23] stream telemetry
- External: SSE specification and `Last-Event-ID` semantics · gRPC flow control · streaming-safe pattern matching

---

## Definition of done

**A client implementer can build a correct, resumable consumer from §3.2, §3.3, §3.6, and §3.13 alone**, including behaviour on every failure in §5.

Secondary bars:
1. **[06 Q5] is resolved**: §3.9 shows pattern-class redaction is streaming-compatible with zero added latency in the common case, and states honestly that whole-output transforms are not — forcing a declared, configured choice.
2. §3.9.3 makes retraction's non-security status unmistakable.
3. §3.12 guarantees buffered and streamed responses cannot disagree, because they are one path.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.2 | 2026-07-24 | **[ADR-0042] cross-referenced.** §3.6/§3.11 note the resume physical model (per-run Redis Stream of committed nodes; projection stays single) and the Redis degradation model (graph/hub fallback, correctness preserved); beyond-window resume is a typed `STREAM_RESUME_WINDOW_EXCEEDED` error, not a graph re-stream | Accepted 2026-07-24 |
| 1.1 | 2026-07-23 | **F1/F2 fixed** — emission is middleware-driven ([06 §3.4.0]); identity is `(run_id, graph_seq)` with `history_seq` explicitly out of scope for streaming | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the graph-projected stream, total per-run ordering, bounded resume from any pod, eviction-based backpressure, and **speculative emission with suspend-on-partial-match** ([ADR-0031]), resolving [06 Q5] | Pending |
