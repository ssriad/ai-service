# 18 — Security

> **Status:** Draft — awaiting approval
> **Version:** 1.2
> **Wave:** W5
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [01](01-architecture.md), [05](05-plugin-system.md), [09](09-tool-system.md), [11](11-memory.md), [12](12-rag.md), [16](16-streaming.md), [23](23-observability.md)
> **Depended on by:** [19], [20], [22], [24]
> **ADRs:** [ADR-0002] plugin isolation · [ADR-0010] prompt logging · [ADR-0013] authorization boundary · [ADR-0033] telemetry zones · [ADR-0034] capability-based security
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

This document states the platform's **threat model** and the controls that answer it — and, equally importantly, **which controls are structural and which depend on someone remembering**.

That second part is the document's spine. The principle it serves: *if a feature can only be secure because developers remember to do the right thing, the architecture should be reconsidered.* §3.13 audits every control against that standard and names the residue honestly.

**In scope:** threat model · zero trust at every boundary · authentication and authorization · capability-based security · secrets · defense in depth · AI-specific threats and their residual risk · data protection · plugin sandboxing and supply chain · provider isolation · audit · **the structural-versus-disciplinary audit** · compliance hooks · security testing.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Tenant isolation *mechanisms* per store | [19] |
| Telemetry zone implementation | [23 §3.14] |
| Network topology, secret delivery infrastructure | [22] |
| Domain-specific compliance rules | **The consumer.** The platform provides hooks, never regimes ([ADR-0000 P1]) |
| Test implementation | [24 §8] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| The runtime does not own user authorization ([ADR-0013]) | We authenticate callers and enforce **capability-level** authorization from claims we verify but do not compute |
| No tenant configuration or secrets at rest ([ADR-0000 P19]) | Secrets transit `ConfigurationProvider` and live only in memory |
| Capabilities resolved by requirement ([ADR-0000 P17]) | **Authorization precedes selection** — the strongest single control in the platform (§3.8) |
| One-directional narrowing ([ADR-0000 P18]) | Privilege escalation across delegation is structurally impossible |
| Fail closed on safety ([ADR-0000 P8]) | Every security control denies on failure |
| Plugins are out-of-process ([ADR-0002]) | Crash and network isolation are available; they are not sufficient alone |
| Observability is a leakage surface ([ADR-0033]) | Telemetry is inside the threat model, not adjacent to it |

---

## 3. Design

### 3.1 Threat model

#### 3.1.1 Assets, ranked

| # | Asset | Why it ranks here |
|---|---|---|
| 1 | **Tenant data confidentiality and isolation** | Cross-tenant leakage is the failure an internal platform does not recover from ([00 §6.3 S11]) |
| 2 | **Consumer credentials** transiting configuration | A leaked provider key is the consumer's incident, caused by us |
| 3 | **Execution integrity** | If a run can be steered to act outside its grants, every other control is moot |
| 4 | **Audit integrity** | An audit trail that can be altered or has gaps cannot support any claim we make |
| 5 | **Model access (cost)** | Abuse is a direct financial loss and a denial-of-service vector |
| 6 | **Platform availability** | Important, and deliberately below integrity — failing closed is preferable to failing open |

#### 3.1.2 Actors

| Actor | Capability assumed |
|---|---|
| **External attacker** | No credentials. Can reach public endpoints |
| **Malicious end user** | Legitimate access through a consumer app. **Controls conversation input** |
| **Compromised consuming application** | Can assert arbitrary claims within its grant ceiling, and can alter its own configuration ([01 §3.9.3]) |
| **Malicious or compromised plugin** | Runs arbitrary code inside its sandbox; controls its own responses |
| **Compromised provider** | Can return arbitrary content, including injection payloads |
| **Poisoned knowledge source** | Content containing instructions — **the indirect injection vector** (§3.7.2) |
| **Insider operator** | Legitimate platform access. Constrained by audit, not by prevention |

#### 3.1.3 STRIDE across the trust boundaries

Boundaries are from [01 §3.9].

| Boundary | Spoofing | Tampering | Repudiation | Info disclosure | DoS | Elevation |
|---|---|---|---|---|---|---|
| **Client → Edge** | mTLS/service JWT + signed claims | TLS; claim signature | Audit with asserting identity | TLS; tenant scoping | Rate limits, quotas | Grant ceiling (§3.4.3) |
| **Edge → Core** | In-process; context constructed once | `ExecutionContext` immutable, derived-only | Graph records every decision | Zone model ([23 §3.14]) | Budgets, bounds | **Narrowing-only derivation** |
| **Core → Plugin** | mTLS + plugin identity | Signed artifacts; manifest hash | Every invocation audited | Narrowed context; no raw claims | Per-plugin limits | Original-principal scoping ([04 I8]) |
| **Core → Provider** | Provider auth | TLS | Every call recorded | Redaction; no secrets in prompts | Rate limits, budgets | n/a |
| **Core → Config** | mTLS | Signature; schema validation | Config resolution audited | Secrets memory-only | Cache; stale-serving | **Grant ceiling** |
| **Telemetry** | Backend auth | Append-only audit | Audit access audited | **Three zones** | Sampling, cardinality bounds | Zone authorization |

### 3.2 Zero trust

> **Nothing is trusted because it is "internal."**

