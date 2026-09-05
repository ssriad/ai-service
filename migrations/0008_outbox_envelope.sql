-- 0008_outbox_envelope.sql
-- Completes outbox_events to the full event envelope ([17 §3.4], [17 I4]:
-- "Every event MUST carry the full envelope"). Additive, forward-only:
-- new nullable/defaulted columns, no data rewritten, no column dropped.
--
-- occurred_at's DEFAULT now() is removed: the envelope's occurred_at is the
-- FACT's time, asserted by the producer via execctx.Clock(), never the
-- outbox-insert time ([17 §3.4] "occurred_at is when the fact happened, not
-- when it was published"). Existing rows keep whatever value they already
-- have; the column stays NOT NULL because every caller now supplies it.

ALTER TABLE outbox_events
    ALTER COLUMN occurred_at DROP DEFAULT,
    ADD COLUMN schema_version int NOT NULL DEFAULT 1,
    ADD COLUMN run_id         text,
    ADD COLUMN causation_id   text,
    ADD COLUMN producer       text NOT NULL DEFAULT '',
    ADD COLUMN trace_context  text,
    ADD COLUMN graph_node_id  text;

-- schema_version's DEFAULT 1 and producer's DEFAULT '' backfill existing
-- rows harmlessly (schema_version 1 is the only version that has ever been
-- published; an empty producer on a pre-envelope row is honest about what
-- that row actually carried) and are then no longer needed for new
-- inserts — every caller supplies both explicitly.
ALTER TABLE outbox_events
    ALTER COLUMN schema_version DROP DEFAULT,
    ALTER COLUMN producer DROP DEFAULT;
