# A6 — Capability Descriptor Schema

> **Status:** Draft — awaiting approval
> **Version:** 1.0 *(candidate — to be validated by the spike in §7)*
> **Wave:** W6a — **mandatory pre-implementation deliverable**
> **Depends on:** [ADR-0000](../26-adrs/ADR-0000-platform-philosophy.md), [05](../05-plugin-system.md), [08](../08-planner.md), [09](../09-tool-system.md)
> **Depended on by:** [05], [08], [09], [27], [A5](A5-data-model.md)
> **ADRs:** [ADR-0011] capability registry · [ADR-0019] capability/tool separation · [ADR-0036] descriptor schema
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document specifies the **Capability Descriptor** — the machine-readable declaration that lets a planner select a capability **without ever seeing its name** ([ADR-0000 P17]).

It is the platform's highest-risk artifact. [05 §3.2.2] calls `semantics` *"the field the platform lives or dies by."* [00 §9 R5] and [ARCHITECTURE-REVIEW R2] both rank it as the single largest architectural risk, for the same reason: **every document assumes it works, and nobody has tried it.**

This document therefore does two things: it specifies the schema, and it specifies **the experiment that validates it** (§7). The schema is a **candidate** until that experiment passes.

**In scope:** the design problem and why the obvious answers fail · the hybrid model · the closed action vocabulary · opaque domain terms · symbolic effects · natural-language fields · the complete schema · authoring rules · how selection uses it · validation · **the spike protocol and its success criteria** · failure paths.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Registry storage, indexing, lifecycle | [05 §3.3] |
| How the planner decomposes goals | [08] |
| Tool execution characteristics | [09 §3.3–3.4] |
| Physical schema | [A5 §4.4] |

---

## 2. The design problem

A planner must choose correctly from a catalogue it has never seen, in a domain nobody on the platform team knows, **without a name to anchor on**.

### 2.1 Why the two obvious answers fail

| Approach | What it gives | Why it fails |
|---|---|---|
| **Free-text description only** — one paragraph per capability, embedded and matched semantically | Trivial to author; captures nuance; no ontology to design | **No structure to filter or chain on.** Every query is a similarity search, so authorization, side-effect constraints, and output→input compatibility all become fuzzy. Near-duplicate capabilities become indistinguishable, and that is the common case in a real catalogue |
| **Fully structured ontology** — a shared vocabulary of domain concepts | Precise, filterable, verifiable | **Requires a domain ontology, which is domain knowledge in the platform.** Directly violates [ADR-0000 P1]. It also does not survive contact with a domain nobody anticipated |

### 2.2 The hybrid, and the pattern it follows

**Platform-defined structure; plugin-defined values.** The *shape* is fixed and domain-agnostic; the *terms* are opaque strings the platform matches but never interprets.

This is the same pattern used three times already, which is evidence it is the right one here:

| Mechanism | Platform knows | Platform never knows |
|---|---|---|
| `ExternalRef` ([02 §3.9]) | It has a type namespace and an ID | What the entity is |
| Behavior conditions ([27 §3.4]) | The grammar and the operators | What a field means |
| Memory classification ([11 §3.6]) | Clearance ordering | What a label signifies |
| **Capability descriptor** | Action verb, effect symbols, schema shape | **What any domain term means** |

---

## 3. The model

A descriptor has **three layers**, each serving a different stage of selection.

```mermaid
flowchart TB
    subgraph L1["<b>1 · Structural</b> — deterministic filtering"]
        A["<b>action</b><br/><i>closed platform verb set</i>"]
        E["<b>effects</b><br/><i>requires / produces —<br/>opaque symbols, symbolically matched</i>"]
        C["<b>constraints</b><br/><i>side-effect class · scopes ·<br/>idempotency · cost · latency</i>"]
    end
    subgraph L2["<b>2 · Semantic</b> — ranking"]
        S["<b>summary · description ·<br/>disambiguation · examples</b><br/><i>natural language, embedded</i>"]
        O["<b>object · qualifiers · tags</b><br/><i>opaque domain terms,<br/>matched and embedded, never parsed</i>"]
    end
    subgraph L3["<b>3 · Contractual</b> — validation and execution"]
        I["<b>input_schema / output_schema</b>"]
        V["<b>version · deprecation</b>"]
    end

    L1 -->|"narrows the set<br/>deterministically"| L2
    L2 -->|"ranks what remains"| L3

    style L1 fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style L2 fill:#fff4e5,stroke:#e8710a,stroke-width:2px
```

