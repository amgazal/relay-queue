ALTER TABLE applications
    ADD max_concurrent integer NOT NULL DEFAULT 0 CHECK (max_concurrent >= 0),
    ADD max_priority integer NOT NULL DEFAULT 1000 CHECK (max_priority BETWEEN 0 AND 1000),
    ADD allowed_queues text[] NOT NULL DEFAULT '{}' CHECK (cardinality(allowed_queues)<=64 AND array_position(allowed_queues,NULL) IS NULL);

CREATE INDEX jobs_active_by_app ON jobs(application_id,state,queue_name) WHERE state IN ('queued','running');
CREATE INDEX jobs_state_counts ON jobs(application_id,state);
CREATE INDEX jobs_completion_window ON jobs(application_id,completed_at) WHERE completed_at IS NOT NULL;
CREATE INDEX attempts_window ON job_attempts(started_at);

-- The candidate scan is only a hint. Serialize even against an operator
-- switching from unlimited. A separate VOLATILE query AFTER locking sees
-- prior commits and earlier rows of this same batch at READ COMMITTED.
CREATE FUNCTION guard_claim() RETURNS trigger LANGUAGE plpgsql VOLATILE SECURITY DEFINER AS $$
DECLARE policy applications%ROWTYPE;
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'Claims require READ COMMITTED';
    END IF;
    SELECT * INTO STRICT policy FROM applications WHERE id=NEW.application_id FOR NO KEY UPDATE;
    IF NEW.priority > policy.max_priority OR
       (cardinality(policy.allowed_queues)>0 AND NOT NEW.queue_name=ANY(policy.allowed_queues)) THEN
        RETURN NULL;
    END IF;
    IF policy.max_concurrent>0 THEN
        IF (SELECT count(*) FROM jobs WHERE application_id=NEW.application_id AND state='running') >= policy.max_concurrent THEN
            RETURN NULL;
        END IF;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER claim_policy BEFORE UPDATE OF state ON jobs FOR EACH ROW
 WHEN (OLD.state='queued' AND NEW.state='running') EXECUTE FUNCTION guard_claim();

CREATE TABLE worker_instances (
    instance text PRIMARY KEY,
    worker text NOT NULL,
    version text NOT NULL,
    capacity integer NOT NULL CHECK(capacity>0),
    active integer NOT NULL CHECK(active BETWEEN 0 AND capacity),
    status text NOT NULL CHECK(status IN ('reporting','draining','stopped')),
    last_seen timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE management_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    application_id uuid NOT NULL REFERENCES applications,
    actor text NOT NULL,
    action text NOT NULL,
    resource_id uuid NOT NULL,
    previous jsonb,
    resulting jsonb NOT NULL,
    outcome text NOT NULL DEFAULT 'success'
);
CREATE INDEX management_by_app ON management_events(application_id,id DESC);
CREATE INDEX management_by_resource ON management_events(application_id,resource_id,id DESC);

-- Project only explicit fields. Never serialize a job, schedule or key row.
CREATE FUNCTION record_management() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
DECLARE
    owner_id uuid;
    who text := 'db/' || session_user;
    operation text;
    prior jsonb;
    result jsonb;
BEGIN
    IF TG_TABLE_NAME='applications' THEN
        owner_id := NEW.id;
        operation := 'application.policy';
        prior := jsonb_build_object('status',OLD.status,'budget',OLD.submissions_per_minute,
          'concurrency',OLD.max_concurrent,'priority',OLD.max_priority,'queues',OLD.allowed_queues);
        result := jsonb_build_object('status',NEW.status,'budget',NEW.submissions_per_minute,
          'concurrency',NEW.max_concurrent,'priority',NEW.max_priority,'queues',NEW.allowed_queues);
    ELSE
        owner_id := NEW.application_id;
        IF TG_TABLE_NAME='application_keys' THEN
            operation := CASE WHEN TG_OP='INSERT' THEN 'credential.issue' ELSE 'credential.revoke' END;
            IF TG_OP='UPDATE' THEN prior := jsonb_build_object('revoked',OLD.revoked_at IS NOT NULL); END IF;
            result := jsonb_build_object('revoked',NEW.revoked_at IS NOT NULL);
        ELSE
            who := coalesce(nullif(current_setting('relay.actor',true),''),who);
            IF TG_TABLE_NAME='jobs' THEN
                operation := CASE WHEN NEW.state='cancelled' THEN 'job.cancel' ELSE 'job.retry' END;
                prior := jsonb_build_object('state',OLD.state,'max_attempts',OLD.max_attempts);
                result := jsonb_build_object('state',NEW.state,'max_attempts',NEW.max_attempts);
            ELSE
                operation := CASE WHEN TG_OP='INSERT' THEN 'schedule.create'
                  WHEN NEW.enabled=OLD.enabled THEN 'schedule.edit'
                  WHEN NEW.enabled THEN 'schedule.resume' ELSE 'schedule.pause' END;
                IF TG_OP='UPDATE' THEN prior := jsonb_build_object('enabled',OLD.enabled,'cron',OLD.cron); END IF;
                result := jsonb_build_object('enabled',NEW.enabled,'cron',NEW.cron);
            END IF;
        END IF;
    END IF;
    IF prior IS DISTINCT FROM result THEN
        INSERT INTO management_events(application_id,actor,action,resource_id,previous,resulting)
        VALUES(owner_id,who,operation,NEW.id,prior,result);
    END IF;
    RETURN NULL;
END $$;
CREATE TRIGGER audit_policy AFTER UPDATE ON applications FOR EACH ROW EXECUTE FUNCTION record_management();
CREATE TRIGGER audit_credentials AFTER INSERT OR UPDATE OF revoked_at ON application_keys FOR EACH ROW EXECUTE FUNCTION record_management();
CREATE TRIGGER audit_schedule AFTER INSERT OR UPDATE OF enabled,cron ON schedules FOR EACH ROW EXECUTE FUNCTION record_management();
CREATE TRIGGER audit_job AFTER UPDATE OF state ON jobs FOR EACH ROW
 WHEN ((OLD.state='queued' AND NEW.state='cancelled') OR (OLD.state='dead' AND NEW.state='queued'))
 EXECUTE FUNCTION record_management();

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.guard_claim() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
    EXECUTE format('ALTER FUNCTION %I.record_management() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
END $$;
REVOKE ALL ON FUNCTION guard_claim(), record_management() FROM PUBLIC;
