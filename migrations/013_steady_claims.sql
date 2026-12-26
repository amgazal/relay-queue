-- Finishing a job looks for jobs waiting on it. PostgreSQL's statistics are
-- often taken while the queue is empty, and it then expects queued jobs to be
-- rare. When a backlog arrived it read every queued job to find these. Looking
-- up the children first, and their state second, always uses jobs_children.
CREATE OR REPLACE FUNCTION release_children() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE route text;
BEGIN
    IF NEW.workflow_id IS NOT NULL THEN
        PERFORM 1 FROM jobs WHERE id IN (SELECT child_id FROM workflow_edges WHERE parent_id=NEW.id)
          ORDER BY id FOR NO KEY UPDATE;
        FOR route IN
          WITH released AS (
            UPDATE jobs SET unmet=unmet-1, released_at=CASE WHEN unmet=1 THEN clock_timestamp() END WHERE id IN (SELECT child_id FROM workflow_edges WHERE parent_id=NEW.id)
            RETURNING queue_name, unmet, state
          ) SELECT DISTINCT queue_name FROM released WHERE unmet=0 AND state='queued'
        LOOP
            PERFORM pg_notify('relay_ready', route);
        END LOOP;
    ELSE
        PERFORM pg_notify('relay_ready', queue_name) FROM
          (SELECT DISTINCT queue_name FROM
            (SELECT queue_name, state FROM jobs WHERE application_id=NEW.application_id
               AND predecessor_id=NEW.id OFFSET 0) children
           WHERE state='queued') waiting;
    END IF;
    RETURN NULL;
END $$;
-- Replacing a function drops its settings.
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.release_children() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
END $$;
REVOKE ALL ON FUNCTION release_children() FROM PUBLIC;
