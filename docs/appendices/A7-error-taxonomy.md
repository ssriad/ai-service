# A7 — Platform Error Taxonomy

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [ADR-0000](../26-adrs/ADR-0000-platform-philosophy.md), [03](../03-hexagonal-architecture.md), [09](../09-tool-system.md), [14](../14-ai-gateway.md), [15](../15-provider-adapters.md), [18](../18-security.md)
> **Depended on by:** [07], [09], [14], [15], [16], [17], [18], [20], [23], [25] — normative in all
> **ADRs:** [ADR-0037] structured errors with no free-text message
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Every component produces errors; ten documents reference a platform error taxonomy as normative; **none defines it** ([ARCHITECTURE-REVIEW G2]). Writing it after components have invented their own error types is a rewrite, and under generated implementation it is a rewrite at volume.

This document also does something [18 §3.13.2] identified and deferred: it **converts "errors must not carry content" from a disciplinary control into a structural one** ([ADR-0037]).

**In scope:** the class set · error codes and typed attributes · the no-free-text rule · the three audience projections · retryability and fallback decision tables · wrapping and cause chains · adapter translation · plugin errors · gRPC mapping · observability obligations.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Go idiom for construction and inspection | [25 §4] |
| gRPC status details encoding | [20 §4] |
| Per-provider error mapping | [15 §3.5] |
| Retry *policy* — attempts, backoff | [09 §3.3], [14 §3.8] |

---

## 2. The three problems this must solve

| Problem | Consequence if unsolved |
|---|---|
| **One error, three audiences** | Errors written for operators leak internals to callers; errors written for callers are useless in a log |
| **Content leakage** | The most common accidental disclosure path ([18 §3.13.2], [23 I12]) — a message interpolating the failing request |
| **Inconsistent retryability** | Every component decides independently; retry storms, or non-idempotent operations retried after dispatch |

---

## 3. Design

### 3.1 An error is structured data, not a string

> **There is no free-text message field** ([ADR-0037]).

```
Error
  ├─ class       enum   — coarse; determines retryability, fallback, gRPC mapping
  ├─ code        enum   — specific, enumerated reason
  ├─ attributes  typed map — structured detail, each entry declaring its disclosure level
  ├─ cause       Error?  — a wrapped platform error, never a foreign one
  ├─ retryable   derived (§3.5)
  └─ origin      component + version
```

**Human-readable text is *rendered* from `code` and `attributes` at the boundary, per audience (§3.4).** It is never stored on the error and never authored at the raise site.

#### 3.1.1 Why this is the structural fix

[18 §3.13.2] listed "errors not carrying content" as disciplinary, depending on *"authors not embedding request data in messages"*, with the path to structural being *"a structured error type whose message field is a fixed enum, with detail confined to typed, redactable attributes."* This is that.

| With a free-text message | With this design |
|---|---|
| `fmt.Errorf("failed to process %v", request)` compiles and leaks | **There is nowhere to put it.** The type has no string field to interpolate into |
| Redaction depends on reviewing every raise site | Attributes declare their disclosure level at the type level |
| Secrets can be formatted into a message | Secrets are non-serializable ([18 §3.5.1]) *and* have no field to occupy |
| Leakage is caught by scanning, after the fact | Leakage is caught at compile time |

**The cost is real and worth naming:** authors cannot dash off a descriptive message. Every new failure mode needs a code added to an enum, which is friction at exactly the moment someone is debugging. That friction is the mechanism — it forces failure modes to be enumerated rather than narrated, which also makes them countable in telemetry.

#### 3.1.2 Attribute disclosure levels

Every attribute declares who may see it. This is what lets one error serve three audiences without three constructions.

| Level | Visible to | Examples |
|---|---|---|
| `public` | Caller, model, operator | Field name, capability kind, limit value, retry-after |
| `tenant` | Caller and operator, not the model | Resource IDs, quota state, deployment identity |
| `internal` | Operator only | Component internals, upstream status, node IDs |
| `restricted` | **Nobody by default** — Zone 3 only ([23 §3.14]) | Argument values, content excerpts |

