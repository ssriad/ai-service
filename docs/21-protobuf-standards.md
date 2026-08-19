# 21 — Protobuf Standards

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [03](03-hexagonal-architecture.md), [04](04-service-boundaries.md), [20](20-grpc-contracts.md), [25](25-coding-standards.md)
> **Depended on by:** [22], [24]; all SDK generation
> **ADRs:** [ADR-0017] API surface classification · [ADR-0040] proto conventions and mechanical compatibility
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Make the wire format **boring, stable, and mechanically governed**. Every rule here exists so that a compatibility mistake fails CI rather than a consumer.

Under generated implementation this matters more than usual: protos are the most literally-followed specification in the repository, and a convention left to judgement will be applied inconsistently across hundreds of messages ([25 §3.1]).

**In scope:** layout and package naming · style · type conventions · versioning · **the exhaustive breaking-change table** · toolchain and CI gates · generated-code placement and the mapping obligation · large payloads · documentation.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Which services exist, RPC semantics | [20] |
| Error class semantics | [A7] |
| Go conventions | [25] |
| Deployment of generated artifacts | [22] |

---

## 2. Layout and packages

```
api/proto/
  airuntime/
    v1/                     # PUBLIC inbound — T1  [ADR-0017]
      conversation.proto  run.proto  knowledge.proto  memory.proto
      capability.proto    tenant.proto  event.proto
      diagnostics.proto   common.proto  errors.proto
    config/v1/              # PUBLIC outbound — consumers implement — T1
      configuration.proto
    plugin/v1/              # PUBLIC plugin contract — T0 wire
      plugin.proto  host.proto  descriptor.proto
    internal/               # INTERNAL — T2, never in an SDK
      (empty at P1 — its first entry signals an extraction [04 §3.8])
gen/
  go/ ts/ python/ …         # generated; never edited; never imported by L1 or L2
```

| Rule | Gate |
|---|---|
| Proto package equals directory path: `airuntime.v1`, `airuntime.plugin.v1` | **buf lint** |
| **Classification is the package path** ([ADR-0017]) — anything under `airuntime.internal.` is internal | **buf lint** + SDK build |
| One top-level concern per file; file name matches its dominant service or message group | buf lint |
| `common.proto` holds only genuinely shared types — **it is not a `util` package** ([25 §5]) | Review + size limit |
| No proto imports across classification boundaries **except** public → common | **Custom check**, blocking (§6.2) |

---

## 3. Style

| Element | Rule |
|---|---|
| Files | `lower_snake_case.proto`; `syntax = "proto3"` |
| Messages | `PascalCase`; request/response always `XRequest` / `XResponse` |
| Fields | `lower_snake_case`; repeated fields plural, singular otherwise |
| Enums | `PascalCase` type; `SCREAMING_SNAKE_CASE` values **prefixed with the enum name** |
| **Enum zero value** | **Always `<NAME>_UNSPECIFIED = 0`** — never a meaningful default |
| Services | `PascalCaseService`; RPCs `VerbNoun` ([20 §4]) |
| Field numbers | 1–15 for the hottest fields (one-byte tags); never reused; **`reserved` on removal** |
| Comments | **Every service, RPC, message, field, and enum value** has a doc comment |
| Oneof | For genuine alternatives only — never as an optional-field workaround |
| Nesting | Maximum two levels; deeper indicates a missing message |

### 3.1 Two rules that are not stylistic

**`UNSPECIFIED = 0` is a compatibility rule.** Proto3 cannot distinguish an unset enum from its zero value. If zero means something, an old client that omits the field silently asserts that meaning — and the bug appears only when a new enum value is added.

**`reserved` on removal is not optional.** Removing a field without reserving its number allows a later field to reuse it, and an old client will then decode new data into an old field. This is the single most damaging proto mistake, it is silent, and `buf` catches it only if the reservation discipline is followed.

---

## 4. Type conventions

