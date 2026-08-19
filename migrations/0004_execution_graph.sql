-- 0004_execution_graph.sql
-- The Execution Graph ([A5 §4.3], [ADR-0021]): the platform's authoritative,
-- append-only, highest-volume record. Current run state is DERIVED from these
-- nodes by replay, never stored as truth.
--
-- Dual sequencing, enforced by two partial unique indexes ([A5 §4.3.1]):
--   * graph_seq   — gapless per run          (streaming / audit)
--   * history_seq — contiguous per instance  (replay); implies replay_relevant
--
-- Append-only is a PERMISSION, not a convention: the app role is granted
-- INSERT and SELECT only — no UPDATE, no DELETE. Monthly RANGE partitions on
-- occurred_at make retention a DETACH, not a mass DELETE.

CREATE TABLE execution_graph_nodes (
  id                   TEXT NOT NULL,
  tenant_id            TEXT NOT NULL,
  run_id               TEXT,                    -- NULL only for instance events outliving a run
  graph_seq            BIGINT,                  -- gapless per run
  workflow_instance_id TEXT,
  history_seq          BIGINT,                  -- contiguous per instance
  replay_relevant      BOOLEAN NOT NULL DEFAULT false,
  parent_node_id       TEXT,
  node_type            TEXT NOT NULL,
  stage                TEXT,
  payload              JSONB,
  payload_ref          TEXT,
  trace_id             TEXT,
  span_id              TEXT,
  occurred_at          TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (tenant_id, id, occurred_at),

  CHECK (history_seq IS NULL OR replay_relevant),      -- [07 I2a]
  CHECK (graph_seq   IS NULL OR run_id IS NOT NULL)     -- [A5 §4.3]
) PARTITION BY RANGE (occurred_at);

-- Partition-key columns must appear in any unique index on a partitioned table
-- (Postgres enforces uniqueness per partition), so occurred_at is included.
-- Per [ADR-0041] this makes the index a within-partition backstop; global
-- uniqueness of (tenant_id, run_id, graph_seq) and
-- (tenant_id, workflow_instance_id, history_seq) is guaranteed by the
-- transactional allocator (runs.last_graph_seq / workflow_instances.last_history_seq,
-- see 0005) and verified by a cross-partition uniqueness property test.
CREATE UNIQUE INDEX egn_graph_seq_uq
  ON execution_graph_nodes (tenant_id, run_id, graph_seq, occurred_at)
  WHERE run_id IS NOT NULL AND graph_seq IS NOT NULL;
CREATE UNIQUE INDEX egn_history_seq_uq
  ON execution_graph_nodes (tenant_id, workflow_instance_id, history_seq, occurred_at)
  WHERE workflow_instance_id IS NOT NULL AND history_seq IS NOT NULL;
CREATE INDEX egn_run_type_idx ON execution_graph_nodes (tenant_id, run_id, node_type);
CREATE INDEX egn_parent_idx ON execution_graph_nodes (parent_node_id) WHERE parent_node_id IS NOT NULL;

ALTER TABLE execution_graph_nodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE execution_graph_nodes FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON execution_graph_nodes
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());

-- Append-only: INSERT + SELECT, deliberately no UPDATE/DELETE.
GRANT SELECT, INSERT ON execution_graph_nodes TO airuntime_app;

-- Monthly partitions. A partition manager creates future months; this migration
-- seeds a bounded window plus a DEFAULT catch-all so an insert never fails for a
-- missing partition (the catch-all is drained by the manager, not left to grow).
CREATE TABLE execution_graph_nodes_default
  PARTITION OF execution_graph_nodes DEFAULT;

DO $$
DECLARE
  m date := date '2026-01-01';
  hi date := date '2027-01-01';
  nm date;
BEGIN
  WHILE m < hi LOOP
    nm := (m + interval '1 month')::date;
    EXECUTE format(
      'CREATE TABLE %I PARTITION OF execution_graph_nodes FOR VALUES FROM (%L) TO (%L)',
      'execution_graph_nodes_' || to_char(m, 'YYYY_MM'), m, nm);
    m := nm;
  END LOOP;
END
$$;
