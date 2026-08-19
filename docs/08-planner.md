# 08 — Planner

> **Status:** Draft — awaiting approval
> **Version:** 1.0
> **Wave:** W3
> **Depends on:** [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md), [02](02-domain-model.md), [05](05-plugin-system.md), [06](06-ai-orchestrator.md), [07](07-workflow-engine.md), [09](09-tool-system.md)
> **Depended on by:** [10], [27], [24]
> **ADRs:** [ADR-0011] capability registry · [ADR-0019] capability/tool separation · [ADR-0021] execution graph · [ADR-0022] definitions are data · [ADR-0023] plan IR and strategy abstraction
> **Last reviewed:** 2026-07-23

---

## 1. Purpose & scope

The Planner is the platform's **reasoning layer**: it decides *what should happen*. It never decides how, never invokes a tool, never knows which plugin or provider exists, and never touches a business domain.

**In scope:** the resolution order · hierarchical planning · the Plan IR · modular components · discovery versus resolution · planning strategies · budget awareness · mandatory validation · immutability · partial replanning and its termination guarantee · explainability · optimization ordering · provider independence · compilation.

**Explicitly not in scope:**

| Excluded | Owner |
|---|---|
| Executing anything at all | [06], [07], [09] |
| Behavior trigger evaluation and composition | [27] |
| Capability descriptors and registry internals | [05] |
| Tool selection and dispatch | [09] |
| Durable execution mechanics | [07] |
| Agent reasoning loops | [10] |

---

## 2. Context & constraints

| Force | Consequence |
|---|---|
| Capabilities resolved by requirement ([ADR-0000 P17]) | **The planner contains no capability name literal.** Its correctness must hold for a domain nobody has heard of |
| Capability ≠ Tool ([ADR-0000 P22]) | The planner produces capability requirements; tools resolve later, elsewhere |
| Determinism where possible ([ADR-0000 P9]) | Everything except the reasoning call itself is deterministic and reproducible |
| Everything bounded ([ADR-0000 P6]) | Depth, breadth, replan count, cost, and time — all bounded, with a termination proof (§3.11.3) |
| Behaviors bias, never decide ([ADR-0000 P20]) | The planner consumes a `ResolvedBehaviorSet` as constraint; it remains correct when that set is empty |
| Provider agnosticism ([ADR-0000 P2]) | A plan is valid independent of which provider eventually executes it |
| Plans are data | Like workflow definitions ([ADR-0022]), a plan is an inspectable structure, never code |
| Fail closed on safety ([ADR-0000 P8]) | An unvalidatable plan is never executed. There is no "probably fine" path |

---

## 3. Design

### 3.1 The planner decides what, never how

| The planner does | The planner never does |
|---|---|
| Analyze a goal into tasks | Execute anything |
| Discover which capabilities *could* serve a task | Choose which tool implements a capability |
| Produce capability **requirements** | Reference a capability, plugin, or provider by name |
| Estimate cost and reject infeasible plans | Spend budget on execution |
| Emit reasoning metadata | Decide business outcomes |
| Request replanning of a failed branch | Retry a tool, or handle an execution error |

**Enforced structurally, not by convention:** the planner module has no import path to the Tool Registry, the invocation port, the workflow executor, or any provider adapter ([03 §9.1]). A planner that tried to execute could not compile.

### 3.2 The resolution order — determinism first, probability last

> **Deterministic where possible; probabilistic only where necessary.**

```mermaid
flowchart LR
    G["Goal"] --> B["<b>1 · Behaviors</b><br/><i>deterministic</i><br/>instructions, filters,<br/>knowledge scope"]
    B --> P["<b>2 · Policies</b><br/><i>deterministic</i><br/>authorization, budget,<br/>safety, compliance"]
    P --> D["<b>3 · Capability Discovery</b><br/><i>deterministic</i><br/>what is available,<br/>scoped and authorized"]
    D --> PL["<b>4 · Planning</b><br/><i><b>probabilistic</b> —<br/>the only such step</i>"]
    PL --> TR["<b>5 · Tool Resolution</b><br/><i>deterministic</i><br/>[09 §3.6]"]
    TR --> EX["<b>6 · Execution</b><br/><i>deterministic dispatch</i><br/>[06], [07]"]

    style PL fill:#fff4e5,stroke:#e8710a,stroke-width:3px
    style B fill:#e6f4ea,stroke:#137333
    style P fill:#e6f4ea,stroke:#137333
    style D fill:#e6f4ea,stroke:#137333
    style TR fill:#e6f4ea,stroke:#137333
    style EX fill:#e6f4ea,stroke:#137333
```

