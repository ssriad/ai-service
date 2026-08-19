# 25 — Implementation Conventions

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [03](03-hexagonal-architecture.md), [A7](appendices/A7-error-taxonomy.md), [A8](appendices/A8-local-development.md)
> **Depended on by:** every package; [24] verifies conformance
> **ADRs:** [ADR-0007] explicit DI · [ADR-0012] ExecutionContext · [ADR-0037] structured errors · [ADR-0038] enforcement-first conventions
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

Conventions that make the codebase read as though one careful engineer wrote it — under the specific condition that **most of it will be generated** ([ARCHITECTURE-REVIEW §7.1a]).

That condition changes what a conventions document is for. Traditionally it teaches humans and is enforced by review. Here it does something narrower and more demanding: **it specifies rules precisely enough that a generator follows them and a machine verifies them.** A convention that exists only in prose will be followed inconsistently at volume and caught by nobody.

**The organizing rule** ([ADR-0038]): **every rule in this document declares its enforcement gate.** A rule with no gate is either promoted to one or deleted. §3.1 explains why, and §17 is the deliberately short list of what genuinely cannot be automated.

**In scope:** enforcement-first policy · baseline · packages · interfaces · errors · context · concurrency · determinism · configuration · logging · naming · documentation · dependencies · generated code · linter configuration · the review checklist.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Layering law and import boundaries | [03] |
| Error taxonomy semantics | [A7] |
| Test strategy and coverage policy | [24] |
| Local environment | [A8] |
| Proto style | [21] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Implementation is largely generated | **Precision beats brevity.** An ambiguous rule produces plausible, inconsistent code at volume rather than a question |
| Review capacity is the bottleneck ([ARCHITECTURE-REVIEW §7.1a]) | Every rule moved from review to lint is capacity returned |
| Determinism is a platform guarantee ([ADR-0000 P9]) | Determinism rules are correctness rules, not style (§9) |
| Explicit over implicit ([ADR-0000 P12]) | No reflection, no globals, no magic |
| Errors are structured ([ADR-0037]) | Free-text error construction does not compile |
| Mandatory `ExecutionContext` ([ADR-0000 P18]) | A two-parameter signature convention with two exceptions (§8) |

---

## 3. Enforcement-first

### 3.1 Why every rule declares a gate

A conventions document is a promise about what the codebase will look like. **The promise is only as good as its enforcement**, and there are three kinds:

| Enforcement | Reliability | Cost |
|---|---|---|
| **Compiler** | Absolute | Free |
| **Linter or analyzer** | Near-absolute; runs on every change ([A8 §6]) | One-time |
| **Review** | Variable. Degrades with volume, fatigue, and familiarity | Recurring, and the scarce resource |

Under generated implementation the third column is decisive. A reviewer reading the twentieth similar adapter will not notice the one that names a vendor in a comment. A linter will, every time.

**So: when a convention is discovered that no gate covers, the correct response is to add a gate — not a line to the review checklist** ([A8 §6.1]). This document is expected to grow its *gate* count and hold its *checklist* count roughly constant. If the checklist grows, the policy has failed.

### 3.2 Notation

Every rule below is tagged:

| Tag | Meaning |
|---|---|
| **[C]** | Compiler-enforced |
| **[L]** | Linter or analyzer, blocking in CI |
| **[T]** | Enforced by a test |
| **[R]** | **Review only** — the residue, collected in §17 |

---

## 4. Baseline

| Rule | Gate |
|---|---|
| Go 1.24+; `gofmt` and `goimports` are non-negotiable | **[L]** |
| *Effective Go* and the Google Go Style Guide are the substrate; this document only **adds or overrides** | **[R]** |
| One module, one `go.mod`. Vendoring off; `go.sum` committed | **[L]** |
| Build tags only for OS/arch and test categories — **never for feature variants** ([ADR-0000 P21]: no tenancy-mode build) | **[L]** |

---

## 5. Package design

