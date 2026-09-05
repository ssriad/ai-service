-- 0007_audit.sql
-- Audit records ([A5 §4.8], [A5 §4.8b], [18 §3.13.2], [23 §3.8], [ADR-0043]).
--
-- Two tables, mirroring the tenant-bound/tenant-less split [ADR-0043] records:
--   * audit_records          — tenant-scoped, RLS-protected, one row per
--                               tenant's authn/authz decision, capability
--                               resolution, invocation, or audit access.
--   * platform_audit_records — tenant-less, no RLS (there is no tenant to
--                               isolate from): plugin admission/quarantine/
--                               removal, and any denial recorded before a
--                               tenant claim resolves.
--
-- Both are append-only as a PERMISSION, not a convention: INSERT + SELECT
-- only, no UPDATE, no DELETE ([A5 §4.8] I6). Monthly RANGE partitions on
-- occurred_at, same shape as execution_graph_nodes (0004).

CREATE TABLE audit_records (
  id            TEXT NOT NULL,
  tenant_id     TEXT NOT NULL,
  event_type    TEXT NOT NULL,
  actor         JSONB NOT NULL,
  decision      TEXT NOT NULL CHECK (decision IN ('allow', 'deny')),
  resource      JSONB NOT NULL,
  detail        JSONB NOT NULL,
  run_id        TEXT,
  correlation_id TEXT,
  trace_id      TEXT,
  occurred_at   TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, id, occurred_at)
) PARTITION BY RANGE (occurred_at);

CREATE INDEX audit_records_type_idx ON audit_records (tenant_id, event_type, occurred_at DESC);
CREATE INDEX audit_records_run_idx ON audit_records (tenant_id, run_id);

ALTER TABLE audit_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_records FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON audit_records
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());

-- Append-only: INSERT + SELECT, deliberately no UPDATE/DELETE ([A5 §4.8] I6).
GRANT SELECT, INSERT ON audit_records TO airuntime_app;

CREATE TABLE audit_records_default
  PARTITION OF audit_records DEFAULT;

DO $$
DECLARE
  m date := date '2026-01-01';
  hi date := date '2027-01-01';
  nm date;
BEGIN
  WHILE m < hi LOOP
    nm := (m + interval '1 month')::date;
    EXECUTE format(
      'CREATE TABLE %I PARTITION OF audit_records FOR VALUES FROM (%L) TO (%L)',
      'audit_records_' || to_char(m, 'YYYY_MM'), m, nm);
    m := nm;
  END LOOP;
END
$$;

-- Tenant-less audit ([A5 §4.8b], [ADR-0043]). Same shape minus tenant_id,
-- deliberately no RLS policy — there is no tenant to isolate from.
CREATE TABLE platform_audit_records (
  id            TEXT NOT NULL,
  event_type    TEXT NOT NULL,
  actor         JSONB NOT NULL,
  decision      TEXT NOT NULL CHECK (decision IN ('allow', 'deny')),
  resource      JSONB NOT NULL,
  detail        JSONB NOT NULL,
  run_id        TEXT,
  correlation_id TEXT,
  trace_id      TEXT,
  occurred_at   TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);

CREATE INDEX platform_audit_records_type_idx ON platform_audit_records (event_type, occurred_at DESC);

GRANT SELECT, INSERT ON platform_audit_records TO airuntime_app;

CREATE TABLE platform_audit_records_default
  PARTITION OF platform_audit_records DEFAULT;

DO $$
DECLARE
  m date := date '2026-01-01';
  hi date := date '2027-01-01';
  nm date;
BEGIN
  WHILE m < hi LOOP
    nm := (m + interval '1 month')::date;
    EXECUTE format(
      'CREATE TABLE %I PARTITION OF platform_audit_records FOR VALUES FROM (%L) TO (%L)',
      'platform_audit_records_' || to_char(m, 'YYYY_MM'), m, nm);
    m := nm;
  END LOOP;
END
$$;