| Boundary | Validated every time |
|---|---|
| Client request | Caller identity, claim signature, issuer, audience, expiry, **grant ceiling** |
| `ExecutionContext` on any hop | Derived, never reconstructed; narrowing-only |
| Capability resolution | Tenant, principal, scopes — **before candidates are returned** |
| **Tool invocation** | **Re-authorized immediately before dispatch** (§3.8.2) |
| Plugin call | Narrowed context; plugin identity; declared permissions |
| Plugin host-service callback | **Context re-validated on receipt** — never trusted as returned ([05 §3.6]) |
| Workflow resume | Claims re-validated against the current ceiling ([07 §3.9.4]) |
| Provider response | Treated as **untrusted content** (§3.7.2) |
| Configuration | Signature, schema, ceiling check |
| Telemetry query | Authorized and tenant-scoped like data |

**The two that matter most are the least obvious:** re-validating an `ExecutionContext` returned from a plugin, and re-authorizing at invocation rather than only at resolution. Both close windows that a "trusted internal" model leaves open.

### 3.3 Identity and authentication

| Boundary | Mechanism | The runtime does **not** |
|---|---|---|
| Consuming app → runtime | mTLS or service JWT | Issue or manage those identities |
| End user | **Claims asserted by the app**, signed, verified for signature/issuer/audience/expiry | Authenticate users, resolve roles, or hold a user model ([ADR-0013]) |
| Runtime → plugin | mTLS, plugin service identity | — |
| Plugin → systems of record | **Plugin's own credentials** | Forward user credentials, ever |
| Runtime → provider | Consumer-supplied credentials from configuration | Persist them (§3.5) |
| Runtime → `ConfigurationProvider` | mTLS, platform service identity | — |
| Operator | The organization's IdP | Own operator identity |

### 3.4 Authorization

#### 3.4.1 What the runtime decides, and what it does not

| Decision | Owner |
|---|---|
| Who the user is; what roles they hold; whether they may perform a *business* action | **Consuming application** ([ADR-0013]) |
| Whether the caller is who it claims | Runtime |
| Whether asserted claims are authentic and within the ceiling | Runtime |
| **Whether this principal may invoke this capability** | **Runtime** |
| Whether a side-effect class requires confirmation | Runtime |

#### 3.4.2 Scope model

Authorization is over **capability scopes**, not business permissions. A scope is an opaque string the consumer grants and the capability requires ([05 §3.2.2]); the platform matches sets and never interprets them.

**Deny by default, everywhere.** An absent scope is a denial, never a permission. No wildcard grants a capability that does not exist yet — a grant names scopes, and a new capability requiring a new scope is unreachable until explicitly granted.

#### 3.4.3 The grant ceiling, and its honest limit

The tenant grant ceiling ([01 §3.9]) bounds what a consuming application may assert. Because P19 means the consumer also supplies the ceiling, it is **not independent of the asserting party** — analyzed in full at [01 §3.9.3].

| Still defends against | No longer defends against |
|---|---|
| Stolen or forged claim-signing key | **Full compromise of the consuming application** |
| Bugs in the consumer's request path — the common case | — |
| Escalation within a compromised session (ceiling is cached, not per-request) | — |

**Compensating controls:** ceiling changes are audited with the asserting service identity, and widening beyond a configured rate is an **incident signal, not a silent config update**. Detectable, not preventable — and stated as such rather than presented as a boundary it is not.

### 3.5 Secrets

> **Secrets never enter the runtime domain.**

| Rule | Enforcement |
|---|---|
| Never persisted to any durable store | **No schema exists for them** ([01 I17]) |
| Memory-only, shortest TTL of any configuration class | Config class policy ([01 §3.12.2]) |
| Never written to L2 cache | Cache path excludes them |
| Never in logs, events, traces, metrics, or the **Execution Graph** | §3.5.1 |
| Never in a prompt | Prompt compilation has no secret input ([14 §3.6]) |
| Never forwarded to a plugin | Plugins use their own credentials ([05 §3.5]) |
| Rotation | Effective within the class TTL (≤5 min), no restart |

#### 3.5.1 Structural non-serializability

Redaction that depends on remembering to redact will fail. The control is **type-level**:

A secret is a distinct type that **implements no string, formatting, JSON, or logging representation** — its accessor is explicit and its default rendering is a fixed placeholder. Passing a secret to a logger, embedding it in an error, marshalling it into an event, or attaching it as a span attribute produces `[REDACTED]`, because **there is no code path that produces anything else**.

**This is the difference between "we redact secrets" and "secrets cannot be rendered."** The first is a policy someone can forget at 2am; the second is a compile-time and runtime property. It is the pattern §3.13 argues every control should aspire to.

### 3.6 Defense in depth

No single control is the only protection. A request passes through nine independent layers, each denying on its own authority.