| Rule | Gate |
|---|---|
| Package name is a single lowercase word, no underscores, no plurals | **[L]** |
| **No `util`, `common`, `helpers`, `misc`, `shared`** — a package whose name does not say what it contains will accumulate everything | **[L]** banned names |
| Package layout follows [03 §3.3] exactly | **[L]** path check |
| No import cycles | **[C]** |
| `internal/` for everything not in `pkg/` | **[C]** Go's own rule |
| A package exports the minimum its consumers need | **[R]** |
| One file per significant type; file name matches the type | **[R]** |

**Why banned package names are worth a lint rule:** `util` is where conventions go to die. Once it exists, the cheapest place to put anything is inside it, and within a year it imports half the codebase and is imported by the other half.

---

## 6. Interfaces

| Rule | Gate |
|---|---|
| Interfaces are declared by their **consumer**, in the consuming package ([ADR-0000 P10], [03 §3.5]) | **[L]** no central interface package |
| Accept interfaces, return concrete types | **[R]** |
| Interface names describe capability, not implementation | **[L]** vendor-name scan |
| **No vendor type in any exported signature** | **[L]** |
| An interface above ~7 methods is flagged | **[L]** warning, **[R]** judgement |
| Every port method takes `(context.Context, *ExecutionContext)` (§8) | **[L]** |
| Every port documents its errors ([A7]) and cancellation semantics | **[L]** doc-comment check, **[R]** content |

---

## 7. Errors

Semantics are [A7]'s. This section is the Go idiom.

| Rule | Gate |
|---|---|
| **No `errors.New`, `fmt.Errorf`, or any string-formatted error** in platform code | **[L]** — the type has no message field ([ADR-0037]) |
| Errors are constructed via the typed builder: class, code, attributes | **[C]** the only constructor available |
| Every attribute declares a disclosure level ([A7 §3.1.2]) | **[C]** typed attribute map |
| Wrapping preserves the chain and may **narrow but not widen** retryability ([A7 §3.7]) | **[C]** builder API |
| Foreign errors are translated at the adapter boundary; none escapes | **[L]** import boundary, **[T]** adapter conformance |
| Inspection uses `errors.Is` / `errors.As` against platform classes and codes | **[R]** |
| **`panic` only for programmer error**, never for expected failure. Recovered at the outermost middleware ([06 §3.9]) | **[L]** panic scan outside permitted sites |
| No `_ = err`. An ignored error is an explicit, commented decision | **[L]** `errcheck` |

**The first rule is the one that matters most and is the easiest to under-appreciate.** It is not a style preference — it is [18 §3.13.2]'s content-leakage control made structural. Under generated implementation it is also what stops a thousand raise sites from inventing a thousand message formats.

---

## 8. Context and `ExecutionContext`

| Rule | Gate |
|---|---|
| Every exported L2 and L3 method: `(ctx context.Context, ec *execctx.ExecutionContext, …)` | **[L]** signature analyzer |
| `ctx` is **always the first parameter**; `ec` **always second** | **[L]** |
| **`ctx` carries cancellation and deadline only.** No facilities, no tenant, no logger ([ADR-0000 P12]) | **[L]** `context.WithValue` banned outside a tiny allowlist |
| `ExecutionContext` is **derived, never constructed** outside the Edge factory ([ADR-0000 P18]) | **[L]** unexported constructor + package check |
| Derivation **narrows only** | **[C]** the API offers no widening operation |
| **L1 domain never sees `ExecutionContext`** ([03 §3.4]) | **[L]** import boundary |
| A context is never stored in a struct field | **[L]** |

**The two exceptions to the two-parameter rule**, and only these:

1. **Pure helpers** with no I/O, no ports, no time, and no randomness.
2. **Adapter internals below the port boundary**, where `ec` has already been consumed into a request.

Both are lint-recognized by package and signature shape; neither is a judgement call.

---

## 9. Determinism

