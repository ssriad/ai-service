# ADR-0043 — A second, tenant-less audit table for platform-scoped events

> **Status:** Accepted
> **Date:** 2026-08-21
> **Deciders:** Product owner (audit-from-middleware increment, ruling on tenant-less audit sources)
> **Triggered by:** [18 §3.13] (audit-from-middleware, a disciplinary control that "should be closed before P1"), [23 §3.8] (the audit taxonomy — admission, denials), [A5 §4.8] (the `audit_records` schema)
> **Governed by:** [ADR-0000](ADR-0000-platform-philosophy.md) — P6 (bounded, nothing implicit), P18 (ExecutionContext is derived truth); [01 I31] (`TenantId` MUST be non-empty in every `ExecutionContext`, MUST NOT be treated as a sentinel)
> **Affects:** [A5 §4.8], [A5 §4.7], [18 §3.13], [23 §3.8]

---

## Context

[18 §3.13] names audit-from-middleware as a disciplinary control that must become structural before P1, mirroring how telemetry became structural via the Stage Runner's middleware chain ([06 §3.9]). [23 §3.8] requires, among other sources, that **plugin admission/quarantine/removal** and **every authn/authz decision including denials** be recorded, always.

[A5 §4.8] specifies `audit_records` as strictly tenant-scoped:

```sql
CREATE TABLE audit_records (
  id TEXT NOT NULL, tenant_id TEXT NOT NULL, ...
  PRIMARY KEY (tenant_id, id, occurred_at)
) PARTITION BY RANGE (occurred_at);
```

with RLS binding every read/write to `app.tenant_id` ([A5 §4.8] I6, mirroring the pattern used throughout [A5]).

Two required audit sources have no tenant to bind to:

