# 27 — Conversation Behavior Framework

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W3
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [05](05-plugin-system.md), [06](06-ai-orchestrator.md), [08](08-planner.md), [09](09-tool-system.md)
> **Depended on by:** [11], [12], [14], [18], [19], [23], [24]
> **ADRs:** [ADR-0014] configuration · [ADR-0015] behavior framework · [ADR-0023] plan IR · [ADR-0024] bounded expression language
> **Last reviewed:** 2026-07-23

---

> **Implementation scope (P1).** The **behavior architecture ships complete** — the definition schema, all eight trigger types and eight influence types in the contract, the bounded condition language ([ADR-0024]), composition semantics, and the configuration class. **P1 implements the minimum engine the first consumer needs:** deterministic triggers (keyword, event, conversation context), four influences (instructions, capability filter, knowledge scope, escalation), and active/inactive lifecycle. Groups and parameters, staged rollout, A/B assignment, automatic suppression, second-pass triggers, and the deterministic short-circuit are specified and deferred ([ADR-0035]).

## 1. Purpose & scope

The Behavior Framework is the platform's **declarative customization layer**: how a consuming application steers AI conduct without writing a plugin, forking the platform, or asking us to learn their domain.

It exists under a constant tension it must not lose: **powerful enough to be worth using, constrained enough that it never becomes a programming language**. Principle 12 is not a caveat on this document — it is its hardest design requirement, and §3.4 and §3.12 are the structural answers.

**In scope:** the definition model · eight trigger types · the bounded condition language · eight influence types and where each is consumed · composition and conflict resolution · groups, inheritance, and parameters · lifecycle · rollout, experimentation, and automatic suppression · telemetry · domain agnosticism · the anti-programming-language guarantees.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| How the planner uses constraints | [08] |
| Capability resolution and tool selection mechanics | [05], [09] |
| Configuration transport, caching, staleness | [01 §3.12], [ADR-0014] |
| Anything requiring loops, branching, state, or domain logic | **A Workflow, Plugin, or Capability — never a Behavior** |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Behaviors bias, never decide ([ADR-0000 P20]) | Every influence is an *input constraint*. There is no execution hook and no post-generation interception |
| No tenant configuration ([ADR-0000 P19]) | The runtime persists **no** behavior definition. Only activations are recorded ([02 §3.3]) |
| Planner is the single reasoning engine ([08]) | Behaviors constrain the planner's inputs; they never plan, and never bypass planning |
| Not a business rules engine ([ADR-0000 NG7]) | §3.4's language is deliberately not Turing-complete |
| Capability ≠ Tool ([ADR-0000 P22]) | Capability filters apply at planning; tool preferences apply at execution (§3.5) |
| Everything bounded ([ADR-0000 P6]) | Behaviors per tenant, conditions per behavior, expression depth, activations per turn, evaluation latency |
| One tenancy model ([ADR-0000 P21]) | Nothing here varies by tenant cardinality |
| Domain-agnostic core ([ADR-0000 P1]) | The **schema** knows triggers and influences; it never knows what any value means |

---

## 3. Design

### 3.1 What a Behavior is

> **A Behavior is an exception layered on a working system, not a branch in a decision tree.**

| Not this | This |
|---|---|
| An intent, classified from input | A trigger that may match zero, one, or many times |
| A rule that determines the response | A constraint that shapes what the planner considers |
| A coverage target | An exception. **Zero matches is the normal, fully-functional case** |
| A place for business logic | A place for conduct steering |
| A hook that runs code | A declaration the planner reads |

**The removal test, restated as the framework's acceptance criterion:** remove every Behavior from a tenant. If the system still works — just less specifically — Behaviors are being used correctly. If anything breaks, that Behavior was business logic wearing configuration's clothes, and belongs in a plugin ([ADR-0000 P20], [01 I23]).

### 3.2 The definition model

A Behavior is tenant-owned configuration supplied through `ConfigurationProvider` ([ADR-0014], §3.13). The runtime validates it, resolves it, records its activation — and stores it never.

| Section | Contents |
|---|---|
| **Identity** | `id` (stable, tenant-scoped), `name`, `description` |
| **Version** | SemVer + content hash ([ADR-0000 V11]) |
| **Lifecycle** | State, rollout stage, experiment arm (§3.8, §3.9) |
| **Priority** | Integer; higher wins in conflicts (§3.6) |
| **Triggers** | One or more, of the eight types (§3.3) |
| **Conditions** | Optional bounded predicates (§3.4) |
| **Influences** | One or more, of the eight types (§3.5) |
| **Parameters** | Declared inputs with defaults, for reuse via groups (§3.7) |
| **Flags** | `safety_critical`, `exclusive`, `substitution_forbidden` |
| **Metadata** | Owner, tags, documentation link, change reason |

