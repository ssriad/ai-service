-- 0003_outbox.sql
-- The transactional outbox ([ADR-0032]). An event row is written in the SAME
-- transaction as the state change that produced it, so fact and record commit
-- atomically. A relay drains published_at IS NULL rows to the bus at-least-once.
--
-- Tenant-scoped and RLS-protected like every tenant table. Append-mostly; the
-- only UPDATE is the relay stamping published_at.

CREATE TABLE outbox_events (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL,
    type         text NOT NULL,
    correlation  text NOT NULL,
    payload      bytea NOT NULL,
    occurred_at  timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

ALTER TABLE outbox_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE outbox_events FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON outbox_events
    USING (tenant_id = app_current_tenant())
    WITH CHECK (tenant_id = app_current_tenant());

GRANT SELECT, INSERT, UPDATE ON outbox_events TO airuntime_app;

-- The relay scans unpublished rows in occurred order.
CREATE INDEX outbox_unpublished_idx ON outbox_events (occurred_at)
    WHERE published_at IS NULL;