**The ordering is the design.** Each deterministic step *narrows the space* before the probabilistic step operates on it:

| Step | Narrows | Effect on the model's task |
|---|---|---|
| Behaviors | Instructions, capability filters, knowledge scope, output shape | The model is steered before it reasons |
| Policies | Removes what this principal may not do, cannot afford, or is forbidden | **The model never sees an option it could not have taken** |
| Capability Discovery | Presents only what exists, is enabled, and is authorized | No hallucinated capability is possible — the model chooses from a closed set |
| **Planning** | — | Reasons over a small, safe, affordable space |

**Three consequences worth naming:**

1. **Hallucinated capabilities are structurally impossible in the plan.** The model selects from a presented set; a name it invents fails validation immediately (§3.9) rather than at execution.
2. **The probabilistic step is as small as it can be.** Everything expressible as a rule is a rule. The model does only what rules cannot: decompose an open-ended goal.
3. **Policy denials never leak.** Because filtering happens before presentation, the model cannot be prompted into requesting something it was never shown ([ADR-0000 §7.1.1]).

**Steps 5 and 6 are not the planner's** — they are listed because the ordering is a platform property, and the planner's output must be well-formed for them.

### 3.3 Hierarchical planning

Five levels. Each is a distinct artifact with its own validation.

```mermaid
flowchart TB
    L1["<b>1 · Goal</b><br/><i>what the user or caller wants</i><br/>normalized intent + constraints"]
    L2["<b>2 · Tasks</b><br/><i>decomposition into units of intent</i><br/>ordered, with dependencies"]
    L3["<b>3 · Capability Requirements</b><br/><i>what each task needs, by requirement</i><br/><b>never by name</b>"]
    L4["<b>4 · Execution Graph</b><br/><i>steps, data flow, parallelism,<br/>approval points, budgets</i>"]
    L5["<b>5 · Workflow</b><br/><i>only when durability is required</i><br/>compiled definition [07 §3.3]"]

    L1 -->|"decomposition"| L2
    L2 -->|"requirement derivation"| L3
    L3 -->|"graph construction"| L4
    L4 -->|"compilation, conditional"| L5

    L1 -.->|"a trivial goal may<br/>collapse to one step"| L4

    style L3 fill:#fff4e5,stroke:#e8710a,stroke-width:2px
```

| Level | Artifact | Validated for | May be produced by |
|---|---|---|---|
| **Goal** | Normalized intent, constraints, success criteria | Well-formedness; feasibility against budget | Analysis (deterministic) |
| **Tasks** | Ordered units of intent with dependencies | Acyclicity; bounded count; each task expressible | Decomposition (strategy-dependent) |
| **Capability Requirements** | Requirement descriptors ([05 §3.3.2]) | **No name literal**; satisfiable by discovery | Requirement derivation |
| **Execution Graph** | Steps, bindings, data flow, parallelism, approvals | Type compatibility; budget; policy; dependency satisfaction | Graph construction (deterministic) |
| **Workflow** | A definition ([07 §3.3]) | Full workflow validation | Compilation (deterministic) |

**Levels collapse when appropriate.** A simple question needing one model call produces a one-task, one-requirement, one-step graph and no workflow. **The hierarchy is a maximum, not a mandate** — forcing every trivial turn through five levels would be latency and cost spent on ceremony.

**Level 5 is conditional.** A plan compiles to a workflow only when durability is required — an approval gate, a long-running capability, an explicit durability request, or an expected duration beyond the request deadline ([04 §3.9]).

### 3.4 The Plan IR

A plan is **data**, like a workflow definition ([ADR-0022]) — inspectable, diffable, serializable, and machine-generatable.

| Element | Contents |
|---|---|
| `plan_id`, `version` | Identity; version increments on replan (§3.10) |
| `goal` | Normalized intent, constraints, success criteria |
| `tasks[]` | Decomposition, with dependencies |
| `steps[]` | Per step: capability **requirement**, input bindings, output schema, budget slice, approval flag, failure policy |
| `edges[]` | Data flow and control dependencies |
| `budget` | Allocated and projected: tokens, cost, time, step count, depth |
| `constraints` | The `ResolvedBehaviorSet` reference, policy constraints, safety rules applied |
| `reasoning` | Explainability metadata per decision (§3.12) |
| `version_set` | Every resolved version at plan time ([ADR-0000 §9.2 rule 4]) |
| `validation` | The validation report, attached and immutable (§3.9) |
| `strategy` | Which strategy produced this plan, and its version |