| Concept | Type | Never |
|---|---|---|
| Timestamp | `google.protobuf.Timestamp`, UTC | Unix ints, strings |
| Duration | `google.protobuf.Duration` | Millisecond ints |
| Money / cost | `Money { int64 units; int32 nanos; string currency; }` | **`double`** ([25 §4]) |
| Token counts | `int64` | `int32` — corpora overflow it |
| IDs | `string`, prefixed ULID ([02 §3.6]) | `bytes`, `int64` |
| Tenant | `string`, always present | Optional |
| Field presence | `optional` (proto3 explicit presence) | Wrapper types, sentinels |
| Enumerations | `enum` with `UNSPECIFIED = 0` | Strings, ints |
| **Opaque JSON-shaped data** | `google.protobuf.Struct` | — |
| **Opaque binary or precision-sensitive data** | `bytes` + a `schema_ref` string | `Struct` |
| Large payloads | An object-storage reference ([09 §3.11]) | Inline bytes above 256 KiB |
| **Polymorphic payloads** | **`oneof` over a closed set** | **`google.protobuf.Any`** |

### 4.1 `Any` is banned

**`google.protobuf.Any` is prohibited in every package**, and the reason is architectural rather than stylistic.

`Any` implies the receiver can resolve the packed type — it requires a shared type registry. For plugin-contributed and tenant-configured payloads the platform **deliberately cannot** interpret the contents ([ADR-0000 P1]); `Any` would suggest it could, and would push consumers toward registering types with us.

| Need | Use instead |
|---|---|
| Opaque plugin data the platform passes through | `Struct`, or `bytes` + `schema_ref` |
| A closed set of alternatives | `oneof` |
| Extensibility over time | Add a field; the compatibility table (§5) permits it |

**`Struct` has a real limitation, stated:** it loses `int64` precision, because it is JSON-shaped. Anything where precision matters — token counts, money, IDs — is a typed field, never a `Struct` entry. Validation enforces this for known-precision-sensitive keys.

---

## 5. Versioning and compatibility

### 5.1 Package versioning

| Rule | Detail |
|---|---|
| Version in the package path: `airuntime.v1` | [ADR-0017] |
| `v1` and `v2` coexist and are served concurrently | [ADR-0000 §8.1] |
| A new major version is a **new directory**, never an edit | — |
| Pre-GA packages use `v1beta1`; graduation requires two independent consumers and one clean release cycle ([ADR-0000 §6.1 rule 2]) | — |
| Internal packages carry a version too — churn is not an excuse for anarchy | — |

### 5.2 The breaking-change table

**Exhaustive. Every change class an author might attempt.** This is the document's definition of done, and `buf breaking` enforces it against a baseline.

| Change | Wire | Source (generated code) | Verdict |
|---|---|---|---|
| **Add a field** with a new number | Compatible | Compatible | ✅ **Allowed** |
| Add an RPC | Compatible | Compatible | ✅ Allowed |
| Add a service | Compatible | Compatible | ✅ Allowed |
| Add an enum value | Compatible **if** unknown-value handling is defined | Compatible | ✅ Allowed — see §5.3 |
| Add a `oneof` member | Compatible | Compatible | ✅ Allowed |
| Loosen validation | Compatible | Compatible | ✅ Allowed |
| Deprecate a field or RPC (`deprecated = true`) | Compatible | Compatible | ✅ Allowed |
| Add a message | Compatible | Compatible | ✅ Allowed |
| **Rename a field** | Compatible | **Breaking** | ❌ **Breaking** |
| **Rename a message, enum, service, or RPC** | Compatible | **Breaking** | ❌ Breaking |
| **Change a field number** | **Breaking** | Breaking | ❌ Breaking |
| **Change a field type** | **Breaking** *(except the int-widening set, §5.4)* | Breaking | ❌ Breaking |
| **Remove a field without `reserved`** | **Breaking — silently** | Breaking | ❌ **Worst case** (§3.1) |
| Remove a field **with `reserved`** | Compatible | Breaking | ❌ Breaking (source) |
| **Remove an RPC, service, message, or enum value** | Breaking | Breaking | ❌ Breaking |
| **Change cardinality** — singular ↔ repeated | **Breaking** | Breaking | ❌ Breaking |
| **Move a field into or out of a `oneof`** | Breaking | Breaking | ❌ Breaking |
| **Change a package name** | Breaking | Breaking | ❌ Breaking |
| **Change an enum's zero value meaning** | **Breaking — silently** | Compatible | ❌ Breaking |
| **Change a default's behaviour** | Compatible on the wire | Compatible | ❌ **Breaking semantically** |
| **Change a field's meaning** with the same type | Compatible on the wire | Compatible | ❌ **Breaking semantically — the most dangerous class** |
| **Tighten validation** | Compatible | Compatible | ❌ Breaking semantically |
| Change streaming-ness of an RPC | Breaking | Breaking | ❌ Breaking |
| Change an RPC's request or response type | Breaking | Breaking | ❌ Breaking |
| Reorder fields (numbers unchanged) | Compatible | Compatible | ✅ Allowed |
| Change a comment | Compatible | Compatible | ✅ Allowed |
| Add or change a `json_name` | Compatible on binary; **breaking for JSON** ([20 §12]) | Compatible | ❌ Breaking |