**A `restricted` attribute is dropped unless Zone 3 capture is enabled for that tenant.** It is not redacted at render time; it is **absent from anything exported**, which is [23 I9]'s "redaction at capture, never at query" applied to errors.

### 3.2 The class set

Fourteen classes. Closed; additions require an ADR.

| Class | Meaning | Retryable | Fallback-eligible | gRPC |
|---|---|---|---|---|
| `Invalid` | Malformed or semantically invalid input | **No** | No | `INVALID_ARGUMENT` |
| `NotFound` | The referenced thing does not exist | No | No | `NOT_FOUND` |
| `Conflict` | State conflict; concurrent modification | **Yes**, with fresh state | No | `ABORTED` |
| `FailedPrecondition` | System state forbids this now — terminal run, quarantined plugin | No | Sometimes | `FAILED_PRECONDITION` |
| `Unauthenticated` | Identity absent, invalid, or expired | Once, after credential refresh | No | `UNAUTHENTICATED` |
| `Denied` | Authorization, policy, safety, or compliance refusal | **No** | **No** (§3.6.2) | `PERMISSION_DENIED` |
| `ResourceExhausted` | Budget, quota, or rate limit reached | **Yes**, after the stated delay | Yes, to another deployment | `RESOURCE_EXHAUSTED` |
| `DeadlineExceeded` | Ran out of time | Only if work definitely did not start | Yes | `DEADLINE_EXCEEDED` |
| `Cancelled` | Caller or operator cancelled | No | No | `CANCELLED` |
| `Unavailable` | A dependency is down or unreachable | **Yes**, with backoff | Yes | `UNAVAILABLE` |
| `Overloaded` | A dependency is shedding load | **Yes**, with backoff and jitter | Yes | `UNAVAILABLE` |
| `Unimplemented` | No implementation satisfies the requirement | No | Yes, to a different capability | `UNIMPLEMENTED` |
| **`UnknownEffect`** | **An operation may or may not have taken effect** | **Never** | **Never** | `UNKNOWN` |
| `Internal` | A platform defect | No | No | `INTERNAL` |
| `DataLoss` | Corruption detected — history gap, index divergence | No | No | `DATA_LOSS` |

#### 3.2.1 `UnknownEffect` is the class most taxonomies lack

[09 §3.10.3] names the case: **a non-idempotent operation that timed out after dispatch.** The work may have completed; the result was never received.

Standard taxonomies fold this into a timeout, which is actively dangerous — timeouts are retryable, and retrying an operation that already took effect is the classic distributed-systems duplicate. Giving it its own class makes the correct handling **enforceable rather than remembered**:

| Rule | Enforced by |
|---|---|
| **Never retried** | The retry decision table (§3.5) has no path from `UnknownEffect` |
| **Never fallen back** | A different implementation would repeat the effect |
| **Escalates to the plan level** | [08 §3.11] handles it as a replanning trigger |
| **Triggers compensation** where declared | [07 §3.11] |
| **Always audited and paged** | [09 §5], [23 §3.15] |

**This is the class where getting it wrong causes duplicate payments and duplicate writes**, and where a taxonomy that quietly maps it to "timeout" produces exactly that.

#### 3.2.2 `Denied` collapses five distinct refusals — deliberately

[18 §3.6]'s policy gate has five stages: authorization, tenant limits, budget, safety, compliance. Internally each has its own `code`. **Externally they are all `Denied`.**

| Audience | Sees |
|---|---|
| Audit ([23 §3.8]) | The specific code and stage — **full detail, always** |
| Operator | The specific code |
| Caller | `Denied` plus a coarse category |
| **Model** | **`Denied` and nothing more** ([18 §3.8]) |

