# 10 — Agent Framework

> **Status:** Draft — awaiting approval
> **Version:** 1.1
> **Wave:** W3
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [05](05-plugin-system.md), [06](06-ai-orchestrator.md), [07](07-workflow-engine.md), [08](08-planner.md), [09](09-tool-system.md), [27](27-behavior-framework.md)
> **Depended on by:** [11], [18], [23], [24]
> **ADRs:** [ADR-0015] behaviors · [ADR-0019] capability/tool separation · [ADR-0021] execution graph · [ADR-0023] plan IR · [ADR-0025] agents as configuration
> **Last reviewed:** 2026-07-23

---

> **Implementation scope (P1).** The **agent architecture ships complete** — the definition schema, the `agent` capability kind ([05 §3.1]), registry integration, selection via capability resolution (§3.5), the activation-as-Run model (§3.6), and the public API surface. **P1 implements single-agent activation only.** Delegation, handoff, supervisor and hierarchical topologies, and multi-agent collaboration are specified here and implemented in later phases **with no contract change** ([ADR-0035]).

## 1. Purpose & scope

An Agent is a **runtime persona**: a declarative configuration that parameterizes the existing runtime. It is not a new execution engine, and this document's central obligation is to ensure it never becomes one.

The test the whole document serves: **there is no agent-specific execution path.** An agent activation runs the same pipeline ([06]), plans with the same planner ([08]), executes the same tools ([09]), persists to the same Execution Graph ([ADR-0021]), and obeys the same policy gate as every other run. If any of those has an "if agent" branch, the framework has failed.

**In scope:** what an agent is mechanically · the definition model · six agent types · profiles and parameters · agent selection as capability resolution · activation as a Run · delegation and handoff · topologies with termination proofs · governed multi-agent communication · context and budget inheritance · statelessness · human supervision · observability · the anti-mini-application guarantees.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Pipeline stages, the tool-calling loop, the Execution Graph | [06] |
| Planning, decomposition, replanning | [08] |
| Tool contracts, policy gate, approval protocol | [09] |
| Durable execution, suspension, compensation | [07] |
| Behavior triggers, conditions, influences | [27] |
| Memory tiers and scoping | [11] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| No agent-specific execution path ([ADR-0025]) | Agents configure; they never implement. Every runtime guarantee applies unchanged |
| Capabilities resolved by requirement ([ADR-0000 P17]) | **Agent selection is capability resolution.** The planner never names an agent |
| Mandatory `ExecutionContext` ([ADR-0000 P18]) | Delegation derives and narrows; an agent can never hold more privilege than its parent |
| Everything bounded ([ADR-0000 P6]) | Depth, breadth, steps, budget, handoff count — all bounded, with termination proofs (§3.8) |
| Behaviors bias, never decide ([ADR-0000 P20]) | An agent's behaviors constrain its planning; they do not encode its logic |
| Plans are immutable ([08 §3.10]) | An agent adapts by replanning, never by mutating a plan |
| Fail closed on safety ([ADR-0000 P8]) | Escalation and approval are runtime primitives, not agent code |
| One engine for five modes ([06 §3.8]) | "Agent" is a mode — an entry point, contributing no execution logic |

---

## 3. Design

### 3.1 An agent is a persona, not an engine

> **An Agent is a named, versioned configuration bundle that parameterizes the runtime.**

| An agent framework that reimplements | This framework |
|---|---|
| Its own reasoning loop | Uses the pipeline's tool-calling loop ([06 §3.4.1]) |
| Its own planner | Uses [08], with agent-scoped constraints |
| Its own tool dispatch | Uses [09], including the policy gate |
| Its own state | Uses [11] memory and [07] durable state |
| Its own retry, budget, and telemetry | Uses middleware ([06 §3.9]) |
| Its own persistence | Records to the Execution Graph ([ADR-0021]) |

**Mechanically, an agent is three things and nothing more:**