```mermaid
flowchart TB
    R["Request"] --> L1["<b>1 · API authentication</b><br/><i>caller identity, claim signature</i>"]
    L1 --> L2["<b>2 · Grant ceiling</b><br/><i>assertion bounded by provisioning</i>"]
    L2 --> L3["<b>3 · ExecutionContext</b><br/><i>immutable, narrowing-only</i>"]
    L3 --> L4["<b>4 · Capability filtering</b><br/><i>unauthorized never presented</i>"]
    L4 --> L5["<b>5 · Plan validation</b><br/><i>policy + safety checks</i>"]
    L5 --> L6["<b>6 · Tool re-authorization</b><br/><i>at invocation, with arguments</i>"]
    L6 --> L7["<b>7 · Approval gating</b><br/><i>destructive side effects</i>"]
    L7 --> L8["<b>8 · Plugin sandbox</b><br/><i>process, network, resource</i>"]
    L8 --> L9["<b>9 · Output validation<br/>+ redaction</b>"]
    L9 --> OUT["Response"]

    L1 & L2 & L3 & L4 & L5 & L6 & L7 & L8 & L9 -.-> AUD[("<b>Audit</b><br/><i>every decision, allow and deny</i>")]

    style L4 fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style L6 fill:#e6f4ea,stroke:#137333,stroke-width:2px
    style AUD fill:#e8f0fe,stroke:#1a73e8
```

**Layers 4 and 6 are highlighted because they are the two doing the most work** (§3.8), and because they are independent: 4 prevents the model from ever considering an unauthorized action; 6 catches anything that reached invocation anyway.

**Layer 1's "claim signature" half is real** ([ADR-0045]): signature, issuer, audience, and expiry are verified against a deployment-configured key. Layer 1's "caller identity" half (mTLS or service JWT authenticating the consuming application itself, [§3.3]) and Layer 2 (the grant ceiling, pending `ConfigurationProvider`, §3.4.3) remain unbuilt — named gaps, not silently weakened controls.

### 3.7 AI-specific threats

Generic mitigations, no domain-specific policy ([ADR-0000 P1]). **Residual risk is stated for every one**, because a threat catalogue that claims complete mitigation is worse than none — it produces false confidence.

#### 3.7.1 The catalogue

| # | Threat | Platform mitigation | **Residual risk** |
|---|---|---|---|
| 1 | **Direct prompt injection** | Structured prompt compilation (roles, not concatenation); capability filtering; output validation; destructive gating | **Not solved.** A model can still be steered to produce harmful text or to misuse capabilities it legitimately holds |
| 2 | **Indirect prompt injection** | Content provenance and trust labelling (§3.7.2); retrieved content placed in data positions; **re-authorization at invocation** so poisoned content cannot grant capability | **The least-solved threat here.** Models do not reliably respect the instruction/data distinction |
| 3 | **Tool injection** | Schema + rule validation before policy; policy evaluates **arguments**, not just tool identity; side-effect gating | A tool whose schema permits dangerous values is dangerous. **Plugin author's responsibility** |
| 4 | **Data exfiltration** | Capability filtering (no general-purpose network tool by default); plugin egress allowlists; output redaction; audit | A *legitimate* `external_effect` capability is indistinguishable from exfiltration — which is why that class exists and can be approval-gated |
| 5 | **Prompt leakage** | **Secrets are never in prompts** (§3.5); instructions are not secrets | **Instructions are recoverable** by a determined attacker. The mitigation reduces the value of the leak, not its likelihood |
| 6 | **Jailbreak** | Provider safety + output validation + **capability filtering** | Not solved for *output*. **But a jailbroken model still cannot act beyond its grants** (§3.7.3) |
| 7 | **Excessive tool execution** | Bounded tool-calling loop; step, depth, and iteration limits; budget | **Structurally bounded.** Terminates by [06 §3.4.1] and [10 §3.8] |
| 8 | **Budget abuse** | Multi-dimensional budgets, rate limits, per-tenant quotas, cost ceilings | **Structurally bounded** |
| 9 | **Model abuse** — using a tenant's model access for unrelated work | Rate limits, cost ceilings, audit, anomaly detection | Detection is behavioural; a low-and-slow abuse within quota is hard to distinguish from use |
| 10 | **Agent abuse** — escalation via delegation | **One-directional narrowing** ([10 §3.10]); depth bounds; original-principal scoping | **Structurally prevented** for privilege. Cost abuse via wide trees is bounded by budget partitioning |

#### 3.7.2 Content provenance and trust labelling

The mechanism behind mitigations 1, 2, and 4.

| Content class | Trust | Placement |
|---|---|---|
| Platform system instructions | **Trusted** | System position |
| Consumer instructions and behaviors | **Trusted** | System position |
| End-user input | **Untrusted** | User position |
| Retrieved knowledge | **Untrusted data** | Data position, provenance-labelled |
| Tool and plugin results | **Untrusted data** | Data position, provenance-labelled |
| Memory content | **Untrusted data** — it was derived from earlier untrusted input | Data position |
| Model output | **Untrusted** until validated | — |

**Every non-trusted content block carries a provenance label into the prompt**, and prompt compilation ([14 §3.6]) places it structurally rather than concatenating. This gives the model the best available chance of distinguishing instruction from data.

**The honest limit:** it is a *chance*, not a guarantee. Current models do not reliably honour the distinction. The architecture's real defence against indirect injection is not that the model resists it — it is that **capability filtering and invocation-time re-authorization mean a successful injection cannot reach an action the principal could not have taken anyway**.

#### 3.7.3 The architectural claim worth stating plainly

> **Injection and jailbreak affect what the model *says*. They do not extend what it can *do*.**

| Because | Mechanism |
|---|---|
| The model is never shown unauthorized capabilities | Filtering precedes selection ([05 §3.3.2]) |
| The planner cannot reference an undiscoverable capability | [ADR-0000 P17] + plan validation check 3 ([08 §3.9]) |
| Every invocation is re-authorized with its arguments | Policy gate ([09 §3.8]) |
| Delegation cannot widen privilege | Narrowing-only derivation ([ADR-0000 P18]) |
| Destructive effects require confirmation bound to arguments | Approval digest ([09 §3.9.1]) |

