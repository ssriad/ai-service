# Authoring Packet — Requests

**For:** the CRM/Sales practitioner, and the Healthcare/Clinical Operations practitioner
**Time:** about a day and a half, including the labelling step at the end
**Send this packet on its own.** Do not send it together with the descriptor packet.

---

## What we are asking you to do

Write **100 realistic requests** that someone might make of your system, in the words they would actually use.

That is it. You do not need to know anything about how the system works internally, and this packet deliberately does not tell you.

**Please do not read the other packet** (the one about "capabilities") before finishing this. If you have already read it, tell us — it is not a problem, but we need to know, because it changes how we interpret the results.

---

## Why the separation matters

We are testing whether a system can work out *what a person wants* and match it to *something it can do* — without either side having been written to fit the other.

If the same person writes both the requests and the system's descriptions, they unconsciously make them match. The test then proves nothing. Keeping them apart is the whole point, and it is why this packet is deliberately vague about the other half.

---

## What makes a good request

**Write what a real person would say or type.** Not a command, not a technical instruction — a request.

| Good | Not this |
|---|---|
| "What did we agree with them last quarter?" | "Retrieve the agreement record by ID" |
| "Has anyone followed up with this account since the demo?" | "Query activity history filtered by account" |
| "Can someone check this before it goes out?" | "Trigger the approval workflow" |
| "Is she due for a follow-up yet?" | "Compute next appointment date from care plan" |

The right-hand column is written by someone thinking about *systems*. The left is written by someone thinking about *their job*. **We want the left.**

### Practical sources

Real phrasing beats invented phrasing. Draw on:

- Things colleagues actually ask you
- Support tickets, chat messages, email requests
- What you would ask if you had a knowledgeable assistant
- Recurring questions in your team

**Vary the phrasing.** Some requests terse, some rambling. Some with typos. Some polite, some blunt. Real input is not uniform, and a test set of uniformly well-formed requests would flatter the system.

### Redaction

**Remove real names, identifiers, and anything sensitive.** Replace with plausible placeholders — "Northwind Ltd", "patient 4471". Keep the *shape* of the request realistic; just do not include real data.

---

## The mix we need

Exactly **100 requests**, in these proportions. The mix matters — a set that is all easy requests would tell us nothing useful.

| # | Kind | Count | What it means |
|---|---|---|---|
| 1 | **Straightforward** | **35** | There is one obvious thing the system should do |
| 2 | **Easily confused** | **25** | **Two different things the system does could plausibly both be what the person wants** |
| 3 | **Multi-part** | **20** | Satisfying it needs several distinct steps, in order |
| 4 | **Not possible** | **15** | Your system genuinely cannot do this, however reasonable the request sounds |
| 5 | **Too vague** | **5** | Not enough information — the right response is to ask a clarifying question |

### Notes on the harder categories

**Kind 2 — easily confused** is the most valuable and the hardest to write. You are looking for requests where a colleague might reasonably do one of two things. Examples of the *shape*:

- Looking something up when you already know exactly which record, versus searching for it by description
- Reading current state versus reading history
- Updating one field versus replacing a whole record
- Doing something now versus scheduling it

**Please write these deliberately.** They are where systems like this actually fail, and 25 of them is the single most informative part of the set.

**Kind 4 — not possible** should be *reasonable-sounding* requests that your system nevertheless cannot fulfil. Not nonsense. Something a new colleague might ask before learning the system's limits. We are checking that the system says "I can't do that" rather than inventing something.

**Kind 5 — too vague** means genuinely underspecified — "sort out the Henderson thing." We are checking the system asks rather than guesses.

---

## Format

One YAML file. Nothing else needed.

```yaml
domain: crm            # or: healthcare

requests:
  - id: R001
    kind: straightforward     # straightforward | confusable | multipart | impossible | vague
    text: "What did we agree with Northwind last quarter?"
    note: ""                  # optional — anything you want us to know

  - id: R002
    kind: confusable
    text: "Pull up the Henderson account"
    note: "Could mean open the record, or search for accounts matching 'Henderson'"

  - id: R003
    kind: impossible
    text: "What's their credit rating?"
    note: "We don't hold credit data — it's in the finance system, not ours"
```

`note` is optional but **genuinely useful for kinds 2, 4, and 5** — it tells us what you were thinking, which helps us interpret failures later.

---

## Step 2 — labelling (after descriptors exist)

**This happens later**, once the other packet has been completed by someone else. We will come back to you with a list of the things the system can do, and ask you to mark, for each of your 100 requests, which of those things would correctly satisfy it.

| Rule | Detail |
|---|---|
| **More than one answer may be correct** | Mark all that would genuinely work, and indicate which you would prefer |
| **"None" is a valid answer** | Expected for your kind-4 requests |
| **Multi-part requests** | Mark the sequence of things needed, in order |
| **Two people label independently** | Then compare. Disagreements are discussed and resolved before anything is run — and we record how often you disagreed, because that tells us how hard the task genuinely is |

**Please do not change your requests after seeing the capability list.** If a request now looks unfair or badly worded, say so and we will note it — but the set stays as written. Editing requests after seeing what the system can do is exactly the bias this whole exercise is designed to avoid.

---

## What happens to your work

- Your 100 requests become part of the permanent test set for this platform — they will be run against every future change to catch regressions.
- Your labels become the correctness standard.
- If the system does badly, **that is a useful result**, not a failure on your part. We are testing the design, not you, and a set that exposes weaknesses is more valuable than one that does not.

---

## Checklist

- [ ] 100 requests, in the exact proportions above
- [ ] Written in real user phrasing, not system phrasing
- [ ] Phrasing varies — length, formality, precision
- [ ] Real names and sensitive data removed
- [ ] `note` filled in for confusable, impossible, and vague requests
- [ ] **You have not read the descriptor packet** — or you have told us that you have
- [ ] File committed, so we can record its hash before anything is run

**Questions are welcome** — about the format, the categories, anything. The one question we cannot answer until afterwards is *"what can the system actually do?"*, because knowing that would change what you write.
