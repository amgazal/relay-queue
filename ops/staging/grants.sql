-- Reapply after each migration. Keep this schema out of all Data API exposure.
\set ON_ERROR_STOP on
BEGIN;
REVOKE ALL ON ALL TABLES IN SCHEMA relay_data FROM PUBLIC;
DO $$
DECLARE consumer text;
BEGIN
  FOREACH consumer IN ARRAY ARRAY['anon','authenticated','service_role'] LOOP
    IF EXISTS (SELECT FROM pg_roles WHERE rolname=consumer) THEN
      EXECUTE format('REVOKE ALL ON SCHEMA relay_data FROM %I',consumer);
      EXECUTE format('REVOKE ALL ON ALL TABLES IN SCHEMA relay_data FROM %I',consumer);
    END IF;
  END LOOP;
END $$;
GRANT USAGE ON SCHEMA relay_data TO relay_operator;
GRANT SELECT(id,status,max_priority,max_concurrent,allowed_queues,submissions_per_minute), INSERT(name), UPDATE(status,max_priority,max_concurrent,allowed_queues,submissions_per_minute) ON relay_data.applications TO relay_operator;
GRANT SELECT(id,revoked_at), INSERT(application_id,digest), UPDATE(revoked_at)
  ON relay_data.application_keys TO relay_operator;
COMMIT;
\set relay_schema relay_data
\ir ../runtime-grants.sql