**The ordering mirrors [08 §3.2]'s resolution order**: deterministic narrowing first, probabilistic ranking only over what survives. Layer 1 must do real work, or the model is left choosing from the whole catalogue by similarity — which is the free-text failure in §2.1.

### 3.1 Layer 1a — the closed action vocabulary

`action` is drawn from a **platform-defined, closed, domain-agnostic set**. It describes the *shape of the operation*, never its subject.

| Action | Means | Typical side-effect class |
|---|---|---|
| `retrieve` | Fetch a specific known item by identifier | read |
| `search` | Find items matching criteria | read |
| `list` | Enumerate items in a collection | read |
| `create` | Bring a new item into existence | write |
| `update` | Modify an existing item | write |
| `delete` | Remove an item | destructive |
| `compute` | Derive a value from inputs, no persistence | read |
| `transform` | Convert a representation | read |
| `validate` | Check conformance, return a verdict | read |
| `classify` | Assign a category | read |
| `extract` | Pull structured data from unstructured input | read |
| `summarize` | Condense content | read |
| `generate` | Produce new content | read |
| `compare` | Evaluate relative to another item | read |
| `aggregate` | Combine many into a summary value | read |
| `notify` | Send a message outward | external_effect |
| `schedule` | Arrange a future occurrence | write |
| `authorize` | Grant, revoke, or check permission | write |
| `monitor` | Observe state over time | read |
| `invoke_external` | Call an outside system without a better fit | external_effect |

**Twenty verbs. The set is closed and additions require an ADR.**

| Property | Rationale |
|---|---|
| **Closed** | An open set drifts into an ontology, one reasonable addition at a time |
| **Domain-agnostic** | Every verb describes information or effect shape. None names a subject |
| **A missing verb is a signal, not a gap** | If an author cannot find one, the capability usually does too much and should be split. That diagnostic is worth more than the flexibility an open set would give |
| **Bounded cardinality** | Twenty values make `action` a cheap, high-selectivity filter |

**Deliberately excluded:** `process`, `handle`, `manage`, `execute`, `perform`. Each is a non-verb that means "something happens," provides no selectivity, and would become the default choice. Validation rejects them.

### 3.2 Layer 1b — symbolic effects

The structural mechanism for **chaining**, and the part that lets a planner compose capabilities it does not understand.

| Field | Meaning |
|---|---|
| `effects.requires[]` | Opaque symbols that must be available before this capability can run |
| `effects.produces[]` | Opaque symbols this capability makes available |

**The platform matches symbols; it never interprets them.** If capability *A* produces `customer_record` and capability *B* requires `customer_record`, the planner can chain *A → B* **without knowing what a customer record is.** It is string equality over plugin-defined terms.

```mermaid
flowchart LR
    G["Goal needs<br/><i>appointment_confirmation</i>"] --> C["<b>C</b> · notify<br/>requires: appointment<br/>produces: appointment_confirmation"]
    C --> B["<b>B</b> · create<br/>requires: patient_record, availability_slot<br/>produces: appointment"]
    B --> A1["<b>A</b> · retrieve<br/>produces: patient_record"]
    B --> A2["<b>D</b> · search<br/>produces: availability_slot"]

    style C fill:#e6f4ea,stroke:#137333
```

**Backward chaining over opaque symbols is classical planning**, and it works here precisely because the symbols carry no meaning the platform needs. It gives the planner genuine structure without a shred of domain knowledge.

| Rule | Rationale |
|---|---|
| Symbols are plugin-namespaced (`crm.customer_record`) | Prevents accidental collision between unrelated plugins |
| Symbol equality is exact | Fuzzy symbol matching would reintroduce ambiguity into the deterministic layer |
| A capability may produce symbols it did not require | Retrieval capabilities have empty `requires` |
| **Symbols are not types** | They are availability facts. Payload shape is `output_schema`'s job |
| Chains are bounded | Depth and breadth limits ([08 §3.11.3]) |