1. **Plugin admission** ([05 §3.4.1]'s Lifecycle Manager) is deployment-wide, not a tenant's request — [A5 §4.7] already makes this exact point for `plugins`/`capabilities`/`tools`: "Global, not tenant-scoped — availability is computed at resolution." Admission runs under `execctx.System(...)`, which leaves `Tenant()` genuinely empty by construction (`internal/platform/execctx/execctx.go`).
2. **A gRPC request that fails auth before any tenant claim resolves.** `execctx.Root` refuses outright to construct an `ExecutionContext` when `cfg.Tenant.Empty()`, returning `ErrNoTenant` ([01 I31]'s enforcement point). A request with a missing or unparseable tenant claim never gets an `ec` at all — there is no tenant-bound context to attach the denial audit row to, yet [23 §3.8] still requires the denial be recorded.

[01 I31] forbids treating `TenantId` as a sentinel: smuggling a synthetic "platform" tenant value through the ordinary tenant-bound path so it reads as tenant data when it is not is exactly the anti-pattern the invariant names. Relaxing `audit_records.tenant_id` to nullable would also mix two different access-control shapes (RLS-scoped tenant rows and un-scoped platform rows) into one relation and one policy, weakening the invariant [18 §3.13] relies on for the tenant-bound rows.

## Decision drivers

1. **[01 I31]** — no sentinel tenant values, ever.
2. **[A5 §4.7]'s own precedent** — the data model already separates global, non-tenant-scoped state (`plugins`/`capabilities`/`tools`) from tenant-scoped state, as two different relations rather than one relation with an optional tenant.
3. **[18 §3.13] I6** — tenant-scoped audit rows keep RLS-enforced immutability and isolation undiluted; a platform-scoped row is a structurally different kind of fact (no tenant to isolate from) and should not share the policy.
4. **Completeness** — [23 §3.8]: "a gap is a defect, not a tuning parameter." Both tenant-less sources must still be recorded, just not in the tenant-scoped table.

## Decision

> **A second table, `platform_audit_records`, holds tenant-less audit events. It is `audit_records` minus `tenant_id` and minus RLS — same columns otherwise, same append-only/no-UPDATE-grant posture, same partitioning strategy. `ports.Tx.Audit()` (tenant-bound, used inside any transaction opened with a `Root`-derived `ec`) writes to `audit_records`; a separate `ports.PlatformAuditWriter` (used with `execctx.System(...)` contexts and pre-tenant-resolution denials) writes to `platform_audit_records`. Callers never choose a table directly — the port they hold determines it, and the port is determined by which kind of `ExecutionContext` they have.**

### D1 — Schema: `audit_records` minus tenant scoping

```sql
CREATE TABLE platform_audit_records (
  id           TEXT NOT NULL,
  event_type   TEXT NOT NULL,
  actor        JSONB NOT NULL,
  decision     TEXT NOT NULL,                -- allow | deny
  resource     JSONB NOT NULL,
  detail       JSONB NOT NULL,
  run_id       TEXT, correlation_id TEXT, trace_id TEXT,
  occurred_at  TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON platform_audit_records (event_type, occurred_at DESC);
```

No RLS: there is no tenant to isolate from, so a policy would be vacuous. The application role still gets `INSERT, SELECT` only — no `UPDATE` grant — preserving the same immutability-as-permission posture as `audit_records` ([A5 §4.8]).

### D2 — Two ports, not one with a nullable field

- `ports.Tx.Audit() AuditWriter` — unchanged from the original increment plan, writes tenant-scoped rows inside an already-open, `Root`-derived transaction.
- `ports.PlatformAuditWriter` — a standalone (non-`Tx`) port, its own `UnitOfWork`-independent write path, used by: Lifecycle Manager admission (`execctx.System(...)`), and the gRPC layer's pre-tenant-resolution denial path (where `contextFrom` itself returned `ErrNoTenant` — no tenant-bound `ec`, hence no `ports.Tx` scope, exists to hang the write from; a fresh `execctx.System(...)` is constructed for the write instead). Its `Record` method still takes `(ctx, ec, r)`, matching every other port under [25 §8]'s enforced two-parameter convention (the `execctxsig` analyzer requires it on any exported method taking a context) — `ec` here is always `System`-built, carries correlation/principal, and is simply never `Root`-built.

A caller is never asked to decide which table to use by passing a flag; the type of port it has already encodes that, matching how `execctx.Root` vs. `execctx.System` already forces the same fork at context-construction time.

### D3 — Denials WITH a resolvable tenant stay in `audit_records`

A denial where the tenant claim parses but authorization still fails (bad scope, expired token, revoked principal) has a valid `ec` from `Root` and is a completely ordinary tenant-scoped audit write via `tx.Audit()` inside a normal `UnitOfWork.Do`. Only the narrower case — no tenant claim resolves at all — routes to `platform_audit_records`. This is expected to be the rare path; most denials carry a tenant.

## Consequences

**Positive**
- No sentinel tenant value is ever introduced; [01 I31] stays intact.
- Mirrors an existing, already-accepted precedent ([A5 §4.7]) rather than inventing a new shape.
- RLS keeps meaning exactly one thing (tenant isolation) across the schema; it is never applied to a table where it would be vacuous.

**Negative — knowingly paid**
- Two audit tables, two ports, two adapters (memory + postgres) instead of one. A reader (operator tooling, the audit-access-read-path) that wants "everything that happened around time T" must query both and merge, since there is no single stream.
- Slightly more code at the two call sites that are genuinely tenant-less (admission, pre-tenant-resolution denial) — they must know to reach for `PlatformAuditWriter` instead of `tx.Audit()`.

**Risks accepted**
- If a future audit consumer (e.g. a compliance export) needs a merged, time-ordered view across both tables, that merge is the consumer's job, not the write path's. Not a concern for this increment's approved scope (no operator/export tooling yet).

**Obligations created**
- **[A5]** gains a new §4.8b documenting `platform_audit_records`, cross-referencing this ADR.
- **[18 §3.13] / [23 §3.8]** should note, where they describe audit as a single stream, that platform-scoped events (admission, pre-tenant-resolution denials) live in a sibling table — same completeness guarantee, different isolation shape.

## Alternatives rejected

### Nullable `tenant_id` in `audit_records`, RLS policy permits NULL rows to be visible platform-wide
**What it offered:** one table, one port, no schema duplication.
**Why rejected:** mixes two access-control shapes in one relation; every reader of `audit_records` would need to reason about a "is this a platform row or a tenant row" branch that the schema itself should make impossible to get wrong. Also weakens the NOT NULL invariant [A5 §4.8] currently states plainly.

### Synthetic platform tenant ID (e.g. `tenant_id = '_platform'`)
**What it offered:** one table, existing RLS policy works unmodified (the "platform" tenant just always matches).
**Why rejected:** directly the anti-pattern [01 I31] names — a sentinel value smuggled through the tenant-bound path, reading as tenant data when it is not. Also creates a magic string every future tenant-scoped query must remember to exclude.

### Defer tenant-less audit entirely, only wire tenant-bound denials/writes now
**What it offered:** smaller increment, ships faster.
**Why rejected:** [23 §3.8] requires plugin admission and all denials without exception ("completeness: a gap is a defect, not a tuning parameter"); admission audit was explicitly in the user-approved scope for this increment. Deferring it would silently narrow already-agreed scope rather than surfacing the narrowing for a decision.

## Reversibility

Bounded. Both tables sit behind their respective ports (`ports.Tx.Audit()`, `ports.PlatformAuditWriter`); call sites depend on the port interfaces, not the schema. Merging the two tables later (e.g. via a reserved sentinel column) is a migration plus an adapter change, not a call-site rewrite.

## Revisit triggers

- If a compliance/export feature needs a single merged, time-ordered audit stream across both tables, consider a read-side view (e.g. a `UNION ALL` view) rather than merging the write-side tables.
- If a third tenant-less audit source appears with materially different access needs, re-examine whether `platform_audit_records` is still the right single home for all platform-scoped events.

## Addendum — the read path (audit-access-itself)

[23 §3.8]'s "access to audit is itself audited" (I10) is unimplementable without a way to access the audit trail. This ADR's original scope covered only the WRITE side (`ports.Tx.Audit()`, `ports.PlatformAuditWriter`). The read side — `ports.AuditReader`, `internal/app/audit.Service.List`, and the `AuditService.ListAuditRecords` RPC ([20 §3.3]) — was added in the same increment once the write side made clear that "auditing the auditors" has no referent without a read path. See [20 §3.3] for the RPC-level resolution (a ninth service in `airuntime.v1`).

## References

- [18 §3.13] — audit-from-middleware, structural vs. disciplinary controls
- [23 §3.8] — the audit taxonomy, "Recorded | Always" table, completeness invariant
- [A5 §4.8] — the `audit_records` schema this ADR extends
- [A5 §4.7] — the "Global, not tenant-scoped" precedent this ADR mirrors
- [01 I31] — `TenantId` MUST be non-empty, MUST NOT be treated as a sentinel
- `internal/platform/execctx/execctx.go` — `Root` (tenant-bound, refuses empty tenant) vs. `System` (platform-internal, tenant genuinely empty)
