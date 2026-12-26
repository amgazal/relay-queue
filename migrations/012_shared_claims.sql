-- Claims in an application with no running limit no longer wait for each other.
-- They share the application row, so a policy change is still ordered against
-- them. A limit needs an exact count, so those claims keep the exclusive lock.
CREATE OR REPLACE FUNCTION guard_claim() RETURNS trigger LANGUAGE plpgsql VOLATILE SECURITY DEFINER AS $$
DECLARE policy applications%ROWTYPE;
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'Claims require READ COMMITTED';
    END IF;
    IF (SELECT max_concurrent FROM applications WHERE id=NEW.application_id) > 0 THEN
        SELECT * INTO STRICT policy FROM applications WHERE id=NEW.application_id FOR NO KEY UPDATE;
    ELSE
        SELECT * INTO STRICT policy FROM applications WHERE id=NEW.application_id FOR SHARE;
        -- A limit arrived while this claim waited. Upgrading the lock could
        -- deadlock, so leave the job for the next claim.
        IF policy.max_concurrent>0 THEN
            RETURN NULL;
        END IF;
    END IF;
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
-- Replacing a function drops its settings.
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.guard_claim() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
END $$;
REVOKE ALL ON FUNCTION guard_claim() FROM PUBLIC;