**This is the platform's strongest security property, and it is architectural rather than model-dependent.** It does not make injection harmless — an attacker who can make the model emit misleading text has still caused harm — but it bounds the blast radius to *the actions the caller was already entitled to perform*.

### 3.8 Capability-based security

#### 3.8.1 Filter before presentation

The model receives a catalogue already filtered by tenant, principal scopes, behavior constraints, and budget ([08 §3.2]). **An unauthorized capability is never scored, never ranked, never presented.**

The alternative — presenting everything and validating afterwards — means the model *will* select unauthorized capabilities, and the only barrier is a check that must never have a bug. Filtering removes the option instead of guarding it.

#### 3.8.2 Two-phase authorization ([ADR-0034])

> **Every tool invocation is re-authorized immediately before execution.**

| Phase | When | Checks |
|---|---|---|
| **Resolution** | Planning time | Scope, tenant enablement, budget feasibility, behavior filters |
| **Invocation** | **Immediately before dispatch** | Scope **again**, plus **arguments**, current budget, current policy, side-effect gating |

**Why both, when the first appears sufficient:**

| Between planning and execution | Consequence |
|---|---|
| Time passes — seconds, or **days** for a suspended workflow | Grants may have been revoked ([07 §3.9.4]) |
| Arguments did not exist at planning time | Policy frequently depends on argument values ([09 §3.8]) |
| Budget has been consumed | A plan affordable at planning may not be at step twelve |
| Configuration may have changed | Policy and limits are refreshed ([01 §3.12]) |
| A capability may have been quarantined | [05 §3.4] |

**Neither phase is redundant.** Resolution-only would authorize against stale state and without arguments; invocation-only would let the model see and plan around capabilities it may not use — which is exactly the injection surface §3.8.1 closes.

#### 3.8.3 Approval is an additional control, never a substitute

> **A human approval does not authorize an unauthorized action.**

An approval-gated invocation passes the **full** policy gate first. Approval is layer 7 *after* layer 6 (§3.6), never instead of it. An approver cannot grant a capability the principal lacks — the request would not have been created, because the capability would never have been resolved.

**This ordering matters because the reverse is a natural-seeming mistake:** treating human approval as the authority makes the human the security boundary, which means social engineering replaces credential theft as the attack path.

### 3.9 Data protection

| Concern | Approach |
|---|---|
| **Classification** | Tenant-defined taxonomy; the platform enforces clearance without interpreting labels ([11 §3.6]) |
| **PII detection** | Pattern-based at ingestion, extraction, and output; streaming-compatible where pattern-class ([16 §3.9.2]) |
| **PII handling** | Tenant-configured: detect-and-redact, detect-and-reject, or retain-classified |
| **In memory** | Classified at extraction; retrieval-gated by clearance ([11 §3.4.2]) |
| **In knowledge** | Source ACLs honoured, with the staleness window stated ([12 §3.10.2]) |
| **In telemetry** | Three zones; capture-time redaction ([23 §3.14]) |
| **In transit** | TLS everywhere, including internal hops |
| **At rest** | Store-level encryption; per-tenant keys available for crypto-shredding ([11 §3.9.3]) |
| **Residency** | Region is a deployment property; routing filters on it ([14 §3.7.1]) |
| **Erasure** | Transitive through derivations ([11 §3.9.2]) |
| **Provider posture** | Data-handling and training-use attributes in the model registry, usable as routing constraints ([14 §3.3]) |

**The platform provides mechanisms; the consumer configures obligations** ([ADR-0000 P1]). There is no "GDPR mode" and no "HIPAA mode" — there are retention windows, classification, scoped deletion, export, residency routing, and audit, which a consumer composes into their regime. A platform encoding a regime would be wrong the moment the regime changed.

### 3.10 Plugin sandboxing and supply chain

#### 3.10.1 What the sandbox does and does not prevent

Honesty here matters, because "sandboxed" is often read as "safe."

| Prevented | **Not prevented** |
|---|---|
| Reaching runtime datastores (NetworkPolicy) | Misusing capabilities the plugin legitimately holds |
| Reaching other plugins directly | Returning malicious or manipulated **content** |
| Escalating beyond its granted scopes | Exfiltrating data through its **own allowed egress** |
| Exhausting runtime resources (limits, own pod) | Being slow, flaky, or subtly wrong |
| Crashing the runtime (out-of-process) | Consuming its own budget wastefully |
| Reading another tenant's data through the runtime | Whatever its own systems of record permit |

**A plugin is trusted with what it was granted, and nothing else.** The sandbox bounds reach, not intent — which is why plugin *content* is treated as untrusted data (§3.7.2) even from a first-party plugin.

#### 3.10.2 Supply chain

| Control | Requirement |
|---|---|
| **Signature** | Every plugin artifact signed; unsigned is rejected before the instance starts ([05 §3.12.2]) |
| **Publisher trust** | A **deployment-level** policy — an operator chooses trusted publishers |
| **Manifest integrity** | Manifest hash covered by the signature; alteration invalidates it |
| **SBOM** | Attached, scanned; policy-configurable blocking |
| **Build provenance** | SLSA-style attestation, recorded |
| **Version immutability** | A published `plugin@version` never changes |
| **Recorded per execution** | **Plugin identity, version, ABI, signature status, and provenance in every run's `VersionSet`** ([ADR-0000 §9.2 rule 4]) |
| **Verification is the runtime's** | Never delegated to a distribution channel ([05 §6]) |