### 5.3 Adding an enum value is allowed **only** with defined unknown handling

An old client receiving a new enum value sees the zero value or the raw number. The change is safe only where the contract already says what a client does with an unrecognized value.

**Every enum in a public package declares this in its doc comment**, and buf lint checks the comment's presence. Enums that gate behaviour — side-effect class, outcome, error class — require a client to treat unknown values conservatively, which is stated per enum rather than assumed.

### 5.4 The narrow type-change exception

Proto3 permits a small set of wire-compatible integer changes (`int32`↔`int64`, `uint32`↔`uint64`, `sint32`↔`sint64`, and `bool`↔`int32` families). **They are permitted only when widening, and only with an ADR**, because the *source* break is real for generated clients even when the wire is fine.

### 5.5 Semantic breaks are the dangerous class

Three rows above are **wire-compatible and source-compatible, and still breaking**: changing a field's meaning, changing a default's behaviour, tightening validation.

**No tool catches these.** `buf breaking` verifies structure, not intent. They are caught only by review, which makes them one of the few genuinely disciplinary controls left ([25 §17]) — and worth naming, because "buf passed" will feel like sufficient evidence.

**The mitigation is a rule, not a tool:** a change to a field's *meaning* requires a **new field**, with the old one deprecated. Reusing a field with new semantics is prohibited even where it compiles and passes breaking-change detection.

---

## 6. Toolchain and CI gates

### 6.1 `buf`

| Function | Configuration |
|---|---|
| Lint | `DEFAULT` plus: comment requirements on all elements, enum-zero-value check, package-directory match, no `Any` |
| Breaking | Against the **main-branch baseline**, blocking on public packages |
| Internal packages | Breaking detection runs and is **advisory**, not blocking ([ADR-0017]) |
| Generation | Go, TypeScript, Python, Java, .NET per [04 §3.11]'s priorities |
| Format | `buf format`, enforced |

### 6.2 Custom gates

Beyond `buf`, and each blocking:

| Gate | Checks |
|---|---|
| **Classification** | No public package imports an internal one, **transitively** ([04 I4]) |
| **SDK exclusion** | No internal package appears in any generation target ([04 I5]) |
| **`Any` ban** | §4.1, including transitively through imported messages |
| **Banned nouns** | No business-domain term in a platform proto ([ADR-0000 §4.1]) |
| **Vendor names** | No provider name in any proto ([ADR-0000 P2]) |
| **Precision** | Known precision-sensitive keys are typed fields, not `Struct` entries (§4.1) |
| **Reserved discipline** | Every removal has a matching `reserved` for both number and name |

**The classification gate is the one that makes [ADR-0017] real.** Without a transitive check, a public message could reference an internal one three imports deep, and the internal surface would leak into an SDK without anyone noticing.

### 6.3 Pipeline

| Stage | Blocking |
|---|---|
| `buf format --diff` | Yes |
| `buf lint` | Yes |
| `buf breaking` on public packages | Yes |
| Custom gates (§6.2) | Yes |
| Generate and compile all targets | Yes |
| SDK conformance ([24 §3]) | Yes |
| `buf breaking` on internal packages | **Advisory** |