**Correctness rules, not style.** Replay ([06 §3.14]), workflow determinism ([07 §3.7]), and prompt hashing ([ADR-0000 V7]) all depend on them, and each violation is silent until it corrupts a replay months later.

| Rule | Gate |
|---|---|
| **No `time.Now()`** outside `platform/clock`. Time is injected | **[L]** |
| **No `math/rand` or `crypto/rand`** in a decision path. The engine supplies recorded randomness ([07 §3.7]) | **[L]** |
| **No map iteration** where order affects output. Sort keys explicitly | **[L]** analyzer, **[T]** determinism tests |
| JSON marshalling of anything hashed or compared uses a **canonical, key-sorted** encoder | **[L]** |
| No dependence on goroutine scheduling order | **[T]** race detector + repeated runs |
| Adapters produce **byte-identical requests** for identical canonical input ([15 §3.2]) | **[T]** conformance |
| No environment or hostname reads in a decision path | **[L]** |

**Map iteration is the one that will bite.** Go randomizes it deliberately, so a bug appears intermittently — often only under replay, long after the code was written and approved. The analyzer flags any range-over-map whose result reaches a hash, a serialized output, or an ordered collection.

---

## 10. Concurrency

| Rule | Gate |
|---|---|
| **Every goroutine has an owner** responsible for its lifetime and shutdown | **[R]** |
| Goroutines are started via `errgroup` or a supervised helper — **never bare `go`** in application code | **[L]** |
| Every goroutine takes a context and exits on cancellation | **[L]** partial, **[R]** |
| Channels: the sender closes; direction is declared in signatures | **[R]** |
| **No unbounded buffers, queues, or fan-out** ([ADR-0000 P6]) | **[L]** partial, **[R]** |
| Mutexes protect data, not code paths; never held across an I/O call | **[L]** partial, **[R]** |
| **`-race` on every test run** | **[L]** CI configuration |
| Leak detection in tests | **[T]** goleak |

---

## 11. Configuration and construction

| Rule | Gate |
|---|---|
| Every component is constructed by `New…` returning `(*T, error)` | **[L]** |
| Constructors **validate and fail fast**; they never panic | **[L]** |
| Dependencies are constructor parameters — **no service locator, no globals** ([ADR-0000 P12]) | **[L]** `gochecknoglobals` |
| **No `init()` with side effects** | **[L]** `gochecknoinits` |
| Functional options only where a constructor exceeds ~5 parameters | **[R]** |
| Deployment config is struct-based, validated at startup ([22 §2]) | **[L]** |
| **Tenant configuration never appears in deployment config** ([ADR-0000 P19]) | **[L]** banned-key scan |

---

## 12. Logging

| Rule | Gate |
|---|---|
| **Structured only.** No formatted message strings | **[L]** |
| The logger comes from `ExecutionContext`, pre-bound ([23 §3.1]) | **[L]** no logger construction outside the composition root |
| Levels: `error` action needed · `warn` degradation · `info` lifecycle · `debug` opt-in | **[R]** |
| **Never logged:** secrets, credentials, raw claims, unredacted PII, prompt or completion content outside Zone 3 ([23 §3.14]) | **[C]** secrets are non-serializable, **[L]** content scan, **[T]** log scanning |
| Log volume is bounded per run — per-token logging is a defect | **[T]** volume assertion |

---

## 13. Naming

Naming matters more than usual here: a generator is consistent with whatever pattern it is given, so an unclear convention is applied unclearly at scale.

| Element | Convention | Gate |
|---|---|---|
| Exported identifiers | No stuttering — `capability.Registry`, not `capability.CapabilityRegistry` | **[L]** |
| Ports | Capability nouns: `CapabilityResolver`, `MemoryStore` | **[R]** |
| Adapters | `<tech>.<Port>` — `pgvector.VectorIndex` | **[R]** |
| Constructors | `New` for one type per package; `NewX` otherwise | **[L]** |
| Test names | `TestX_Scenario_Expectation` | **[L]** |
| Abbreviations | Only the well-known set (`ID`, `URL`, `API`, `TTL`). **No invented ones** | **[L]** |
| Booleans | Positive: `enabled`, not `disabled` | **[R]** |
| Domain terms | **Exactly as [02 §3.2] defines them** — a `Run` is never a `Job`, `Task`, or `Execution` | **[L]** banned-synonym scan |