**Parameters are what make reuse possible without duplication.** A behavior declares typed parameters with defaults; a group supplies group-level values; a tenant overrides specific values. The *structure* is authored once (§3.7).

### 3.3 Trigger types

A trigger makes a Behavior a **candidate**. Triggers are independent predicates, not mutually exclusive buckets — several may match, and none matching is normal.

| # | Trigger | Matches on | Deterministic | Cost |
|---|---|---|---|---|
| 1 | **Semantic intent** | Embedding similarity between turn input and declared intent phrases, above a threshold | Yes, given a fixed index generation | One embedding + ANN query |
| 2 | **Keyword** | Literal or pattern match over normalized input | Yes | Negligible |
| 3 | **Event** | The run was triggered by an event of a declared type | Yes | Negligible |
| 4 | **Workflow state** | The run is in a declared workflow, at a declared node or state | Yes | Negligible |
| 5 | **Capability requirement** | The plan requires a capability matching a declared requirement shape | Yes | Negligible |
| 6 | **Conversation context** | Turn index, participant class, conversation tags, prior outcome | Yes | Negligible |
| 7 | **Time-based** | Time window, day, schedule, elapsed conversation duration | **Yes, given captured time** ([07 §3.7]) | Negligible |
| 8 | **Custom metadata** | Consumer-supplied request metadata matching a declared predicate | Yes | Negligible |

**Trigger 5 is evaluated at a second point.** Capability-requirement triggers cannot be evaluated before planning, because the requirements do not exist yet. Behaviors triggered this way are resolved in a **second pass** after decomposition, and may only contribute influences the planner has not yet consumed — capability filtering, tool preference, and escalation. This is stated explicitly because it is the one place the framework's single-pass model bends, and quietly allowing a second-pass behavior to inject instructions after prompt construction would be a silent ordering bug.

**Semantic triggers use embeddings computed at configuration resolution, not per turn** ([01 §3.13]). Trigger phrase embeddings are cached with the resolved behavior set and invalidated on configuration change.

**Time-based triggers read captured time**, never the wall clock directly, so a replayed run activates the same behaviors ([ADR-0000 P9]).

### 3.4 Conditions — a deliberately bounded language

> **The condition language is total, non-Turing-complete, and bounded by construction** ([ADR-0024]).

This is the structural half of principle 12. A configuration language that can loop, recurse, or hold state *is* a programming language regardless of what its documentation says, so the framework's answer is to make those things inexpressible.

#### 3.4.1 What the language has

| Construct | Notes |
|---|---|
| Field access | Over a **fixed, typed context schema** — turn, conversation, run, behavior parameters |
| Comparison | `=`, `≠`, `<`, `≤`, `>`, `≥` on typed values |
| Set membership | `in`, `not in` over literal sets |
| String predicates | `starts_with`, `ends_with`, `contains`, `matches` (bounded regex, no backtracking) |
| Boolean composition | `and`, `or`, `not` |
| Existence | `exists`, `is_empty` |
| Bounded arithmetic | `+`, `-`, comparison against literals. No division, no unbounded accumulation |
| Bounded quantification | `any_of` / `all_of` over a **collection with a declared maximum size** |

#### 3.4.2 What it deliberately does not have, and why

| Absent | Why its absence is the point |
|---|---|
| **Loops and iteration** | The single clearest line between configuration and code. Bounded quantification covers the legitimate cases |
| **Recursion** | Same |
| **User-defined functions** | Abstraction is how a config language becomes a library, then a codebase |
| **Variables and assignment** | State within an evaluation is a program |
| **Persistent state between activations** | A behavior that remembers is a stateful process. Memory is [11]'s job |
| **Side effects of any kind** | A condition that *does* something is not a condition |
| **External calls** | Would make evaluation non-deterministic, unbounded, and a security surface |
| **Unbounded regex** | Catastrophic backtracking is a DoS vector; the dialect excludes it |
| **Arbitrary numeric computation** | Calculation is domain logic |