**Collapsing is the security property.** A model told *which* policy refused it can be steered toward the one that will not — which is precisely the probing behaviour [18 §3.7]'s injection defence exists to prevent. The distinction is preserved where it is safe and useful, and erased where it is not.

### 3.3 Codes and attributes

`class` is coarse and drives mechanism. `code` is specific and drives diagnosis.

```
Invalid
  ├─ INVALID_SCHEMA            attrs: field(public), expected_type(public)
  ├─ INVALID_VALUE             attrs: field(public), constraint(public)
  ├─ INVALID_REFERENCE         attrs: field(public), ref_kind(public)
  └─ INVALID_COMPOSITION       attrs: constraint(public), conflicting(tenant)

ResourceExhausted
  ├─ BUDGET_TOKENS             attrs: dimension(public), remaining(tenant), retry_after(public)
  ├─ BUDGET_COST               attrs: dimension(public), remaining(tenant)
  ├─ RATE_LIMIT                attrs: scope(public), retry_after(public)
  ├─ CONCURRENCY_LIMIT         attrs: retry_after(public)
  └─ QUOTA_EXCEEDED            attrs: quota_kind(public), reset_at(tenant)

Denied
  ├─ DENIED_SCOPE              attrs: required_scope(internal)      ← never public
  ├─ DENIED_TENANT_LIMIT       attrs: limit_kind(internal)
  ├─ DENIED_BUDGET             attrs: —
  ├─ DENIED_SAFETY             attrs: category(internal)
  └─ DENIED_COMPLIANCE         attrs: policy_id(internal)

UnknownEffect
  ├─ DISPATCH_TIMEOUT          attrs: capability_kind(public), elapsed_ms(tenant)
  └─ CONNECTION_LOST_MID_CALL  attrs: capability_kind(public)
```

**Note `DENIED_SCOPE`'s `required_scope` is `internal`.** Telling a caller which scope they lack is usually helpful and occasionally an enumeration oracle. Operators get it; callers get a category and a documentation pointer.

### 3.4 Three projections, one error

```mermaid
flowchart LR
    E["<b>Error</b><br/><i>class · code · typed attributes ·<br/>cause chain</i>"]
    E --> C["<b>Caller projection</b><br/><i>class + code + public/tenant attrs<br/>+ retry guidance</i><br/>gRPC status + details"]
    E --> M["<b>Model projection</b><br/><i>category + actionability<br/>+ public attrs only</i><br/>tool-result content"]
    E --> O["<b>Operator projection</b><br/><i>everything except restricted<br/>+ full cause chain + trace</i><br/>logs, traces, audit"]

    style M fill:#fff4e5,stroke:#e8710a
    style O fill:#e8f0fe,stroke:#1a73e8
```

#### 3.4.1 The model projection

The one that needs the most care, because it feeds back into generation ([09 §3.11]) and is read by something that will act on it.

| The model is told | Never told |
|---|---|
| A category: *invalid arguments*, *unavailable*, *denied*, *limit reached* | Which policy denied it (§3.2.2) |
| **Whether a different attempt could succeed** | Internal component names or codes |
| **What to change** — the field name and constraint for `Invalid` | Stack traces, upstream status, IDs |
| Nothing at all for `Internal` and `DataLoss` beyond "unavailable" | That a platform defect occurred |

**Actionability is the organizing principle.** The most common tool failure is malformed arguments ([09 §3.10.1]) and it is *recoverable* — so `Invalid` tells the model the field and the constraint, and it retries correctly. `Denied` tells it to stop trying, without telling it what to try instead.

#### 3.4.2 Rendering

Text is generated from `code` + attributes via a message catalogue, per audience and locale. **The catalogue is data, not code**, so a wording change is not a deployment, and no raise site ever contains prose.

### 3.5 Retryability

Retryability is a function of **class, dispatch state, and idempotency** — not class alone. This table is canonical; [09 §3.10.3] and [14 §3.8.3] defer to it.

