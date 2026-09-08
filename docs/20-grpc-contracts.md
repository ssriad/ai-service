# 20 — gRPC Contracts

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [04](04-service-boundaries.md), [16](16-streaming.md), [18](18-security.md), [A7](appendices/A7-error-taxonomy.md)
> **Depended on by:** [21], [22], [24]; every consuming application
> **ADRs:** [ADR-0008] edge transport · [ADR-0013] authorization boundary · [ADR-0017] API surface classification · [ADR-0037] structured errors · [ADR-0039] typed job handles over `google.longrunning`
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The API surface a consuming application programs against, and the contract the SDKs are generated from ([04 §3.11]).

**In scope:** the service catalogue · RPC conventions · streaming design · the error model · deadlines and cancellation · retry safety · the metadata contract · interceptors · long-running operations · the HTTP edge · versioning.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Proto file layout, style, breaking-change rules | [21] |
| Error class semantics | [A7] |
| Stream event taxonomy and resume mechanics | [16] |
| Which services exist and why | [04 §3.7] |
| SDK ergonomics | [04 §3.11] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Public surface is deliberately small ([04 §3.7.2]) | Seven services. Adding one requires an ADR |
| Internal components are never exposed ([04 §3.7.2]) | No RPC returns a plan IR, a graph node type, or a routing decision as a *contract* |
| Runtime does not own users ([ADR-0013]) | No user, role, or permission RPCs. Identity arrives as signed claims |
| No tenant configuration ([ADR-0000 P19]) | **No configuration RPCs.** Configuration flows inward |
| Structured errors ([ADR-0037]) | The status message is empty; detail is structured |
| Streaming-first ([ADR-0000 P5]) | Server-streaming is the primary shape; unary is derived |
| gRPC internal, SSE at the edge ([ADR-0008]) | §11 |

---

## 3. The service catalogue

Seven services were the original catalogue; §3.2 and §3.3 each resolve a gap the seven left open by adding one more, for nine total in `airuntime.v1`, all **T1 — stable** ([ADR-0017]).

| Service | RPCs | Notes |
|---|---|---|
| **ConversationService** | `CreateConversation` · `GetConversation` · `ListTurns` · `DeleteConversation` | Deletion satisfies erasure ([11 §3.9]) |
| **RunService** | `StartRun` · `StreamRun` ⇊ · `GetRun` · `CancelRun` · `ResolveApproval` | The primary execution surface |
| **KnowledgeService** | `RegisterSource` · `IngestDocuments` · `GetIngestionJob` · `DeleteDocuments` · `ReindexSource` · `Search` | `Search` needs **no model** ([12 §3.14]) |
| **MemoryService** | `QueryMemory` · `DeleteMemoryScope` · `ExportMemory` | **No write RPC** ([11 §3.1.2]) |
| **CapabilityService** | `ListCapabilities` · `DescribeCapability` | Read-only, tenant- and principal-scoped |
| **TenantService** | `GetTenantStatus` · `SuspendTenant` · `ExportTenantData` · `DeleteTenant` | **No `CreateTenant`** ([04 §3.7.3]) |
| **DiagnosticsService** | `GetExecutionGraph` · `GetCostBreakdown` · `GetLatencyBreakdown` · `ReplayRun` · `WatchRun` ⇊ | §3.1 |
| **EventService** | `Subscribe` ⇊ | §3.2 |
| **AuditService** | `ListAuditRecords` | §3.3 |

⇊ = server-streaming.

**Implementation status (2026-09-08):** `CancelRun`/`ResolveApproval` are real, calling [07]'s workflow executor (`internal/app/workflowexec.Service.CancelRun`/`ResolveApprovalForRun`) via `runs.workflow_instance_id` ([07 §3.13]). `ResolveApproval` is complete for its documented shape. `CancelRun` implements ONLY the case [07 §3.14] itself calls immediate — a currently-`Waiting` node. A run whose instance has a `Scheduled`/`Running` node returns `Unimplemented`: cooperative signal-and-grace-period cancellation of in-flight work, and compensation, are real, separate mechanisms not yet built ([07 §3.11] compensation is named later-phase in that document's own scoping). `StartInstance`/generic `SignalInstance`/`QueryInstance`/`GetHistory`/`ScheduleWorkflow` from [07 §3.16]'s own "generic API" are NOT exposed as a public surface — that section describes the engine's own conceptual API; the platform's actual public surface routes durable-workflow operations through `RunService` only, a decision recorded here rather than in [07] itself.