**Human-readability is a requirement, not a nicety.** A plan must be legible to an engineer debugging at 3am and to an auditor asking why an action was taken. A compact binary IR would be marginally faster and considerably less useful.

### 3.5 Modular components

Seven components behind clear interfaces, so planning techniques evolve independently.

```mermaid
flowchart TB
    IN["Turn input + ExecutionContext<br/>+ ResolvedBehaviorSet"] --> C1

    subgraph planner["Planner"]
        direction TB
        C1["<b>1 · Goal Analyzer</b><br/><i>normalize intent, extract<br/>constraints and success criteria</i>"]
        C2["<b>2 · Constraint Assembler</b><br/><i>fold behaviors + policies into<br/>a single constraint set</i>"]
        C3["<b>3 · Capability Discoverer</b><br/><i>query the registry;<br/>present the closed, authorized set</i>"]
        C4["<b>4 · Decomposer</b><br/><i>goal → tasks → requirements<br/><b>strategy-pluggable</b></i>"]
        C5["<b>5 · Graph Constructor</b><br/><i>requirements → steps, edges,<br/>budgets, approval points</i>"]
        C6["<b>6 · Validator</b><br/><i>six mandatory checks</i>"]
        C7["<b>7 · Optimizer</b><br/><i>correctness-preserving only</i>"]

        C1 --> C2 --> C3 --> C4 --> C5 --> C6 --> C7
        C7 -->|"re-validate after<br/>any transformation"| C6
    end

    C6 --> OUT["Immutable Plan"]

    style C4 fill:#fff4e5,stroke:#e8710a,stroke-width:2px
    style C6 fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Component | Deterministic? | Pluggable? |
|---|---|---|
| Goal Analyzer | Yes, unless it uses a model for normalization | Yes |
| Constraint Assembler | **Always** | No — folding rules are platform semantics |
| Capability Discoverer | **Always** | No — it is the registry query ([05 §3.3.2]) |
| **Decomposer** | **Strategy-dependent** — the only probabilistic component | **Yes** (§3.7) |
| Graph Constructor | **Always** | Yes |
| Validator | **Always** | No — validation is a platform guarantee |
| Optimizer | **Always** | Yes |

**Only the Decomposer may be probabilistic.** Everything else is a pure function of its inputs. This is what makes a plan reproducible given the same recorded model output, and it confines the non-deterministic surface to one replaceable component.

**The Constraint Assembler does not resolve behaviors** — [27] does, in pipeline stage 3, and the planner consumes the result. The assembler *folds* behaviors and policies into one constraint set the decomposer and validator both read, so neither has to know where a constraint came from.

### 3.6 Discovery is not resolution

A distinction that reconciles this document's ordering with [06]'s pipeline, and one that will otherwise be conflated:

| | **Capability Discovery** (§3.2 step 3) | **Capability Resolution** ([06] stage 5) |
|---|---|---|
| Question | *What could serve this goal?* | *Bind these requirements to pinned capabilities* |
| When | **Inside** planning, before decomposition | **After** planning, as a pipeline stage |
| Output | A presented set — grounding for the decomposer | `CapabilityBinding`s, version-pinned |
| Purpose | Ground the model in what exists | Fix exactly what will run |
| Scoped and authorized | Yes | Yes, again — re-checked at resolution |

**Both are scoped and authorized.** Discovery filters so the model never sees the unavailable; resolution re-checks because time passes between planning and execution, and a grant may have been revoked. **Double-checking is deliberate, not redundant.**

### 3.7 Planning strategies

One interface, several implementations ([ADR-0023]).

| Strategy | How it decomposes | Deterministic | When it fits |
|---|---|---|---|
| **Rule-based** | Declarative decomposition rules over goal shape and available capabilities | **Yes** | Well-understood, repetitive intents. Fastest, cheapest, fully reproducible |
| **LLM-assisted** | A model decomposes the goal against the discovered capability set | No | Open-ended intent; the general case |
| **Hybrid** | Rules handle recognized shapes; the model handles the remainder | Partially | **The expected default** — deterministic where possible ([ADR-0000 P9]) |
| **Direct** | No decomposition; a single step | Yes | Trivial turns. The fastest path, and the most common in chat |
| **Future strategies** | Any implementation of the interface | — | Tree search, learned planners, plan libraries |

**Selection is deterministic**, from goal shape, tenant configuration, behavior constraints, and budget. It is never itself a model call — that would put a probabilistic step before the step that decides how probabilistic to be.

**Every strategy produces the same Plan IR and passes the same validation.** A strategy that needed a weaker validator would not be admissible; a strategy is a *decomposition technique*, not a different contract.

**Plugin-contributed strategies** register as a capability, letting a domain contribute planning expertise without platform change ([05 §3.1]).

### 3.8 Budget awareness from the start

> **Budget influences planning before any model call.**

| Point | Check |
|---|---|
| **Before analysis** | Is the remaining budget sufficient to plan at all? If not, fail immediately — no model call |
| **Strategy selection** | A constrained budget selects a cheaper strategy: direct or rule-based over LLM-assisted |
| **Discovery** | Capabilities whose `cost_hint` exceeds the remaining budget are **not presented** — the model cannot plan what cannot be afforded |
| **Decomposition** | Task and step counts bounded by budget, not only by policy |
| **Graph construction** | Each step receives a budget slice; the sum cannot exceed the allocation |
| **Validation** | Projected total cost ≤ allocated budget, or the plan is rejected (§3.9) |
| **Optimization** | May reduce cost; may never exceed the allocation |

**Cost estimation is explicitly imprecise.** Model calls have variable output length, retrieval varies with corpus, tool cost varies with arguments. The estimate uses declared `cost_hint`s and historical distributions, and the plan carries **projected** and **worst-case** figures. Validation checks the worst case against the budget, so a plan admitted for execution cannot exceed its allocation even in the bad case.

**Filtering discovery by affordability is the highest-leverage placement.** It means an expensive plan is not produced and then rejected — wasting the planning call — but is never conceived.

### 3.9 Plan validation — mandatory

> **No plan executes without passing validation.** There is no bypass, no trusted strategy, no fast path.

```mermaid
flowchart TD
    P["Candidate Plan"] --> V1["<b>1 · Structural</b><br/>well-formed IR · acyclic ·<br/>reachable · bounded"]
    V1 -->|fail| REJ["<b>REJECT</b><br/>typed reason<br/>→ replan or fail"]
    V1 --> V2["<b>2 · Dependency satisfaction</b><br/>every input bound · type-compatible ·<br/>no dangling reference"]
    V2 -->|fail| REJ
    V2 --> V3["<b>3 · Capability availability</b><br/>every requirement satisfiable<br/>by discovery, right now"]
    V3 -->|fail| REJ
    V3 --> V4["<b>4 · Policy compliance</b><br/>authorization · tenant limits ·<br/>behavior constraints"]
    V4 -->|fail| REJ
    V4 --> V5["<b>5 · Budget</b><br/>worst-case cost, tokens,<br/>time, depth ≤ allocation"]
    V5 -->|fail| REJ
    V5 --> V6["<b>6 · Safety</b><br/>destructive gating · approval points ·<br/>compensation completeness"]
    V6 -->|fail| REJ
    V6 --> OK["<b>APPROVED</b><br/>plan sealed, immutable"]

    style REJ fill:#fce8e6,stroke:#c5221f
    style OK fill:#e6f4ea,stroke:#137333,stroke-width:2px