**Honest limitation:** symbolic chaining only works when plugin authors use symbols consistently. Two plugins in the same domain using `customer` and `customer_record` for the same thing will not chain. §5.3's authoring rules and §6's validation reduce this; they do not eliminate it. **The spike must measure it** (§7.4).

### 3.3 Layer 2 — opaque domain terms

| Field | Purpose | Platform treatment |
|---|---|---|
| `object` | The primary thing acted upon, plugin-defined | Grouped, embedded, filtered by equality. **Never parsed** |
| `qualifiers{}` | Refinements — scope, mode, variant | Same |
| `tags[]` | Free labels for behavior filters ([27 §3.5]) | Same |

**`object` is what makes `action` useful.** `retrieve` alone is not selective; `retrieve` + `object: patient_record` is. The pair is the descriptor's spine, and neither half means anything to the platform on its own.

### 3.4 Layer 2b — natural language

Four fields, embedded together for semantic ranking.

| Field | Purpose | Authoring rule |
|---|---|---|
| `summary` | One sentence: what it does, for whom, under what condition | Required. Present tense, active voice, ≤ 200 chars |
| `description` | A paragraph: behaviour, notable constraints, what it returns | Required. ≤ 1,000 chars |
| **`disambiguation`** | **`use_when[]` and `do_not_use_when[]`** | **Required when a sibling capability shares `action` + `object`** |
| `examples[]` | 2–5 realistic input/output pairs | Required. Also serve as eval fixtures ([24 §6]) |

#### 3.4.1 `disambiguation` is the field that will earn its keep

In a real catalogue, selection rarely fails between obviously different capabilities. **It fails between two that are nearly the same** — `retrieve customer_record` versus `search customer_record`, or two update capabilities differing only in scope.

`disambiguation` targets exactly that:

```yaml
disambiguation:
  use_when:
    - "the caller has an exact identifier for a single record"
    - "only current state is needed, not history"
  do_not_use_when:
    - "matching by attributes rather than identifier — use the search capability instead"
    - "historical versions are required"
```

**Note the phrasing rule:** *"use the search capability instead"* — a description of the alternative, **never its name**. Naming a sibling would put a capability name into a descriptor that the planner reads, which is [ADR-0000 P17]'s violation by the back door. §6 validation rejects descriptors whose text contains a capability-ID pattern.

**The spike ablates this field** (§7.5) because if it does not measurably improve near-duplicate selection, it is authoring burden for nothing — and if it does, it is the highest-leverage field in the schema.

---

## 4. The complete schema

```yaml
# Capability Descriptor — normative shape
id:            string          # cap_<plugin>.<name>@<semver>. Registry/audit only; NEVER shown to a planner
kind:          enum            # one of nine [05 §3.1]
version:       semver

# ---- Layer 1: structural, deterministic ----
action:        enum            # closed set, §3.1
object:        string          # opaque, plugin-defined, namespaced
qualifiers:    map[string]string   # opaque
effects:
  requires:    [string]        # opaque namespaced symbols
  produces:    [string]
side_effect_class: enum        # read | write | destructive | external_effect
idempotent:    bool
required_scopes: [string]      # opaque; matched against granted scopes [18 §3.4.2]
cost_hint:     { unit, typical, maximum }
latency_hint:  { p50_ms, p99_ms }

# ---- Layer 2: semantic, for ranking ----
summary:       string          # ≤200 chars, required
description:   string          # ≤1000 chars, required
disambiguation:
  use_when:        [string]
  do_not_use_when: [string]
tags:          [string]        # opaque
examples:      [ { input, output, note } ]   # 2–5, required

# ---- Layer 3: contractual ----
input_schema:  json-schema
output_schema: json-schema
validation_rules: [rule]
deprecation:   { replacement_requirement, sunset_date }   # optional
```

### 4.1 What is deliberately absent

