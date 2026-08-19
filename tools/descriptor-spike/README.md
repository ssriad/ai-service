# SPIKE-01 Harness

Evaluation harness for [SPIKE-01](../../docs/SPIKE-01-capability-descriptor.md) — validating that a
planner can select capabilities from [A6](../../docs/appendices/A6-capability-descriptor.md)
descriptors **without ever seeing a capability name**.

This is spike infrastructure, not platform code. It is a standalone module and
imports nothing from the runtime.

## Quick start

```bash
go test ./...                                    # includes the M7 guard tests
go run ./cmd/spike validate -corpus testdata/library
go run ./cmd/spike run -corpus testdata/library -split holdout -topn 4
```

No credentials, no network, no spend. The calibration path uses a deterministic
embedder and a deterministic selector.

## What the calibration corpus is for

`testdata/library` is a **document library** — deliberately a third domain,
neither CRM/Sales nor Healthcare/Clinical Operations ([SPIKE-01 §18.3]).

Its only purpose is to exercise the harness before real domain data exists:
prompt rendering, the M7 guard, parsing, scoring, provenance hashing. **Its
accuracy numbers are meaningless and are discarded** — the hash embedder has no
semantics and the rank selector makes no judgement. What matters is that
`M7 = 0%` and that every failure is classified correctly.

## The M7 guarantee

M7 (hallucinated capability rate) must be **zero by construction**: the model is
shown opaque per-request handles, never identifiers ([A6 §8]).

The harness does not assume this. `presenter.assertNoLeak` scans **every rendered
prompt** for every descriptor ID, object, and effect symbol in the candidate set,
and a hit aborts the run:

```
M7 VIOLATION: capability identifier "crm.account" reached the prompt (context: "object").
This is a harness defect, not a result. Fix before interpreting any metric.
```

`presenter_test.go` proves the guard **fires** — a guard that never fires is
indistinguishable from a broken one.

Object and effect symbols are withheld alongside the ID, deliberately:
`crm.account` names the domain and half the capability, which would let a model
select on vocabulary rather than on the description under test.

## M2 — locked to the presented set

