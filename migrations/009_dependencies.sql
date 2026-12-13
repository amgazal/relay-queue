ALTER TABLE jobs
    ADD predecessor_id uuid REFERENCES jobs(id),
    ADD dependency_depth smallint NOT NULL DEFAULT 0 CHECK (dependency_depth BETWEEN 0 AND 64),
    ADD CHECK (predecessor_id IS NULL OR predecessor_id <> id),
    ADD CHECK ((predecessor_id IS NULL) = (dependency_depth = 0));

CREATE INDEX jobs_children ON jobs(application_id,predecessor_id,id)
    WHERE predecessor_id IS NOT NULL;

-- Only a previously visible row may be a parent. An immutable owner and
-- immutable parent make this local check sufficient even for multi-row inserts.
CREATE FUNCTION check_dependency() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE depth integer;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (OLD.id,OLD.application_id,OLD.predecessor_id,OLD.dependency_depth)
           IS DISTINCT FROM (NEW.id,NEW.application_id,NEW.predecessor_id,NEW.dependency_depth) THEN
            RAISE EXCEPTION 'immutable job identity or predecessor' USING ERRCODE='23514';
        END IF;
        RETURN NEW;
    END IF;
    SELECT dependency_depth INTO depth FROM jobs
        WHERE id=NEW.predecessor_id AND application_id=NEW.application_id;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'unknown predecessor' USING ERRCODE='RL404';
    END IF;
    IF depth>=64 THEN
        RAISE EXCEPTION 'dependency path too long' USING ERRCODE='RL064';
    END IF;
    NEW.dependency_depth := depth+1;
    RETURN NEW;
END $$;
CREATE TRIGGER dependency_insert BEFORE INSERT ON jobs FOR EACH ROW
 WHEN (NEW.predecessor_id IS NOT NULL) EXECUTE FUNCTION check_dependency();
CREATE TRIGGER dependency_immutable BEFORE UPDATE OF id,application_id,predecessor_id,dependency_depth
 ON jobs FOR EACH ROW EXECUTE FUNCTION check_dependency();

-- Backstop a stale worker or a direct attempted transition. Parent success
-- is absorbing, so observing it needs no exclusive lock on the parent.
CREATE FUNCTION check_release() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM jobs WHERE id=NEW.predecessor_id
       AND application_id=NEW.application_id AND state='succeeded') THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER dependency_release BEFORE UPDATE OF state ON jobs FOR EACH ROW
 WHEN (NEW.predecessor_id IS NOT NULL AND NEW.state='running' AND OLD.state='queued')
 EXECUTE FUNCTION check_release();

CREATE FUNCTION record_dependency() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    INSERT INTO management_events(application_id,actor,action,resource_id,resulting)
    VALUES(NEW.application_id,coalesce(nullif(current_setting('relay.actor',true),''),'db/'||session_user),
           'job.link',NEW.id,jsonb_build_object('predecessor_id',NEW.predecessor_id));
    RETURN NULL;
END $$;
CREATE TRIGGER dependency_audit AFTER INSERT ON jobs FOR EACH ROW
 WHEN (NEW.predecessor_id IS NOT NULL) EXECUTE FUNCTION record_dependency();
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.record_dependency() SET search_path=pg_catalog,%I,pg_temp',current_schema(),current_schema());
END $$;
REVOKE ALL ON FUNCTION check_dependency(),check_release(),record_dependency() FROM PUBLIC;