---

## 7. Generated code and the mapping obligation

| Rule | Gate |
|---|---|
| Generated code lives in `gen/`, is committed, and is **never edited** | **[L]** ([25 §16]) |
| **L1 domain and L2 application never import `gen/`** ([03 I13]) | **[L]** import boundary, blocking |
| Only `adapter/grpcapi` and `pkg/` may import generated types | **[L]** |
| Wire ↔ domain mapping is **hand-written**, in the adapter | Review |
| A domain type never carries proto tags, `protobuf:` annotations, or generated embedding | **[L]** struct-tag scan |

### 7.1 Why hand-written mapping, given the volume

It is the tedious part and the obvious candidate for elimination — sharing a struct between wire and domain would remove hundreds of lines.

**It is rejected because the mapping layer is where wire evolution is absorbed.** A shared struct means a proto change is a domain change: adding an optional wire field alters the domain type, and a domain refactor becomes a wire break. The anti-corruption layer ([03 §3.9]) exists precisely so the two evolve independently, and **the tedium is the mechanism**.

Under generated implementation this cost is much lower than it would otherwise be — mapping code is mechanical, which is exactly what generation handles well. **The argument for sharing structs was always an effort argument, and that argument is now weaker, not stronger.**

---

## 8. Large payloads

| Rule | Detail |
|---|---|
| Message size cap: 4 MiB | gRPC default; not raised |
| Payloads above 256 KiB use an object-storage reference ([09 §3.11]) | — |
| No streaming used to circumvent the cap | Chunking a large payload across stream messages hides an unbounded transfer |
| References carry a digest so the receiver can verify | — |

---

## 9. Documentation

| Rule | Detail |
|---|---|
| Every element carries a doc comment | buf lint, blocking |
| Comments state **contract**, not implementation | Review |
| Every enum documents unknown-value handling (§5.3) | buf lint checks presence |
| Every RPC documents its errors ([A7]), idempotency, and deadline expectations | Review |
| Reference docs are generated from protos and published with each release | — |
| **Protos are the source of truth for the API** — a discrepancy with prose is a defect in the prose | — |

---

## 10. Contracts & invariants

| # | Invariant | Gate |
|---|---|---|
| I1 | Proto package matches its directory | buf lint |
| I2 | Classification is the package path; no public package imports an internal one transitively | Custom gate, blocking |
| I3 | Internal packages never appear in an SDK target | SDK build gate |
| I4 | `google.protobuf.Any` appears nowhere | Custom gate |
| I5 | Every enum has `UNSPECIFIED = 0` | buf lint |
| I6 | Every removed field is `reserved` by number **and** name | Custom gate |
| I7 | `buf breaking` passes on public packages | CI, blocking |
| I8 | Every element has a doc comment | buf lint |
| I9 | `gen/` is never imported by L1 or L2 | Import lint |
| I10 | Domain types carry no proto annotations | Struct-tag scan |
| I11 | No business-domain noun or vendor name in any proto | Custom gates |
| I12 | Money is never `double`; token counts are never `int32` | Custom gate |
| I13 | A field's meaning is never changed; a new field is added instead | **Review** — §5.5, no tool catches it |

---

## 11. Failure modes

| Failure | Detection | Response |
|---|---|---|
| Field removed without `reserved` | Custom gate | **Blocked.** The most damaging silent break (§3.1) |
| Field number reused | `buf breaking` | Blocked |
| **Field meaning changed** | **Review only** | §5.5 — the residual risk this document cannot close |
| Public message references an internal type | Classification gate | Blocked |
| Internal package reaches an SDK | SDK build | Blocked |
| Enum value added without unknown-handling docs | buf lint | Blocked |
| `Any` introduced | Custom gate | Blocked |
| Generated code edited | Diff check | Blocked; regenerate |
| Domain type gains proto tags | Struct-tag scan | Blocked |
| JSON name changed | `buf breaking` | Blocked — breaks the HTTP edge ([20 §12]) |