### 3.1 `DiagnosticsService` — resolving [ARCHITECTURE-REVIEW F7] and [23 Q3]

[23 §3.13] specifies eight production diagnostic capabilities; [23 Q3] left their surface undecided; [04 §3.8] states the internal gRPC surface is empty. An operator console would have needed a service, contradicting that.

**Resolution: diagnostics are public, in `airuntime.v1`, as their own T1 service.**

| Reason | Detail |
|---|---|
| Consumers legitimately need it | Their own support flows need run inspection; without it they will ask us to run queries |
| An operator console consumes the same API | No second surface to build or govern |
| [04 §3.8] stays true | The internal surface remains empty, and its first entry still signals an extraction |
| Cost, stated | It becomes a permanent compatibility surface ([ADR-0017]). Accepted — better than an ungoverned second surface |

**`ReplayRun` is safe to expose** because replay never re-executes side effects ([06 §3.14]) — it reads recorded outputs. That property is what makes it an operational capability rather than a staging-only tool.

### 3.2 `EventService` — resolving [17 Q2]

[17 Q2] asked whether consumers subscribe **directly to the bus** or through a platform surface. Direct subscription would make the subject grammar and every event schema a permanently-versioned public contract — a far larger commitment than the seven services above.

**Resolution: the bus stays internal. Consumers subscribe through `EventService.Subscribe`** (server-streaming), an eighth service in `airuntime.v1`.

| Property | Value |
|---|---|
| Filtering | By event type and resource, **never by raw subject** |
| Scoping | Tenant and principal, enforced server-side ([17 §3.5]) |
| Delivery | At-least-once, with a resumable cursor |
| What is hidden | Subject grammar, stream names, consumer groups, broker identity |
| What is public | The event **envelope** and the typed payloads for T1 event types ([17 §3.3]) |

**This keeps [ADR-0000 P2] intact for the broker** — a consumer subscribing directly would make JetStream's semantics a public contract, and replacing the broker would break every consumer.

> **This is a decision I have made in order to specify the surface, not one you have ratified.** If direct bus access is preferred for efficiency, say so and §3.2 becomes a different design — but the subject grammar then becomes permanent.

### 3.3 `AuditService` — resolving the audit-from-middleware increment's read gap

[18 §3.13.2] names audit-from-middleware as a disciplinary control to close before P1; [23 §3.8] specifies the audit taxonomy AND its own access requirement: "access is separately authorized... access to audit is itself audited." That second half is unimplementable without a read path — there is no access to audit the access of when nothing can read the audit trail back.

**Resolution: a minimal, tenant-scoped read surface, `AuditService.ListAuditRecords`, a ninth service in `airuntime.v1`.**

| Property | Value |
|---|---|
| Scope | `audit.read` — its own scope, distinct from any resource-read scope ([23 §3.8] "separately authorized") |
| Filtering | By event type only; no free-text or cross-tenant query |
| Pagination | `page_size` + opaque `page_token`, per §4's convention |
| Self-audit | Every call records its own `AUDIT_EVENT_TYPE_AUDIT_ACCESS` fact ([23 §3.8] I10, [ADR-0043]) |

**Not in this increment's scope, named rather than silently absent:** filtering by actor, resource, or time range; export; and any UI/operator console consuming this RPC. `ListAuditRecords` is the read primitive those would be built on, not those features themselves.

---

## 4. RPC conventions

