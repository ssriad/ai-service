-- 0002_conversation.sql
-- The Conversation aggregate table with tenant isolation enforced by RLS.
--
-- FORCE ROW LEVEL SECURITY so even the table owner is subject to policy — the
-- app role must never see across tenants regardless of ownership ([A5 §RLS]).
-- No cross-aggregate foreign keys ([A5 §aggregates]).

CREATE TABLE conversations (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL,
    subject     text NOT NULL,
    state       text NOT NULL,
    turn_count  integer NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversations FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON conversations
    USING (tenant_id = app_current_tenant())
    WITH CHECK (tenant_id = app_current_tenant());

GRANT SELECT, INSERT, UPDATE ON conversations TO airuntime_app;

CREATE INDEX conversations_tenant_idx ON conversations (tenant_id);