| Absent | Why |
|---|---|
| Free-text `semantics` blob | Replaced by the structured layer plus targeted NL fields. An unstructured blob cannot be filtered or validated |
| Preconditions as evaluable predicates | The platform cannot evaluate domain predicates. `effects.requires` gives the useful half symbolically |
| Priority or weight | Ranking is the resolver's, from live signals ([09 §3.6.1]). A self-declared priority is an author asserting their capability matters more |
| Domain type references | Would be an ontology ([ADR-0000 P1]) |
| Sibling references by ID | §3.4.1 — would leak names into the planner's input |

---

## 5. Authoring rules

### 5.1 One capability, one action

A descriptor with `action: update` whose description says *"…and notifies the owner"* is two capabilities. Split them. **The notification is a separate capability with its own side-effect class and its own approval gating** — merging them hides an `external_effect` behind a `write`.

### 5.2 Describe behaviour, not implementation

| Good | Bad |
|---|---|
| "Returns the current record for a given identifier" | "Queries the customers table via the REST API" |
| "Fails if the record does not exist" | "Returns HTTP 404" |

The planner reasons about *what happens*. Implementation detail is noise in the embedding and becomes wrong when the implementation changes.

### 5.3 Symbol discipline

| Rule | Rationale |
|---|---|
| Reuse an existing symbol within your plugin before inventing one | Chaining depends on exact equality (§3.2) |
| Symbols name **things**, not actions | `customer_record`, not `customer_retrieved` |
| Singular nouns | `appointment`, not `appointments` |
| Registration reports newly-introduced symbols | An author sees when they have created a near-duplicate ([§6]) |

### 5.4 Write `disambiguation` when siblings exist

Mandatory when another capability shares `action` + `object`. Validation enforces it, because that is precisely the case where selection is hardest.

---

## 6. Validation at registration

