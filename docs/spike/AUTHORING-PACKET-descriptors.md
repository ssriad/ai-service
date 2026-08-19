# Authoring Packet — Capability Descriptions

**For:** the CRM/Sales practitioner, and the Healthcare/Clinical Operations practitioner
**Time:** about a day
**Send this packet on its own**, after the requests packet is complete. Do not send both together.

> **A note on the examples below.** Every example in this packet is from a **document library** — a domain deliberately unrelated to yours. That is on purpose: examples from your own domain would steer what you write, and we need your descriptions to reflect your system, not our examples.

---

## What we are asking you to do

Describe **25–30 things your system can do**, following the template.

The catch, and the entire point of the exercise:

> **The system that reads your descriptions will never see the name of any capability.**
> It has to choose the right one from your description alone.

You are not writing documentation for a human who can also see a function name and guess. You are writing for something that has only your words.

**Please do not look at the request set.** Someone else wrote 100 realistic requests, and we deliberately keep the two apart — if you write descriptions with those requests in mind, they will match, and the test proves nothing.

---

## Why we are testing this

The platform is meant to work for any domain — CRM, healthcare, HR, anything — without us building domain knowledge into it. That only works if a description written by *you* is enough for the system to pick correctly.

If it is not, we need to know now, before we build on the assumption. **A poor result here is a genuinely useful finding.** Please write these as you would for a real integration, not to pass a test.

---

## The template

```yaml
action:      # one of the 20 verbs below — pick the closest
object:      # what it acts on, in your words, prefixed with your domain
qualifiers:  {}          # optional: any refinement that distinguishes it

effects:
  requires:  []          # what must already exist before this can run
  produces:  []          # what becomes available afterwards

side_effect_class:       # read | write | destructive | external_effect
idempotent:              # true if running it twice is harmless

summary:      # ONE sentence, under 200 characters
description:  # one paragraph, under 1000 characters

disambiguation:          # REQUIRED if another of your capabilities could be confused with this
  use_when:        []
  do_not_use_when: []

input_schema:  {}        # what it takes — informal JSON shape is fine
output_schema: {}        # what it returns
examples:      []        # 2–5 realistic input/output pairs
```

---

## The 20 verbs

Pick the closest. These describe the *shape* of an operation, not your domain.

| | | | |
|---|---|---|---|
| `retrieve` | `search` | `list` | `create` |
| `update` | `delete` | `compute` | `transform` |
| `validate` | `classify` | `extract` | `summarize` |
| `generate` | `compare` | `aggregate` | `notify` |
| `schedule` | `authorize` | `monitor` | `invoke_external` |

**If none fits, that is important — tell us.** It usually means the capability does two things and should be split. Occasionally it means our list is missing a verb, which is exactly the kind of thing this exercise is meant to surface.

**Do not use** `process`, `handle`, `manage`, `execute` — they are not really verbs, they describe nothing, and everything would end up using them.

---

## The rules

| Rule | What it means in practice |
|---|---|
| **One capability, one action** | If your description needs the word "and", it is two capabilities. Split them |
| **Describe behaviour, not implementation** | *"Returns the current record"* — not *"queries the accounts table"*. No endpoints, no status codes, no table names |
| **Say what fails, and when** | *"Fails if the identifier does not exist"* is a selection signal. So is *"never fails; returns an empty list"* |
| **Reuse your symbols exactly** | If two capabilities work with the same thing, spell it identically. `crm.account` and `crm.account_record` are two different things to the system, even if they are the same to you |
| **Symbols name things, not events** | `library.document`, not `library.document_published`. Singular, not plural |
| **Disambiguate look-alikes** | If two of your capabilities could be confused, say when to use each — **but never name the other one** (see below) |
| **Realistic examples** | Real-shaped inputs and outputs, with names and identifiers replaced by placeholders |

### The one rule that is easy to break

In `disambiguation`, you may **describe** an alternative but never **name** it:

