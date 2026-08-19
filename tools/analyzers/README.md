# airlint — platform static analyzers

Custom `go/analysis` analyzers enforcing rules Go's own tooling does not know
about ([25 §18]). Under generated implementation these are the **primary review
mechanism** ([ARCHITECTURE-REVIEW §7.1a]): the reviewer checks *judgement*, the
analyzers check *conformance*. A P1 deliverable, blocking before the first
generated component merges ([25 I10]).

```bash
go test ./...                          # analyzer test suites
go build -o airlint ./cmd/airlint
go vet -vettool=$(pwd)/airlint ./...   # run against the platform (repo root)
```

## The five analyzers

| Analyzer | Enforces | Doubted case handled |
|---|---|---|
| `execctxsig` | `(context.Context, *execctx.ExecutionContext)` on app-layer methods ([ADR-0000 P18], [25 §8]) | **Interface embedding, generics** — [25] Q1 |
| `importboundary` | The dependency rule ([03 §9.1]) — layers, adapter isolation, no gen in L1/L2 | The one permitted edge (`adapter/llm/shared`) |
| `bannedident` | No vendor name outside adapters; no business noun in core; no capability literal ([ADR-0000 P2, P17, §4.1]) | Whole-word vs substring (`Order` vs `Reorder`) |
| `determinism` | No `time.Now`, `rand`, or order-dependent map iteration in decision paths ([ADR-0000 P9], [25 §9]) | Order-sensitive vs order-independent map reads |
| `errconstruct` | No `errors.New` / `fmt.Errorf` in platform code ([ADR-0037], [25 §7]) | `fmt.Sprintf` for non-error formatting allowed |

Each has a test fixture covering both the violations it must catch **and** the
false positives it must not — a guard that never fires is indistinguishable from
a broken one.

## What each resolves

- **execctxsig answers [25] Q1 favourably.** [ADR-0000 P18] is machine-enforceable
  across embedding and generics, so it moves to the structural column and [25 §17]'s
  review checklist does not grow. This was the one M0 risk that could have changed
  an architectural claim.

- **importboundary is [ARCHITECTURE-REVIEW]'s "single most valuable gate."** The
  anti-corruption seams ([03 §3.9]) hold without a human noticing each violation.

## Known limits, recorded not hidden

**bannedident precision on common-English nouns.** Three [ADR-0000 §4.1] nouns —
`case`, `account`, `order` — are also ordinary English words. Whole-word matching
removes substring false positives (`Reorder`, `Ordinal`, `Coordinator`), but
`TestCase` and `UseCase` genuinely contain the word `Case` and will be flagged.

**The nouns are not dropped** — they are constitutional. The gate needs either a
small allowlist of known-safe compounds or a `//nolint` escape hatch with a
required justification. Tracked in [25 §18]; not silently tuned away, because
tuning a constitutional rule to reduce noise is exactly how the thesis-guard
erodes.

## Design notes

- **Package-path classification**, independent of the module name, so the
  analyzers work in the real repo and in test fixtures unchanged.
- **Type-resolved, not string-matched**, where it matters: `determinism` resolves
  `time`/`rand` through the type checker so a shadowing local named `time` is not
  a false positive; `execctxsig` resolves type parameters through their
  constraints.
- **Exceptions are structural, not annotated**: pure helpers, adapter internals,
  and the one shared-LLM edge are recognised by shape and path, never by a
  comment a generator might omit.
