-- 0001_roles_and_rls_session.sql
-- Multi-tenancy foundation: the RLS session mechanism ([A5], [ADR-0000 P14]).
--
-- Two roles, deliberately separated ([A5 §RLS]):
--   * airuntime_migrate  — owns DDL, BYPASSRLS, used only by the migration
--                          runner. Never used to serve requests.
--   * airuntime_app      — the request-serving role. Subject to RLS with NO
--                          bypass, so a missing SET LOCAL fails closed (sees
--                          zero rows) rather than leaking across tenants.
--
-- The application binds the tenant per transaction with:
--     SET LOCAL app.tenant_id = '<tenant>';
-- RLS policies compare each row's tenant_id to current_setting('app.tenant_id').
-- SET LOCAL is transaction-scoped, so a connection returned to the pool carries
-- no residual tenant.
--
-- Forward-only, expand/contract ([A5 §migrations]). This file is idempotent
-- where role creation is concerned so a re-run on a fresh cluster is safe.

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'airuntime_app') THEN
        CREATE ROLE airuntime_app NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'airuntime_migrate') THEN
        CREATE ROLE airuntime_migrate NOLOGIN BYPASSRLS;
    END IF;
END
$$;

-- A helper the policies use so the intent reads clearly and a NULL/blank
-- setting can never match a real tenant. missing_ok = true so an unset GUC
-- yields '' (fail-closed) instead of raising.
CREATE OR REPLACE FUNCTION app_current_tenant() RETURNS text
    LANGUAGE sql STABLE
    AS $$ SELECT COALESCE(NULLIF(current_setting('app.tenant_id', true), ''), '\x00-no-tenant') $$;
