-- 0011_workflow_tasks_relay_grant.sql
-- Fixes a gap in migration 0009: WorkflowTaskReader
-- (internal/adapter/store/postgres/workflow_task_reader.go) is documented,
-- and built, as a BYPASSRLS, cross-tenant reader on the airuntime_relay
-- role — "the SAME relay-role access pattern RelayReader/WorkflowTaskReader
-- themselves use" — mirroring migration 0006's own grant of outbox_events to
-- airuntime_relay for the identical reason ([ADR-0032]'s Outbox Relay). But
-- 0009 never granted airuntime_relay any privilege on workflow_tasks, so
-- the role that table-level BYPASSRLS reasoning depends on could not
-- actually SELECT or UPDATE the table it exists to drain — a real, live
-- gap, not merely a hypothetical one (caught running WorkflowTaskReader
-- against a real airuntime_relay-role connection).
--
-- Additive, forward-only: only a GRANT, no DDL on the table itself.

GRANT SELECT ON workflow_tasks TO airuntime_relay;
-- MarkPublished ([07 §3.4.1] "Ready -> Scheduled: task enqueued") only
-- ever moves the state column — the same narrowed UPDATE shape 0006
-- already applied to outbox_events.published_at, for the same reason: the
-- relay role should not be able to touch anything else in the row.
GRANT UPDATE (state) ON workflow_tasks TO airuntime_relay;
