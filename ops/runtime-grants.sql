-- Apply as owner after migrations in a dedicated Relay database.
-- Provision fresh NOLOGIN groups relay_api and relay_worker separately.
BEGIN;
GRANT USAGE ON SCHEMA public TO relay_api, relay_worker;
GRANT SELECT ON public.schema_migrations TO relay_api, relay_worker;
GRANT SELECT ON public.applications, public.application_keys, public.job_attempts TO relay_api;
-- PostgreSQL requires UPDATE privilege on at least one column for FOR NO KEY UPDATE.
GRANT UPDATE (name) ON public.applications TO relay_api;
GRANT SELECT, INSERT, UPDATE ON public.schedules TO relay_api;
GRANT SELECT, INSERT ON public.jobs TO relay_api;
GRANT UPDATE (state, updated_at, original_max_attempts, max_attempts, available_at,
              schedule_id, occurrence_at) ON public.jobs TO relay_api;
GRANT SELECT ON public.jobs TO relay_worker;
GRANT UPDATE (state, attempt_count, lease_owner, lock_token, lease_expires_at,
              updated_at, available_at, completed_at) ON public.jobs TO relay_worker;
GRANT SELECT, INSERT, UPDATE ON public.job_attempts TO relay_worker;
COMMIT;