1. A **Capability** of kind `agent` ([05 §3.1 #4]), discoverable and resolvable by requirement.
2. A **configuration bundle** — instructions, capability scope, knowledge scope, memory strategy, budgets, escalation rules — applied to a run.
3. A **graph node type** recording that a run (or child run) executed under that configuration.

There is no agent runtime, no agent process, and no agent object with behaviour. **An agent has no code**, which is what makes principle 7's statelessness structural rather than a rule someone must follow: configuration cannot hold state.

### 3.2 The agent definition

Declarative, versioned ([ADR-0000 V5]), and sourced from either a plugin or the consumer.

| Element | Contents | Constrains |
|---|---|---|
| **Identity** | ID, name, description, version | — |
| **Goals** | What this agent is for, in requirement terms | Selection (§3.5) |
| **Instructions** | System guidance for its activations | Prompt Construction ([06] stage 9) |
| **Behaviors** | Behavior groups and IDs active within its activations | Behavior Resolution ([27 §3.7]) |
| **Capabilities** | Requirement-shaped scope of what it may use | Capability Discovery ([08 §3.2]) |
| **Memory strategy** | Which tiers, what scope, read/write policy | Memory Operations ([11 §10]) |
| **Knowledge scope** | Which sources it may retrieve from | Knowledge Retrieval ([12 §8]) |
| **Tool policies** | Preferences and prohibitions | Tool Resolution ([09 §3.6]) |
| **Budget limits** | Ceilings on tokens, cost, steps, depth, delegation | Budget middleware ([06 §3.9]) |
| **Escalation rules** | When to require approval or hand to a human | Approval and escalation ([09 §3.9]) |
| **Delegation policy** | Whether it may delegate, to what requirement shapes, how deep | §3.7 |

#### 3.2.1 Two sources, one contract

| Source | Authored by | Delivered via | Use |
|---|---|---|---|
| **Plugin-contributed** | Plugin developer | `agent` capability kind ([05 §3.1]) | Reusable agents shipped with a domain plugin |
| **Consumer-configured** | Consuming application | `ConfigurationProvider` ([ADR-0014]) | Tenant-specific agents, no plugin required |

**Both are validated identically and registered identically.** A consumer-configured agent gets no less scrutiny than a plugin one, and neither gets privilege ([ADR-0000 P3]).

**Every element is narrowing.** An agent definition can only *restrict* — a narrower capability scope, a smaller budget, a tighter knowledge scope than the tenant grants. **No definition element can widen anything** ([ADR-0000 P18]). An agent is a constrained view of the runtime, never an expanded one.

### 3.3 Agent types

Six types, **differing only in configuration**. There is no type-specific code path, and `type` is descriptive metadata used for discovery and defaults, never a runtime branch.

| Type | Typical goal shape | Distinguishing configuration | Delegation |
|---|---|---|---|
| **Assistant** | Open-ended conversational help | Broad capability scope, conversation memory, low escalation | Rarely |
| **Task** | One bounded objective to completion | Narrow scope, task-scoped memory, tight budget | No |
| **Workflow** | Drive a durable, multi-step process | Durability required, compensation-aware, long horizons | Via child workflows |
| **Retrieval** | Answer from a knowledge corpus | Read-only capabilities, wide knowledge scope, minimal tools | No |
| **Coordinator** | Decompose and delegate to specialists | Delegation policy enabled, aggregate budget, thin own capability scope | **Yes — its purpose** |
| **Custom** | Anything | Any valid combination | Per policy |

**The table is defaults, not enforcement.** A Retrieval agent granted write capabilities is a valid, if unusual, configuration — it fails no check, because the runtime does not know what "retrieval" means. **The types are a vocabulary for humans, not a taxonomy the runtime enforces**, and stating that plainly prevents someone from adding type-conditional logic later "because Retrieval agents shouldn't write."

### 3.4 Profiles and parameters

Reusable templates, following the same pattern as Behavior Groups ([27 §3.7]) so consumers learn one mechanism.

| Mechanism | Semantics |
|---|---|
| **Profile** | A versioned agent template with declared parameters and defaults |
| **Instantiation** | An agent is a profile plus parameter values |
| **Parameter override** | Consumers supply values for declared parameters only |
| **Composition** | A profile may include behavior groups and capability scopes by reference |
| **Depth** | **One.** Profiles do not extend profiles |
| **Patching** | **None.** Parameters or wholesale replacement — no structural field patching |

The same two restrictions as [27 §3.7.1], for the same reason: **the effective agent definition must be computable and displayable**, not reconstructed by mentally replaying a merge chain.

### 3.5 Agent selection is capability resolution

> **The planner may decide one agent, several agents, or none. It never names one** ([ADR-0000 P17]).

```mermaid
flowchart TB
    G["Goal"] --> D["<b>Capability Discovery</b><br/>[08 §3.2 step 3]"]
    D --> SET["Presented set:<br/><i>tools · knowledge sources ·<br/><b>agents</b> · workflow nodes</i><br/>— all scoped and authorized"]
    SET --> P["<b>Planner decomposes</b>"]
    P --> R1["Plan uses <b>no agent</b><br/><i>direct capability steps</i>"]
    P --> R2["Plan uses <b>one agent</b><br/><i>a step whose requirement<br/>an agent capability satisfies</i>"]
    P --> R3["Plan uses <b>several agents</b><br/><i>multiple steps, possibly parallel</i>"]

    style SET fill:#fff4e5,stroke:#e8710a,stroke-width:2px
```

**Agents are capabilities in the discovered set, indistinguishable in kind from any other.** The planner produces a requirement; if an agent capability best satisfies it, that step becomes an agent activation. Three consequences:

1. **No agent-routing logic exists.** There is no "which agent should handle this" component, because that is capability resolution ([05 §3.3.2]).
2. **A tenant with no agents works normally.** Agents are one capability kind among nine; their absence is unremarkable.
3. **Adding an agent changes behaviour with no code change** — it enters the catalogue and becomes selectable, exactly like a tool.

**Coordinator agents do not bypass this.** When a coordinator delegates, it issues a *requirement* through the runtime, and resolution picks the subordinate — the coordinator never names it (§3.9).

### 3.6 An activation is a Run

**An agent activation is a Run** ([02 A3]) whose configuration derives from an agent definition. It is not a distinct execution primitive.

| Case | Realization |
|---|---|
| **Root agent** — the whole turn runs under one agent | The current Run's configuration is agent-derived. No child run |
| **Agent as a plan step** | A **child Run**, linked to the parent, with a derived context and budget slice |
| **Delegated agent** | A child Run of the delegating agent's run |

```mermaid
flowchart TB
    R0["<b>Run</b> (coordinator agent)<br/><i>budget 100%, depth 0</i>"]
    R1["<b>Child Run</b> (specialist A)<br/><i>budget slice, depth 1</i>"]
    R2["<b>Child Run</b> (specialist B)<br/><i>budget slice, depth 1</i>"]
    R3["<b>Child Run</b> (sub-specialist)<br/><i>slice of A's remainder, depth 2</i>"]

    R0 --> R1 & R2
    R1 --> R3

    GRAPH[("<b>One Execution Graph</b><br/><i>one trace · one budget ledger ·<br/>one security context lineage ·<br/>one audit record</i>")]

    R0 -.-> GRAPH
    R1 -.-> GRAPH
    R2 -.-> GRAPH
    R3 -.-> GRAPH

    style GRAPH fill:#e8f0fe,stroke:#1a73e8,stroke-width:3px
```

**One graph, one trace, one budget, one security context** across the whole tree. Child runs are subgraphs of the parent's Execution Graph, not separate records — the same unification [07 §3.8.3] applies to workflow history.

Every child run executes the **same sixteen-stage pipeline** ([06 §3.4]). Its composition may differ — an agent may disable enrichment stages it does not need — but the composition mechanism is [06 §3.6], not agent-specific machinery.

### 3.7 Delegation and handoff

Two distinct primitives, deliberately separated ([02 §3.2.4]).

| | **Delegation** | **Handoff** |
|---|---|---|
| Control | Returns to the delegator | **Does not return** |
| Realization | Child run; parent suspends or continues | Successor run; predecessor terminates |
| Budget | Slice; unused returns to the parent | Remaining budget transfers |
| Result | Flows back as a step output | The successor produces the outcome |
| Use | "Do this part for me" | "You should take this from here" |
| Depth | Increments | Does not increment; **counts against a separate handoff bound** |

**Handoff needs its own bound because it does not increment depth.** Without one, agents could hand off in a cycle indefinitely at depth zero. §3.8's termination argument depends on both bounds existing.

| Handoff carries | Handoff never carries |
|---|---|
| Conversation context, narrowed | Wider privilege than the predecessor held |
| Remaining budget | A raised budget |
| Provenance: who handed off, why | The predecessor's ability to resume |
| A declared summary of work done | Implicit shared state |

**Loop detection:** a handoff to an agent already in the run's handoff chain is rejected unless the chain declares it permissible and the bound allows it. The rejection is recorded, and the run continues with the current agent.

### 3.8 Topologies and termination

Every supported topology must **provably terminate** ([ADR-0000 P6]).

| Topology | Shape | Termination argument |
|---|---|---|
| **Single** | One agent, one run | The pipeline's tool-calling loop is bounded by iteration count, budget, and deadline ([06 §3.4.1]). All three decrease monotonically |
| **Supervisor / Coordinator** | One coordinator, N subordinates, results aggregated | Depth is bounded and increments per delegation; breadth is bounded per level; each child's budget is a strict slice of the parent's remainder, so total consumption is bounded by the root allocation |
| **Sequential handoff** | A → B → C, control transfers | Handoff count is bounded independently of depth; budget decreases monotonically across handoffs; chain-membership loop detection prevents cycles within the bound |
| **Parallel** | N agents on independent subtasks, joined | Breadth bounded; each branch is a Single or Supervisor topology, which terminate; join waits on a bounded set with a deadline |
| **Hierarchical** | Coordinators of coordinators | Depth bound applies globally, not per level. The tree is finite because depth and breadth are both bounded |

#### 3.8.1 The general argument

*Claim: every agent tree terminates.*

*Proof.* Consider `(B, D, H, S)` — remaining budget, remaining depth, remaining handoff allowance, remaining step allowance for the current activation — ordered lexicographically over well-founded non-negative integers.

1. **Every agent operation strictly decreases at least one component and increases none.** A reasoning step consumes `B` (tokens, cost, time) and `S`. A delegation consumes `D`. A handoff consumes `H`. Derivation narrows only ([ADR-0000 P18]) — no operation can raise any component.
2. **Budget is strictly partitioned, not shared.** A child receives a slice of the parent's *remainder*; the sum across a tree cannot exceed the root allocation. This is what stops breadth from defeating a depth bound.
3. **Each component is bounded below by zero**, and reaching zero terminates the activation with a typed outcome: `BudgetExhausted`, depth-limit, handoff-limit, or `StepLimitReached` ([02 §3.4.4]).
4. **Loop detection is an independent backstop.** Handoff chain-membership and no-progress replan detection ([08 §3.11.2]) terminate degenerate cases that would otherwise consume negligible budget per cycle.

Therefore no agent tree can execute indefinitely. ∎

**The argument's weak point, named:** step 1 requires that *every* operation consume something. An agent that reasons without producing tokens — a hypothetical no-op step — would break it, which is why step count `S` is a separate dimension from budget and why §3.8's loop detection exists as an independent guard rather than an optimization. The same weakness and the same mitigation as [08 §3.11.3].

### 3.9 Governed multi-agent communication

> **Agent-to-agent communication flows through the runtime. Always.**

```mermaid
sequenceDiagram
    autonumber
    participant A as Coordinator agent
    participant RT as AI Runtime
    participant REG as Capability Registry
    participant B as Specialist agent

    A->>RT: Delegate(requirement, narrowed context)
    Note over RT,REG: full resolution: scoped by the<br/>ORIGINAL principal, authorized,<br/>budget-checked, version-pinned
    RT->>REG: resolve(requirement)
    REG-->>RT: agent capability binding
    RT->>RT: derive child ExecutionContext<br/>(narrow budget, depth+1)
    RT->>B: start child Run
    B-->>RT: outcome
    RT-->>A: result as a step output

    Note over A,B: A never learns B's identity,<br/>address, or existence
```

**Four properties direct agent coupling would destroy** — identical to the plugin case ([04 §3.6.1]), and deliberately so:

1. **Authorization is never bypassed.** Resolution is scoped by the original principal, so a coordinator cannot reach an agent the caller could not have used. No confused deputy.
2. **Budget, depth, and deadline apply** to the inner activation.
3. **The whole chain is one trace, one graph, one cost attribution.**
4. **Agents stay mutually anonymous**, so no agent develops a hard dependency on another's presence — which would make the catalogue's composition load-bearing.

**There is no message bus between agents, no shared blackboard, and no direct addressing.** A blackboard would be shared mutable state between activations, which contradicts §3.11. Where agents genuinely need to accumulate shared findings, that is memory with an explicit scope ([11 §9]) — recorded, bounded, and auditable.

### 3.10 Context, budget, and security inheritance

> **Agents never receive elevated privileges.**

| Inherited, narrowed | Never |
|---|---|
| Tenant — identical throughout the tree | A different tenant |
| Principal and granted scopes — **narrowed** to the agent's declared scope ∩ parent's | Wider scopes than the parent held |
| Budget — a strict slice of the parent's remainder | A raised or replenished budget |
| Deadline — `min(parent remaining, agent limit)` | An extended deadline |
| Depth, step, handoff counters — incremented | Reset |
| Correlation and trace context | A new trace |
| Policy and behavior constraints | Relaxation of a parent's constraint |

**The narrowing rule makes escalation across a delegation tree structurally impossible** ([ADR-0000 P18]). A subordinate cannot do something its coordinator could not, and a coordinator cannot do something the calling principal could not. The tree's maximum privilege is set at the edge and only shrinks.

**The policy gate applies to every agent's tool invocations** ([09 §3.8]) — there is no agent-level exemption, no trusted agent, and no fast path.

### 3.11 Statelessness

> **Agents are stateful only through platform services.**

This is structural rather than a rule: **an agent has no code and no instance** (§3.1), so there is nowhere for state to live.

| State | Home |
|---|---|
| Conversation history | Conversation store ([11 §4]) |
| Working state within an activation | The Run's Execution Graph ([06 §3.7]) |
| Cross-turn agent memory | Memory subsystem, agent-scoped ([11 §9]) |
| Long-running process state | Durable workflow ([07 §3.8]) |
| Accumulated findings across agents | Memory with an explicit shared scope, never a blackboard |
| Configuration | `ConfigurationProvider` or the plugin manifest — read-only |

**Why this matters beyond tidiness:** stateful agents cannot be scaled horizontally, cannot survive a pod loss, cannot be replayed, and cannot be audited — because their state is invisible to the Execution Graph. Every runtime guarantee depends on state being in platform services.

### 3.12 Human supervision

> **Approval, escalation, interruption, and resumption are runtime primitives, not agent implementations.**

| Primitive | Mechanism | Owner |
|---|---|---|
| **Approval** | An agent's tool invocation hits an approval-gated capability; the run suspends with an argument digest | [09 §3.9] |
| **Escalation** | An escalation rule fires; the activation terminates as `Escalated` with context for the human | This doc, [27 §3.5] |
| **Interruption** | An external signal pauses a running activation at the next safe point | [07 §3.12] |
| **Resumption** | Human input arrives; the activation resumes with re-validated context | [07 §3.9.4] |

**Interruption semantics**, since this is the one primitive not already fully specified elsewhere:

| Aspect | Decision |
|---|---|
| Safe point | Between steps, never mid-invocation. A dispatched tool call completes or times out |
| Effect | The activation suspends; its budget and context are preserved |
| Durability | **An interruptible agent runs durably.** A human may take days ([04 §3.9]) |
| Subordinates | Interrupting a coordinator interrupts its `await` children; `detached` children continue |
| Resume | Context is re-validated ([07 §3.9.4]); a revoked grant fails the resume rather than proceeding |
| Timeout | Bounded; on expiry the activation terminates per its escalation rule — **deny by default** ([ADR-0000 P8]) |

**Autonomous and supervised agents differ only in configuration.** There is no supervised-agent code path; an agent with escalation rules and approval-gated capabilities is supervised, and one without is autonomous. This is principle 10's structural form.

### 3.13 Observability

Every activation records into the Execution Graph ([ADR-0021]) — no separate agent telemetry.

| Recorded | Notes |
|---|---|
| Agent identity, version, content hash, profile and parameters | Reconstructability ([ADR-0000 §9.2 rule 4]) |
| **Delegation chain** | Full tree with depth, parent-child links, and budget slices |
| **Handoff chain** | Predecessors, reasons, transferred context summary |
| Reasoning summaries | **Recorded as a model claim, not as truth** ([08 §3.12]) |
| Capability decisions and tool selections | Standard nodes ([06 §3.7.1]) |
| Cost and latency | Per activation and aggregated up the tree |
| Escalations, approvals, interruptions | With actor and timing |
| Termination reason | Which bound was reached, or the outcome produced |
| Behaviors active within the activation | Version, hash, arm ([27 §3.10]) |

**Per-activation *and* aggregated cost is the important pair.** "This agent tree cost $4.20" is the operator's question; "specialist B consumed 60% of it" is the debugging answer. Recording only the total would hide which subordinate is expensive.

### 3.14 Provider independence

An agent definition contains **no provider reference**. Model needs are expressed as requirements resolved by Provider Routing ([06] stage 10, [14 §3]).

An agent behaves consistently across providers in the sense the platform can guarantee: the same capabilities, budgets, constraints, escalation rules, and topology. **The platform does not claim identical model outputs across providers** — that is not achievable, and claiming it would be dishonest. What is guaranteed is that agent *structure and governance* are provider-invariant.

### 3.15 Agents are not mini-applications

Principle 13, made concrete. Same structural/observational split as [27 §3.12].

#### Structural

| Guarantee | Mechanism |
|---|---|
| An agent cannot hold state | It has no code and no instance (§3.11) |
| An agent cannot execute directly | All execution is capability invocation through the policy gate ([09 §3.8]) |
| An agent cannot escalate privilege | One-directional narrowing (§3.10) |
| An agent cannot loop indefinitely | §3.8's bounds and termination proof |
| An agent cannot address another agent | Communication is runtime-mediated (§3.9) |
| An agent cannot contain branching logic | Its definition has no conditional constructs — **decision-making is the planner's** |
| An agent cannot bypass a stage | It composes the pipeline; it does not replace it ([06 §3.6.3]) |

#### Observational

| Risk | Detector | Response |
|---|---|---|
| Instructions become a program — long procedural prompts encoding decision trees | Instruction length and complexity metrics | Review; the correct home is a Workflow |
| An agent's capability scope grows until it is the whole catalogue | Scope-breadth metric | Review; suggests the agent lacks a purpose |
| Agent count grows to encode domain taxonomy | Count growth per tenant | Review — a hundred agents is a decision tree wearing personas |
| Delegation trees become deep and wide | Depth and breadth distributions | Review; usually a decomposition problem |

**The honest boundary:** an agent definition is structurally incapable of containing logic. It **cannot** prevent a consumer from writing a two-thousand-word instruction block that encodes a procedure in prose. That is observational, and it is the framework's genuine residual risk — the same shape as [27 §3.12]'s aggregate risk, and named rather than papered over.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | There **MUST** be no agent-specific execution path | Agents are configuration; no `if agent` branch exists | **Core-path audit; agent-mode conformance test asserting identical stage sequence** |
| I2 | An agent activation **MUST** be a Run and record to the same Execution Graph | Activation constructs a Run | Graph shape test across modes |
| I3 | The planner **MUST NOT** reference an agent by name | Agents are capabilities; banned-literal gate | CI, blocking ([03 §9.2]) |
| I4 | An agent definition **MUST NOT** widen any scope, budget, or deadline | Definition elements are narrowing-only | Property test over definitions |
| I5 | A child activation's budget **MUST** be a strict slice of the parent's remainder | Budget derivation | Property test over trees |
| I6 | A subordinate **MUST NOT** hold scopes its parent lacked | Context narrowing ([ADR-0000 P18]) | Security test over delegation trees |
| I7 | Every supported topology **MUST** terminate | §3.8 bounds | **Adversarial test per topology: force recursion, assert termination** |
| I8 | Handoff **MUST** be bounded independently of depth | Separate counter | Property test: cyclic handoff at depth 0 terminates |
| I9 | Agent-to-agent communication **MUST** flow through the runtime | No agent receives another's address | Network policy; delegation contract test |
| I10 | A delegated resolution **MUST** be scoped by the **original** principal | Inherited narrowed context | Security test: coordinator cannot reach an agent the caller could not |
| I11 | An agent **MUST NOT** hold state outside platform services | No agent instance exists | Design review; statelessness follows structurally |
| I12 | The policy gate **MUST** apply to every agent tool invocation | Gate is inside the only dispatch path ([09 §3.8]) | Contract test: no agent-exempt path |
| I13 | Reasoning summaries **MUST** be recorded as model claims, distinguished from deterministic rationale | Separate metadata fields ([08 §3.12]) | Schema validation |
| I14 | Cost **MUST** be recorded per activation **and** aggregated up the tree | Graph node + rollup | Telemetry completeness test |
| I15 | Interruption **MUST** occur at a safe point, never mid-invocation | Interrupt checked between steps | Interruption test with an in-flight tool |
| I16 | Resumption **MUST** re-validate the context | Rehydration re-checks claims ([07 §3.9.4]) | Security test: revoke a grant mid-suspension |
| I17 | Agent `type` **MUST NOT** be used as a runtime branch | Type is descriptive metadata only | Code review; banned-branch check |
| I18 | Profile inheritance depth **MUST NOT** exceed one | Validation | Validation test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Depth limit reached | Depth counter | Activation terminates; parent receives a typed outcome and may replan | One subtree | Depth-exhaustion rate — usually a decomposition problem |
| Handoff limit reached | Handoff counter | Terminates with `HandoffLimitReached` | One run | Handoff-exhaustion rate |
| Handoff cycle attempted | Chain-membership check | Rejected and recorded; run continues with the current agent | One handoff | Cycle-rejection rate |
| Budget exhausted mid-tree | Budget ledger | The activation terminates cleanly with partial results; the parent decides | One subtree | Per-tree budget exhaustion |
| Subordinate fails | Child run outcome | Coordinator's step failure policy applies: fail, continue, or replan the branch ([08 §3.11]) | One branch | Subordinate failure rate |
| Subordinate agent capability unavailable | Resolution | Partial replan of the delegating branch | One branch | Agent-unavailable rate |
| Step limit reached within an activation | Step counter | `StepLimitReached`; partial output retained | One activation | Step-exhaustion rate |
| Escalation with no human available | Escalation timeout | Terminates per escalation rule; **deny by default** | One run | Escalation-timeout rate |
| Interruption while a tool is dispatched | Safe-point check | Interrupt deferred until the tool completes or times out | One activation | Interrupt-latency distribution |
| Resume after grant revocation | Context re-validation | **Fails** with a typed authorization error | One run | `agent.resume_denied` — **security signal** |
| Agent definition invalid | Validation | Rejected; not registered; other agents unaffected | One agent | `agent.invalid` — alerts the author |
| Instruction block exceeds bounds | Size check | Rejected at registration with a pointer to Workflows | One agent | `agent.instructions_too_large` |
| Agent tree cost dominates a tenant's spend | Cost rollup | No automated action — a **review signal** | Architectural | Cost-per-tree distribution |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: agents as configuration over the existing runtime, selection via capability resolution, delegation as child runs

**Gains:** every runtime guarantee — policy, budget, tenancy, observability, replay, durability — applies to agents with zero additional work; statelessness and no-privilege-escalation are structural rather than rules; adding an agent is configuration, not a release; one Execution Graph covers a whole tree.

**Costs:** agents cannot do anything the runtime cannot; a capability the runtime lacks cannot be added agent-side as a shortcut; expressiveness is bounded by the definition schema; delegation costs a child-run setup rather than an in-process call.

**Accepted risks:** consumers may encode procedures in long instruction blocks, which no structural check prevents (§3.15). And the framework's value depends entirely on the underlying runtime being good — an agent framework cannot compensate for a weak planner or a thin capability catalogue, and pressure to "fix it in the agent layer" will be real.

### Rejected: agents as a distinct execution engine

**What it offered:** the conventional design, and a genuinely tempting one. Agent-specific loops optimized for reasoning, purpose-built state, agent-native tool protocols, and freedom to evolve agent execution independently of the pipeline.

**Why rejected:** it duplicates the runtime. Two execution paths means two policy implementations, two budget accountings, two telemetry shapes, two replay stories — which drift, and the agent path inevitably becomes the one with weaker guarantees because it moves faster. It also breaks the single Execution Graph, so "what happened in this run" would need assembling from two records.

**What would change our mind:** if agent execution genuinely needs a control-flow shape the pipeline cannot express, the answer is a **new pipeline composition** ([06 §3.6]) or a workflow — not a second engine.

### Rejected: direct agent-to-agent messaging

**What it offered:** the natural multi-agent idiom — agents addressing each other, a shared blackboard, emergent collaboration. It is what most multi-agent frameworks do, and it enables patterns this design makes awkward.

**Why rejected:** it bypasses authorization, budget, tracing, and audit simultaneously. A coordinator could reach an agent the caller could not — a confused deputy. It also creates hard inter-agent dependencies, making the catalogue's composition load-bearing, and a shared blackboard is exactly the shared mutable state §3.11 forbids.

**What would change our mind:** nothing about mediation. If agents need to accumulate shared findings, that is memory with an explicit shared scope ([11 §9]) — recorded, bounded, and auditable, which a blackboard is not.

### Rejected: agent types as runtime behaviour

**What it offered:** type-appropriate defaults enforced by the runtime — a Retrieval agent that structurally cannot write, a Task agent that structurally cannot delegate. Safer-feeling and easier to reason about.

**Why rejected:** it puts semantic knowledge of agent *purpose* into the runtime, which is domain knowledge by another name. "Retrieval agents shouldn't write" is a policy judgement, and policy belongs in configuration ([27]) or plugin-contributed policy ([05 §3.1 #7]) where a consumer can decide it. The runtime enforcing it would mean the runtime having an opinion about what agents are for.

**What would change our mind:** nothing. Consumers wanting the constraint express it as a capability scope, which achieves the same effect declaratively.

### Rejected: agents holding conversational state

**What it offered:** simpler, faster agents — state in memory, no round-trip to the memory subsystem, natural continuity across turns.

**Why rejected:** stateful agents cannot scale horizontally, survive pod loss, be replayed, or be audited, because their state is invisible to the Execution Graph. It would violate [04 §3.10]'s statelessness rule and break every durability guarantee.

**What would change our mind:** nothing. If memory access is too slow, the fix is memory-tier caching ([11]), not state in an ephemeral process.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New agent** | Author a definition; register as a capability or supply via configuration | Within definition bounds; narrowing only |
| **New agent profile** | Author a template with parameters | Depth one; no nested profiles |
| **New agent type** | Add to the vocabulary | **Descriptive only.** May never become a runtime branch (I17) |
| **New topology** | Compose delegation and handoff | **Must have a termination proof** in §3.8 |
| **New escalation rule type** | Extend the escalation schema | Must be evaluable within budget; deny-by-default on timeout |
| **Plugin-contributed agent** | `agent` capability kind ([05 §3.1]) | Same validation, no privilege |

**Deliberately not extensible:** the absence of an agent execution path, runtime-mediated communication, one-directional narrowing, statelessness, and the termination bounds. These are what keep agents a configuration layer.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | What are the right depth, breadth, and handoff bounds? All are proposals | Too low breaks legitimate decomposition; too high permits expensive trees within budget | Platform + TNT AI CRM | Measured in P2 |
| Q2 | Should budget be allocated **eagerly** (fixed slice at delegation) or **lazily** (drawn from a shared remainder)? Eager is simpler and provably bounded; lazy uses budget better but complicates the termination proof | Eager may starve a subordinate that needed more; lazy weakens §3.8's step 2 | Platform | Settle before P1 |
| Q3 | Do coordinators need to see *why* a subordinate failed, in detail? Full detail helps replanning; it also leaks the subordinate's internals upward | Under-informing makes replanning blind; over-informing couples agents | Platform | [08 §3.11] |
| Q4 | Should agent-scoped memory be readable by sibling agents in the same tree, or strictly per-activation? | Sibling sharing enables real collaboration; it also creates implicit coupling and a leakage surface | Platform + [11] | [11 §9], before P2 |
| Q5 | Is "reasoning summary" worth recording given [08 §3.12] treats it as a claim, not truth? It is large, and its evidential value is limited | Storage cost versus debugging value | Platform + [23] | [23 §5] |
| Q6 | Should handoff be supported at P1, or is delegation sufficient? Handoff adds a bound, a loop detector, and a whole topology to prove | Shipping it early risks complexity for an unproven pattern | Platform | Settle before P1 |

**Q2 is the one that touches correctness.** Q1 and Q6 are scoping; Q2 changes whether §3.8's termination proof holds as written.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P1 (§3.3), P3 (§3.2.1), P6 (§3.8), P8 (§3.12), P17 (§3.5), P18 (§3.10), P20 (§3.2), V5
- [ADR-0015] behaviors · [ADR-0019] capability/tool separation · [ADR-0021] execution graph · [ADR-0023] plan IR · [ADR-0025] agents as configuration
- [02 §3.2.4] agent vocabulary · [02 §3.4.4] activation states · [06 §3.4.1] tool-calling loop · [06 §3.8] execution modes · [07 §3.12] suspension · [08 §3.5] planner components · [09 §3.9] approvals · [27 §3.7] groups and parameters
- Forward: [11 §9] agent memory scoping · [18] agent threat surface · [23] delegation-tree observability
- External: OpenAI Agents SDK handoff primitive · AutoGen topologies (and their termination gap) · supervisor patterns in Erlang/OTP

---

## Definition of done

**§3.8 proves termination for every supported topology**, and §3.10 states the isolation guarantee in terms testable by a cross-tenant and cross-privilege leakage test.

Secondary bars:
1. **There is no agent-specific execution path** — I1's conformance test asserts an agent run and a non-agent run traverse an identical stage sequence.
2. §3.15 states honestly which anti-mini-application guarantees are structural and which are observational.
3. A new agent can be added by a consumer with zero platform code change, and the document walks one example through §3.5.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.1 | 2026-07-23 | P1 implementation scope recorded: architecture complete, single-agent activation only ([ADR-0035]). F4 resolved — activation is a Run; a Run acquires a workflow instance when durable | Pending |
| 1.0 | 2026-07-23 | Initial draft. Establishes agents as configuration ([ADR-0025]), selection via capability resolution, activation as a Run, delegation and handoff with independent bounds, per-topology termination proofs, runtime-mediated communication, and human supervision as runtime primitives | Pending |