```

| Check | Catches |
|---|---|
| **Structural** | Malformed IR, cycles, unreachable steps, bounds exceeded |
| **Dependency satisfaction** | Unbound inputs, type mismatches, dangling references, missing producers |
| **Capability availability** | **Hallucinated capabilities**; requirements no discovered capability satisfies; capabilities that vanished during planning |
| **Policy compliance** | Steps the principal may not perform; tenant-limit violations; behavior denials |
| **Budget** | Worst-case projections exceeding allocation on any dimension |
| **Safety** | `destructive` steps without approval gating; durable `destructive` steps without compensation ([07 I8]); unsafe parallelism |

**Rejection reasons are enumerated and structured**, not free text — because a rejection is an input to replanning (§3.11), and the planner must be able to act on it programmatically. A validator returning "invalid plan" would make replanning guesswork.

**The validation report is attached to the plan and immutable.** An auditor can see not just that a plan was valid, but which checks ran and what they found.

### 3.10 Plans are immutable

> **Once approved for execution, a plan never changes.**

| Situation | Response |
|---|---|
| Execution needs a different step | **Replan** — produces a new plan version |
| A capability becomes unavailable mid-run | **Partial replan** of the affected branch (§3.11) |
| New information arrives from a tool result | Replan if the plan cannot accommodate it; otherwise continue |
| Budget is revised | Replan; budget is a plan input |
| Optimization is desired mid-run | **Not permitted.** Optimization happens before sealing |

**Execution never mutates a plan.** Execution produces Execution Graph nodes referencing plan steps; the plan is a read-only input throughout. This is what makes "what was the system trying to do?" answerable independently of "what actually happened."

**Plan versions form a chain.** Each records its predecessor and the reason it was superseded, so a run with three replans has an auditable record of what changed and why ([ADR-0021]).

### 3.11 Partial replanning

> **Replan only the affected branch, never the whole graph.**

#### 3.11.1 Triggers and scope

| Trigger | Scope |
|---|---|
| Capability unavailable at resolution | The steps requiring it, plus dependents |
| Recoverable execution failure after tool fallback exhausted ([09 §3.6.2]) | The failed step and its dependents |
| Approval rejected ([09 §3.9]) | The gated step and its dependents |
| Validation failure of a generated sub-branch | That branch only |
| New information contradicting a plan assumption | The steps whose inputs are invalidated |

**The unaffected subgraph is preserved**, including completed steps and their results. Replanning re-derives only the invalidated region, and the new plan version references the retained portion.

**Why this matters beyond efficiency:** full replanning would discard completed work whose side effects already happened. A plan that re-runs a completed write because an unrelated branch failed is not merely wasteful — it is incorrect.

#### 3.11.2 Loop prevention

| Guard | Bound |
|---|---|
| Replan count per run | Hard maximum |
| Replan count per branch | Lower maximum — repeated failure of one branch is not a planning problem |
| Budget | Monotonically decreasing; each replan consumes from it |
| No-progress detection | If a replan produces a structurally equivalent plan for the same failure, **stop** |
| Failure memory | Each replan receives the accumulated failure history, so it does not retry an exhausted approach |

#### 3.11.3 Termination

**Claim: every planning process terminates.**

*Proof.* Consider the tuple `(B, R, D)` where `B` is remaining budget, `R` is remaining replan allowance, `D` is remaining decomposition depth. Order tuples lexicographically over the well-founded order on non-negative integers.

1. **Every planning operation strictly decreases at least one component and increases none.** Analysis, discovery, decomposition, and validation each consume budget `B` — a model call consumes tokens and cost; a deterministic step consumes time, which is a budget dimension. Replanning additionally decrements `R`. Decomposition additionally decrements `D`.
2. **No operation increases any component.** Budget derivation narrows only ([ADR-0000 P18]); `R` and `D` are set at run start and never raised.
3. **Each component is bounded below by zero**, and reaching zero on any component terminates with a typed outcome: `BudgetExhausted`, replan-limit-reached, or depth-limit-reached.
4. **The no-progress guard handles the degenerate case** where an operation would consume a negligible amount: a structurally equivalent replan for the same failure terminates immediately, regardless of remaining budget.

Therefore the process cannot loop indefinitely; it either produces an approved plan or terminates with a typed failure. ∎

**The proof's weak point, stated:** step 1 depends on *every* operation genuinely consuming budget. A deterministic step consuming zero time would break it — which is why time is a budget dimension and why the no-progress guard exists as an independent backstop rather than as an optimization.

### 3.12 Explainability

> **Every plan carries reasoning metadata explaining why each choice was made** — for audit and debugging, not necessarily for end users.

| Decision | Recorded |
|---|---|
| Strategy selection | Which strategy, and the deterministic inputs that selected it |
| Task decomposition | Why the goal split this way; for LLM-assisted, the model's stated rationale plus prompt hash |
| Capability requirement derivation | Which task property produced which requirement |
| Capability candidates | What discovery returned, what was filtered out and by which rule |
| Knowledge source selection | Why these sources were scoped in ([12 §8]) |
| Behavior influence | Which behaviors contributed which constraint ([27 §5]) |
| Budget allocation | How the budget was divided across steps |
| Optimization | Every transformation applied and why it preserves correctness |
| Rejection and replan | Which check failed, what changed in response |

| Property | Requirement |
|---|---|
| **Structured** | Machine-readable, queryable. Not a prose blob |
| **Attributed** | Every entry names the component that produced it |
| **Audience** | Engineers and auditors. **Exposure to end users is the consumer's choice, never automatic** |
| **Bounded** | Capped size; large rationale stored by reference ([ADR-0000 P6]) |
| **Recorded** | Attached to the plan and to the Execution Graph ([ADR-0021]) |

**A model's stated rationale is recorded as a claim, not as truth.** Chain-of-thought explains what the model *said* it was doing, which is not reliably why it did it. The metadata distinguishes deterministic rationale (which rule fired, which filter applied — verifiable) from model-stated rationale (recorded, useful, not authoritative). Conflating them would make the audit trail confidently wrong.

### 3.13 Optimization: correctness, then cost, then latency

> **A cheaper or faster plan must never violate policy, safety, or semantic correctness.**

| Priority | Never traded for |
|---|---|
| **1 · Correctness** | Anything |
| **2 · Policy and safety** | Anything below |
| **3 · Cost** | Latency |
| **4 · Latency** | — |

Permitted transformations, all correctness-preserving and **all re-validated afterward** (§3.5):

| Transformation | Constraint |
|---|---|
| Parallelize independent steps | Only when every step is `parallel_safe` ([09 §3.4]) |
| Eliminate redundant steps | Only when provably identical inputs and a deterministic capability |
| Reorder | Only within dependency and ordering constraints |
| Merge into a composed capability | Only when a single requirement covers both |
| Narrow retrieval scope | Only within behavior and policy scope |
| Select a cheaper strategy | Only before decomposition |

**Optimization runs before sealing and never during execution** (§3.10). **Every optimized plan is re-validated** — an optimizer bug that produced an invalid plan would otherwise bypass the guarantee that validation is mandatory.

### 3.14 Provider independence

A plan contains **no provider reference**. It expresses model needs as *requirements* — tool calling, context length, structured output, a quality tier — which Provider Routing resolves at execution ([06] stage 10, [14 §3]).

**Consequences:** the same plan is valid whichever provider executes it; a provider outage triggers gateway fallback, not replanning; and a plan generated today remains valid after a provider migration. Enforced by import lint and the banned-identifier scan ([03 §9.2]).

### 3.15 Compilation

| Target | When | Produced by |
|---|---|---|
| **Execution Graph steps** | Always | Graph Constructor |
| **Workflow definition** | Durability required (§3.3) | Deterministic compilation ([07 §3.3]) |

Compilation is **purely deterministic and separately validated** — a compiled workflow passes full workflow validation ([07 §3.3]) regardless of having come from a validated plan. Two validations catch different classes of error: plan validation checks intent-level correctness; workflow validation checks execution-level well-formedness.

---

## 4. Contracts & invariants

| # | Invariant | Enforced by | Verified by |
|---|---|---|---|
| I1 | The planner **MUST NOT** contain a capability, plugin, or provider name literal | Banned-literal CI gate ([03 §9.2]) | CI, blocking |
| I2 | The planner **MUST NOT** be able to execute a tool or workflow | No import path | Import-boundary lint |
| I3 | Only the Decomposer **MAY** be probabilistic | Component contracts; strategy interface | Determinism test: fix the model output, assert identical plans |
| I4 | Every plan **MUST** pass all six validation checks before execution | No bypass path exists | Contract test: attempt to execute an unvalidated plan |
| I5 | An approved plan **MUST** be immutable | No mutation API; sealed on approval | Compile-time; contract test |
| I6 | Every step **MUST** reference a capability **requirement**, never an identity | IR type has no identity field | Schema validation |
| I7 | Worst-case projected cost **MUST NOT** exceed the allocated budget | Validation check 5 | Property test over generated plans |
| I8 | Capabilities exceeding remaining budget **MUST NOT** be presented to the decomposer | Discovery filter | Test: constrain budget, assert filtered discovery |
| I9 | Planning **MUST** terminate | §3.11.3 guards | Adversarial test: force repeated failures, assert termination |
| I10 | A replan **MUST NOT** discard completed work outside the affected branch | Partial replan scope | Test: fail one branch, assert others retained |
| I11 | Every plan **MUST** carry structured reasoning metadata | Required IR field | Schema validation |
| I12 | Model-stated rationale **MUST** be distinguished from deterministic rationale | Separate metadata fields | Schema validation |
| I13 | Optimization **MUST** preserve correctness and **MUST** re-validate | Optimizer re-invokes the validator | Property test: optimized plans pass validation |
| I14 | A plan **MUST** be valid independent of provider | No provider reference in the IR | Banned-identifier scan |
| I15 | The planner **MUST** produce a correct plan with an empty `ResolvedBehaviorSet` | No dependency on behaviors | **P20 removal test** ([ADR-0000 §14.15]) |
| I16 | Validation rejection reasons **MUST** be enumerated and structured | Typed rejection enum | Schema validation |
| I17 | A compiled workflow **MUST** pass workflow validation independently | Compilation calls the workflow validator | Compilation test |

---

## 5. Failure modes

| Failure | Detection | Behaviour | Blast radius | Operator signal |
|---|---|---|---|---|
| Goal unplannable — no capability combination serves it | Discovery returns nothing relevant | Typed `unplannable` outcome with the reason. **Never a fabricated plan** | One run | `planner.unplannable` rate — often a tenant-configuration problem |
| Empty capability catalogue | Discovery returns nothing at all | Typed outcome naming the cause; distinguished from unplannable | That tenant | `planner.no_capability` — **pages**; usually plugin quarantine ([05 §3.4]) |
| Model produces a hallucinated capability | Validation check 3 | Rejected; replan with the failure recorded | One planning cycle | `plan.hallucinated_capability` rate — **a planner-quality signal** |
| Model produces a malformed plan | Validation check 1 | Rejected; replan | One planning cycle | `plan.malformed` rate |
| Plan exceeds budget | Validation check 5 | Rejected; replan under a tightened budget, or fail | One run | Budget-rejection rate |
| Repeated validation failure | Replan counter | Terminate with the accumulated failure history | One run | Replan-exhaustion rate — **strong planner-quality signal** |
| No-progress replan loop | Structural equivalence check | Immediate termination | One run | `planner.no_progress` |
| Capability vanishes between planning and resolution | [06] stage 5 | Partial replan of the affected branch | One branch | Vanish rate — indicates plugin instability |
| Decomposition depth exceeded | Depth counter | Terminate with typed outcome | One run | Depth-exhaustion rate |
| Strategy unavailable — plugin-contributed strategy quarantined | Strategy selection | Fall back to a built-in strategy; record degradation | Quality of one run | Strategy-fallback rate |
| Reasoning metadata exceeds bounds | Size check | Truncated with a reference to full content | Audit detail | Truncation rate |
| Optimizer produces an invalid plan | Re-validation | Optimization discarded; unoptimized plan used | Efficiency only | `optimizer.invalid` — **always a bug** |

---

## 6. Tradeoffs & rejected alternatives

### Chosen: deterministic narrowing before probabilistic decomposition, mandatory validation, partial replanning, plans as immutable data

**Gains:** the probabilistic surface is one replaceable component; hallucinated capabilities cannot survive validation; plans are reproducible given a recorded model output; partial replanning preserves completed work; budget filtering means unaffordable plans are never conceived.

**Costs:** more machinery than "ask the model for a plan and run it" — seven components, six validation checks, an IR to maintain; validation adds latency before execution; the IR must evolve carefully because plans are persisted and replayed.

**Accepted risks:** the deterministic narrowing may over-constrain, so the model cannot find a valid plan that a less constrained planner would have found. This surfaces as a raised `unplannable` rate and is genuinely hard to distinguish from "the goal really was unplannable" — an observability gap named here rather than solved.

### Rejected: the model plans freely, validation catches problems

**What it offered:** simplicity and flexibility. Give the model everything and let it reason; the validator is the safety net. Fewer components, less to build, and arguably better plans in the open-ended case.

**Why rejected:** presenting unauthorized or unaffordable capabilities means the model *will* select them, producing plans that fail validation and burn planning calls. Worse, it makes prompt injection materially more dangerous: a model shown a destructive capability it may not invoke can be talked into requesting it, and the only barrier is validation. Filtering before presentation removes the option entirely.

**What would change our mind:** nothing about filtering. If narrowing proves over-constraining, the fix is better requirement expression, not showing the model things it cannot use.

### Rejected: full replanning on any failure

**What it offered:** far simpler — one replanning path, no partial-graph reasoning, no invalidation scope analysis.

**Why rejected:** it discards completed work whose side effects already happened. Re-running a completed write because an unrelated branch failed is incorrect, not merely wasteful. It is also unboundedly expensive: every failure costs a full planning call.

**What would change our mind:** if invalidation-scope analysis proves error-prone — replanning too little and leaving stale steps — a conservative middle ground (replan the affected branch plus all steps depending on any of its outputs, transitively) is already what §3.11.1 specifies. Full replanning remains the wrong default.

### Rejected: mutable plans

**What it offered:** execution adapts in place — cheaper than versioning, and a natural fit for agentic execution where the plan evolves continuously.

**Why rejected:** it destroys the audit story. "What was the system trying to do?" becomes unanswerable if the plan changed while running, and there is no point at which a validated artifact existed. It also makes replay meaningless, since the plan replayed against is not the plan executed.

**What would change our mind:** nothing. Plan versioning gives adaptation with a record; mutation gives adaptation without one.

### Rejected: a single planning strategy

**What it offered:** one code path, one prompt, one set of failure modes to understand.

**Why rejected:** a trivial chat turn and a twelve-step research task do not want the same planner. Forcing everything through LLM-assisted decomposition would put a model call on every turn — including ones needing no plan — costing latency and money for nothing.

**What would change our mind:** if strategy selection proves consistently wrong, collapsing to hybrid-only with internal branching would be simpler than maintaining several strategies with a selector.

---

## 7. Extension points

| Extension point | Mechanism | Constraint |
|---|---|---|
| **New planning strategy** | Implement the strategy interface; register as a capability | Produces the same IR; passes the same validation |
| **Plugin-contributed strategy** | `agent`-adjacent capability kind ([05 §3.1]) | Sandboxed; budget-bounded; no privileged access |
| **New optimization** | Add to the optimizer | **Must be correctness-preserving and re-validated** |
| **New validation check** | Add to the pipeline | ADR required — it can reject previously valid plans |
| **New decomposition level** | Extend the hierarchy | ADR required. Must collapse cleanly for simple goals |
| **New reasoning metadata** | Extend the schema | Additive; must distinguish deterministic from model-stated |

**Deliberately not extensible:** the resolution order, mandatory validation, plan immutability, the termination guards, and the prohibition on naming capabilities. These are the correctness properties.

---

## 8. Open questions

| # | Question | Impact if wrong | Owner | Resolved in |
|---|---|---|---|---|
| Q1 | How is the capability set presented to the decomposer when it exceeds the prompt budget? Semantic retrieval risks omitting the capability that was needed | **Directly determines planning quality**, and is the practical face of [05 Q1] | Platform + TNT AI CRM | [05 §3.3.3], validated in P2 |
| Q2 | Is hybrid the right default, or should strategy be per-tenant configuration from the start? | Wrong default means either needless model calls on trivial turns or poor plans on complex ones | Platform | Settle in P2 |
| Q3 | How is `unplannable` distinguished from over-constrained-by-narrowing? Both look identical from outside | Named as an accepted risk in §6; without a signal, a narrowing bug is invisible | Platform + [23] | [23 §10] |
| Q4 | Should plans be cacheable and reusable across turns for recurring goals? A plan library would cut cost and latency substantially | Caching plans risks staleness as capabilities change; not caching leaves value unclaimed | Platform | After P2 |
| Q5 | What are the right replan bounds — per run and per branch? Too low abandons recoverable work; too high burns budget on hopeless retries | Affects both cost and perceived reliability | Platform | Measured in P2 |
| Q6 | Does partial replanning need to invalidate *transitively* on data dependencies, or only on direct dependents? | Under-invalidating leaves steps operating on stale assumptions — a correctness bug, not a performance one | Platform | Before P1 |

**Q6 is the correctness-critical one.** Q1 most affects quality; Q6 most affects being *wrong*.

---

## 9. References

- [ADR-0000](26-adrs/ADR-0000-platform-philosophy.md) — P2 (§3.14), P6 (§3.11.3), P8 (§3.9), P9 (§3.2), P17 (§3.1), P18 (§3.11.3), P20 (§3.5), P22 (§3.6)
- [ADR-0011] registry · [ADR-0019] capability/tool separation · [ADR-0021] execution graph · [ADR-0022] definitions are data · [ADR-0023] plan IR and strategy abstraction
- [05 §3.3] capability resolution · [06 §3.4] pipeline placement · [06 §3.11] planning/execution separation · [07 §3.3] workflow compilation · [09 §3.4] execution characteristics · [27 §5] behavior influences
- Forward: [10] agents as planning consumers · [23 §10] planner quality observability · [24 §6] planner evaluation
- External: hierarchical task network planning · Temporal's determinism boundary · saga-aware planning

---

## Definition of done

**§3.11.3 contains a termination argument that survives adversarial reading**, and §3.9 is implementable as a validator with an enumerated rejection-reason list.

Secondary bars:
1. The document contains **no capability name literal anywhere**, and passes all three parts of [ADR-0000 P17]'s test — including producing correct plans for a domain the platform team has never heard of.
2. §3.2's resolution order is specified precisely enough that an implementer cannot accidentally present an unauthorized or unaffordable capability to the model.
3. §3.12's metadata distinguishes verifiable deterministic rationale from recorded model claims, so the audit trail is never confidently wrong.

## Changelog

| Version | Date | Change | Approved |
|---|---|---|---|
| 1.0 | 2026-07-23 | Initial draft. Establishes the deterministic-narrowing resolution order, five-level hierarchy, seven modular components, the strategy abstraction ([ADR-0023]), mandatory six-check validation, plan immutability, partial replanning with a termination proof, and explainability | Pending |