| ✅ Allowed | ❌ Not allowed |
|---|---|
| *"…when matching by attributes rather than an identifier, use the capability that searches instead"* | *"…use `crm.search_accounts` instead"* |

The system must never see a capability name, including inside someone else's description. Validation will reject a description containing one.

---

## Worked example

**Deliberately from a different domain — a document library — so it teaches the shape without steering what you write.**

Two capabilities that are easy to confuse. Note how `disambiguation` separates them.

```yaml
# ---------- A ----------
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
  the current published version with full text and metadata. Fails if the
  identifier does not exist or the document has been withdrawn. Does not
  search, and does not return earlier versions.
disambiguation:
  use_when:
    - "the exact catalogue identifier is already known"
    - "the full text is needed, not a summary or a snippet"
  do_not_use_when:
    - "matching by title, author, or subject rather than identifier —
       use the capability that searches the catalogue instead"
    - "an earlier revision is required"
examples:
  - input:  { document_id: "LIB-2024-0113" }
    output: { title: "Annual Review", content: "…", published_at: "2024-03-02" }

# ---------- B ----------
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
  Searches the catalogue and returns ranked matches, each with a short
  snippet rather than full content. Returns an empty list when nothing
  matches; never fails for a no-match query.
disambiguation:
  use_when:
    - "the identifier is unknown and the document must be found by attributes"
    - "several candidates are acceptable and will be narrowed later"
  do_not_use_when:
    - "the exact identifier is already known — retrieving directly is
       cheaper and returns full content"
    - "the full document text is required in the result"
```

### What that example is showing you

| Detail | Why it is there |
|---|---|
| Same `object`, different `action` | The most common way two capabilities get confused |
| **Different `produces`** — `document` vs `document_match` | This matters more than it looks. Something that needs full content requires `library.document`, and a *match* will not satisfy it. Getting symbols right is what lets the system chain steps together |
| `disambiguation` describes the sibling, never names it | The rule above |
| Failure behaviour in the description | *"Fails if…"* and *"never fails…"* both help the system choose |

---

## About `requires` and `produces`

These let the system work out that it needs to do one thing before another — **without understanding your domain at all.** It just matches the strings.

So if capability A `produces: [library.document]` and capability B `requires: [library.document]`, the system knows B comes after A. It has no idea what a document is, and does not need to.

| Do | Don't |
|---|---|
| Use the same spelling everywhere | Mix `document`, `document_record`, `doc` |
| Prefix with your domain — whatever you call it | Use bare words that might collide |
| Leave `requires` empty for lookups that need nothing first | Invent dependencies that are not real |

**Most lookups have empty `requires`.** That is normal.

---

## What to tell us as you go

Please keep a short note of:

- Any capability where **none of the 20 verbs fit**
- Any capability you **wanted to split** but were not sure how
- Any pair where you **struggled to write `disambiguation`**
- Roughly **how long** the 25 took
- Which template field you found **hardest**

**This is genuinely as valuable as the descriptions.** If the template is awkward, we need to know now — a system that only works when experts write the descriptions is not a system that works.

---

## Checklist

- [ ] 25–30 capabilities, covering the main things your system does
- [ ] Every one uses a verb from the 20
- [ ] `summary` and `description` within their limits
- [ ] `disambiguation` filled in for every look-alike pair
- [ ] **No capability names anywhere in any text**
- [ ] Symbols spelled consistently and domain-prefixed
- [ ] 2–5 realistic examples each, with sensitive data replaced
- [ ] Notes captured, per the section above
- [ ] **You have not read the requests packet** — or you have told us that you have
- [ ] File committed, so we can record its hash before anything is run

---

## What happens next

Your descriptions and the request set are frozen and hashed. Someone labels which capabilities correctly answer which requests. Then we run it and measure whether the system picks correctly — with your capability names hidden throughout.

If it does, the platform's core assumption holds. If it does not, **we fix the template or the guidance — not by letting the system see the names.** That option is ruled out in advance, precisely so a disappointing result cannot quietly become a shortcut.
