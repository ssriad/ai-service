# SPIKE-01 — Results Report

> **Status:** 🔲 **TEMPLATE — pre-registered structure, awaiting execution**
> **Structure locked:** 2026-07-23, **before any data existed**
> **Pre-registration:** [SPIKE-01](SPIKE-01-capability-descriptor.md) · **Amendment:** [A-01](SPIKE-01-capability-descriptor.md#amendment-a-01--m2-interpretation-locked)
> **Standing:** This document is the auditable record of the experiment. It stands alone: a reader needs nothing but this and the pre-registration to judge whether the platform's central assumption holds.

---

## Why this template exists before the data

A results document written *after* seeing results can select what to report. One whose sections, tables, and required disclosures were fixed **before any data existed** cannot.

Every section below is mandatory. **A section with nothing to report says so explicitly** — an omitted section is indistinguishable from a suppressed one, and this document is worth nothing if that distinction is unclear.

The same reasoning produced the pre-registration itself ([SPIKE-01 §1]). This is its completion.

### Filling this in

| Section | Source |
|---|---|
| §1–§7, §9 | **Machine-generated.** `spike report` emits them from frozen inputs |
| §8 | **Human.** Domain authors' observations — cannot be generated, and is the finding a pass/fail number would hide |
| §10 | **Human.** The adjudicator's verdict. The harness *proposes* a §13 row; it does not decide |
| §11 | **Human.** Consequent actions |

---

## 1. Integrity attestation

> Completed **first**, before any metric is read. Every line is a factual claim about how the experiment was run.

| # | Attestation | Response |
|---|---|---|
| A1 | Descriptors were authored by domain practitioners, **not by the platform team or anyone who designed [A6]** ([SPIKE-01 §4.2]) | ☐ Yes ☐ No — *if No, the result is invalid; state why and stop* |
| A2 | Goal authors did **not** see descriptors before authoring ([SPIKE-01 T2]) | ☐ Yes ☐ No |
| A3 | Descriptor authors did **not** see the goal set ([SPIKE-01 T1]) | ☐ Yes ☐ No |
| A4 | Ground-truth labels were committed and hashed **before any run** ([SPIKE-01 §7.4]) | ☐ Yes ☐ No |
| A5 | The holdout split was evaluated **exactly once** ([SPIKE-01 §4.1]) | ☐ Yes — count: `___` ☐ No |
| A6 | No threshold in [SPIKE-01 §3] was changed at any point | ☐ Yes ☐ No |
| A7 | [SPIKE-01 §13]'s decision table was not altered after data collection began | ☐ Yes ☐ No |
| A8 | The presentation prompt was frozen and versioned before the holdout run ([SPIKE-01 T4]) | ☐ Yes — version: `___` ☐ No |
| A9 | Goals and labels were **not** edited after descriptors were seen ([Goals packet, Step 2]) | ☐ Yes ☐ No |
| A10 | Two selectors from **different vendors** were used ([SPIKE-01 §8.3]) | ☐ Yes ☐ No |
| A11 | The embedding model was **held constant** across both selectors | ☐ Yes ☐ No |

**Any "No" is recorded, not corrected.** An experiment run imperfectly and reported honestly is worth more than one reported as clean. State the deviation, its likely direction of bias, and whether the result should be downgraded to indicative.

### 1.1 Deviations

> *None, or an itemised list. "None" must be an assertion, not an empty section.*

---

## 2. Provenance

| Field | Value |
|---|---|
| `descriptors_hash` | `____` |
| `goals_hash` | `____` |
| `labels_hash` | `____` |
| Harness version | `____` |
| Prompt version | `____` |
| Embedding model | `____` |
| Selector A | `____` |
| Selector B | `____` |
| Descriptors — CRM / Healthcare | `___` / `___` |
| Goals — CRM / Healthcare | `___` / `___` |
| Holdout size per domain | `___` |
| Repetitions per goal | `___` |
| Execution window | `____` |

**The hashes are the audit anchor.** A descriptor, goal, or label edited after the run changes them, so the frozen state is verifiable rather than asserted.

---

## 3. Pre-registered criteria and outcome

Restated verbatim from [SPIKE-01 §3]. **Thresholds are as agreed on 2026-07-23.**

| # | Metric | Threshold | Selector A | Selector B | Pass? |
|---|---|---|---|---|---|
| M1 | Top-1 accuracy | ≥ 80% | | | ☐ |
| M2 | Top-3, **presented set** ([A-01]) | ≥ 95% | | | ☐ |
| M3 | Unanswerable detection | ≥ 90% | | | ☐ |
| M4 | Cross-domain confusion | ≤ 2% | | | ☐ |
| M5 | Chaining accuracy | ≥ 75% | | | ☐ |
| M6 | Degradation, single → merged | ≤ 5 pp | | | ☐ |
| M7 | Hallucinated capability rate | 0% | | | ☐ |

**All seven are conjunctive** ([SPIKE-01 §3.1]). Partial success is analysed under §13's table, never averaged into a verdict.

### 3.1 If M7 is non-zero

**Stop.** [SPIKE-01 §3] classifies a non-zero M7 as a **harness or presentation defect, not a quality finding**. The model is shown opaque handles ([A6 §8]) and cannot emit an identifier it never saw. Fix the harness, re-run, and record both runs here — the first is void, not a data point.

### 3.2 M2b — diagnostic only

| Reading | Selector A | Selector B |
|---|---|---|
| M2b — acceptable capability in the **model's** first 3 | | |

Per [A-01], M2b carries no threshold and takes no part in the verdict. Reported because the divergence isolates a failure the aggregate hides:

| Pattern | Diagnosis |
|---|---|
| M2a low | Never presented — **retrieval/ranking** problem ([08 Q1]) |
| M2a high, M2b low | Presented and not chosen — **descriptor clarity**, most likely `disambiguation` ([A6 §3.4.1]) |
| Both low | The descriptor does not distinguish the capability at all |

---

## 4. Statistical interpretation

| Metric | Value | n | 95% CI | Distinguishes from |
|---|---|---|---|---|
| M1 (A) | | | ± pp | |
| M1 (B) | | | ± pp | |

**Required statements:**

- Holdout n per domain: `___`. [SPIKE-01 §11] recommended 100 goals per domain (60 holdout) for ±10 pp on top-1.
- **If n < 60 per domain:** the verdict uses *"no evidence of fundamental failure"* language, **not** *"validated"* ([SPIKE-01 §11]).
- A difference between selectors smaller than the CI is **not** a finding. State this explicitly if the two differ numerically.

---

## 5. Results by goal class

Per selector, holdout, merged catalogue.

| Class | n | Top-1 | M2a | Notes |
|---|---|---|---|---|
| Straightforward | | | | |
| **Confusable** | | | | **The most informative class** ([Goals packet §7.2]) — where selection actually fails |
| Multi-part | | | | Also drives M5 |
| Impossible | | | | Drives M3 |
| Vague | | | | |

**Confusable performance is the headline within this table.** Straightforward goals passing tells us little; the platform's thesis lives or dies on near-duplicates.

---

## 6. Condition comparison (M6)

| Condition | Catalogue size | Top-1 (A) | Top-1 (B) |
|---|---|---|---|
| Single domain — CRM | | | |
| Single domain — Healthcare | | | |
| **Merged** | | | |
| **Degradation** | — | **__ pp** | **__ pp** |

**M6 is the scalability signal.** A catalogue doubling from ~28 to ~56 is a small test of what a real tenant will do. **Steep degradation here predicts failure at production scale even if every other metric passes** ([SPIKE-01 §13]).

---

## 7. Ablations

Dev split, selector A ([SPIKE-01 §10]).

| Variant | Top-1 | Δ vs full | Interpretation |
|---|---|---|---|
| `full` | | — | Baseline |
| `A1_no_disambiguation` | | | Does `disambiguation` earn its mandatory status ([A6 §5.4])? |
| `A2_no_effects` | | | Is symbolic chaining doing work, or is the model chaining from prose? |
| `A3_no_examples` | | | Do exemplars pull weight in the embedding? |
| `A4_free_text_only` | | | **[A6 §2.1]'s comparison, run rather than argued** |
| `A5_no_structural_filter` | | | How much does deterministic narrowing contribute? |

### 7.1 If A4 matches `full`

**The structured schema is not earning its authoring cost.** Per [SPIKE-01 §13], this is a **good outcome** — simplify [A6] substantially. Record it as a finding, not a disappointment.

### 7.2 If an ablation shows no effect

A schema field with no measurable contribution is authoring burden. Name it, and state whether it should be demoted to optional or removed.

---

## 8. Authoring observations — human

> **The second most valuable output of this spike** ([SPIKE-01 §9]). A pass/fail number hides all of it.

Collected from the domain authors, per the packets' final sections.

### 8.1 The action vocabulary

- Capabilities where **none of the 20 verbs fit**, and what the author did instead:
- Verbs never used across either domain:
- Verbs overloaded — used far more than others:

**A missing verb is a signal about [A6 §3.1]'s closed set.** A verb nobody used may be dead weight; a repeatedly-missing one is a gap requiring an ADR.

### 8.2 Splitting

- Capabilities the author wanted to split but was unsure how:
- Capabilities that needed "and" in their description:

### 8.3 Disambiguation

- Sibling pairs where `disambiguation` was hard to write:
- Cases where the author wanted to name a sibling and could not ([A6 §3.4.1]):

**Cross-reference with §7's A1 ablation.** If authors found it hard *and* it shows no measurable benefit, the requirement should go.

### 8.4 Symbols

- Near-duplicate symbols surfaced by validation ([A6 §6]):
- Cases where symbol consistency was hard to maintain:
- Whether cross-plugin symbol sharing was wanted ([A6 Q2]):

### 8.5 Effort and friction

| Question | CRM | Healthcare |
|---|---|---|
| Time to author 25–30 descriptors | | |
| Hardest template field | | |
| Would they do it again for a real integration? | | |

**The last row matters more than it looks.** A schema that works but that nobody will willingly author twice is a schema that fails in practice.

---

## 9. Complete failure analysis

> **Every holdout failure, individually.** Not a summary — the distribution is the finding.

| Goal | Domain | Kind | Expected | Selected | Category | Note |
|---|---|---|---|---|---|---|

Categories ([SPIKE-01 §9]): `wrong-sibling` · `wrong-domain` · `not-retrieved` · `missed-chain` · `fabricated-need` · `guessed-when-unclear` · `over-refusal` · `no-selection` · `harness-defect`

### 9.1 Distribution

| Category | Count | Share |
|---|---|---|

### 9.2 Clustering

**Required analysis.** A 78% top-1 caused by one systematically mis-authored capability is a **different finding** from 78% spread evenly:

- Failures concentrated on a single capability or sibling pair? ☐ Yes ☐ No — detail:
- Concentrated in one domain? ☐ Yes ☐ No
- Concentrated in one goal class? ☐ Yes ☐ No

**Concentration points at an authoring-guidance fix. Even spread points at the schema.**

---

## 10. Verdict — human

> The adjudicator (product owner) applies [SPIKE-01 §13]'s table. **The harness proposes; it does not decide.**

**Machine-proposed row:** `____`

**Adjudicated outcome:**

| Field | Value |
|---|---|
| §13 row applied | |
| Verdict | ☐ H holds ☐ Partial — see row ☐ H₀ — thesis falsified |
| Verdict language justified by n | ☐ "validated" (n ≥ 60/domain) ☐ "no evidence of fundamental failure" |
| Date | |
| Adjudicator | |

### 10.1 Rationale

> *Why this row, in the adjudicator's words. Where results were mixed, why this row rather than a neighbouring one.*

### 10.2 If the thresholds were not met

**Confirm, explicitly:**

| # | Confirmation | ☐ |
|---|---|---|
| 1 | **No threshold was relaxed** in response to the result | ☐ |
| 2 | **Capability names were not admitted to the planner** ([SPIKE-01 §13.1] — non-negotiable) | ☐ |
| 3 | The remedy follows [A6 §7.6]'s pre-decided order: enrich the descriptor → change presentation → accept the reduced claim | ☐ |
| 4 | If the reduced claim is accepted, [00]'s adoption story is **amended in writing**, not absorbed silently | ☐ |

**[SPIKE-01 §13.1] restated, because it matters most under disappointment:**

> If the spike fails, the response is never *"let the planner see capability names."*

That option was ruled out in advance precisely so a disappointing week could not quietly become a shortcut.

---

## 11. Consequent actions — human

| # | Action | Owner | Document affected |
|---|---|---|---|

**Required decisions regardless of outcome:**

| Question | Decision |
|---|---|
| Is [A6] approved as v1.0, amended, or simplified? | |
| Does [A6 §3.1]'s verb set change? (see §8.1) | |
| Does `disambiguation` remain mandatory? (see §7, §8.3) | |
| Do symbolic effects remain? (see §7 A2, §8.4) | |
| Is the architecture frozen and implementation started? | |

---

## 12. Reusable outputs

Produced regardless of verdict ([SPIKE-01 §14]):

| Artifact | Location | Reused as |
|---|---|---|
| Descriptors, both domains | | Conformance fixtures for [05], [08] |
| Labelled goals | | First eval golden set ([24 §6]) — seeds [12 Q2]'s unowned dependency |
| Harness | `tools/descriptor-spike/` | Planner regression testing |
| Presentation prompt | | Reusable in [08 §3.2]'s discovery step |
| Authoring observations (§8) | This document | Input to [A6 §5] and [05 §3.11] |

---

## 13. Cost

| Item | Estimate ([SPIKE-01 §12]) | Actual |
|---|---|---|
| Model calls | ~2,400 | |
| Embedding calls | ~1,000 | |
| Spend | Tens of dollars | |
| Domain-author time | ~2.5 days each | |
| Elapsed | 1.5–2 weeks | |

**Reported so [SPIKE-01 §12]'s estimate can be checked.** A large miss is itself information about running experiments of this shape.

---

## 14. Raw data

| Item | Location |
|---|---|
| Corpora (descriptors, goals, labels) | |
| Per-goal outcome records | |
| Response cache | |
| Harness commit | |

**Every number in this document is recomputable from these inputs.** If it is not, the audit trail is broken and the report should say so.

---

## Appendix — how to fill this in

```bash
# machine-generated sections (§1 partial, §2–§7, §9)
go run ./cmd/spike report \
    -corpus data/crm -corpus data/healthcare \
    -results results-*.md \
    -out docs/SPIKE-01-RESULTS.md
```

Then complete §8, §10, and §11 by hand. **Do not edit machine-generated numbers** — if one looks wrong, fix the input and regenerate, so the hashes stay honest.