| Class | Not dispatched | Dispatched, idempotent | Dispatched, non-idempotent |
|---|---|---|---|
| `Invalid`, `NotFound`, `Denied`, `Cancelled`, `Unimplemented` | **No** | No | No |
| `Unauthenticated` | Once, after refresh | Once | **No** |
| `Conflict` | Yes, fresh state | Yes | **No** |
| `FailedPrecondition` | No | No | No |
| `ResourceExhausted` | **Yes**, after delay | Yes | **No** |
| `DeadlineExceeded` | **Yes** | Yes | **No** — becomes `UnknownEffect` (§3.5.1) |
| `Unavailable`, `Overloaded` | **Yes**, backoff | Yes | **No** |
| `UnknownEffect` | n/a | **Never** | **Never** |
| `Internal`, `DataLoss` | No | No | No |

**Every cell is defined. There is no "it depends."**

#### 3.5.1 The promotion rule

> **A `DeadlineExceeded` or `Unavailable` on a *non-idempotent* operation *after dispatch* is promoted to `UnknownEffect`.**

The adapter or invoker performs the promotion at the point it knows both facts — it knows whether it dispatched, and the capability declares idempotency ([09 §3.3]). Neither the caller nor a retry policy needs to reason about it, because by the time the error surfaces it is already the class that cannot be retried.

**This single rule is what makes §3.2.1's guarantee real** rather than a note someone must remember while writing retry code.

### 3.6 Fallback eligibility

| Class | Fallback | Rationale |
|---|---|---|
| `Unavailable`, `Overloaded`, `ResourceExhausted` | **Yes** | The request is fine; this path is not |
| `Unimplemented` | Yes | Another capability may satisfy the requirement |
| `DeadlineExceeded` | Yes, if budget remains | — |
| `Invalid`, `NotFound`, `Conflict`, `FailedPrecondition` | **No** | The request is the problem |
| `Unauthenticated` | No | Same credentials fail identically |
| **`Denied`** | **No** — §3.6.2 | |
| **`UnknownEffect`** | **Never** | A different implementation repeats the effect |
| `Internal`, `DataLoss` | No | Fallback would mask a defect |

#### 3.6.2 Denials are never worked around

Carried from [15 §3.5] and made general: **a `Denied` is a statement about the request, not about the path.** Falling back to a provider, capability, or deployment that permits it would make the platform a policy-laundering mechanism.

**This is a hard rule with no exception**, and it is one of the few places where the taxonomy encodes an ethical position rather than a mechanical one.

### 3.7 Wrapping and cause chains

| Rule | Rationale |
|---|---|
| Wrapping **preserves the chain**; each link carries its own class, code, and attributes | The operator projection renders the whole chain |
| The **outermost class governs** mechanism | Retry and fallback read the top |
| **Foreign errors never enter a chain** | Vendor and driver errors are translated at the adapter boundary ([03 §3.6.1], §3.8) |
| The original foreign error may be attached as a `restricted` attribute | [15 §3.5] preserves it for debugging without it escaping |
| Chain depth is bounded | An unbounded chain is a rendering and storage problem |
| Wrapping **may narrow but not widen** retryability | An outer layer may declare something non-retryable; it may not make a non-retryable error retryable |

### 3.8 Adapter translation

Every adapter is **total**: no foreign error escapes untranslated ([03 I3], [15 I3]).

| Source | Translated by | Unmapped behaviour |
|---|---|---|
| LLM providers | `adapter/llm/*` ([15 §3.5]) | `ProviderError` → conservative class, **mapping gap reported** |
| Vector stores | `adapter/vector/*` | Same |
| Postgres | `adapter/store/postgres` | Constraint violations → `Conflict`; deadlock → `Conflict` retryable; connection → `Unavailable` |
| JetStream | `adapter/bus/jetstream` | Publish failure → `Unavailable`; the outbox retains ([17 §3.6]) |
| Plugins | `adapter/plugin/*` | §3.9 |
| `ConfigurationProvider` | `adapter/config` | Per-class staleness policy ([01 §3.12.4]) |