**The guarantee this buys:** every condition **terminates in a number of steps bounded by its own syntax**, computable at validation time without evaluating it. Not "usually terminates" — the language has no construct capable of non-termination. Evaluation cost is knowable before execution, which is what makes the §3.4.3 budget enforceable.

#### 3.4.3 Complexity bounds

| Bound | Default | On breach |
|---|---|---|
| Expression depth | 8 | Validation rejects |
| Conditions per behavior | 16 | Validation rejects |
| Total expression nodes per behavior | 128 | Validation rejects |
| Quantified collection size | Declared, capped at 64 | Validation rejects |
| Regex length and complexity | Bounded dialect | Validation rejects |
| Evaluation cost per behavior | Computed statically from the above | Behavior not admitted |

**A behavior that needs more than these bounds is not a behavior.** The rejection message says so, and names Workflow, Plugin, or Capability as the correct home — because a rejection that only says "too complex" invites working around the limit rather than moving the logic.

### 3.5 Influences and where each is consumed

Eight influence types. Each is an **input constraint at a specific consumption point** — never a hook, never an interception.

| # | Influence | Consumed by | Consumption point | Composition rule |
|---|---|---|---|---|
| 1 | **AI instructions** | Planner, Prompt Construction | Planning, stage 9 | **Append**, in resolved order |
| 2 | **Capability filtering** | Capability Discovery ([08 §3.2]) | Before decomposition | **Intersect; deny beats allow** |
| 3 | **Knowledge source selection** | Knowledge Retrieval ([12 §8]) | Stage 7 | Union of includes, minus union of excludes |
| 4 | **Memory retrieval strategy** | Memory Operations ([11 §10]) | Stage 8 | Exclusive — highest priority wins |
| 5 | **Tool preferences** | **Tool Resolution** ([09 §3.6.1]) | **Execution, stage 13** | Ranking hint only; never a hard selection |
| 6 | **Response constraints** | Validator chain, Prompt Construction | Stages 9 and 12 | Exclusive — highest priority wins; ties are a validation error |
| 7 | **Escalation strategy** | Agent Runtime, approval gating ([09 §3.9]) | Wherever escalation is evaluated | **Union — any match applies** |
| 8 | **Budget preferences** | Cost Meter, planner budget allocation | Planning and execution | **Minimum wins — narrowing only** |

**Influence 5 is the one that needs care.** "Tool preference" cannot mean "use this tool," because that would put implementation selection into configuration and collapse [ADR-0000 P22]'s separation. It is a **ranking hint consumed at execution** — it reorders candidates that already fulfil the pinned capability. If the preferred tool is unhealthy, unavailable, or unauthorized, resolution proceeds without it and records that the preference could not be honoured.

**Narrowing is one-directional across every influence.** A behavior may remove a capability, shrink a knowledge scope, tighten an output contract, or lower a budget. **It may never add a capability the principal lacks, widen scope beyond tenant grants, or raise a budget** ([01 I25]) — the same rule that governs `ExecutionContext` derivation ([ADR-0000 P18]).

**No influence executes anything.** There is no influence type that invokes a tool, calls a model, writes memory, or emits an event. That is the framework's boundary against becoming an execution mechanism.

### 3.6 Composition and conflict resolution

Multiple Behaviors may activate. Resolution is **total, deterministic, and independent of definition order**.

**Ordering:** priority (descending) → trigger specificity (descending) → behavior ID (ascending).

The final tiebreak guarantees totality; specificity is computed from the trigger set — a behavior matching on three conditions is more specific than one matching on one.

| Situation | Resolution |
|---|---|
| Two behaviors append instructions | Both apply, in resolved order |
| Two behaviors filter capabilities | Intersect; **any denial wins** |
| Two behaviors set an exclusive influence at different priorities | Higher priority wins; the loser is recorded as **ignored, with the reason** (§3.10) |
| Two behaviors set an exclusive influence at **equal** priority | **Configuration validation error.** Both are dropped and the consumer is notified — never an arbitrary pick |
| A behavior would widen what another narrowed | The narrower wins. Widening is inexpressible |
| A `safety_critical` behavior conflicts with a non-critical one | Safety-critical wins regardless of priority |

**Equal-priority conflicts fail loudly rather than resolving arbitrarily.** An arbitrary pick would be deterministic but meaningless, and would hide a real authoring error until it produced a surprising result in production.

### 3.7 Groups, inheritance, and parameters

> **Reusable collections with tenant-specific overrides, without duplication.**

