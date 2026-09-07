-- 0010_runs_principal.sql
-- Adds the ONE column [07 §3.9.4]/I12's ExecutionContext rehydration needs
-- and A5 §4.2 already specifies: runs.principal, "verified claims snapshot
-- [ADR-0013]". Absent from the M1 subset (migration 0005) for the same
-- reason workflow_instances' own missing columns were: nothing needed it
-- yet. The Workflow Engine's resume path is the first real reader.
--
-- Additive, forward-only. NULLABLE (A5's text shows NOT NULL) for the same
-- reason workflow_instances.definition_id was relaxed in migration 0009:
-- existing rows (and any caller not yet updated) have no value to supply.
-- Tightening to NOT NULL is deferred until every OpenRun call site is
-- confirmed to populate it.

ALTER TABLE runs
  ADD COLUMN principal JSONB;
