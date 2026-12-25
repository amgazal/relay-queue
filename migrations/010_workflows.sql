-- A workflow is one atomic submission of up to 100 jobs and their prerequisites.
CREATE TABLE workflows (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id uuid NOT NULL REFERENCES applications,
    name text NOT NULL CHECK (name <> '' AND length(name) <= 128),
    idempotency_key text CHECK (idempotency_key <> ''),
    request_digest bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (application_id, idempotency_key)
);
CREATE INDEX workflows_recent ON workflows(application_id, created_at DESC, id DESC);

-- unmet counts prerequisites that have not succeeded. A claim reads this one
-- column instead of probing every parent.
ALTER TABLE jobs
    ADD workflow_id uuid REFERENCES workflows,
    ADD workflow_key text,
    ADD released_at timestamptz,
    ADD unmet smallint NOT NULL DEFAULT 0 CHECK (unmet >= 0),
    ADD CHECK ((workflow_id IS NULL) = (workflow_key IS NULL)),
    ADD CHECK (workflow_id IS NOT NULL OR unmet = 0),
    ADD CHECK (workflow_id IS NULL OR predecessor_id IS NULL);
CREATE UNIQUE INDEX jobs_workflow ON jobs(workflow_id, workflow_key) WHERE workflow_id IS NOT NULL;

CREATE TABLE workflow_edges (
    parent_id uuid NOT NULL REFERENCES jobs,
    child_id uuid NOT NULL REFERENCES jobs,
    PRIMARY KEY (parent_id, child_id),
    CHECK (parent_id <> child_id)
);
CREATE INDEX workflow_edges_child ON workflow_edges(child_id);

-- Wake idle workers after commit. Delivery is a hint: polling still finds
-- work if a listener is disconnected. Notifying commits are serialized across the
-- database, so stay silent when the route already has ready work: whoever claims
-- that work wakes the next slot.
CREATE FUNCTION wake_submitted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('relay_ready', queue_name) FROM
      (SELECT DISTINCT queue_name FROM added
        WHERE state='queued' AND unmet=0 AND available_at<=clock_timestamp()) ready
      WHERE NOT EXISTS (SELECT FROM jobs j WHERE j.queue_name=ready.queue_name AND j.state='queued'
        AND j.unmet=0 AND j.predecessor_id IS NULL AND j.available_at<=clock_timestamp()
        AND NOT EXISTS (SELECT FROM added a WHERE a.id=j.id));
    RETURN NULL;
END $$;
CREATE TRIGGER jobs_wake_insert AFTER INSERT ON jobs
 REFERENCING NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION wake_submitted();

-- Success is absorbing, so each parent releases its children exactly once.
-- Children are locked in id order: parents finishing together cannot deadlock.
CREATE FUNCTION release_children() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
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
          (SELECT DISTINCT queue_name FROM jobs WHERE application_id=NEW.application_id
             AND predecessor_id=NEW.id AND state='queued') waiting;
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER jobs_release AFTER UPDATE OF state ON jobs FOR EACH ROW
 WHEN (NEW.state='succeeded' AND OLD.state<>'succeeded') EXECUTE FUNCTION release_children();

CREATE FUNCTION wake_retried() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('relay_ready', NEW.queue_name);
    RETURN NULL;
END $$;
CREATE TRIGGER jobs_wake_retry AFTER UPDATE OF state ON jobs FOR EACH ROW
 WHEN (OLD.state='dead' AND NEW.state='queued') EXECUTE FUNCTION wake_retried();

-- Backstop for a worker built before this migration. It cannot start held work.
CREATE FUNCTION refuse_held() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RETURN NULL;
END $$;
CREATE TRIGGER workflow_hold BEFORE UPDATE OF state ON jobs FOR EACH ROW
 WHEN (NEW.unmet>0 AND NEW.state='running' AND OLD.state='queued') EXECUTE FUNCTION refuse_held();

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.release_children() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
END $$;
REVOKE ALL ON FUNCTION wake_submitted(),release_children(),wake_retried(),refuse_held() FROM PUBLIC;