**The last row earns its lint rule.** [02] spent a document distinguishing Run, Turn, Activation, and Instance. A synonym drifting into code erodes that distinction faster than any prose can defend it.

---

## 14. Documentation

| Rule | Gate |
|---|---|
| Every package has a `doc.go` stating its purpose and its layer | **[L]** |
| Every exported symbol has a comment beginning with its name | **[L]** `revive` |
| Every port documents errors, cancellation, and concurrency safety | **[L]** presence, **[R]** content |
| Comments explain **why**, not what | **[R]** |
| **No commented-out code** | **[L]** |
| A comment contradicting the code is a defect, not a note | **[R]** |

---

## 15. Dependencies

| Rule | Gate |
|---|---|
| A new third-party dependency requires justification against: maintenance, licence, transitive weight, and whether the standard library suffices | **[R]** + PR template |
| No dependency in L1 domain beyond stdlib and the permitted-shared set ([03 §3.2.1]) | **[L]** |
| Vendor SDKs only inside their adapter ([03 §3.6]) | **[L]** |
| Dependencies are pinned; updates are deliberate and reviewed | **[L]** |
| **No dependency that panics on invalid input** in a request path, unless wrapped | **[R]** |

---

## 16. Generated code

Two kinds, with different rules.

| Kind | Rules |
|---|---|
| **Protobuf-generated** ([21 §7]) | Lives in `gen/`; never edited; never imported by L1 or L2 **[L]**; mapped to domain types by hand |
| **Application code generated by Claude Code** | **Subject to every rule in this document, without exception** |

### 16.1 The rule for generated application code

> **Generated code is not a separate category with relaxed rules.** It is reviewed against the same gates, lives in the same packages, and is indistinguishable in the repository.

| Rule | Gate |
|---|---|
| No marker comments distinguishing generated from hand-written application code | **[R]** |
| `make verify` passes before any generated change is proposed | **[L]** CI |
| Generated code that fails a gate is **regenerated, not patched by hand** | **[R]** |
| A gate failing repeatedly on generated code signals an **unclear specification** — fix the document, not the output | **[R]** |

**That last row is the operative feedback loop.** When a generator repeatedly produces something a gate rejects, the honest diagnosis is usually that the architecture document was ambiguous. Patching the output hides the ambiguity and it recurs; fixing the document fixes it once.

---

## 17. The review checklist — deliberately short

Everything not enforced by **[C]**, **[L]**, or **[T]**. **This list is a liability and is expected to shrink.**

| # | Check | Why it cannot be automated (yet) |
|---|---|---|
| 1 | **Is this the right behaviour?** | The only genuinely irreducible item |
| 2 | Is the abstraction at the right altitude — a port too broad, a type too generic? | Requires judgement about intent |
| 3 | Does the change belong in this layer, given [03]? | Import lint catches violations, not misplacements |
| 4 | Is a new dependency justified? | §15 |
| 5 | Do goroutine lifetimes have owners? | §10; partially linted |
| 6 | Does a comment explain *why*, and does it match the code? | §14 |
| 7 | **Is there a convention here that should become a gate?** | **The standing question that keeps this list short** |

**Seven items.** If this list reaches fifteen, conventions are being added faster than they are being automated, and §3.1's policy has failed. Item 7 is how it is prevented.

---

## 18. Linter configuration