| Convention | Rule |
|---|---|
| Naming | `VerbNoun`, verb from a small set: `Get`, `List`, `Create`, `Delete`, `Update`, `Start`, `Cancel`, `Export`, `Search`, `Watch`, `Stream`, `Resolve` |
| Request / response | **Always a dedicated message**, `XRequest` / `XResponse`, even when empty. Never a bare scalar or a shared message |
| Field masks | `google.protobuf.FieldMask` on `Get` and `List` where responses are large |
| Pagination | `page_size` + `page_token`; opaque, server-generated tokens. **Never offset-based** — offsets are wrong under concurrent writes |
| Sorting | `order_by` from a declared enum, never a free-text expression |
| Idempotency | `idempotency_key` on every mutating RPC (§4.1) |
| Partial success | Batch RPCs return **per-item results**, never a single boolean ([13 §3.3] precedent) |
| Empty results | An empty list, never an error |
| Nullability | Explicit field presence (`optional`), never sentinel values ([21 §4]) |

### 4.1 Idempotency

| RPC class | Key | Behaviour |
|---|---|---|
| `Get`, `List`, `Search`, `Describe`, `Watch`, `Stream` | Not applicable | Naturally safe |
| `Create*`, `Start*`, `Ingest*`, `Register*` | **Required** | A repeated key within the window returns the original result, not a new resource |
| `Delete*`, `Cancel*`, `Suspend*` | Optional | Naturally idempotent by target state |
| `ResolveApproval` | **Required** | Also bound to the argument digest ([09 §3.9.1]) |

Keys are caller-supplied, tenant-scoped, and retained for a bounded window. **A missing key on a required RPC is `Invalid`, not a silent best-effort** — because a caller who did not supply one cannot safely retry, and the failure of that assumption is a duplicate run.

---

## 5. Streaming

| Aspect | Design |
|---|---|
| Shape | **Server-streaming.** No client-streaming or bidirectional RPCs in `airuntime.v1` |
| Events | The taxonomy from [16 §3.2], one proto `oneof` per category |
| Resume | `from_sequence` in the request; replay-then-live with no gap or duplicate ([16 §3.6]) |
| Ordering | Total per run, by `graph_seq` ([16 §3.3]) |
| Unknown types | Clients **must** tolerate them ([16 §3.13]) — this is what makes T2 event evolution possible |
| Termination | Always a terminal event, then clean close |
| Backpressure | gRPC flow control, plus server-side bounds ([16 §3.5]) |
| Keepalive | Periodic, so proxies do not idle-close a quiet stream |

**No bidirectional streaming, deliberately.** Mid-stream client input — interactive approval — is served by a separate unary `ResolveApproval` correlated by run and step. Bidirectional streams are materially harder to proxy, resume, and reason about, and the only use case has a simpler shape.

---

## 6. The error model

Semantics from [A7]. This is the wire mapping.

| Element | Rule |
|---|---|
| Status code | From [A7 §3.2]'s table |
| **Status message** | **Empty.** There is no free-text to put there ([ADR-0037]) |
| Detail | One `ErrorDetail` message: `class`, `code`, `attributes` (public and tenant levels only), `retry_after`, `run_id`, `trace_id` |
| Retryability | Explicit `retryable` boolean — clients never infer it from the code |
| Denials | Category only, never the deciding policy ([A7 §3.2.2]) |
| Multiple failures | `field_violations` for validation; per-item results for batches |

**Every error a client can receive is enumerated in [A7], with prescribed handling.** That is [20]'s definition of done and [A7]'s jointly.

---

## 7. Deadlines and cancellation

| Rule | Rationale |
|---|---|
| **Every RPC requires a deadline.** A request without one is rejected | An unbounded request is an unbounded resource commitment |
| Deadlines are **capped** by a per-RPC maximum | A client cannot request a two-hour synchronous turn |
| The deadline is propagated into `ExecutionContext` and narrowed at every hop ([ADR-0000 P18]) | Never extended |
| Client cancellation **propagates to the provider** ([16 §3.7]) | Cancellation must stop the bill |
| A durable run **detaches** rather than cancelling on disconnect ([02 §3.4.2]) | Durability is opt-in and must survive the caller |