```mermaid
flowchart TB
    LIB["<b>Behavior Group: 'support-baseline'</b><br/><i>authored once, shared</i><br/>behaviors + parameter defaults"]
    G2["<b>Group: 'regulated-tier'</b><br/><i>stricter escalation, tighter budgets</i>"]

    T1["<b>Tenant A</b><br/>includes: support-baseline<br/>parameter overrides<br/>+ own behaviors"]
    T2["<b>Tenant B</b><br/>includes: support-baseline, regulated-tier<br/>disables: 2 behaviors<br/>+ own behaviors"]

    LIB --> T1
    LIB --> T2
    G2 --> T2

    T1 --> R1["<b>Flattened behavior set</b><br/><i>resolved deterministically,<br/>then composed per §3.6</i>"]
    T2 --> R2["<b>Flattened behavior set</b>"]

    style LIB fill:#e8f0fe,stroke:#1a73e8
    style G2 fill:#e8f0fe,stroke:#1a73e8
```

| Mechanism | Semantics |
|---|---|
| **Group** | A named, versioned collection of behaviors with parameter defaults |
| **Include** | A tenant includes zero or more groups, in a declared order |
| **Parameter override** | A tenant supplies values for a behavior's **declared** parameters |
| **Disable** | A tenant disables a specific behavior by ID |
| **Replace** | A tenant replaces a behavior by ID with its own full definition |
| **Add** | A tenant adds behaviors of its own |

#### 3.7.1 Two deliberate restrictions

**No field-level structural patching.** A tenant may override *declared parameters*, disable, or replace wholesale — it may not patch arbitrary fields of an inherited behavior. Field-level patching across an inheritance chain is precisely how configuration systems become unreadable: the effective definition exists nowhere, and understanding it requires mentally replaying a merge.

**Inheritance depth is one.** Groups do not include other groups. A tenant includes groups; groups contain behaviors. Nothing deeper.

Both restrictions cost some expressiveness. Both buy the property that **the effective behavior set is computable and displayable** — a consumer can always ask "what is actually active for this tenant?" and get a flat, complete answer rather than a merge trace.

**Flattening is deterministic:** groups in declared order, then tenant-level operations, then §3.6 composition. The flattened set is what the resolver caches and what telemetry reports.

### 3.8 Lifecycle

```mermaid
stateDiagram-v2
    [*] --> Draft: authored
    Draft --> Testing: validation passes
    Testing --> Draft: revision needed
    Testing --> StagedRollout: evaluation passes
    StagedRollout --> Active: rollout completes
    StagedRollout --> Testing: metrics regress
    StagedRollout --> Suppressed: threshold breach (§3.9.3)
    Active --> Suppressed: threshold breach
    Suppressed --> Active: consumer clears, or recovery
    Active --> Deprecated: replacement declared
    Deprecated --> Archived: no longer referenced
    Draft --> Archived: abandoned
    Archived --> [*]
```

| State | Runtime treatment |
|---|---|
| **Draft** | **Never resolved.** Not eligible under any condition |
| **Testing** | Resolved only for explicitly designated test principals or a shadow-evaluation path |
| **Staged rollout** | Resolved for the assigned percentage (§3.9.1) |
| **Active** | Resolved normally |
| **Suppressed** | **Runtime-side circuit break** (§3.9.3) — not resolved, consumer notified |
| **Deprecated** | Still resolved; activation emits a deprecation signal naming the replacement |
| **Archived** | Never resolved; retained by the consumer for audit |

**Lifecycle state lives in the definition**, which the consumer owns. The runtime reads it and honours it; it never changes it — except for `Suppressed`, which is a runtime-local override (§3.9.3).

### 3.9 Rollout, experimentation, and suppression

#### 3.9.1 Stateless assignment

Rollout percentage and experiment arm are assigned by a **deterministic hash** of `(subject identity, experiment identity, arm weights)`.

| Property | Consequence |
|---|---|
| **Sticky** | The same subject always lands in the same arm |
| **Stateless** | The runtime stores no bucket. Bucket state would be per-tenant per-subject configuration — exactly what [ADR-0000 P19] excludes |
| **Reproducible** | Assignment is recomputable from telemetry alone |
| **Overridable** | A consumer may assert an assignment for held-out cohorts |

#### 3.9.2 Evaluation metrics

Emitted per behavior, per version, per arm ([23]):