| Category | Tools |
|---|---|
| Formatting | `gofmt`, `goimports` |
| Correctness | `govet`, `staticcheck`, `errcheck`, `bodyclose`, `rowserrcheck` |
| Structure | `gochecknoglobals`, `gochecknoinits`, `depguard` (import boundaries, [03 §9.1]) |
| Documentation | `revive` with exported-comment rules |
| **Custom analyzers** | Signature check (§8) · import boundary ([03 §9.1]) · banned identifiers — vendor, domain noun, capability literal · determinism (§9) · error construction (§7). **Five built in M0**: `tools/analyzers`, all tested against their doubted cases. Banned package names (§5) and domain-synonym scan (§13) remain to add |

**The six custom analyzers are the ones that enforce *this platform's* rules** rather than Go's. They are modest to write — each is an AST walk — and they are what make [ARCHITECTURE-REVIEW §7.1a]'s "reviewability as an architectural requirement" real rather than aspirational.

**They are a P1 deliverable, not a later improvement.** Without them, generated code is reviewed by humans against prose, which is exactly the arrangement this document exists to avoid.

**Status (2026-07-23):** five analyzers built and passing in `tools/analyzers` — `execctxsig`, `importboundary`, `bannedident`, `determinism`, `errconstruct`. Each carries a test fixture covering both the violations it catches and the false positives it must not.

**Known limit — `bannedident` on common-English nouns.** Three [ADR-0000 §4.1] nouns (`case`, `account`, `order`) are also ordinary English words. Whole-word matching removes substring false positives (`Reorder`, `Ordinal`), but `TestCase` and `UseCase` genuinely contain `Case` and will be flagged. The nouns are **not dropped** — they are constitutional — so the gate needs a small allowlist of known-safe compounds or a `//nolint` escape hatch with a required justification. **Recorded here rather than tuned away**, because quietly weakening a thesis-guard to reduce noise is how domain-agnosticism erodes.

---

## 19. Contracts & invariants

| # | Invariant | Gate |
|---|---|---|
| I1 | Every rule in this document declares an enforcement gate | This document; §17 is the complete **[R]** set |
| I2 | No string-formatted error exists in platform code | **[L]** |
| I3 | No `time.Now()`, `rand`, or order-dependent map iteration in a decision path | **[L]** + **[T]** |
| I4 | Every L2/L3 exported method has the two-parameter signature, or is a documented exception | **[L]** |
| I5 | No globals, no `init()` side effects | **[L]** |
| I6 | No vendor name outside its adapter | **[L]** |
| I7 | No domain synonym for a term [02] defines | **[L]** |
| I8 | Generated application code is subject to every rule | **[L]** CI on all code |
| I9 | The review checklist has **≤ 10 items** | This document; review at each release |
| I10 | The six custom analyzers exist and are blocking before the first generated component merges | **[L]** CI configuration |

---

## 20. Failure modes

| Failure | Detection | Response |
|---|---|---|
| A convention is followed inconsistently | Code review noticing variation | **Add a gate** (§3.1), do not add a checklist item |
| A gate is too strict and blocks legitimate code | Repeated overrides or frustration | Fix the gate. **A gate people routinely bypass is worse than none** |
| The review checklist grows | §19 I9 | Automate the additions |
| Generated code repeatedly fails one gate | CI trend | **Ambiguous specification.** Fix the document (§16.1) |
| A custom analyzer is slow | `make verify` exceeding 5 minutes ([A8 §2]) | Optimize or scope; the budget is the constraint |
| A rule exists in prose with no gate | Audit of this document | Promote or delete |

---

## 21. Tradeoffs & rejected alternatives

### Chosen: enforcement-first conventions with a minimal review residue

**Gains:** conventions hold at generated volume; review capacity is spent on behaviour rather than style; the residue is explicit and shrinking; a new engineer or a generator learns rules from failures in seconds rather than from a document.

**Costs:** six custom analyzers to write and maintain; friction when a gate is wrong; some legitimate code needs an explicit exception.

**Accepted risk:** over-enforcement. A codebase where every deviation is blocked can make unusual-but-correct solutions expensive. §20's "a gate people routinely bypass is worse than none" is the check, and it depends on someone acting on the signal.

### Rejected: conventional style-guide-plus-review