**Rejecting deadline-less requests is unusual and deliberate.** The gRPC default is to allow them; permitting one means a client bug becomes a server resource leak, and under [ADR-0000 P6] every operation is bounded.

---

## 8. Retry safety

| RPC class | Client retry | Notes |
|---|---|---|
| Read RPCs | **Safe** | Idempotent |
| Mutating with an idempotency key | **Safe** | Within the key window |
| Mutating without a key | **Unsafe** — and the key is required (§4.1) | — |
| `StreamRun` | **Safe**, with `from_sequence` | Resume, not restart |
| Any RPC returning `UnknownEffect` | **Never** ([A7 §3.2.1]) | May have taken effect |

**Service config ships retry policy** so SDKs and generic clients get correct defaults: retry on `UNAVAILABLE` and `RESOURCE_EXHAUSTED` with backoff, never on `INVALID_ARGUMENT`, `PERMISSION_DENIED`, or `UNKNOWN`.

**Hedging is not enabled on any public RPC.** It would duplicate work and, on mutating RPCs, duplicate effects.

---

## 9. The metadata contract

| Key | Required | Contents |
|---|---|---|
| `authorization` | **Yes** | Caller service identity — mTLS-bound token or service JWT ([18 §3.3]) |
| `x-airuntime-claims` | **Yes** | The signed claim set: subject, **tenant**, granted scopes ([ADR-0013]) |
| `traceparent` / `tracestate` | Recommended | W3C trace context; generated if absent |
| `x-idempotency-key` | Per §4.1 | Caller-supplied |
| `x-airuntime-api-version` | Optional | Explicit version pin |

### 9.1 Tenant is never a separate header

**Tenant comes only from the signed claim set.** A separate `x-tenant-id` header would be unsigned and could disagree with the claims — and the resolution of that disagreement is either a vulnerability or a confusing rejection.

Putting tenant inside the signature means **asserting a tenant requires the signing key**, which is what makes [01 §3.9]'s grant-ceiling check meaningful.

---

## 10. Interceptor stack

Outermost first. **Order is load-bearing, not incidental.**

```
1  Recovery        panic → Internal error; outermost so it catches other interceptors
2  Tracing         span started before auth, so auth failures are traceable
3  Metrics         counts every request, including rejected ones
4  Logging         correlation bound as early as possible
5  Authentication  caller service identity
6  Claims          signature, issuer, audience, expiry
7  Tenant + ExecutionContext   construction (§9.1); grant-ceiling check
8  Rate limiting   requires tenant, so it must follow 7
9  Validation      request-shape and field validation
   → handler
```

> **Amends [01 §3.4.1]**, which listed tracing *after* tenant resolution. **Tracing must precede authentication**, or authentication failures produce no span — and auth failures are exactly what an operator needs to trace. [01] is corrected.

| Position | Why it is there |
|---|---|
| Recovery outermost | A panic in an interceptor must not escape as a raw error |
| Tracing before auth | Otherwise the failures most needing investigation are invisible |
| Metrics before auth | Rejected requests are load and must be counted |
| Rate limiting after tenant | It is per-tenant; it cannot run before the tenant is known |
| Validation last | No point validating a request that will be rejected |

**Implementation status (2026-08-22):** Position 6 (Claims: signature, issuer, audience, expiry) is real — [ADR-0045] verifies the `x-airuntime-claims` JWT ([§9]) against a deployment-configured key, collapsed with position 5 into one interceptor since both are one cryptographic operation over one token. Position 5's OTHER half — caller service identity via the separate `authorization` header ([§9], mTLS or service JWT for the consuming application itself) — is not yet built; it is a distinct mechanism ADR-0045 does not address. Position 7's grant-ceiling check remains unbuilt pending `ConfigurationProvider` ([18 §3.4.3], [ADR-0045] D3). Rate limiting (8) is not yet built either.

---

## 11. Long-running operations