**An unmapped error is a reported gap, not a silent default.** It maps to the most conservative class and increments `error.unmapped` — which [15 §5] already treats as always-a-bug.

### 3.9 Plugin errors

A plugin declares a class from a permitted subset and may attach an **opaque `plugin_reason`**.

| Rule | Rationale |
|---|---|
| Plugins choose from `Invalid`, `NotFound`, `Conflict`, `FailedPrecondition`, `ResourceExhausted`, `Unavailable`, `Unimplemented` | Restricted set — a plugin cannot declare `Internal`, `Denied`, `DataLoss`, or `UnknownEffect`. Those are the platform's to determine |
| `plugin_reason` is opaque, `tenant`-level, and **never branched on** | [ADR-0000 P1] — the platform transports a domain reason without interpreting it |
| A plugin returning an unclassifiable error → `Internal` attributed to the plugin | The plugin is at fault, not the runtime |
| **`UnknownEffect` is derived by the host**, never declared by the plugin | Only the host knows dispatch state (§3.5.1) |

### 3.10 gRPC mapping

| Requirement | Approach |
|---|---|
| Status code | Per §3.2's table |
| Details | The caller projection as a structured detail message ([20 §4]) |
| Retry guidance | `retry_after` where applicable |
| Correlation | `run_id` and `trace_id` in details, always |
| **Never in the status message** | Free text — there is none to put there (§3.1) |

### 3.11 Observability obligations

| Requirement | Where |
|---|---|
| Every error increments `errors_total{class, code, component}` | [23 §3.6.1] |
| Class and code are **bounded-cardinality labels**; attributes are **never** labels | [23 I5] |
| The full error, including `internal` attributes, goes to the operator log | [23 §3.7] |
| `restricted` attributes are dropped unless Zone 3 is enabled | [23 §3.14], §3.1.2 |
| Every `Denied` is audited with its **specific** code | [18 §3.12] |
| `UnknownEffect` and `DataLoss` **page** | [23 §3.15] |
| `error.unmapped` is always a defect | §3.8 |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by |
|---|---|---|
| I1 | The error type has **no free-text message field** | Type definition; lint rejecting message-like construction |
| I2 | Every error has a class from the closed set and an enumerated code | Type; registration of codes |
| I3 | Every attribute declares a disclosure level | Type — attributes are a typed map, not `map[string]any` |
| I4 | `restricted` attributes are absent from any export unless Zone 3 is enabled | Serialization path |
| I5 | Foreign errors never escape an adapter | Import lint + per-adapter conformance ([15 §3.13]) |
| I6 | Error mapping is **total**; unmapped errors are reported | Adapter default + `error.unmapped` |
| I7 | `UnknownEffect` is never retried and never falls back | Decision tables have no such path |
| I8 | Non-idempotent post-dispatch timeouts are **promoted** to `UnknownEffect` | Invoker promotion rule (§3.5.1) |
| I9 | `Denied` is never worked around by fallback | Fallback table |
| I10 | The model projection never reveals which policy denied | Projection excludes `internal` attributes |
| I11 | Errors never carry secrets | Secrets are non-serializable ([18 §3.5.1]) **and** have no field |
| I12 | Wrapping may narrow but not widen retryability | Construction API |
| I13 | Plugins may declare only the permitted class subset | Host validation |
| I14 | Attributes are never metric labels | Metric registration ([23 I5]) |

---

## 5. Failure modes

| Failure | Detection | Behaviour |
|---|---|---|
| Unmapped foreign error | Adapter default path | Conservative class; `error.unmapped` — **always a defect** |
| Author needs a code that does not exist | Compile failure | Add to the enum. **The friction is the mechanism** (§3.1.1) |
| Attribute leaks at the wrong level | Projection test | Caught by per-class projection tests |
| Cause chain exceeds depth | Wrapping guard | Truncated, oldest preserved, truncation flagged |
| Promotion rule not applied | Duplicate-effect incident | **The failure this design exists to prevent** — conformance-tested per adapter |
| Message catalogue missing an entry | Render time | Falls back to `class/code`; catalogue-completeness test |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: closed classes, enumerated codes, typed attributes, no free text, three projections