| Metric | Meaning |
|---|---|
| Activation rate | Fraction of eligible turns where it matched |
| Influence-application rate | How often each influence was actually consumed rather than lost to conflict |
| Plan outcome rate | Completed / degraded / failed for runs it influenced |
| Escalation rate | How often runs it influenced escalated to a human |
| Cost and latency delta | Versus the control arm |
| Validation-failure rate | Output constraint violations |
| **Consumer-supplied feedback** | Success signals the consumer asserts (§3.9.4) |

#### 3.9.3 Automatic suppression, and its P19 boundary

> **The runtime suppresses; the consumer rolls back.**

The runtime **cannot roll back a behavior** — it does not own the definition ([ADR-0000 P19]). What it can and does do is stop honouring one locally.

```mermaid
flowchart LR
    M["Metrics breach a<br/>configured threshold"] --> S["<b>Runtime suppresses</b><br/><i>behavior removed from<br/>resolution for this tenant</i>"]
    S --> E["Emit <code>behavior.suppressed</code><br/><i>with metric, threshold, window</i>"]
    E --> C["<b>Consumer decides</b><br/><i>roll back, revise, or clear<br/>the suppression</i>"]
    C -.->|"definition change"| M

    style S fill:#fff4e5,stroke:#e8710a,stroke-width:2px
    style C fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Aspect | Decision |
|---|---|
| Thresholds | Declared in the behavior; bounded by platform maxima |
| Window | Minimum sample size before suppression, to avoid reacting to noise |
| Effect | Local to the runtime, per tenant. The definition is untouched |
| Notification | Event + metric + a status readable via the API |
| Recovery | Consumer clears it, or a recovery probe window passes cleanly |
| Flapping | Exponential backoff; after N cycles, suppression requires an explicit consumer clear |

**This is the same shape as plugin quarantine** ([05 §3.4]) and deliberately so: the runtime protects itself locally and reports; the owner of the artifact decides what to do about it. Consistency here means one mental model for "the platform stopped using something of mine."

#### 3.9.4 Consumer-supplied feedback

Success is domain-specific and the runtime cannot judge it ([ADR-0000 P1]). Consumers report outcomes against a run ID through the public API; the runtime attributes them to the active behavior versions and arms. **The runtime aggregates a signal it does not interpret.**

### 3.10 Telemetry and explainability

Every resolution emits a structured record — including for behaviors that **did not** activate.

| Recorded | Why it matters |
|---|---|
| **Which behaviors matched, and which trigger fired** | The first debugging question |
| **Which conditions passed, and which failed** | "Why didn't my behavior fire?" is otherwise unanswerable |
| **Which influences were applied**, per influence type | An applied behavior whose influence was lost to conflict looks identical to one that fired correctly |
| **Which behaviors were ignored, and why** | Priority loss, policy denial, lifecycle state, suppression, equal-priority conflict |
| **Which planner inputs were modified** | Before/after on constraints, so the planner's input is attributable |
| Versions, hashes, arms | Reconstructability ([ADR-0000 §9.2 rule 4]) |
| Evaluation cost and latency | Budget compliance |

**Recording non-activation is unusual and deliberate.** In most rule systems, a rule that does not fire leaves no trace, which makes "why didn't it fire" the hardest question to answer. Here the resolver records evaluated-but-unmatched behaviors with the failing condition — bounded to the top N by priority to keep the record from growing with catalogue size.

All of it lands as `BehaviorActivation` nodes in the Execution Graph ([ADR-0021], [02 §3.3]).

### 3.11 Domain agnosticism

**The schema knows structure; it never knows meaning.**

| The platform's schema knows | The platform never knows |
|---|---|
| That a trigger has a type and a threshold | What the trigger phrase means |
| That an influence filters capabilities | What those capabilities do |
| That a condition compares a field to a value | What the field represents |
| That a knowledge source is scoped in | What is in it |

**A tenant may name their own capabilities, sources, and metadata fields inside their own behaviors.** That is their domain knowledge, in their configuration. The banned-noun CI gate ([ADR-0000 §4.1]) applies to **the platform's schema**, not to tenant data flowing through it — exactly as with `ExternalRef` ([02 §3.9]).

**The swap test:** take a tenant's complete behavior set, replace every capability ID, trigger phrase, and knowledge source with a different domain's, and the framework behaves identically. **No platform code changes.** If any does, domain knowledge has leaked into the schema.

### 3.12 The anti-programming-language guarantees

Principle 12 consolidated. Guarantees are split honestly into **structural** — enforced by construction — and **observational** — detected by metric and review.

#### Structural

| Guarantee | Mechanism |
|---|---|
| A behavior cannot loop or recurse | The language has no such construct (§3.4.2) |
| A behavior cannot hold state | No variables, no persistence between activations |
| A behavior cannot call out | No external-call construct |
| A behavior cannot execute | No influence type invokes anything (§3.5) |
| A behavior cannot escalate privilege | Narrowing is one-directional |
| A behavior cannot exceed bounded complexity | Static cost computed at validation (§3.4.3) |
| A single behavior cannot be a program | All of the above, together |

#### Observational

| Risk | Detector | Response |
|---|---|---|
| A **corpus** of behaviors encodes business logic in aggregate | Behavior count growth; activation-distribution entropy; coverage-shaped usage | [ADR-0000 §14.14] review trigger |
| Deterministic short-circuits replace reasoning | Short-circuit rate > 10% of turns | [ADR-0000 §14.14] |
| Behaviors become load-bearing for correctness | **The removal test** ([01 I23]) run in CI | [ADR-0000 §14.15] |

**The honest split:** §3.4 makes it structurally impossible for *one* behavior to be a program. It does **not** make it impossible for *five hundred* behaviors to collectively encode a decision tree — that remains observational, and is the framework's genuine residual risk. Naming the two separately is better than claiming a structural guarantee that only covers half the problem.

### 3.13 Configuration integration

| Aspect | Behaviour |
|---|---|
| Source | `ConfigurationProvider`, `behaviors` class ([01 §3.12.2]) |
| TTL / stale window | 5 min / 30 min |
| Degradation | Last-known-good, then the **empty set** — unless a definition is `safety_critical`, which fails closed |
| Validation | At resolution. Invalid definitions are **rejected individually**; the rest still apply |
| Pinning | The flattened set is pinned for the turn. A refresh never changes an in-flight turn |
| Embeddings | Trigger-phrase embeddings computed at resolution, cached, invalidated on change |
| Secrets | **Behaviors may not contain secrets.** Validation rejects fields marked secret in the schema |

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | The runtime **MUST NOT** persist a behavior definition | No repository exists ([02 §3.3]) | Schema review |
| I2 | The system **MUST** produce a correct turn with an empty behavior set | Planner requires no behavior input | **Removal test in CI** ([01 I23]) |
| I3 | The condition language **MUST NOT** admit loops, recursion, state, side effects, or external calls | Grammar excludes them | Grammar test; fuzzing for parser escapes |
| I4 | Every condition's evaluation cost **MUST** be statically computable | Total language | Validation test |
| I5 | Composition **MUST** be total and independent of definition order | ID tiebreak | Property test: shuffle order, assert identical result |
| I6 | No influence **MAY** widen a grant, scope, or budget | Composition narrows only | Property test; security suite |
| I7 | No influence type **MAY** execute anything | Influence taxonomy is closed | Contract test over all eight types |
| I8 | Equal-priority exclusive conflicts **MUST** be validation errors, not arbitrary picks | Resolver detects and rejects | Composition test |
| I9 | Behavior evaluation **MUST** complete within budget or yield the empty set | Resolver deadline | Latency test with a pathological set |
| I10 | Every turn **MUST** record activated behaviors, versions, hashes, and arms | Required in the `VersionSet` | Telemetry completeness check |
| I11 | Non-activation of evaluated behaviors **MUST** be recorded, bounded to top N | Resolver records with reasons | Telemetry test |
| I12 | Experiment assignment **MUST** be deterministic and stateless | Pure hash | Property test across processes and restarts |
| I13 | Inheritance depth **MUST NOT** exceed one | Group inclusion validated | Validation test |
| I14 | Only declared parameters **MAY** be overridden; no structural patching | Override API accepts parameters only | Validation test |
| I15 | `Draft` and `Archived` behaviors **MUST NEVER** be resolved | Lifecycle gate | Resolution test per state |
| I16 | Suppression **MUST** be runtime-local and **MUST NOT** modify the definition | No write path to the consumer | Contract test |
| I17 | The behavior **schema** **MUST NOT** contain a business-domain term | Banned-noun gate applies to the schema | CI, blocking |
| I18 | Behaviors **MUST NOT** contain secrets | Validation rejects secret-marked fields | Validation test |
| I19 | Capability-requirement triggers **MUST** only contribute influences not yet consumed | Second-pass resolver restricts the influence set | Ordering test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Behavior definition invalid | Schema/grammar validation | **Rejected individually**; the tenant's others still apply | One behavior | `behavior.invalid` — alerts the **consumer** |
| Complexity bound exceeded | Static cost computation | Rejected with a message naming Workflow/Plugin/Capability as the correct home | One behavior | `behavior.too_complex` |
| Evaluation exceeds latency budget | Resolver deadline | **Empty set**; turn proceeds on the baseline path | Specificity of one turn, never latency | `behavior.budget_exceeded` |
| Semantic trigger index unavailable | Embedding lookup failure | Semantic triggers no-match; the other seven types still work | Reduced specificity | `behavior.semantic_unavailable` |
| Equal-priority exclusive conflict | Composition | Both dropped; configuration validation error to the consumer | Those behaviors | `behavior.conflict_unresolvable` |
| Behavior metrics breach threshold | Evaluation window | **Suppressed** locally; consumer notified | That behavior, that tenant | `behavior.suppressed` |
| Suppression flapping | Cycle counter | Backoff; then requires explicit consumer clear | That behavior | Flap count |
| Behavior count grows without bound | Catalogue size | Bounded by policy; admission rejected past the cap | That tenant | Growth trend — **[ADR-0000 §14.14] review trigger** |
| Short-circuit rate climbs | Per-tenant metric | **No automated action** — a design-review trigger, not a runtime failure | Architectural | `behavior.shortcircuit_rate` > 10% |
| Removal test fails | CI | **Build fails.** A behavior has become load-bearing | Platform-wide correctness claim | CI failure |
| Tenant's whole behavior set fails validation | Configuration resolution | Empty set; turn proceeds on baseline; consumer alerted | That tenant's specificity | `behavior.set_invalid` |
| Group referenced but unavailable | Flattening | Tenant's own behaviors still apply; group's do not; recorded | Partial specificity | `behavior.group_missing` |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: a bounded declarative language, eight triggers, eight input-only influences, groups with parameters, stateless experimentation

**Gains:** consumers customize conduct without code or deploys; conduct becomes a versioned, testable, A/B-able artifact; the runtime stays domain-agnostic; a single behavior is structurally incapable of being a program.

**Costs:** the bounded language will feel limiting, and the limits will be tested constantly; a second configuration surface for consumers to learn and operate; behavior resolution adds latency to every turn; groups-with-parameters is less flexible than free-form inheritance.

**Accepted risks:** the aggregate risk (§3.12) is real and only observationally detected. A determined consumer can encode a decision tree across many small, individually-valid behaviors, and no structural check catches that. **This remains the framework's genuine residual risk**, and the honest response is that it is detectable and reviewable, not preventable.

### Rejected: a general-purpose expression language

**What it offered:** far more expressive conditions; consumers would not hit limits; no rejections to explain; a familiar authoring experience.

**Why rejected:** it *is* a programming language, and would become one in practice within two quarters — with none of the tooling, testing, or review discipline real code gets, running inside our latency budget, authored by people who do not think of themselves as writing code. Debugging a production incident caused by a config expression nobody can test is a worse failure mode than a rejected behavior.

**What would change our mind:** if the bounded language's rejections cluster around a few legitimate patterns, the answer is **new bounded constructs for those patterns** — not general expressiveness.

### Rejected: behaviors that can execute

**What it offered:** enormous power and an obvious ask — "when X, always call Y first." Consumers will request it.

**Why rejected:** it makes behaviors an execution mechanism, bypassing the planner, the policy gate, budget accounting, and capability authorization. Every safety property the platform holds is enforced on the execution path; a behavior that executes would route around all of them. It also collapses [ADR-0000 P20]: a behavior that acts is deciding, not biasing.

**What would change our mind:** nothing. The legitimate version of the request is a capability filter plus an instruction, which biases the planner strongly toward Y without bypassing anything.

### Rejected: field-level inheritance patching

**What it offered:** maximum reuse — override any field of any inherited behavior, no duplication anywhere.

**Why rejected:** the effective definition would exist nowhere. Understanding what is actually active would mean mentally replaying a merge across a group chain, which is how configuration systems become unmaintainable. Parameters give the reuse that matters with a flat, displayable result.

**What would change our mind:** if parameters prove insufficient for real reuse patterns, **richer parameter types** — structured, list-valued — before structural patching.

### Rejected: runtime-owned automatic rollback

**What it offered:** genuinely automatic recovery — a bad behavior reverts without human involvement.

**Why rejected:** the runtime does not own the definition ([ADR-0000 P19]). Rolling back would mean writing to the consumer's configuration store, which inverts the ownership boundary the platform is built on. Suppression achieves the protective effect while leaving ownership intact.

**What would change our mind:** nothing about ownership. If suppression proves insufficiently prompt, the answer is faster detection windows.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New behavior** | Author, validate, stage, activate | Within complexity bounds |
| **New behavior group** | Author a collection with parameter defaults | Depth one; no nested groups |
| **New trigger type** | Implement the bounded trigger contract | **ADR required.** Must be deterministic and evaluable within budget |
| **New influence type** | Extend the taxonomy with a declared consumption point and composition rule | **ADR required.** Must be narrowing-or-additive-input only. **Never an execution hook** |
| **New condition construct** | Extend the grammar | **ADR required.** Must preserve totality and static cost computability |
| **New evaluation metric** | Extend §3.9.2 | Additive |

**Deliberately not extensible:** the language's totality, the prohibition on execution, one-directional narrowing, inheritance depth, stateless assignment, and the removal test. These are what keep this a configuration layer.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | Are the §3.4.3 complexity bounds right? They are proposals, not measurements | Too tight pushes legitimate steering into plugins; too loose erodes [ADR-0024] | Platform + TNT AI CRM | Validated in P2 |
| Q2 | Should the deterministic short-circuit exist at all? (inherited [01 Q11]) | **Decides whether P20 has a structural guarantee or only an observational one** | Platform + first consumer | [ADR-0015], before P2 |
| Q3 | Are trigger-phrase embeddings computed by the runtime or supplied pre-computed by the consumer? (inherited [01 Q10]) | Runtime-computed couples trigger matching to our embedding model and costs on every config refresh | Platform | [12 §6] |
| Q4 | Is a hard per-tenant behavior cap needed at launch, or is the growth metric sufficient? (inherited [01 Q12]) | A soft limit relies on someone noticing; a hard cap may block a legitimate large tenant | Platform | Settle in P2 |
| Q5 | Should second-pass (capability-requirement) triggers exist at all, given they complicate the single-pass model? | Removing them loses genuinely useful steering; keeping them is an ordering complexity that will confuse authors | Platform | Settle before P1 |
| Q6 | How is "why didn't my behavior fire?" surfaced to consumers — API, telemetry export, or a debug mode on a run? | Without a good answer, authoring is trial-and-error and adoption suffers | Platform + [23] | [23 §11] |

**Q2 is the one that matters most.** Everything else tunes the framework; Q2 decides whether principle 12 has structural teeth or rests on a metric and a review.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.11), P6 (§3.4.3), P8 (§3.13), P18 (§3.5), P19 (§3.9.3), P20 (§3.1), P22 (§3.5), NG7, V11, §14.14–15
- [ADR-0014] configuration · [ADR-0015] behavior framework · [ADR-0023] plan IR · [ADR-0024] bounded expression language
- [01 §3.13] architectural placement · [02 §3.2.2] behavior vocabulary · [06 §3.4] pipeline stages · [08 §3.2] resolution order · [09 §3.6.1] tool resolution
- Forward: [11 §10] memory strategy · [12 §8] knowledge scoping · [18 §3] policy interaction · [23 §11] behavior observability · [24] removal test
- External: feature-flag and experimentation platforms · total functional languages · Kubernetes admission policy (CEL) as a bounded-language precedent

---

## Definition of done

**The removal test is an automated check**: the full integration suite passes with every Behavior disabled ([01 I23]).

Secondary bars:
1. Two engineers given §3.6 independently produce identical composition results for an adversarial behavior set.
2. §3.5 contains no influence type capable of widening a grant, scope, or budget, or of executing anything.
3. §3.4's language is provably total — the grammar admits no non-terminating expression — and §3.12 states honestly which guarantees are structural and which are observational.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.1 | 2026-07-23 | P1 implementation scope recorded: architecture complete, minimum engine implemented ([ADR-0035]) | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the bounded condition language ([ADR-0024]), eight triggers, eight input-only influences with declared consumption points, groups with parameters, six-state lifecycle, stateless experimentation with runtime-local suppression, and non-activation telemetry | Pending |