**Recording provenance per execution is what makes a supply-chain incident tractable.** When a plugin version is found compromised, "which runs used it?" is a query, not an investigation.

#### 3.10.3 Provider adapters

Adapters are **platform modules, not plugins** — compiled in, reviewed, and gated by conformance ([15 §3.13]) including a live-provider run. They are trusted code, and the trust is bounded by review and testing rather than by sandboxing.

**Provider *responses* are untrusted** regardless (§3.7.2). A compromised provider returning an injection payload is in the threat model (§3.1.2).

### 3.11 Provider isolation

| Concern | Control |
|---|---|
| Credentials | Per tenant, memory-only, never shared across tenants |
| Blast radius | Per-deployment circuit breakers and bulkheads ([14 §3.18]) |
| Data handling | Registry attributes usable as routing constraints |
| Residency | Region filtering on deployments |
| Response trust | Untrusted content (§3.7.2) |
| Cost isolation | Per-tenant budgets prevent one tenant exhausting another's access |
| Content policy | **Refusals are never worked around by fallback** ([15 §3.5]) |

### 3.12 Audit

Specified in [23 §3.8]. The security-relevant obligations:

| Requirement | Rationale |
|---|---|
| **Denials are recorded as fully as approvals** | A denial pattern is an attack indicator; a success-only trail cannot show an attempted breach |
| Append-only, never sampled | A gap is a defect, not a tuning parameter |
| **Access to audit is itself audited** | Insider risk is constrained by observation, not prevention |
| Approval records carry the **argument digest** | Proves what was approved, not merely that something was |
| Ceiling changes are audited with the asserting identity | §3.4.3's compensating control |
| Retention is long and per-tenant policy | Investigations are retrospective by nature |

### 3.13 Security by architecture — the honest audit

> **If a control depends on developers remembering, the architecture should be reconsidered.**

Every control, classified. **Disciplinary controls are named, not hidden**, and each carries what would make it structural.

#### 3.13.1 Structural controls

These cannot be forgotten, because the alternative is not expressible.

| Control | Structural because |
|---|---|
| Tenant isolation | `ExecutionContext` is a mandatory parameter; RLS is in the session; an unscoped query returns nothing ([ADR-0000 P18], [19]) |
| Privilege escalation across delegation | The derivation API has **no widening operation** |
| Unauthorized capability reaching the model | Filtering precedes ranking; unauthorized candidates are never returned ([05 §3.3.2]) |
| Invocation bypassing policy | The gate is inside the **only** dispatch path ([09 §3.8]) |
| Secrets rendered in logs, errors, traces, events | **No serialization path exists** (§3.5.1), **and errors have no text field to hold one** ([A7 §3.1]) |
| Secrets persisted | **No schema exists** |
| Planner naming a capability | Banned-literal CI gate ([ADR-0000 P17], [03 §9.2]) |
| Plugin reaching runtime stores or other plugins | **Derived** egress policy ([A8 §9.1]) enforced in production and locally; no address is ever provided |
| Unsigned plugin admitted | Verification precedes process start |
| Runaway loops, trees, budgets | Bounded by construction, with termination proofs ([06 §3.4.1], [08 §3.11.3], [10 §3.8]) |
| Approval replay against altered arguments | Digest binding ([09 §3.9.1]) |
| Tenant identity in a shared metrics backend | Not a label; registration rejects it ([23 §3.6.2]) |
| Provider name outside its adapter | Banned-identifier scan ([03 §9.2]) |
| Business domain in core | Banned-noun gate ([ADR-0000 §4.1]) |

#### 3.13.2 Disciplinary controls — the residue

**These depend on someone doing the right thing.** Each is named with its detector and what would make it structural.

| Control | Depends on | Detector | Path to structural |
|---|---|---|---|
| ~~**Errors not carrying content**~~ | — | — | ✅ **CLOSED — now structural.** [A7 §3.1] / [ADR-0037]: the error type has no free-text message field, so there is nowhere to interpolate content. Leakage is a compile-time impossibility |
| **Redaction pattern coverage** | The tenant configuring the right patterns | PII-detection rate; sampling | **Not fully closable** — the platform cannot know what a tenant considers sensitive. Ship a strong default set and report coverage |
| ~~**Plugin egress allowlists**~~ | — | — | ✅ **CLOSED — now structural.** [A8 §9.1]: the allowlist is **derived** from manifest declarations and rendered for both the production NetworkPolicy and the local egress proxy. Undeclared egress is rejected at admission, and a negative conformance test asserts denial in both environments |
| **Audit call-site completeness** | Every security-relevant path calling the writer | Audit-completeness tests | ✅ **CLOSED — now structural.** [ADR-0043], [A5 §4.8]/[§4.8b]: audit writes go through `ports.Tx.Audit()` (tenant-bound) or `ports.PlatformAuditWriter` (tenant-less — admission, pre-tenant-resolution denials), wired into the gRPC interceptor stack's denial path and the app-layer capability-resolution/invocation/admission call sites, mirroring the move that made telemetry structural ([06 §3.9]) |
| **Validator configuration** | The tenant enabling output validators | Validation-failure rate; absence detection | A non-removable platform baseline validator set, tenant validators additive |
| **Plugin author's argument schema tightness** | The plugin author constraining inputs | Conformance review; side-effect class review | **Not closable** — the platform cannot know what a safe value is in the plugin's domain |
| **Consumer claim-assertion correctness** | The consuming application asserting truthfully | Ceiling checks; anomaly detection ([01 §3.9.3]) | **Not closable under [ADR-0013]** — an accepted, documented limit |
| **Golden-set maintenance** | The consumer keeping evaluation sets current | Staleness detection ([12 Q2]) | Not closable; surface staleness prominently |

