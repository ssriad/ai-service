# NN — Document Title

> **Status:** Draft | In Review | Approved | Amended | Superseded
> **Version:** 1.0
> **Wave:** W_
> **Depends on:** [NN], [NN]
> **Depended on by:** [NN], [NN]
> **ADRs:** [ADR-NNNN](26-adrs/ADR-NNNN-slug.md)
> **Last reviewed:** YYYY-MM-DD

---

## 1. Purpose & scope

What this document decides, in two or three sentences.

**In scope:** …

**Explicitly not in scope:** each exclusion paired with the document that owns it. An exclusion without a destination is a gap, not a boundary.

---

## 2. Context & constraints

The forces acting on this design: requirements it must satisfy, decisions from earlier documents it must respect, and physical or operational limits it cannot escape. State constraints that are negotiable separately from those that are not.

---

## 3. Design

The substance. Structure freely, but cover:

- **Concepts** — the nouns this document introduces, each defined against [02] and [A1].
- **Contracts** — every port: purpose, operations, guarantees, error semantics, concurrency and cancellation semantics. A port specified without error and cancellation semantics is incomplete.
- **Data shapes** — schemas, envelopes, payloads, with field-level semantics.
- **Behaviour** — state machines and sequence diagrams for anything with more than one valid ordering.
- **Configuration** — what is tunable, its default, and the consequence of changing it.

Interface sketches may use Go-shaped pseudo-signatures where prose would be ambiguous. Label them:

> *Non-normative illustration. Not an implementation.*

---

## 4. Contracts & invariants

The normative core. Numbered, testable statements using RFC 2119 language.

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | … `MUST` … | component | test / lint / runtime check |

An invariant with no enforcement mechanism is a wish. Name one or remove the invariant.

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| … | … | fail-fast / degrade / retry / queue | … | metric, alert, or log |

Cover at minimum: dependency unavailable, dependency slow, malformed input, resource exhaustion, partial failure mid-operation.

---

## 6. Tradeoffs & rejected alternatives

The chosen design, then **at least two** rejected alternatives.

### Chosen: …
**Gains:** … **Costs:** … **Accepted risks:** …

### Rejected: …
**What it would have given us:** … **Why rejected:** … **What would make us reconsider:** …

Quantify where possible. "Slower" is not a tradeoff; "one extra network hop, ~1–3 ms p50, in exchange for crash isolation" is.

---

## 7. Extension points

How a plugin, adapter, or future component hooks in **without modifying core code**. For each: the interface, the registration mechanism, the constraints, and a worked example described in prose.

If this document introduces no extension point, say so and justify it.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | … | … | … | [NN] / [ADR-NNNN] / awaiting decision |

Every open question has a destination. None are left dangling.

---

## 9. References

- Internal: [NN §x.y] — why it is relevant
- ADRs: [ADR-NNNN](…) — the decision this document depends on
- External: prior art, specifications, papers — with what was taken from each

---

## Definition of done

The specific, falsifiable bar for this document. Restate it concretely — not "is complete", but e.g. *"a third party can author a conforming plugin from this document alone, and the platform can reject a non-conforming one automatically."*

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | YYYY-MM-DD | Initial | — |
