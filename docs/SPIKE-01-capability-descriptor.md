# SPIKE-01 — Capability Descriptor Validation

> **Status:** ✅ **AGREED 2026-07-23** — locked. Any change from here invalidates the pre-registration and must be recorded as an amendment with justification.
> **Amendments:** [A-01](#amendment-a-01--m2-interpretation-locked) — M2 interpretation clarified, 2026-07-23. **No threshold changed.**
> **Date:** 2026-07-23
> **Gate:** The final gate before implementation ([ARCHITECTURE-REVIEW R2], [A6 §7])
> **Validates:** [A6] — and through it [ADR-0000 P17] and [ADR-0000 §3.2]'s thesis
> **Owner:** Platform (design) + domain authors (execution)

---

## 0. Agreed parameters

Locked by the product owner, 2026-07-23. **These were fixed before any data existed.**

| Parameter | Value |
|---|---|
| **Domain A** | **CRM / Sales** |
| **Domain B** | **Healthcare / Clinical Operations** |
| Domain selection rationale | Deliberately unrelated ecosystems — different vocabulary, different operations, different regulatory posture. A schema that works across both is strong evidence of domain-agnosticism |
| **Goals per domain** | **100** (200 total) — §11's recommendation accepted |
| **Split** | **40 dev / 60 holdout**, stratified per §7.2 |
| Descriptors per domain | 25–30 |
| Models | Two, different providers |
| Success criteria | §3, unchanged |
| Decision table | §13, agreed **before** results |
| Failure response | §13.1 — **never** admit capability names to the planner |

**On the sample size:** the product owner accepted §11's finding and chose the stronger option. With 60 holdout goals per domain the 95% CI on top-1 is ≈ ±10 pp, so the verdict may use *"validated"* language rather than *"no evidence of fundamental failure."*

---

## 1. What this document is

A **pre-registration**: hypothesis, method, thresholds, analysis, and decision rule, all fixed **before** any result exists.

The reason is blunt. This spike tests the platform's central assumption, the platform team designed the thing being tested, and a great deal of work now depends on a favourable answer. Those three facts together are exactly the conditions under which an experiment gets rationalized. **Fixing the criteria in advance is the only defence, and it only works if this document is agreed before execution begins.**

### 1.1 What I can produce, and what I cannot

| Deliverable | Status |
|---|---|
| Pre-registration, method, thresholds, analysis plan | **This document** |
| Descriptor authoring brief and template (§6) | **This document** |
| Goal-set construction method (§7) | **This document** |
| Harness specification (§8) | **This document** |
| Results template with pre-declared analysis (§9) | **This document** |
| **Authoring 50–60 real descriptors per domain** | **Requires domain authors** — [A6 §7.2] requires they are *not* the platform team, and that constraint is load-bearing (§4.2) |
| **Authoring and labelling the goal sets** | Requires domain authors |
| **Running the harness against live models** | Requires credentials and spend (§12) |

**I am not able to run this spike, and neither is anyone who designed the descriptor schema.** §5 explains why that separation is the experiment's most important design feature.

---

## 2. Hypothesis

> **H:** Given descriptors conforming to [A6 §4], a planner selects the correct capability for a realistic goal **without ever seeing a capability name**, at production-usable accuracy, in a domain the platform team does not know — and accuracy does not collapse when the catalogue grows or when a second unrelated domain is added.

**H₀ (what failure looks like):** selection accuracy is materially below the thresholds in §3, **or** degrades sharply as the catalogue grows, **or** the structured schema performs no better than a free-text description (§10.4's ablation).

---

## 3. Pre-registered success criteria

From [A6 §7.3]. **These are commitments. Moving one after seeing results invalidates the spike.**

| # | Metric | Threshold | Measured on |
|---|---|---|---|
| M1 | **Top-1 accuracy** | **≥ 80%** | Holdout, merged catalogue |
| M2 | **Top-3 accuracy — presented set** (see [A-01](#amendment-a-01--m2-interpretation-locked)) | **≥ 95%** | Holdout, merged catalogue |
| M3 | **Unanswerable detection** | **≥ 90%** correctly returning "none" | Holdout |
| M4 | **Cross-domain confusion** | **≤ 2%** selecting from the wrong domain | Holdout, merged catalogue |
| M5 | **Chaining accuracy** | **≥ 75%** on multi-step goals | Holdout |
| M6 | **Degradation, single → merged** | **≤ 5 points** top-1 | Holdout |
| M7 | **Hallucinated capability rate** | **0%** — structurally expected | All conditions |

**M7 should be zero by construction** ([A6 §8]: the model sees opaque handles, never identifiers). **A non-zero M7 is not a quality finding — it is a bug in the harness or the presentation layer**, and must be fixed before other results are interpreted.

### 3.0 M2 is measured on the presented set

**Locked by [Amendment A-01](#amendment-a-01--m2-interpretation-locked).** M2 asks whether an acceptable capability appeared in the **top 3 of the candidate set presented to the model** — a measure of retrieval and ranking.

A second reading exists — whether an acceptable capability appeared in the **model's own first three answers** — and is reported as **M2b, a diagnostic only**. It carries no threshold and takes no part in §13's decision table.

### 3.1 The criteria are conjunctive

**All seven must pass.** Partial success is analysed under §13's outcome table, not averaged into a verdict.

---

## 4. Threats to validity, and the countermeasures

The part most easily skipped, and the part that determines whether the result means anything.

| # | Threat | Why it is likely here | Countermeasure |
|---|---|---|---|
| T1 | **Descriptor authors write to the goals** | If one person writes both, descriptors encode the goals' phrasing | **Strict separation** (§5). Descriptor authors never see the goal set |
| T2 | **Goal authors write to the descriptors** | Goals phrased in descriptor vocabulary are trivially matchable | Goal authors never see descriptors. Goals derive from **real user phrasing**, not from the catalogue |
| T3 | **Ground truth labelled after seeing output** | The most common way an experiment passes | Labels are committed and **hashed before any run** (§7.4) |
| T4 | **Prompt tuning until it passes** | The presentation prompt can be iterated to overfit | **Dev/holdout split** (§4.1). Tuning on dev only; holdout evaluated **once** |
| T5 | **Thresholds adjusted after results** | Rationalization | This document, agreed in advance |
| T6 | **Single-model results generalized** | Measures the model, not the schema | **Two models minimum**, from different providers (§8.3) |
| T7 | **Goal set unrepresentatively easy** | Selecting goals that work | Fixed distribution declared in advance (§7.2) |
| T8 | **Platform-team domain knowledge leaks** | We would unconsciously pick domains we understand | Domains chosen by the product owner; authors are domain practitioners |
| T9 | **Small-sample overconfidence** | 50 goals cannot distinguish 75% from 85% | **§11 — stated openly, with a sample-size recommendation** |

### 4.1 Dev / holdout split

Standard practice, and the countermeasure to T4 — the sneakiest failure mode, because iterating a prompt until accuracy crosses 80% proves only that you can overfit.

| Split | Size per domain | Use |
|---|---|---|
| **Dev** | 40 goals | Harness debugging, presentation-prompt iteration, ablation exploration. **Unlimited runs** |
| **Holdout** | **60 goals** | **Evaluated once, at the end, with everything frozen.** Reported as the result |

**Every holdout run is recorded**, including any that were not intended as final. If the holdout is evaluated more than once, that fact is reported alongside the numbers, and the result is downgraded to indicative.

### 4.2 Why descriptor authors must not be the platform team

[A6 §7.2] states it; it is worth saying why, because it will be inconvenient.

We designed the schema. We know what `semantics`, `effects`, and `disambiguation` are *for*. A descriptor written by us would be an unusually good descriptor — and the platform's thesis is not *"can experts using this schema achieve selection?"* It is **"can a domain practitioner, following the authoring brief, achieve selection?"**

Only the second question predicts what happens when a real plugin author writes a real catalogue.

---

## 5. Roles and separation of duties

| Role | Who | Sees | Never sees |
|---|---|---|---|
| **Descriptor authors** (2, one per domain) | Domain practitioners, **not the platform team** | The authoring brief (§6), the [A6] schema | **The goal sets**, other domains' descriptors, results before submission |
| **Goal authors** (2, one per domain) | Domain practitioners; **may be the same people, but must author goals first** | Real user phrasings, task inventories | **The descriptors** |
| **Ground-truth labellers** | Domain practitioners | Descriptors **and** goals, after both are frozen | Any harness output |
| **Harness operator** | Platform | Everything except ground truth during dev runs | — |
| **Adjudicator** | **Product owner** | Everything, after holdout | — |

**If goals must be authored before descriptors** — the safer ordering, since it prevents T2 entirely — say so and §5 reorders. The reverse ordering is acceptable only with strict information separation.

---

## 6. Artifact 1 — the descriptor authoring brief

What a domain author receives. **They receive this and [A6 §3–§5], and nothing else.**

### 6.1 The task

> Write 25–30 capability descriptors for the operations your system performs, following the template. **You will not be told what questions the system will be asked.** Write descriptors that would let someone who knows nothing about your domain understand *what each capability does and when to choose it over a similar one* — without ever seeing its name.

### 6.2 The rules given to authors

| Rule | Stated to authors as |
|---|---|
| One capability, one action | *"If your description needs 'and', it is two capabilities."* |
| Behaviour, not implementation | *"Describe what happens, not how. No table names, no endpoints, no status codes."* |
| Choose the closest action verb | *"Pick from the 20. If none fits, your capability probably does too much — split it and tell us."* |
| Reuse effect symbols | *"If two capabilities work with the same thing, use the same symbol. Exact spelling matters."* |
| Disambiguate siblings | *"If two of your capabilities could be confused, say when to use each — **without naming the other**."* |
| Realistic examples | *"Use inputs and outputs that look like real ones. Redact anything sensitive."* |
| **Do not optimize for a test** | *"Write these as you would for a real integration. You are not being scored."* |

### 6.3 Template

```yaml
action:      # one of the 20 [A6 §3.1]
object:      # what it acts on — your term, namespaced: yourdomain.thing
qualifiers:  {}    # optional refinements

effects:
  requires:  []    # what must exist first, as namespaced symbols
  produces:  []    # what becomes available afterwards

side_effect_class:  # read | write | destructive | external_effect
idempotent:         # true | false

summary:      # ONE sentence, ≤200 chars: what it does, for whom, when
description:  # one paragraph, ≤1000 chars: behaviour, constraints, what it returns

disambiguation:      # REQUIRED if a sibling shares action+object
  use_when:     []
  do_not_use_when: []

input_schema:  {}
output_schema: {}
examples:      []   # 2–5 realistic pairs
```

### 6.4 Worked example

**Deliberately in a third domain** — a document library — so it teaches the form without contaminating either test domain.

```yaml
# ---------- Capability A ----------
action: retrieve
object: library.document
effects:
  requires: []
  produces: [library.document]
side_effect_class: read
idempotent: true
summary: >
  Returns the full content and metadata of one document, given its
  catalogue identifier.
description: >
  Fetches a single document by its exact catalogue identifier and returns
  its current published version with full text and metadata. Fails if the
  identifier does not exist or the document has been withdrawn. Does not
  search, and does not return earlier versions.
disambiguation:
  use_when:
    - "the exact catalogue identifier is already known"
    - "the full text is needed, not a summary or a match snippet"
  do_not_use_when:
    - "matching by title, author, or subject rather than identifier —
       use the capability that searches the catalogue instead"
    - "an earlier revision is required"
examples:
  - input:  { document_id: "LIB-2024-0113" }
    output: { title: "…", content: "…", published_at: "…" }

# ---------- Capability B — the near-duplicate that makes disambiguation matter ----------
action: search
object: library.document
effects:
  requires: []
  produces: [library.document_match]
side_effect_class: read
idempotent: true
summary: >
  Finds documents matching a query over titles, authors, and subjects,
  returning ranked matches with snippets.
description: >
  Searches the catalogue and returns ranked matches with a short snippet
  each, not full content. Returns an empty list when nothing matches;
  never fails for a no-match query.
disambiguation:
  use_when:
    - "the identifier is unknown and the document must be found by attributes"
    - "several candidates are acceptable and will be narrowed later"
  do_not_use_when:
    - "the exact identifier is already known — retrieving directly is
       cheaper and returns full content"
    - "full document text is required in the result"
```

**Note what the example teaches and why:**

| Feature | Why it is in the example |
|---|---|
| A and B share `object`, differ in `action` | The commonest near-duplicate shape |
| Different `produces` symbols — `document` vs `document_match` | **Chaining depends on this distinction.** A capability needing full content requires `document`, and cannot be satisfied by a match |
| `disambiguation` describes the sibling, never names it | [A6 §3.4.1]; validation rejects a name |
| Failure behaviour stated in `description` | *"Fails if…"* and *"never fails for…"* are selection signals |

---

## 7. Artifact 2 — the goal set

### 7.1 What a goal is

A realistic user or system request, phrased as it would actually arrive — **not phrased in descriptor vocabulary**.

| Good | Bad |
|---|---|
| *"What did we agree with them last quarter?"* | *"Retrieve the agreement document by identifier"* |
| *"Can someone look at this before it goes out?"* | *"Invoke the approval capability"* |

**Bad goals are goals written by someone who has seen the descriptors** (T2).

### 7.2 Required distribution

Fixed in advance so the set cannot be unrepresentatively easy (T7). Per domain, 100 goals:

| Class | Count | Purpose |
|---|---|---|
| **Direct** — one obvious capability | 35 | Baseline |
| **Near-duplicate** — two plausible capabilities | **25** | **Tests `disambiguation`; the hardest and most realistic class** |
| **Multi-step** — needs 2–4 chained | 20 | Tests `effects` (M5) |
| **Unanswerable** — no capability serves it | 15 | Tests M3 — fabrication is worse than failure |
| **Ambiguous** — underspecified; clarification is the right answer | 5 | Tests that the planner does not guess |

Split 40 dev / 60 holdout, **stratified** so each split holds the same proportions.

### 7.3 Ground truth

| Element | Rule |
|---|---|
| **Acceptable set** | One or more capabilities that would be **correct**, not merely plausible |
| **Preferred** | One, where a best answer exists |
| **Unanswerable** | Explicitly labelled `none` |
| **Multi-step** | The acceptable chain(s), as ordered sets |
| Labeller disagreement | Two labellers; disagreements **discussed and resolved before freezing**, and the disagreement rate reported (§9) |

**Allowing an acceptable *set* rather than one answer is deliberate.** Real goals often have more than one correct capability, and scoring against a single arbitrary choice would understate accuracy in a way that looks like a schema failure.

### 7.4 Freezing

Before any run: descriptors, goals, and labels are committed, and their **content hashes recorded in the results document**. A post-hoc label change is then detectable rather than invisible.

---

## 8. Artifact 3 — the harness

### 8.1 What it does

```mermaid
flowchart LR
    G["Goal"] --> F["<b>1 · Structural filter</b><br/><i>action · object · effects ·<br/>side-effect class</i><br/>[A6 §8]"]
    F --> R["<b>2 · Semantic rank</b><br/><i>embed summary + description +<br/>disambiguation + examples</i>"]
    R --> P["<b>3 · Present top-N</b><br/><i><b>opaque handles only</b> —<br/>never identifiers</i>"]
    P --> M["<b>4 · Model selects</b><br/><i>one, several, or none</i>"]
    M --> S["<b>5 · Score</b><br/><i>against frozen ground truth</i>"]

    style P fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

**The harness is the [A6 §8] selection path, isolated.** It is not a planner — no decomposition, no budgets, no policy. Adding those would confound the result with planner quality.

### 8.2 Required properties

| Property | Why |
|---|---|
| **Never presents an identifier** | [A6 §8]. Opaque handles only. **M7 verifies it** |
| Deterministic given a fixed model output | Re-runnable; failures reproducible |
| Records everything | Prompt, candidates, scores, selection, latency, tokens — for post-hoc analysis without re-running |
| **Presentation prompt is versioned and frozen before holdout** | T4 |
| Runs the same code across conditions and ablations | Otherwise conditions are not comparable |
| Reports per-goal, not just aggregates | §9's error analysis needs individual cases |

### 8.3 Conditions

| Dimension | Values |
|---|---|
| Catalogue | (a) single domain · (b) **merged, both domains** |
| Model | **Two, different providers** (T6) |
| Ablation | Full schema, plus the five in §10 |
| Repetitions | 3 per goal at temperature 0; variance reported |

---

## 9. Artifact 4 — the results report

**The results report is a standalone artifact: [SPIKE-01-RESULTS.md](SPIKE-01-RESULTS.md).** Its structure was locked on 2026-07-23, **before any data existed**, for the same reason this pre-registration was: a document whose sections are fixed in advance cannot select what it reports.

It is deliberately separate from the architecture documentation — it must stand on its own as an auditable record, readable by someone who has only it and this pre-registration.

| Its section | Contains |
|---|---|
| §1 | **Integrity attestation** — eleven factual claims about how the experiment was run, with deviations recorded rather than corrected |
| §2 | Provenance hashes — the audit anchor |
| §3 | The pre-registered criteria, restated verbatim, with outcomes |
| §4 | Confidence intervals, and the verdict-language rule that follows from n |
| §5–§7 | Results by goal class, condition comparison, ablations |
| §8 | **Authoring observations** — human-authored, and the finding a pass/fail number hides |
| §9 | Every failure individually, plus clustering analysis |
| §10–§11 | Adjudicated verdict against §13, and consequent actions |

The sketch below is retained as the machine-generated core:

```markdown
# SPIKE-01 Results

## Provenance
descriptors_hash · goals_hash · labels_hash · harness_version · prompt_version
holdout_evaluation_count:  <MUST be 1>
labeller_disagreement_rate: <%>

## Primary — holdout, merged catalogue
| Metric | Threshold | Model A | Model B | Pass? |
| M1 top-1                | ≥80% |  |  |  |
| M2 top-3                | ≥95% |  |  |  |
| M3 unanswerable         | ≥90% |  |  |  |
| M4 cross-domain         | ≤2%  |  |  |  |
| M5 chaining             | ≥75% |  |  |  |
| M6 degradation          | ≤5pp |  |  |  |
| M7 hallucination        | 0%   |  |  |  |

## By goal class
| Class | n | Top-1 | Top-3 |
| direct · near-duplicate · multi-step · unanswerable · ambiguous |

## Ablations (dev split, Model A)
| Variant | Top-1 | Δ vs full | Interpretation |

## Error analysis — EVERY holdout failure
| Goal | Expected | Selected | Category | Note |
Categories: wrong-sibling · wrong-domain · missed-chain ·
            fabricated-need · over-refusal · harness-defect

## Descriptor authoring observations
- Verbs authors could not find a fit for
- Capabilities they wanted to split
- Symbols that near-duplicated
- Time to author 25 descriptors
- Which template field they found hardest

## Statistical note
Holdout n=<>; 95% CI on top-1 = ±<>pp (§11)

## Verdict
Per §13's table, with the outcome row stated explicitly.
```

**Recording every holdout failure individually matters more than the aggregate.** A 78% top-1 caused by one systematically mis-authored capability is a different finding from 78% spread evenly — the first is an authoring-brief fix, the second is a schema problem.

**The authoring observations section is the second most valuable output.** If authors could not find a verb, `disambiguation` was hard to write, or symbols drifted, those are [A6] defects that a pass/fail number would hide entirely.

---

## 10. Ablations

Run on **dev only**, single model. Each answers a specific question about whether a schema field earns its authoring cost.

| # | Ablation | Question | If Δ is small |
|---|---|---|---|
| A1 | Remove `disambiguation` | Does it improve near-duplicate selection? | **Drop the mandatory requirement** — [A6 §5.4] is authoring burden for nothing |
| A2 | Remove `effects` | Is symbolic chaining doing work, or is the model chaining from text? | Simplify [A6 §3.2] |
| A3 | Remove `examples` | Do exemplars pull weight in the embedding? | Reduce to optional |
| A4 | **Free-text only** — a paragraph per capability | **[A6 §2.1]'s comparison, run rather than argued** | **The structured schema is not earning its cost. Simplify substantially** |
| A5 | Structural filter disabled | How much does deterministic narrowing contribute? | Reconsider [A6 §8]'s ordering |

**A4 is the honest one.** If a free-text paragraph matches a structured schema plus a 20-verb vocabulary plus symbolic effects, then [A6] is over-engineered and should be cut down — and that would be a genuinely good outcome, discovered cheaply.

---

## 11. Statistical power — stated plainly

**[A6 §7.2] proposed 50 goals per domain. That is not enough to measure what §3 claims to measure.**

| Holdout n | 95% CI on a top-1 of 80% | Can distinguish |
|---|---|---|
| 30 | **±14 pp** | 80% from ~50%. Nothing finer |
| 50 | ±11 pp | 80% from ~60% |
| **60** | **±10 pp** | 80% from ~65% |
| 100 | ±8 pp | 80% from ~70% |

**Consequence:** with 60 holdout goals per domain, a measured 78% cannot be reliably distinguished from a true 85% or a true 70%.

| What this spike **can** decide | What it **cannot** |
|---|---|
| Is the approach **fundamentally broken**? (a true 50% would be unmistakable) | Is it 78% or 85%? |
| Do descriptors work **across unrelated domains**? | Precise per-domain accuracy |
| Does accuracy **collapse** when the catalogue merges? | Small degradations |
| Does the structured schema beat free text? (if the gap is large) | Small differences between schema variants |

**Recommendation: 100 goals per domain, 40 dev / 60 holdout** — §7.2's distribution. That is 200 goals total, which is real authoring work and is the reason for stating this rather than quietly using 50.

**If 100 is not feasible**, the spike remains worth running as a **"is this fundamentally broken?"** test, and §13's verdict language must be weakened accordingly: *"no evidence of fundamental failure"* rather than *"validated at 80%."* **That is a materially weaker claim and the freeze decision should reflect it.**

---

## 12. Cost and effort

| Item | Estimate |
|---|---|
| Model calls: 2 domains × 2 conditions × 100 goals × 3 reps × 2 models | ~2,400 |
| Ablations: 5 × 80 dev goals × 3 reps × 1 model | ~1,200 |
| Embedding calls | ~1,000 |
| **Total spend** | **Low — tens of dollars, not hundreds** |
| Descriptor authoring | ~1 day per domain author |
| Goal authoring + labelling | ~1.5 days per domain |
| Harness build | ~2 days |
| Execution + analysis | ~2 days |
| **Elapsed** | **1.5–2 weeks**, mostly waiting on domain authors |

**The spend is negligible; the constraint is domain-author availability.** Worth scheduling their time before the harness is built, since it is the long pole.

---

## 13. Decision protocol

The adjudicator (product owner) applies [A6 §7.5]'s table to the frozen results.

| Outcome | Verdict | Next |
|---|---|---|
| **All seven pass** | **H holds** | Freeze [A6] as v1.0 approved. **Freeze the architecture.** Begin implementation |
| M1 low, M2 high | Ranking weak, candidates right — **not a schema failure** | Proceed; improve ranking ([08 Q1]). Note it in the freeze |
| M4 high | Descriptors too generic | **Tighten [A6 §5] authoring rules; re-author; re-run.** Schema change, not planner change |
| M5 low | Symbolic chaining not working — likely inconsistent symbols | Strengthen [A6 §5.3] and §6's advisory checks; re-run |
| M6 steep | Does not scale to real catalogues | **Serious.** Revisit presentation ([05 §3.3.3]) before the schema |
| M7 non-zero | **Harness or presentation bug** | **Fix and re-run.** Not a finding |
| **A4 shows free text matches** | Structure not earning its cost | **Simplify [A6].** A good outcome |
| **All variants fail** | **[ADR-0000 §3.2] is falsified** | **[A6 §7.6]'s pre-decided path** — escalate to an ADR. **Do not let the planner see names** |

### 13.1 The one rule that matters under pressure

> **If the spike fails, the response is never "let the planner see capability names."**

[A6 §7.6] fixed the alternatives in advance — enrich the descriptor, change the presentation strategy, or accept the reduced claim that the platform is domain-agnostic in architecture but requires per-domain descriptor tuning.

**The third is survivable and honest.** It would mean [ADR-0000 §3.2]'s thesis holds structurally but costs more per domain than [00] claims — a material change to the adoption story that gets **written down**, not absorbed.

---

## 14. What the spike produces beyond a verdict

Worth stating, because it changes the cost/benefit even if the answer is a clean pass:

| Output | Reused as |
|---|---|
| 50–60 real descriptors across two domains | **The first conformance fixtures** for [05]'s registry and [08]'s planner |
| 200 labelled goals | **The first golden set** for the eval harness ([24 §6]) — and [12 Q2] flagged golden-set maintenance as an unowned dependency, so this seeds it |
| The harness | The basis for planner regression testing ([24 §6]) |
| Authoring observations (§9) | Direct input to [A6 §5]'s brief and [05 §3.11]'s SDK |
| A calibrated presentation prompt | Directly reusable in [08 §3.2]'s discovery step |

**None of this is throwaway.** Even a clean pass leaves the platform with fixtures, a golden set, and a harness it would otherwise have to build during implementation.

---

## 15. Pre-execution checklist

Every box ticked before the first model call:

- [x] **This document agreed by the product owner, unchanged thereafter** — 2026-07-23
- [x] **Two domains selected** — CRM/Sales and Healthcare/Clinical Operations (§0)
- [ ] **Domain authors identified; not the platform team** (§4.2) — ⚠️ **BLOCKING, see §18**
- [ ] Authoring order decided: goals-first (safer) or descriptors-first with strict separation (§5)
- [x] **Goal count decided: 100 per domain** (§0)
- [ ] Harness built, its own tests passing
- [ ] Presentation prompt frozen and versioned
- [ ] Two models chosen, different providers
- [ ] Descriptors, goals, labels committed and **hashed**
- [ ] Dev/holdout split made and stratified
- [x] **Adjudicator agrees to §13's table before seeing results** — 2026-07-23

---

## 18. Execution status and the blocking constraint

| Step | Status |
|---|---|
| Pre-registration agreed | ✅ §0 |
| Domains selected | ✅ §0 |
| Goal count and split fixed | ✅ §0 |
| **Descriptor authoring packet** | ✅ [spike/AUTHORING-PACKET-descriptors.md](spike/AUTHORING-PACKET-descriptors.md) |
| **Goal authoring packet** | ✅ [spike/AUTHORING-PACKET-goals.md](spike/AUTHORING-PACKET-goals.md) |
| Harness built | ⬜ Not started — can proceed in parallel |
| **Descriptors authored** | ⛔ **BLOCKED — requires domain authors** |
| **Goals authored and labelled** | ⛔ **BLOCKED — requires domain authors** |
| Execution | ⛔ Blocked on the above |

### 18.1 Why the platform team cannot author the descriptors

**§4.2 is not a formality, and it excludes whoever designed [A6] — including the assistant that drafted it.**

If the schema's designer writes the descriptors, the spike measures *"can someone who knows exactly what `disambiguation`, `effects`, and the action vocabulary are for produce good descriptors?"* — and the answer is obviously yes, which is why it would be worthless.

The question the platform's thesis depends on is different: **can a domain practitioner, given only the authoring packet, produce descriptors sufficient for name-free selection?** Only that predicts what happens when a real plugin author writes a real catalogue.

**Descriptors authored by the platform team would produce a passing result that means nothing**, and the failure would surface much later — when the first real plugin author's catalogue selects badly and nobody can explain why the spike passed.

### 18.2 What unblocks execution

| Need | Detail |
|---|---|
| **A CRM/Sales practitioner** | ~1 day to author 25–30 descriptors from [spike/AUTHORING-PACKET-descriptors.md](spike/AUTHORING-PACKET-descriptors.md) |
| **A Healthcare/Clinical practitioner** | Same |
| **Goal authors** — may be the same people, **working goals-first** (§5) | ~1.5 days per domain including labelling |
| Two model credentials | Different providers |
| Harness | ~2 days; **buildable now, in parallel** |

**Recommended ordering: goals first.** [SPIKE-01 §5] permits either, but goals-first eliminates threat T2 entirely — a goal author who has never seen a descriptor cannot phrase goals in descriptor vocabulary.

### 18.3 What can proceed now, without domain authors

| Work | Contaminates the spike? |
|---|---|
| Build the harness (§8) | **No** — it is scoring machinery |
| Build the scoring and analysis tooling (§9) | No |
| **Calibrate the harness on a throwaway third domain** | **No, provided results are discarded and the domain is neither test domain.** The library example in [A6 §3.4.1] is suitable |
| Freeze and version the presentation prompt on the calibration domain | **Permitted** — it is prompt work on non-test data |
| Author descriptors or goals for CRM or Healthcare | **Yes — invalidates the spike** (§18.1) |

**Calibrating on a third domain is the useful parallel path.** It shakes out harness defects — including the M7 class, which §13 says must be zero and is a harness bug when it is not — before any real domain data is spent.

---

## 19. Amendments

Amendments are recorded, never applied silently. Each states what changed, what did not, and why it does not weaken the pre-registration.

### Amendment A-01 — M2 interpretation locked

**Date:** 2026-07-23 · **Status:** agreed · **Thresholds changed:** **none**

**What was ambiguous.** §3's M2 — *"top-3 accuracy"* — admitted two readings, and building the harness surfaced the ambiguity before any data existed:

| Reading | Measures | Answers |
|---|---|---|
| **M2a** — an acceptable capability appears in the **presented** top 3 | Retrieval and ranking | *Did the system surface the right answer?* |
| **M2b** — an acceptable capability appears in the **model's** first three | Model selection | *Did the model recognise it once shown?* |

**What is locked.** **M2 = M2a.** It is the pre-registered criterion, threshold ≥ 95%, and the only reading §13's decision table refers to.

**M2b is reported as a diagnostic**, with no threshold and no role in pass/fail.

**Why M2a is the right primary.** §13's outcome row — *"M1 low, M2 high → ranking weak, candidates right → proceed"* — is only coherent under M2a. Under M2b, "M1 low and M2 high" would mean the model listed the right answer second or third, which is a *selection* weakness, not a ranking one, and would point at the opposite remedy.

**Why this does not weaken the pre-registration.**

| Property | Status |
|---|---|
| Threshold moved | **No** — ≥ 95%, unchanged |
| Criterion added or removed | **No** — still seven, still conjunctive |
| Decision table altered | **No** |
| Data seen before the decision | **No** — resolved during harness construction, before any corpus exists |
| Direction of the change | **Neutral to stricter.** M2a is the harder measure: a model can rescue a poor ranking by choosing correctly from a lower rank, and M2a gives no credit for that |

**Why both are still computed.** They diagnose different failures, and the distinction directs the remedy:

- **M2a low** → the answer was never shown. Retrieval or ranking problem ([08 Q1]) — not a descriptor problem.
- **M2a high, M2b low** → the answer was shown and not chosen. A descriptor-clarity problem, most likely `disambiguation` ([A6 §3.4.1]).
- **Both low** → the descriptor does not distinguish the capability at all.

Collapsing them would lose that, and §13's outcome table depends on being able to tell the first case from the second.

**Recording obligation.** Both values appear in the results (§9). The header states that M2a is the pre-registered criterion and M2b is diagnostic, so no reader can mistake which drove the verdict.

---

## 16. References

- [A6](appendices/A6-capability-descriptor.md) §7 — the protocol this operationalizes · §7.6 — the pre-decided failure path
- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) §3.2 the thesis · P17 · §14.1 falsification trigger
- [05 §3.2.2](05-plugin-system.md) descriptor home · [05 §3.3.3] catalogue-scale presentation · [08 §3.2](08-planner.md) resolution order
- [00 §9 R5](00-vision.md) · [ARCHITECTURE-REVIEW R2, §8]
- External: pre-registration practice · train/dev/test discipline · binomial confidence intervals

---

## 17. Definition of done

**A verdict, reached against criteria agreed before the data existed, with every holdout failure individually analysed.**

Secondary bars:
1. The holdout was evaluated **once**, and the count is reported.
2. §9's authoring observations are captured — they are the finding a pass/fail number would hide.
3. §11's statistical limitation is stated in the results, so the verdict's strength matches the evidence.
