-- 0006_outbox_relay_role.sql
-- The Outbox Relay ([ADR-0032]) drains outbox_events across ALL tenants and
-- publishes to the bus. It is infrastructure, not a tenant-scoped use case, so
-- it runs as a dedicated role that reads every tenant's unpublished rows.
--
-- airuntime_relay has BYPASSRLS — the ONE cross-tenant reader in the system —
-- and is granted SELECT + UPDATE(published_at) only. It cannot INSERT or DELETE
-- outbox rows, and cannot touch any other tenant table, so its blast radius is
-- exactly "mark platform events as published".

DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'airuntime_relay') THEN
    CREATE ROLE airuntime_relay NOLOGIN BYPASSRLS;
  END IF;
END
$$;

GRANT SELECT (id, tenant_id, type, correlation, payload, occurred_at, published_at)
  ON outbox_events TO airuntime_relay;
GRANT UPDATE (published_at) ON outbox_events TO airuntime_relay;