---

## 12. Tradeoffs & rejected alternatives

### Chosen: package-path classification, banned `Any`, hand-written mapping, exhaustive breaking table with custom gates

**Gains:** classification cannot be forgotten because it is the import path; compatibility mistakes fail CI rather than a consumer; wire and domain evolve independently; opacity is preserved for plugin and tenant data.

**Costs:** hand-written mapping; seven custom gates to build and maintain; `oneof` where `Any` would be terser.

**Accepted risk:** §5.5's semantic breaks are invisible to tooling. I13 is a review item, and it is one of the few that cannot be automated — a field whose meaning drifts compiles, passes `buf breaking`, and breaks consumers silently.

### Rejected: sharing structs between wire and domain

**What it offered:** eliminating the whole mapping layer — hundreds of lines, entirely mechanical.

**Why rejected:** §7.1. It couples domain evolution to wire evolution in both directions, and the anti-corruption layer exists to prevent exactly that. **The effort argument that motivated it is weakened, not strengthened, by generated implementation.**

### Rejected: `google.protobuf.Any` for plugin payloads

**What it offered:** typed, self-describing payloads with tooling support.

**Why rejected:** §4.1. It implies the platform can resolve the type, which for plugin data it deliberately cannot ([ADR-0000 P1]), and it would draw consumers into registering types with us.

**What would change our mind:** nothing for plugin and tenant data. For a genuinely closed internal set, `oneof` already serves.

### Rejected: blocking breaking-change detection on internal packages

**What it offered:** uniform rigour, one rule for everything.

**Why rejected:** [ADR-0017] and [ADR-0000 §6.1 rule 5] — internal churn is healthy, and treating it as a compatibility event is how a codebase ossifies. Advisory detection keeps the information without the friction.

---

## 13. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| Q1 | Which SDK targets are generated at P1? [04 §3.11] prioritizes Go first, then TypeScript | Each target is a generation config, a conformance run, and a publish pipeline | Before M1 |
| Q2 | Where does the breaking-change baseline live — a git tag, a published buf module, or a checked-in image? | A wrong baseline means breaking detection silently passes | Before M0 |
| Q3 | Should `airuntime.plugin.v1` version independently of `airuntime.v1`? It is T0 and changes on a different cadence ([ADR-0000 V2]) | Coupling them forces plugin authors onto our API cadence | **Before M2** |
| Q4 | Is `Struct` acceptable for behavior definitions, given its `int64` precision loss? ([27]) | Behavior conditions may compare numeric values | Before M1 |

**Q3 should be settled as "yes, independently."** Plugin ABI is already an independent version surface ([ADR-0000 V2]); coupling its proto package to the client API would drag plugin authors onto a cadence they have no reason to follow — but it is worth confirming rather than assuming.

---

## 14. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§4.1), P2 (§6.2), §4.1 banned nouns, §6 tiers, §8.2 compatibility, §9.1 V2/V3
- [ADR-0017] classification · [ADR-0040] proto conventions
- [03 §3.9](03-hexagonal-architecture.md) anti-corruption · [04 §3.7](04-service-boundaries.md) surface · [20](20-grpc-contracts.md) RPC semantics · [25 §16](25-coding-standards.md) generated code · [A7](appendices/A7-error-taxonomy.md) error messages
- External: `buf` lint and breaking rules · Google Protobuf style guide · proto3 field presence

---

## Definition of done

**§5.2's table covers every change class an engineer might attempt, and §6 makes violations fail CI rather than review** — with §5.5's semantic breaks named as the exception no tool catches.

Secondary bars:
1. §6.2's classification gate is transitive, so [ADR-0017] cannot be circumvented through an import chain.
2. §4.1's `Any` ban is enforced transitively.
3. Generated code is never edited, and no domain type carries a proto annotation.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Package-path classification with a transitive gate, banned `Any` with the architectural rationale, exhaustive breaking-change table including the three semantic classes no tool catches, seven custom CI gates, and the hand-written mapping obligation re-argued under generated implementation | Pending |