**Three of these are now closed** — errors, by [ADR-0037]; derived egress allowlists, by [A8 §9.1]; audit call-site completeness, by [ADR-0043]. None remain in the "should be closed before P1" state as of this revision.

**Four are not closable**, and saying so is the point: consumer claim correctness, tenant pattern coverage, plugin schema tightness, and golden-set maintenance all depend on parties outside the platform. The architecture's job is to **bound their blast radius and make their failure visible**, which it does — not to pretend they are solved.

### 3.14 Compliance hooks

The platform enables sector-specific compliance **without embedding any regime** ([ADR-0000 §4 NG-list]).

| Requirement pattern | Hook |
|---|---|
| Data residency | Region-constrained deployment routing ([14 §3.7.1]) |
| Right to erasure | Transitive erasure ([11 §3.9.2]); scoped deletion ([04 §3.7.3]) |
| Right to export | Tenant and memory export |
| Retention limits | Per-layer, per-classification retention ([11 §3.6]) |
| Access audit | [23 §3.8], including audit-access auditing |
| Consent-scoped processing | Classification + clearance gating |
| Data minimization | Zone model; content capture off by default |
| Provider data handling | Registry attributes as routing constraints |
| Encryption and shredding | Per-tenant keys ([11 §3.9.3]) |
| Human oversight | Approval and escalation as runtime primitives ([09 §3.9], [10 §3.12]) |
| Decision explainability | Execution Graph ([23 §3.12]) |

**A regulated consumer composes these into their obligations.** The platform never asserts compliance with a regime — it provides the mechanisms and the evidence, and the consumer's own assessment does the rest.

### 3.15 Security testing obligations

| Category | Requirement |
|---|---|
| **Cross-tenant leakage** | Every store, every cache, every index, every telemetry path. **No acceptable failure** |
| **Authorization matrix** | Every capability × every scope combination, including absence |
| **Two-phase authorization** | Grant revoked between resolution and invocation ⇒ denial (§3.8.2) |
| **Approval integrity** | Replay against altered arguments ⇒ rejection |
| **Injection corpus** | Direct and indirect payloads; **asserts capability bounds hold**, not that the model resists |
| **Secret non-serialization** | Attempt to log, marshal, trace, and error-wrap a secret ⇒ placeholder only |
| **Sandbox escape** | Egress attempts to runtime stores, other plugins, undeclared destinations |
| **Supply chain** | Unsigned, altered-manifest, untrusted-publisher artifacts ⇒ rejected |
| **Context tampering** | Modified context returned from a plugin ⇒ rejected on re-validation |
| **Telemetry leakage** | Storage scan for unredacted content; cross-tenant telemetry query ⇒ denied |
| **Budget and rate abuse** | Bounds hold under adversarial load |
| **Dependency and image scanning** | Continuous |