**Typed job handles, not `google.longrunning.Operation`** ([ADR-0039]).

| Aspect | Design |
|---|---|
| Return | A typed handle: `IngestionJob`, `ExportJob` |
| Progress | `Get<X>Job` for a snapshot; `EventService.Subscribe` for push ([17]) |
| Completion | A terminal event, and a terminal job state |
| Cancellation | A typed `Cancel<X>Job` |

**Why not the standard `Operation`:** its polling model duplicates two mechanisms the platform already has — streaming ([16]) and events ([17]) — and its `Any`-typed result forces a type registry, which conflicts with [21 §4]'s prohibition on `Any`. A typed handle is more code and considerably clearer.

**This is a deliberate deviation from the Google API Design Guide**, which the rest of this document follows closely. Stated as such so it is a decision rather than an oversight.

---

## 12. The HTTP edge

| Concern | Approach |
|---|---|
| JSON transcoding | `grpc-gateway` annotations for unary RPCs. Generated, not hand-written |
| **Streaming to browsers** | **SSE**, purpose-built, not transcoded ([ADR-0008]) — `Last-Event-ID` maps directly onto `from_sequence` ([16 §3.10]) |
| Auth | Same metadata as headers |
| Errors | The same `ErrorDetail`, JSON-encoded, with the HTTP status mapped from the gRPC code |
| WebSocket | Only if a bidirectional case appears. None exists today (§5) |

**The HTTP edge is a transcoding layer, not a second API.** Every operation exists in gRPC first; nothing is HTTP-only.

---

## 13. Versioning and deprecation

| Rule | Detail |
|---|---|
| Version in the proto package: `airuntime.v1` | [ADR-0017] |
| `v1` and `v2` are served **concurrently** from one deployment | [ADR-0000 §8.1] |
| Within a version: **additive only** | [21 §5]'s table is normative |
| Deprecation | 12-month window minimum, with a metric identifying remaining callers ([ADR-0000 §6.1 rule 4]) |
| A deprecated RPC emits a response header naming its replacement | Discoverable without reading release notes |
| Removal requires telemetry showing no usage | We do not guess |

---

## 14. Contracts & invariants

| # | Invariant | Enforced by |
|---|---|---|
| I1 | The public surface is exactly the services in §3; additions require an ADR | Proto review; service-count check |
| I2 | No public RPC exposes an internal type, transitively | Proto import analysis ([21 §6]), blocking |
| I3 | No RPC exists for users, roles, permissions, or configuration | Proto review; banned-name scan |
| I4 | Every RPC requires a deadline | Interceptor rejection |
| I5 | Status messages are empty; detail is structured | Serialization path; contract test |
| I6 | Tenant is read **only** from signed claims | No tenant header is parsed anywhere |
| I7 | Mutating RPCs in §4.1's required class reject a missing idempotency key | Validation interceptor |
| I8 | Interceptor order matches §10 | Composition-root test asserting the chain |
| I9 | Streaming RPCs support `from_sequence` resume | Contract test per streaming RPC |
| I10 | Clients tolerate unknown event types | SDK conformance ([24 §3]) |
| I11 | No bidirectional streaming in `airuntime.v1` | Proto lint |
| I12 | Every error a client can receive is enumerated in [A7] | Error-catalogue completeness test |

---

## 15. Failure modes

| Failure | Behaviour |
|---|---|
| Missing or invalid claims | `UNAUTHENTICATED`; traced (§10), audited |
| Claims exceed the grant ceiling | `PERMISSION_DENIED`; **security event** ([18 §5]) |
| Missing deadline | `INVALID_ARGUMENT` before any work |
| Deadline exceeds the cap | `INVALID_ARGUMENT` naming the cap |
| Missing required idempotency key | `INVALID_ARGUMENT` |
| Duplicate idempotency key | **Original result returned**, not an error |
| Stream resume past retention | `FAILED_PRECONDITION`; client falls back to `GetRun` ([16 §3.11]) |
| Client disconnects mid-stream | Durable run detaches; non-durable cancels ([16 §3.4.1]) |
| Rate limit exceeded | `RESOURCE_EXHAUSTED` with `retry_after` |
| Unknown RPC on an old server | `UNIMPLEMENTED`; client checks the version header |