**[SPIKE-01 Amendment A-01](../../docs/SPIKE-01-capability-descriptor.md#amendment-a-01--m2-interpretation-locked)**
locks M2 to the presented-set reading. No threshold moved.

| Reading | Meaning | Role |
|---|---|---|
| **M2a** — acceptable capability in the **presented** top 3 | Retrieval and ranking | **Pre-registered criterion, ≥95%.** The only reading §13's decision table uses |
| M2b — acceptable capability in the **model's** first 3 | Model selection | **Diagnostic only.** No threshold, no pass/fail role |

`PreRegistered()` scores M2a. M2b is computed and reported alongside it because
the divergence isolates a failure the aggregate would hide:

| Pattern | Diagnosis |
|---|---|
| M2a low | The answer was **never presented** — a retrieval or ranking problem ([08 Q1]) |
| M2a high, M2b low | The answer was **presented and not chosen** — a descriptor-clarity problem, most likely `disambiguation` ([A6 §3.4.1]) |
| Both low | The descriptor does not distinguish the capability at all |

The renderer states which reading drove the verdict, and prints the diagnosis
when the two diverge — so no reader can mistake M2b for a criterion.

## Ablations

One code path with variants ([SPIKE-01 §10]); copies would not be comparable.

| Flag | Removes | Answers |
|---|---|---|
| `full` | — | Baseline |
| `A1_no_disambiguation` | `disambiguation` from the embedding | Does it earn its mandatory status? |
| `A2_no_effects` | Symbolic chaining and effect filtering | Is chaining doing real work? |
| `A3_no_examples` | Examples from the embedding | Do exemplars pull weight? |
| `A4_free_text_only` | All structure — description only | **[A6 §2.1]'s comparison, run rather than argued** |
| `A5_no_structural_filter` | Deterministic narrowing | How much does filtering contribute? |

**If A4 matches `full`, [A6] is over-engineered and should be simplified.** That
is a good outcome, found cheaply.

## Determinism

Two runs over the same frozen corpus must produce identical ordering, or the
pre-registration is void. Enforced by:

- Score-descending, then **ID-ascending** as a total tiebreak
- Deterministic dev/holdout stratification (sorted by goal ID, not shuffled)
- Deterministic chaining (producers scanned in sorted order)
- `TestRankingIsDeterministic` — 20 repeats

Handles are the deliberate exception: fresh per request, so a handle can never
become a stable alias for an identifier.

## Provenance

Every result carries `descriptors_hash` and `goals_hash`. A post-hoc edit to a
descriptor, goal, or label changes them, making [SPIKE-01 §7.4]'s freeze
verifiable rather than asserted. `TestFingerprint_DetectsEdit` covers it.

`holdout_evaluation_count` must be **1**. The renderer flags anything else and
downgrades the result to indicative ([SPIKE-01 §4.1]).

## Providers

Two selectors from different vendors, per [SPIKE-01 §8.3]:

```bash
export OPENAI_API_KEY=...
export ANTHROPIC_API_KEY=...

# dev split — prompt iteration, ablations, unlimited runs
go run ./cmd/spike run -corpus data/crm -corpus data/healthcare \
    -split dev -selector openai -embedder openai -reps 3

# holdout — ONCE, everything frozen
go run ./cmd/spike run -corpus data/crm -corpus data/healthcare \
    -split holdout -condition merged -selector openai   -embedder openai -reps 3 -out results-openai.md
go run ./cmd/spike run -corpus data/crm -corpus data/healthcare \
    -split holdout -condition merged -selector anthropic -embedder openai -reps 3 -out results-anthropic.md
```

| Flag | Values |
|---|---|
| `-selector` | `calibration` · `openai` · `anthropic` |
| `-embedder` | `hash` · `openai` |
| `-cache` | cache directory (`""` disables) |

Model versions pin via `SPIKE_OPENAI_CHAT_MODEL`, `SPIKE_OPENAI_EMBED_MODEL`,
`SPIKE_ANTHROPIC_MODEL`. The resolved identity is recorded in every result.

**The embedding model is held constant across both selectors.** §8.3 asks for
two *chat* providers; varying retrieval at the same time would make selection
differences unattributable. Anthropic offers no embedding endpoint, which makes
this the only honest arrangement anyway.

### Two guards

A holdout run is **refused** — not warned about — when it would produce a
meaningless number:

| Refused | Why |
|---|---|
| `-split holdout -selector calibration` | The stub always picks rank 1 and makes no judgement. A "result" would be a comparison against nothing |
| `-split holdout -embedder hash` | The hash embedder is deterministic but semantically empty. Ranking metrics would be noise |

Guards run **before** provider construction, so a misconfigured run reports the
real problem rather than a missing-credentials error that hides it.

### Caching

Responses cache to disk, keyed by provider, model, prompt, **and repetition
index**. The repetition index matters: without it three reps would collapse to
one cached answer and the variance §8.3 asks for would be structurally
unobservable.

A crashed run resumes without re-spending. Re-analysis is free. `usage:` on
stderr reports calls, cache hits, retries, and tokens, so §12's spend estimate
can be checked against reality.

Retries cover transport failures, 429, and 5xx only. A 4xx is a request defect —
retrying spends money and hides the bug.

## Corpus layout

```
corpus-dir/
  descriptors.yaml   # domain + descriptors[]   — authored per AUTHORING-PACKET-descriptors
  goals.yaml         # domain + requests[]      — authored per AUTHORING-PACKET-goals
  labels.yaml        # domain + labels[]        — frozen ground truth
```

`spike validate` checks [A6 §6]'s admission rules, [SPIKE-01 §7.2]'s goal mix,
and global ID uniqueness across corpora — without which M4's cross-domain
measurement is meaningless.

## What this harness is not

- **Not a planner.** No decomposition, budgets, or policy — adding them would
  confound descriptor quality with planner quality.
- **Not platform code.** Separate module, no runtime imports.
- **Not a quality judge.** It scores against frozen labels and nothing else.
