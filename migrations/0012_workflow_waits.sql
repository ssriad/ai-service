-- 0012_workflow_waits.sql
-- Suspension ([07 §3.12]): the durable record of what a Waiting node is
-- actually waiting for. "Waiting is free: an instance holds no worker, no
-- connection, and no memory while suspended — only a row and a timer" —
-- this table IS that row. Node lifecycle state itself is still derived
-- purely from execution_graph_nodes history ([07 I3]); this table is NOT
-- an alternate source of truth for state, only the DETAIL a resumer needs
-- (which correlation key to match, which approval binding governs, which
-- instant a timer fires at) that the history's WorkflowNodePayload
-- (NodeID, ToState only) deliberately does not carry.
--
-- One row per (instance_id, node_id): a node enters Waiting at most once
-- per attempt (workflow nodes are not retried the way capability nodes
-- are — a resumed wait either resolves or the node fails; it does not
-- re-wait under the same row). resolved_at NULL means still pending;
-- filled in (regardless of outcome) means claimed, so a duplicate
-- resume attempt (e.g. two events matching the same correlation key)
-- is rejected rather than double-processed.

CREATE TABLE workflow_waits (
  instance_id   TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
  node_id       TEXT NOT NULL,
  tenant_id     TEXT NOT NULL,
  kind          TEXT NOT NULL CHECK (kind IN ('timer', 'wait_event', 'wait_approval')),
  -- correlation_key is populated for kind='wait_event' only ([07 §3.12]
  -- "Correlation key registered; matched events resume the instance",
  -- [07 I13] "Correlation keys MUST be tenant-scoped" — enforced here by
  -- the UNIQUE constraint below including tenant_id, not just the key).
  correlation_key TEXT,
  -- detail carries kind-specific data this table's own columns don't
  -- generalize across all three kinds: timer's fire-at instant is instead
  -- its own indexed column below (fire_at) since the relay-cycle poll
  -- needs to range-scan it efficiently; wait_approval's full
  -- approval.Request (JSON-encoded, mirroring workflow_definitions.graph's
  -- own "decode through the validating constructor" discipline) lives
  -- here since nothing else needs to index into it.
  detail        JSONB,
  fire_at       TIMESTAMPTZ,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  resolved_at   TIMESTAMPTZ,
  PRIMARY KEY (instance_id, node_id)
);

-- Tenant-scoped correlation key lookup ([07 §3.12], [07 I13]) — a
-- wait_event resume looks up "is any instance in THIS tenant waiting on
-- this key," never across tenants.
CREATE UNIQUE INDEX workflow_waits_correlation_idx ON workflow_waits (tenant_id, correlation_key)
  WHERE kind = 'wait_event' AND resolved_at IS NULL;

-- Timer poll: "which unresolved timers have already fired" — a simple
-- range scan, matching workflow_tasks_pickup_idx's own partial-index shape.
CREATE INDEX workflow_waits_fire_at_idx ON workflow_waits (fire_at)
  WHERE kind = 'timer' AND resolved_at IS NULL;

ALTER TABLE workflow_waits ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_waits FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_waits
  USING (tenant_id = app_current_tenant())
  WITH CHECK (tenant_id = app_current_tenant());
-- The app registers and resolves waits; no DELETE — a resolved wait stays
-- as part of the durable record (an operator/auditor can see what an
-- instance waited for and how it resolved), matching
-- execution_graph_nodes' own append-only-forever discipline even though
-- this table technically allows UPDATE (resolved_at) rather than being
-- purely append-only itself.
GRANT SELECT, INSERT, UPDATE ON workflow_waits TO airuntime_app;

-- The timer poller ([07 §3.12]) is cross-tenant infrastructure exactly
-- like the outbox relay ([ADR-0032]) and the workflow task dispatcher
-- (migration 0011's own reasoning) — it must find EVERY tenant's fired
-- timers on one poll cycle, not one tenant at a time, so it runs as
-- airuntime_relay (BYPASSRLS) rather than iterating per-tenant
-- app.tenant_id binds.
GRANT SELECT ON workflow_waits TO airuntime_relay;
GRANT UPDATE (resolved_at) ON workflow_waits TO airuntime_relay;