---

## 16. Tradeoffs & rejected alternatives

### Chosen: eight small services, server-streaming only, typed job handles, structured errors

**Gains:** a surface a consumer can read in one sitting; one streaming shape to implement and resume; errors that cannot leak; the broker stays replaceable.

**Costs:** typed job handles are more proto than `Operation`; `EventService` is an extra hop versus direct bus access; no bidirectional streaming means approval is a separate call.

**Accepted risk:** the surface may prove *too* small, and each addition is permanent ([ADR-0017]). §3's ADR requirement is the check.

### Rejected: exposing the event bus directly ([17 Q2])

**What it offered:** lower latency, no extra service, and consumers using standard NATS clients.

**Why rejected:** the subject grammar and every event schema become permanent public contracts, and the broker becomes irreplaceable — [ADR-0000 P2] lost for one dependency. §3.2's service hides all of it at the cost of one hop.

**What would change our mind:** a consumer with genuine throughput requirements that the service cannot meet. Measure before assuming.

### Rejected: `google.longrunning.Operation`

**What it offered:** the standard pattern, familiar tooling, and generated clients that already understand it.

**Why rejected:** §11. It duplicates streaming and events, and its `Any` result conflicts with [21 §4].

### Rejected: allowing deadline-less requests

**What it offered:** the gRPC default, and one less way for a client call to fail.

**Why rejected:** an unbounded request is an unbounded resource commitment, and [ADR-0000 P6] admits no unbounded anything. A client bug would become a server leak.

---

## 17. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| Q1 | Does `EventService` (§3.2) meet real throughput needs, or will a consumer need direct bus access? | If it does not, [17 Q2] reopens and the subject grammar becomes public | Measure in P2 |
| Q2 | Should `DiagnosticsService` be a separate proto package so it can version independently? | It will churn faster than the core services | Before P1 — cheap now |
| Q3 | What are the per-RPC deadline caps? | Too low breaks legitimate long turns; too high defeats §7 | Measure in P1 |
| Q4 | Should `CapabilityService` return full descriptors or a projection? (inherited [04 Q1]) | Full descriptors make [A6]'s schema a public contract before it is validated | **After the spike** — do not expose an unvalidated schema |

**Q4 should be answered conservatively until the spike completes:** return a reduced projection, because publishing [A6]'s schema as a T1 contract before §7's validation would freeze the platform's least-proven artifact.

---

## 18. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.2), P5 (§5), P6 (§7), P18 (§7), §6 tiers, §8 compatibility
- [ADR-0008] SSE · [ADR-0013] claims · [ADR-0017] surface classification · [ADR-0037] errors · [ADR-0039] typed job handles
- [04 §3.7](04-service-boundaries.md) the surface · [16](16-streaming.md) events and resume · [17 §3.3](17-event-bus.md) envelope · [18 §3.3](18-security.md) identity · [A7](appendices/A7-error-taxonomy.md) errors · [21](21-protobuf-standards.md) proto rules
- External: Google API Design Guide (followed, with §11 as a stated deviation) · gRPC service config · W3C Trace Context

---

## Definition of done

**A client team can implement against §3–§9 without reading any other document, and every error they can receive is enumerated with prescribed handling.**

Secondary bars:
1. §10's interceptor order is asserted by a test, not assumed.
2. §9.1 makes tenant spoofing structurally impossible — there is no unsigned path to assert one.
3. §3.1 and §3.2 close [23 Q3] and [17 Q2] without adding a second ungoverned surface.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Eight public services including `DiagnosticsService` (resolving [23 Q3]/[F7]) and `EventService` (resolving [17 Q2]); server-streaming only; typed job handles ([ADR-0039]); mandatory deadlines; tenant only from signed claims; interceptor order corrected against [01 §3.4.1] | Pending |