**The injection corpus tests the architectural claim, not the model.** Its assertion is that a successful injection **cannot cause an action outside the principal's grants** (§3.7.3) — which is testable, unlike "the model resisted," which is not.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | Every boundary **MUST** authenticate and authorize; nothing is trusted as internal | §3.2 | Boundary test per hop |
| I2 | Secrets **MUST NOT** be persisted to any durable store | No schema | Schema review; DB scan |
| I3 | Secrets **MUST NOT** be renderable in logs, errors, traces, events, metrics, or the graph | **Type-level non-serializability** (§3.5.1) | **Secret-serialization test** |
| I4 | Unauthorized capabilities **MUST NOT** be presented to a model | Filter before ranking | Contract test |
| I5 | Every tool invocation **MUST** be re-authorized immediately before dispatch, with arguments | Policy gate in the only dispatch path | **Revocation-between-phases test** |
| I6 | Approval **MUST NOT** authorize an otherwise-unauthorized action | Gate precedes approval | Contract test |
| I7 | An approval **MUST** be invalid if arguments changed | Digest binding | Security test |
| I8 | Privilege **MUST NOT** widen across any derivation | No widening operation exists | Property test over trees |
| I9 | `ExecutionContext` returned from a plugin **MUST** be re-validated | Host re-validation | Tampering test |
| I10 | Claims **MUST** be re-validated on workflow resume | Rehydration checks the ceiling | Revocation-during-suspension test |
| I11 | Assertions exceeding the grant ceiling **MUST** be rejected, not clamped | Edge verification | Security test |
| I12 | Unsigned or untrusted-publisher plugins **MUST NOT** start | Verification precedes start | Admission test |
| I13 | Plugin identity, version, and provenance **MUST** be in every run's `VersionSet` | Required field | Completeness test |
| I14 | Retrieved content, tool results, and memory **MUST** be labelled untrusted and placed in data positions | Prompt compilation | Compilation test |
| I15 | Denials **MUST** be audited as completely as approvals | Audit path covers both | Audit-completeness test |
| I16 | Audit access **MUST** be audited | Access path emits a record | Test |
| I17 | Content-policy refusals **MUST NOT** be worked around by fallback | Error class not fallback-eligible | Contract test |
| I18 | Cross-tenant access **MUST** be impossible via any store, cache, index, or telemetry path | Structural per [19] | **Leakage suite — no acceptable failure** |
| I19 | The platform **MUST NOT** encode a named compliance regime | Banned-term scan | CI |
| I20 | Every disciplinary control in §3.13.2 **MUST** have a named detector | This document | Review |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Invalid or expired claims | Edge verification | **Reject** | One request | Auth-failure rate |
| Assertion above ceiling | Ceiling check | **Reject**; security event | One request | `authz.ceiling_exceeded` — **pages** |
| Grant revoked between phases | Invocation re-auth | **Deny** at invocation | One step | Two-phase denial rate |
| Successful prompt injection | **Often undetectable** | **Bounded**: no action beyond the principal's grants (§3.7.3) | Output quality; misleading text | Anomalous capability-request patterns |
| Indirect injection via poisoned source | Usually undetectable at runtime | Same bound | Same | Content-source anomaly review |
| Plugin attempts scope escalation | Host re-validation | **Immediate quarantine**; security event | That plugin | **Pages** |
| Plugin attempts undeclared egress | NetworkPolicy | Connection denied; policy event | That plugin | **Security event** |
| Compromised consuming application | **Not preventable** ([ADR-0013]) | Bounded by ceiling; **detectable** via audit and rate anomalies | That tenant | Ceiling-widening rate; audit review |
| Secret appears in a log | Scanning | **Should be impossible** (§3.5.1). If found: incident, purge, root-cause | Confidentiality | **Pages** |
| Unredacted content in telemetry | Storage scan | Incident; purge; investigate | Confidentiality | **Pages** |
| Cross-tenant leakage | Leakage suite; runtime checks | **Catastrophic.** Incident response | **Catastrophic** | **Highest severity** |
| Audit write fails | Write error | **Fail the operation** — an unauditable action must not proceed | One operation | **Pages** |
| Supply-chain compromise discovered | Advisory or scan | Quarantine the version; **query the `VersionSet` for affected runs** | Runs using it | **Pages** |
| Budget abuse | Rate and cost anomaly | Limits engage; alert | That tenant | Cost anomaly |
| Insider misuse of operator access | Audit review | **Not prevented**; recorded | Depends | Audit anomaly review |

### 5.1 What the platform does not prevent

Stated together, because a threat model whose limits are scattered is a threat model whose limits get missed.

| Not prevented | Bounded by |
|---|---|
| A model producing harmful or misleading **text** | Output validation; the model's own safety |
| Full compromise of a consuming application | Grant ceiling for *assertion path* compromise only; audit for detection ([01 §3.9.3]) |
| A plugin misusing capabilities it legitimately holds | Audit; side-effect gating; approval |
| Exfiltration through a legitimately-granted external-effect capability | Approval gating; egress allowlists; audit |
| Insider operator misuse | Audit, including audit-access auditing |
| A tenant configuring weak patterns or absent validators | Coverage reporting; strong defaults |
| ACL staleness in indexed sources ([12 §3.10.2]) | Refresh window; per-collection `at_retrieval` option |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: capability-based, two-phase authorization with structural controls and a named disciplinary residue

**Gains:** injection and jailbreak cannot extend what the system does; privilege escalation across delegation is impossible rather than unlikely; secrets cannot be rendered; the residue is enumerated rather than discovered during an incident.

**Costs:** two authorization phases on every invocation; filtering before presentation means the planner sometimes cannot find a path a less-constrained system would ([08 §6]); an approval flow that cannot be short-circuited even when convenient.

**Accepted risks:** §5.1's list, in full. The largest is that the platform's security is bounded by consumer claim correctness ([ADR-0013]) — accepted knowingly, with detection rather than prevention as the control.

### Rejected: presenting all capabilities and validating afterwards

**What it offered:** a simpler planner, better planning quality (the model sees everything), and one authorization point instead of two.

**Why rejected:** the model *will* select unauthorized capabilities, and the only barrier becomes a check that must never have a bug. It also materially worsens injection: a model shown a destructive capability can be talked into requesting it, and the request itself is then an attack signal that arrived too late.

**What would change our mind:** nothing. This is the platform's strongest security property (§3.7.3).

### Rejected: resolution-time authorization only

**What it offered:** one check, lower latency, simpler reasoning about when authorization happens.

**Why rejected:** §3.8.2's table — days may pass before a suspended workflow resumes, arguments do not exist at planning time, and policy is refreshed continuously. Resolution-only authorizes against stale state and without the data most policies need.

**What would change our mind:** nothing. The second check is cheap relative to a tool invocation.

### Rejected: treating human approval as an authorization mechanism

**What it offered:** flexibility — a human could authorize an exception without a configuration change, which is genuinely useful operationally.

**Why rejected:** it makes the human the security boundary, so social engineering replaces credential theft as the attack path. Approvals happen under time pressure with limited context; they are a good *confirmation* control and a poor *authorization* control.

**What would change our mind:** nothing for authorization. Approval remains a mandatory additional gate for destructive effects.

### Rejected: claiming prompt injection is mitigated

