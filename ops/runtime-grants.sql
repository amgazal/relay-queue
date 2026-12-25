-- Apply as owner after migrations in a dedicated Relay database.
-- Provision fresh NOLOGIN groups relay_api and relay_worker separately.
\if :{?relay_schema}
\else
    \set relay_schema public
\endif
BEGIN;
GRANT USAGE ON SCHEMA :"relay_schema" TO relay_api, relay_worker;
GRANT SELECT ON :"relay_schema".schema_migrations TO relay_api, relay_worker;
GRANT SELECT ON :"relay_schema".applications, :"relay_schema".application_keys, :"relay_schema".job_attempts TO relay_api;
-- PostgreSQL requires UPDATE privilege on at least one column for FOR NO KEY UPDATE.
GRANT UPDATE (name) ON :"relay_schema".applications TO relay_api;
GRANT SELECT, INSERT, UPDATE ON :"relay_schema".schedules TO relay_api;
GRANT SELECT, INSERT ON :"relay_schema".jobs TO relay_api;
GRANT UPDATE (state, updated_at, original_max_attempts, max_attempts, available_at,
              schedule_id, occurrence_at) ON :"relay_schema".jobs TO relay_api;
GRANT SELECT ON :"relay_schema".jobs TO relay_worker;
GRANT UPDATE (state, attempt_count, lease_owner, lock_token, lease_expires_at,
              updated_at, available_at, completed_at) ON :"relay_schema".jobs TO relay_worker;
GRANT SELECT, INSERT, UPDATE ON :"relay_schema".job_attempts TO relay_worker;
GRANT SELECT, INSERT ON :"relay_schema".workflows, :"relay_schema".workflow_edges TO relay_api;
GRANT SELECT ON :"relay_schema".management_events, :"relay_schema".worker_instances TO relay_api;
GRANT SELECT(id,max_concurrent,max_priority,allowed_queues) ON :"relay_schema".applications TO relay_worker;
GRANT INSERT, SELECT, UPDATE(active,status,last_seen) ON :"relay_schema".worker_instances TO relay_worker;
-- Remote workers claim, renew and finish through the API, which also recovers their leases.
GRANT UPDATE (state, attempt_count, lease_owner, lock_token, lease_expires_at,
              updated_at, available_at, completed_at, result) ON :"relay_schema".jobs TO relay_api;
GRANT INSERT, UPDATE ON :"relay_schema".job_attempts TO relay_api;
COMMIT;