**What it offered:** no analyzers to build, flexibility for judgement, the familiar arrangement.

**Why rejected:** it does not survive generated volume. A reviewer reading the twentieth similar adapter will not catch the one that drifts. Review-based enforcement degrades exactly as the codebase grows, which is when consistency matters most.

**What would change our mind:** nothing, given the implementation strategy. This conclusion follows directly from it.

### Rejected: relaxed rules for generated code

**What it offered:** faster iteration — generate, review lightly, tighten later.

**Why rejected:** "tighten later" does not happen, and a two-tier codebase means the tier with weaker rules grows fastest. It would also lose §16.1's feedback loop: a gate failing on generated code is a *specification* signal, and that signal only exists if the gate applies.

**What would change our mind:** nothing.

### Rejected: allowing `fmt.Errorf` with a review rule against interpolating request data

**What it offered:** the Go idiom, and errors that read naturally at the raise site.

**Why rejected:** [ADR-0037]. It is the clearest disciplinary-to-structural conversion available, and at generated volume a review rule against interpolation would be violated within a week.

---

## 22. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New convention** | Add here **with a gate** | A rule without a gate is not added |
| **New analyzer** | Add to §18 and to `make verify` | Must keep the 5-minute budget ([A8 §2]) |
| **New banned identifier** | Extend the scan lists | Additive |
| **Exception to a rule** | Documented, narrow, lint-recognized | Never ad hoc; never a comment-based opt-out |

**Deliberately not extensible:** the enforcement-first policy itself, and the review checklist's size limit.

---

## 23. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| ~~Q1~~ | ~~Can the signature analyzer be written reliably, given interface embedding and generics?~~ | — | ✅ **Resolved 2026-07-23 — yes.** Built and tested in `tools/analyzers/internal/execctxsig`; the test suite covers embedding and generics, the two doubted cases. [ADR-0000 P18] is machine-enforceable and moves to the structural column |
| Q2 | Should the determinism analyzer (§9) be conservative and noisy, or precise and permissive? | Noisy erodes trust in gates; permissive misses the bug that surfaces in replay | Prototype in M0 |
| Q3 | How are lint exceptions granted — file-level, line-level, or a registry? | Line-level `nolint` is easy and becomes invisible debt | Before M0 |
| Q4 | Should the domain-synonym scan (§13) cover comments and identifiers, or identifiers only? | Comments drift first; scanning them is noisier | During M1 |

**Q1 is resolved** — the analyzer was built rather than debated, and it handles embedding and generics. [ADR-0000 P18] is machine-enforced, so [25 §17]'s checklist does not grow to cover it.

---

## 24. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P6, P9 (§9), P10 (§6), P12 (§11), P18 (§8), P19 (§11)
- [ADR-0007] explicit DI · [ADR-0012] ExecutionContext · [ADR-0037] structured errors · [ADR-0038] enforcement-first
- [02 §3.2](02-domain-model.md) the vocabulary §13 protects · [03 §3.3, §9](03-hexagonal-architecture.md) layout and gates · [A7](appendices/A7-error-taxonomy.md) error semantics · [A8 §6](appendices/A8-local-development.md) the verification loop · [23 §3.1](23-observability.md) pre-bound facilities
- External: *Effective Go* · Google Go Style Guide · `golangci-lint` · `go/analysis`

---

## Definition of done

**Every rule is either machine-enforced or on §17's checklist — nothing sits in the ambiguous middle where everyone assumes someone else is checking.**

Secondary bars:
1. §17 has ≤ 10 items, and item 7 keeps it there.
2. §18's six custom analyzers are a P1 deliverable, blocking before the first generated component merges.
3. §16.1's feedback loop is understood: a gate failing repeatedly on generated code means the *document* is ambiguous.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Enforcement-first policy ([ADR-0038]) with every rule declaring its gate; determinism as correctness rather than style; generated code held to identical rules with an ambiguity feedback loop; a seven-item review checklist with a size limit | Pending |
