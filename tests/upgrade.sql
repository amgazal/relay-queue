-- Run using psql -f tests/upgrade.sql in a disposable test database.
\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA relay_upgrade_test;
SET LOCAL search_path = relay_upgrade_test;
\ir ../migrations/001_jobs.sql
\ir ../migrations/002_queue.sql
\ir ../migrations/003_api.sql
\ir ../migrations/004_schedules.sql
\ir ../migrations/005_demo_events.sql
INSERT INTO schedules(name,cron,kind,payload,next_run)
VALUES('prior','0 0 * * *','demo.noop','{}',now()+interval '1 day');
INSERT INTO jobs(kind,payload,idempotency_key,available_at,schedule_id,occurrence_at)
SELECT kind,payload,'prior',next_run,id,next_run FROM schedules;
CREATE TEMP TABLE prior AS SELECT to_jsonb(j) AS snapshot FROM jobs j;
CREATE TEMP TABLE prior_schedule AS SELECT to_jsonb(s) AS snapshot FROM schedules s;
\ir ../migrations/006_applications.sql
DO $$
BEGIN
    IF (SELECT count(*) FROM jobs)<>1 OR (SELECT count(*) FROM schedules)<>1 OR
       NOT EXISTS(SELECT FROM jobs j, prior WHERE to_jsonb(j)-'application_id'-'queue_name'=snapshot
           AND queue_name='default' AND application_id='00000000-0000-0000-0000-000000000000') OR
       NOT EXISTS(SELECT FROM schedules s, prior_schedule WHERE to_jsonb(s)-'application_id'-'queue_name'=snapshot
           AND queue_name='default' AND application_id='00000000-0000-0000-0000-000000000000')
    THEN RAISE EXCEPTION 'migration changed legacy data'; END IF;
END $$;
\ir ../migrations/007_retry_policy.sql
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM jobs WHERE retry_initial_seconds=1 AND retry_max_seconds=300)
 THEN RAISE EXCEPTION 'missing retry defaults'; END IF;
END $$;
\ir ../migrations/008_operations.sql
DO $$
BEGIN
 IF EXISTS (SELECT FROM management_events) OR EXISTS (SELECT FROM applications WHERE max_concurrent<>0 OR max_priority<>1000 OR cardinality(allowed_queues)>0)
 THEN RAISE EXCEPTION 'unexpected policy or retroactive event'; END IF;
END $$;
\ir ../migrations/009_dependencies.sql
DO $$
BEGIN
 IF EXISTS (SELECT FROM jobs WHERE predecessor_id IS NOT NULL OR dependency_depth<>0)
 THEN RAISE EXCEPTION 'unexpected dependency'; END IF;
END $$;
\ir ../migrations/010_workflows.sql
DO $$
BEGIN
 IF EXISTS (SELECT FROM jobs WHERE workflow_id IS NOT NULL OR unmet<>0) OR EXISTS (SELECT FROM workflows)
 THEN RAISE EXCEPTION 'unexpected workflow'; END IF;
END $$;
\ir ../migrations/011_remote_workers.sql
DO $$
BEGIN
 IF EXISTS (SELECT FROM jobs WHERE result IS NOT NULL)
 THEN RAISE EXCEPTION 'unexpected result'; END IF;
 BEGIN
  UPDATE jobs SET result='1' WHERE state<>'succeeded';
  RAISE EXCEPTION 'an unfinished job accepted a result';
 EXCEPTION WHEN check_violation THEN NULL;
 END;
END $$;
\ir ../migrations/012_shared_claims.sql
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_proc WHERE proname='guard_claim' AND prosecdef AND proconfig IS NOT NULL)
 THEN RAISE EXCEPTION 'guard_claim lost its settings'; END IF;
END $$;
ROLLBACK;
