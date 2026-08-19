-- 0005_runs_and_instances.sql
-- Sequence-allocation rows for the Execution Graph ([A5 §4.3.1]).
--
-- These are the M1 SUBSET of the full runs / workflow_instances tables in
-- [A5 §4.2, §4.7]: only the columns needed to allocate graph_seq (per run) and
-- history_seq (per instance) now. The remaining columns — plan/budget/agent
-- linkage, workflow definition binding, task scheduling — are added ADDITIVELY
-- when the (deferred) Workflow engine lands ([P23]).
--
-- last_graph_seq / last_history_seq are the AUTHORITATIVE uniqueness allocators
-- for the Execution Graph sequences ([A5 §4.3.1, I5], [ADR-0041]). Allocation is
-- `UPDATE ... SET last_x = last_x + 1 RETURNING` in the same transaction as the
-- node insert, which serializes appends and makes the sequence gapless. A5 v1.1
-- added runs.last_graph_seq to reconcile the appendix listing with §4.3.1.

CREATE TABLE workflow_instances (
  id                TEXT PRIMARY KEY,
  tenant_id         TEXT NOT NULL,
  state             TEXT NOT NULL,
  last_history_seq  BIGINT NOT NULL DEFAULT 0,   -- allocator for history_seq
  started_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended_at          TIMESTAMPTZ
);
ALTER TABLE workflow_instances ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_instances FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_instances
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());
GRANT SELECT, INSERT, UPDATE ON workflow_instances TO airuntime_app;

CREATE TABLE runs (
  id                   TEXT PRIMARY KEY,
  tenant_id            TEXT NOT NULL,
  correlation_id       TEXT NOT NULL,
  mode                 TEXT NOT NULL CHECK (mode IN ('chat','workflow','agent','batch','event')),
  state                TEXT NOT NULL,
  workflow_instance_id TEXT,
  last_graph_seq       BIGINT NOT NULL DEFAULT 0,  -- allocator for graph_seq
  started_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended_at             TIMESTAMPTZ
);
CREATE INDEX runs_correlation_idx ON runs (tenant_id, correlation_id);
ALTER TABLE runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE runs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON runs
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());
GRANT SELECT, INSERT, UPDATE ON runs TO airuntime_app;