**Gains:** content leakage becomes structurally impossible; retryability is a table with no undefined cells; one error serves three audiences without three constructions; error rates are countable because codes are enumerated.

**Costs:** enum churn — every new failure mode needs a code; a message catalogue to maintain; more ceremony at every raise site than `fmt.Errorf`.

**Accepted risk:** authors under time pressure will reach for a generic code rather than adding a specific one, degrading diagnosability without breaking anything. **Detected by** `errors_total` concentrating on generic codes — a review signal, not an alert.

### Rejected: free-text messages with redaction

**What it offered:** the Go idiom, descriptive errors, no enum maintenance, immediate expressiveness.

**Why rejected:** redaction of free text is a disciplinary control that [18 §3.13.2] already identified as needing to become structural. Scanning finds leaks *after* they are written, and under generated implementation the volume of raise sites makes review-based enforcement unrealistic.

**What would change our mind:** nothing. This is the single clearest disciplinary-to-structural conversion available.

### Rejected: distinguishing denial reasons to the caller

**What it offered:** genuinely better developer experience — "you lack scope X" is far more actionable than "denied."

**Why rejected:** §3.2.2. The same detail that helps a developer helps an attacker probe. Operators and audit keep full detail; the caller gets a category and a documentation pointer.

**What would change our mind:** a per-tenant setting exposing detail to trusted first-party callers is defensible — but it is a security decision for [18], not a default.

### Rejected: folding `UnknownEffect` into `DeadlineExceeded`

**What it offered:** thirteen classes instead of fourteen, and a taxonomy matching gRPC's more closely.

**Why rejected:** timeouts are retryable and unknown-effect operations are not. Merging them means the correct handling depends on remembering to check idempotency at every retry site — exactly the disciplinary control this document exists to remove.

**What would change our mind:** nothing. This class is the reason the taxonomy is worth writing.

---

## 7. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| Q1 | Should the message catalogue support localization at P1? | Adds a dimension to every entry; consumers may prefer to render from `code` themselves | Before [20] |
| Q2 | Should `Denied` detail be exposable to first-party callers by configuration? | DX versus enumeration-oracle risk (§6) | [18], after P1 |
| Q3 | Is fourteen the right class count, or do `Unavailable` and `Overloaded` collapse? | They differ only in backoff shape; collapsing simplifies the tables | Measure in P1 |
| Q4 | How are plugin `plugin_reason` values surfaced to a consumer without the platform interpreting them? | Consumers want domain error detail; the platform must not parse it | [05], before P2 |

---

## 8. References

- [ADR-0000](../26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.9), P8, P15 (§3.11)
- [ADR-0037] structured errors · [03 §3.6.1] adapter translation · [09 §3.10.3] retry matrix · [14 §3.8] fallback ladder · [15 §3.5] provider mapping · [18 §3.13.2] the disciplinary control this closes · [20 §4] gRPC mapping · [23 §3.6] metrics · [25 §4] Go idiom
- External: gRPC status code semantics · structured error practice

---

## Definition of done

**Every error a caller can receive is enumerated, with prescribed handling**, and §3.5's retry table has no undefined cell.

Secondary bars:
1. §3.1 makes content leakage a compile-time impossibility, closing [18 §3.13.2]'s named disciplinary control.
2. §3.5.1's promotion rule makes `UnknownEffect` structural rather than remembered.
3. Each of the three projections is independently testable.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Fourteen closed classes with enumerated codes and typed, disclosure-levelled attributes; **no free-text message field** ([ADR-0037]); `UnknownEffect` as a first-class class with a promotion rule; three audience projections; canonical retry and fallback tables | Pending |