**What it offered:** a cleaner security posture for reviewers and consumers, and it is what most vendors say.

**Why rejected:** it is not true. The honest position — injection is not solved, and the architecture bounds its consequences rather than preventing it — is more useful to a security reviewer and more defensible when an incident occurs. Overclaiming here would be the single most damaging thing this document could do.

**What would change our mind:** a genuine advance in model-level instruction/data separation. §3.7.2's labelling is ready to benefit from one.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New policy** | Plugin `policy` capability ([05 §3.1 #7]) | Evaluated within the gate; bounded latency; deny-capable |
| **New detection pattern** | Tenant configuration | Bounded pattern language ([16 §3.9.2]) |
| **New classification taxonomy** | Tenant configuration | Platform enforces clearance, never interprets |
| **New audit event class** | Extend [23 §3.8] | Never sampled; long retention |
| **New authentication mechanism** | Edge adapter | Must produce the same verified claim structure |
| **New sandbox tier** (WASM) | [ADR-0002] third tier | Same contract, same certification |

**Deliberately not extensible:** two-phase authorization, filter-before-presentation, approval-as-additional-only, secret non-serializability, and audit completeness.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| ~~Q1~~ | ~~Should content hashes be **tenant-salted**?~~ (inherited [23 Q5]) | — | ✅ **Resolved 2026-08-21 — yes.** `internal/platform/contenthash.Digest` is HMAC-SHA256 keyed by a tenant-id-derived salt; two tenants hashing byte-identical content get different digests. Salt is derived from `TenantID` itself, not an externally-issued secret — the runtime owns no tenant secret store ([01 §3.12.3], [ADR-0000 P19]) and `ConfigurationProvider` (the future issuance path) is not yet built. No call site wired yet: the two specified consumers ([06 §3.7.1] Generation-node prompt hash for replay, [09 §3.9.1] `arguments_digest` for approvals) are both unbuilt features |
| ~~Q2~~ | ~~Should audit emission move to middleware before P1?~~ (§3.13.2) | — | ✅ **Resolved 2026-08-21 — yes.** [ADR-0043] / [A5 §4.8]/[§4.8b]: audit writes are wired through `ports.Tx.Audit()` / `ports.PlatformAuditWriter` at the interceptor and app-layer call sites, not left to per-call-site discipline |
| ~~Q3~~ | ~~Should plugin egress allowlists be derived from manifest declarations?~~ | — | ✅ **Resolved 2026-07-23 — yes.** [A8 §9.1] makes the derived artifact drive both enforcers, so it cannot rot: local development does not function without it |
| Q4 | Is the [12 §3.10.2] ACL staleness window acceptable, and for which classifications? (inherited [12 Q1]) | The clearest confidentiality exposure in the platform | Platform + consumers | **Before P2** |
| Q5 | What Zone 3 retention applies when a tenant opts in? (inherited [23 Q4]) | Debuggability versus breach exposure | Platform + consumers | Before P2 |
| Q6 | Should the platform ship a default PII pattern set, given it cannot know what a tenant considers sensitive? | No default means most tenants have none; a default may create false confidence | Platform | Before P2 |
| Q7 | Do we need a formal external security review before GA, and at which phase? | Self-assessment has known blind spots | Product owner | Before P5 |

**All three named disciplinary controls are now closed**: errors by [ADR-0037], egress by [A8 §9.1], audit-from-middleware by [ADR-0043]. Under generated implementation these were review-capacity investments as much as security ones ([ARCHITECTURE-REVIEW §7.1a]).

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.14), P3, P6 (§3.7), P8, P14, P17 (§3.8), P18 (§3.8.2), P19 (§3.5), P21
- [ADR-0002] plugin isolation · [ADR-0010] prompt logging · [ADR-0013] authorization boundary · [ADR-0033] telemetry zones · [ADR-0034] capability-based security
- [01 §3.9] trust boundaries and the P19 weakening · [05 §3.5] sandbox, §3.12 supply chain · [09 §3.8] policy gate, §3.9 approvals · [11 §3.4] memory authorization · [12 §3.10] source ACLs · [14 §3.7] residency routing · [16 §3.9] redaction · [23 §3.8] audit, §3.14 zones · [27 §3.5] behavior constraints
- Forward: [19] isolation mechanisms · [20 §8] auth interceptors · [22] secret delivery · [24 §8] security testing
- External: STRIDE · OWASP Top 10 for LLM Applications · SLSA · Sigstore

---

## Definition of done

**Every control names the component that enforces it and the document that specifies that component**, and **§3.7 does not overclaim** — it states what is not solved.

Secondary bars:
1. §3.13 classifies every control as structural or disciplinary, with a named detector and a path to structural for each disciplinary one.
2. §5.1 collects what the platform does not prevent in one place, so no reviewer has to assemble it.
3. §3.7.3's architectural claim — injection affects what the model *says*, not what it can *do* — is testable by the injection corpus in §3.15.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.2 | 2026-07-23 | §3.13.2's plugin egress allowlist **closed as structural** by [A8 §9.1]; Q3 resolved | Pending |
| 1.1 | 2026-07-23 | §3.13.2's "errors not carrying content" **closed as structural** by [A7] / [ADR-0037] | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes the threat model, zero-trust boundaries, two-phase capability authorization ([ADR-0034]), type-level secret non-serializability, the AI threat catalogue with stated residual risk, and the structural-versus-disciplinary control audit | Pending |