| Check | Failure |
|---|---|
| `action` in the closed set | Reject, listing valid verbs |
| `action` not a banned non-verb (`process`, `handle`, …) | Reject with the reason |
| `object` present, namespaced, non-empty | Reject |
| Symbols namespaced and well-formed | Reject |
| `summary`, `description`, `examples` present and within bounds | Reject |
| **No capability-ID pattern in any text field** | **Reject** — [ADR-0000 P17] via the back door (§3.4.1) |
| **No banned business noun in a platform field** | N/A — plugin fields are opaque data ([ADR-0000 §4.1] applies to the platform's schema) |
| `disambiguation` present when a sibling shares `action`+`object` | Reject |
| `side_effect_class` consistent with `action` | **Warn**, do not reject — an author may know better |
| Schemas valid, and expressible in the normalized dialect ([09 §3.14]) | Reject |
| Examples validate against the schemas | Reject |
| **Near-duplicate symbol report** | **Advisory** — `customer` vs `customer_record` surfaced to the author |
| **Embedding collision report** | **Advisory** — descriptor within a similarity threshold of an existing one, flagged as a likely disambiguation gap |

**The two advisory checks are the interesting ones.** Neither can be an error — legitimate near-duplicates exist — but both catch the failure mode that produces bad selection, at authoring time rather than in production.

---

## 7. The validation spike

> **No planner implementation begins until this passes** ([ARCHITECTURE-REVIEW R2], product-owner decision).

### 7.1 Hypothesis

**H:** Given a catalogue of descriptors conforming to §4, a planner can select the correct capability for a realistic goal **without any capability name**, at an accuracy usable in production, **in a domain the platform team does not know** — and accuracy does not collapse as the catalogue grows or as a second unrelated domain is added.

### 7.2 Design

| Element | Specification |
|---|---|
| **Domains** | **Two, deliberately unrelated**: TNT AI CRM, and Healthcare or HR ([00 §10]) |
| **Descriptors** | 25–30 per domain, authored by someone with that domain's knowledge, **not by the platform team** |
| **Goals** | 50 per domain, realistic phrasing, including ambiguous and unanswerable ones |
| **Ground truth** | The correct capability (or "none") per goal, labelled by the domain author **before** any run |
| **Catalogue conditions** | (a) single domain, (b) **both domains merged** — cross-domain confusion is the real test |
| **Presentation** | Structural filter, then top-N by embedding, exactly as [08 §3.2] specifies. **Names never presented** |

### 7.3 Success criteria

| Metric | Threshold | Why this number |
|---|---|---|
| **Top-1 accuracy** | **≥ 80%** | Below this, the planner is wrong often enough that replanning dominates cost |
| **Top-3 accuracy** | **≥ 95%** | The model sees a candidate set; if the right answer is in the top 3 it can usually recover |
| **Unanswerable detection** | **≥ 90%** correctly returning "none" | Fabricating a capability for an impossible goal is worse than failing ([08 §5]) |
| **Cross-domain confusion** | **≤ 2%** selecting from the wrong domain in the merged catalogue | The clearest signal that descriptors are too generic |
| **Chaining accuracy** | **≥ 75%** on multi-step goals | Tests §3.2's symbolic effects specifically |
| **Degradation from single to merged** | **≤ 5 points** top-1 | If accuracy collapses when the catalogue doubles, it will not survive a real tenant |

**Thresholds are proposals and should be argued with before the spike runs**, not after results are in. Setting them afterwards is how a failed experiment becomes a passed one.

### 7.4 Ablations

Cheap, and they tell us which fields carry the weight:

| Ablation | Question |
|---|---|
| Remove `disambiguation` | Does it improve near-duplicate selection enough to justify mandating it? (§3.4.1) |
| Remove `effects` | Is symbolic chaining doing real work, or is the model chaining from text anyway? |
| Remove `examples` | Are exemplars pulling their weight in the embedding? |
| Remove `action`/`object`, free-text only | **The §2.1 comparison, run rather than argued** |
| Structural filter disabled | How much does deterministic narrowing contribute? |

### 7.5 Outcomes and what each means

| Result | Interpretation | Action |
|---|---|---|
| **All thresholds met** | H holds. The thesis is validated | Proceed. Freeze A6 as v1.0 and begin planner work |
| **Top-1 low, M2a high** | The right capability was **presented** but not chosen first | **Not a schema failure.** Improve ranking and presentation ([08 Q1]); proceed |
| **M2a high, M2b low** | The right capability was presented and the model still did not pick it | A **descriptor-clarity** problem — most likely `disambiguation` (§3.4.1). Tighten authoring and re-run |
| **Cross-domain confusion high** | Descriptors are too generic; `object` and `disambiguation` are under-specified | Tighten authoring rules (§5) and re-run. **Schema change, not planner change** |
| **Chaining accuracy low** | Symbolic effects are not working — likely inconsistent symbols (§3.2's stated limitation) | Strengthen §5.3 and §6's advisory checks; re-run |
| **Degradation steep with catalogue size** | The approach does not scale to real tenants | **Serious.** Revisit presentation strategy ([05 §3.3.3]) before revisiting the schema |
| **Free-text ablation matches or beats the structured schema** | The structure is not earning its authoring cost | **Simplify the schema.** A real and acceptable outcome |
| **All variants fail** | **[ADR-0000 §3.2] is falsified** | §7.6 |

### 7.6 If the spike fails outright

Stated in advance, so the decision is not made under pressure after a disappointing week:

1. **Do not let the planner see names.** That is the tempting fix and it falsifies the platform thesis by increments ([ADR-0000 §14.1]).
2. **Escalate to an ADR.** A descriptor model that cannot support name-free selection is a platform-level finding, not a tuning problem.
3. **The options, in order of preference:** enrich the descriptor further (more structure, better authoring tooling, author-supplied negative examples) → change *presentation* rather than the descriptor (hierarchical narrowing, iterative refinement, a retrieval step before selection) → **accept a reduced claim**: the platform is domain-agnostic in *architecture* but requires per-domain descriptor tuning to reach production accuracy.
4. **The third option is survivable and honest.** It would mean [ADR-0000 §3.2]'s thesis holds structurally but costs more per domain than claimed — a material change to [00]'s adoption story, and one that must be written down rather than absorbed silently.

---

## 8. How selection consumes the descriptor

Tying the schema to [08 §3.2] and [05 §3.3.2]:

| Stage | Uses | Effect |
|---|---|---|
| **Authorization filter** | `required_scopes` | Unauthorized capabilities are **never presented** ([18 §3.8.1]) |
| **Structural filter** | `action`, `object`, `side_effect_class`, `kind`, tags from behavior filters | Cuts the catalogue hard, deterministically |
| **Affordability filter** | `cost_hint` | Unaffordable capabilities are not presented ([08 §3.8]) |
| **Symbolic chaining** | `effects` | Builds candidate chains for multi-step goals |
| **Semantic ranking** | Embedding of `summary` + `description` + `disambiguation` + `examples` | Orders what survives |
| **Presentation** | `summary`, `disambiguation`, `input_schema`, and an **opaque handle** | What the model sees. **Never `id`** |
| **Binding** | `id`, `version` | Recorded after selection ([02 §3.7]) |

**The model sees an opaque handle, not an ID.** The handle is meaningless outside the request, so nothing in the model's output can reference a capability by name — which makes [ADR-0000 P17]'s guarantee structural at the presentation boundary, not merely a convention in the prompt.

---

## 9. Contracts & invariants

| # | Invariant | Enforced by |
|---|---|---|
| I1 | `action` is from the closed set; the set changes only by ADR | Registration validation |
| I2 | No text field contains a capability-ID pattern | Registration validation ([§6]) |
| I3 | A capability's `id` is **never** presented to a planner or a model | Presentation uses opaque handles (§8) |
| I4 | `disambiguation` is present when a sibling shares `action` + `object` | Registration validation |
| I5 | Effect symbols are plugin-namespaced and matched by exact equality | Validation + resolver |
| I6 | Descriptors contain no platform-defined domain vocabulary | Schema shape; plugin fields are opaque |
| I7 | Examples validate against the declared schemas | Registration validation |
| I8 | Registration reports near-duplicate symbols and embedding collisions | Advisory checks |
| I9 | The schema is **not frozen** until §7's spike passes | This document's status |

---

## 10. Open questions

| # | Question | Impact | Resolve by |
|---|---|---|---|
| Q1 | Are twenty actions the right number? Too few forces `invoke_external`; too many becomes an ontology | Selectivity of the strongest deterministic filter | **The spike** — measure action distribution across 50 real descriptors |
| Q2 | Should `effects` symbols be cross-plugin shareable via a declared alias, so two plugins in one domain can chain? | Without it, chaining works within a plugin and rarely across | After the spike; a real limitation (§3.2) |
| Q3 | Is one embedding over four concatenated fields right, or should fields be embedded separately and fused? | Separate embeddings allow weighting; one is simpler and cheaper | **Spike ablation** (§7.4) |
| Q4 | Should authors supply **negative** examples — inputs this capability should *not* handle? | Likely improves near-duplicate discrimination; adds authoring burden | Spike, if `disambiguation` alone is insufficient |
| Q5 | Who curates symbol vocabularies within a domain — plugin author, consumer, or nobody? | Determines whether cross-plugin chaining is achievable at all | [05], after the spike |

---

## 11. References

- [ADR-0000](../26-adrs/ADR-0000-platform-philosophy.md) — P1 (§2.1), P17 (§8), §3.2 thesis (§7.6), §14.1 falsification
- [ADR-0011] registry · [ADR-0019] capability/tool · [ADR-0036] this schema
- [05 §3.2.2](../05-plugin-system.md) — the descriptor's home · [05 §3.3.3] presentation at catalogue scale
- [08 §3.2](../08-planner.md) resolution order · [08 §3.9] validation · [09 §3.3] tool contract · [27 §3.5] behavior filters
- [A5 §4.4](A5-data-model.md) — physical storage · [ARCHITECTURE-REVIEW G3, R2]
- External: STRIPS-style symbolic planning · hybrid retrieval literature

---

## Definition of done

**The schema is sufficient for [08]'s planner to select correctly across two unrelated domains without a single name literal — demonstrated by §7's spike, not asserted.**

Secondary bars:
1. §7.3's thresholds are agreed **before** the spike runs.
2. §7.6's failure path is decided in advance, so a disappointing result does not become a quiet concession to naming.
3. §6's validation is implementable as-is, and its two advisory checks catch the near-duplicate failure at authoring time.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial candidate. Three-layer hybrid model: closed action vocabulary, opaque symbolic effects for chaining, opaque domain terms, and targeted natural-language fields including mandatory `disambiguation`. Includes the validation spike protocol, thresholds, ablations, and the pre-agreed failure path | Pending — **candidate until §7 passes** |
