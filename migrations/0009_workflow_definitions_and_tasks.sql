-- 0009_workflow_definitions_and_tasks.sql
-- Completes the Workflow Engine's persistence schema ([07], [A5 §4.5]) to
-- its full target shape. Migration 0005's own comment named this moment
-- explicitly: "These are the M1 SUBSET of the full runs / workflow_instances
-- tables... the remaining columns are added ADDITIVELY when the (deferred)
-- Workflow engine lands." This is that migration.
--
-- Additive, forward-only, matching every prior migration's discipline: new
-- tables (workflow_definitions, workflow_tasks) and new, NULLABLE columns on
-- the existing workflow_instances table — no column dropped, no existing
-- row rewritten, no existing INSERT statement broken.
--
-- ONE deliberate, documented deviation from [A5 §4.5]'s literal DDL:
-- workflow_instances.definition_id is NOT NULL in A5's text but is added
-- here WITHOUT that constraint. The only current writer
-- (internal/adapter/store/postgres/store.go's OpenInstance, from the M1
-- Execution Graph slice) creates an instance with no definition reference
-- at all — populating a real definition_id is EXECUTION-increment work
-- (selecting and pinning a workflow_definitions row), which does not exist
-- yet. Tightening this to NOT NULL is deferred to that increment, exactly
-- the same relaxation the M1 subset itself already made by omitting the
-- column entirely. A nullable FK is valid Postgres (NULL never has to
-- satisfy the constraint) and this is recorded here rather than silently
-- diverging from the appendix.

CREATE TABLE workflow_definitions (
  id             TEXT PRIMARY KEY,           -- wfd_<name>@<version> | wfd_gen_<sha256>
  tenant_id      TEXT NOT NULL,
  name           TEXT,
  version        INT,
  source         TEXT NOT NULL CHECK (source IN ('static','generated','hybrid')),
  content_hash   TEXT NOT NULL,
  graph          JSONB NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, name, version)
);
ALTER TABLE workflow_definitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_definitions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_definitions
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());
-- Definitions are immutable once created ([07 §3.15] "Running workflows
-- continue on the version they started with"): SELECT + INSERT only, no
-- UPDATE, no DELETE — the same append-only grant shape execution_graph_nodes
-- already uses (0004).
GRANT SELECT, INSERT ON workflow_definitions TO airuntime_app;

-- workflow_instances: complete the M1 subset (0005) to [A5 §4.5]'s full
-- shape. See this file's header for the definition_id NOT NULL deviation.
ALTER TABLE workflow_instances
  ADD COLUMN definition_id      TEXT REFERENCES workflow_definitions(id),
  ADD COLUMN definition_version INT,
  ADD COLUMN parent_instance_id TEXT,
  ADD COLUMN originating_run_id TEXT,
  ADD COLUMN continued_from_id  TEXT,
  ADD COLUMN snapshot           JSONB,
  ADD COLUMN snapshot_at_seq    BIGINT,
  ADD COLUMN deadline_at        TIMESTAMPTZ;

CREATE INDEX workflow_instances_active_idx ON workflow_instances (tenant_id, state)
  WHERE ended_at IS NULL;

CREATE TABLE workflow_tasks (
  id              TEXT PRIMARY KEY,
  tenant_id       TEXT NOT NULL,
  instance_id     TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
  node_id         TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN
                    ('ready','scheduled','running','completed','failed')),
  attempt         INT  NOT NULL DEFAULT 0,
  lease_owner     TEXT,
  lease_expires_at TIMESTAMPTZ,
  idempotency_key TEXT,
  visible_at      TIMESTAMPTZ NOT NULL DEFAULT now(),  -- timers [07 §3.12]
  UNIQUE (instance_id, node_id, attempt)
);
CREATE INDEX workflow_tasks_pickup_idx ON workflow_tasks (state, visible_at)
  WHERE state IN ('ready','scheduled');
CREATE INDEX workflow_tasks_lease_idx ON workflow_tasks (lease_expires_at)
  WHERE lease_owner IS NOT NULL;
ALTER TABLE workflow_tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_tasks FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_tasks
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());
-- Tasks are mutated in place as they move through the scheduling/leasing
-- state machine ([07 §3.9.1]) — unlike the append-only tables above, this
-- one needs UPDATE too. No DELETE: a retried node's new attempt is a NEW
-- row (attempt increments, [instance_id, node_id, attempt] stays unique),
-- so old attempt rows are never removed, only superseded — consistent
-- with "every transition is a history event."
GRANT SELECT, INSERT, UPDATE ON workflow_tasks TO airuntime_app;
