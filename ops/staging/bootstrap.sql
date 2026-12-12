-- One-time only on an empty, dedicated Relay database. Use its migration owner.
\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA relay_data;
REVOKE ALL ON SCHEMA relay_data FROM PUBLIC;
CREATE ROLE relay_api NOLOGIN;
CREATE ROLE relay_worker NOLOGIN;
CREATE ROLE relay_operator NOLOGIN;
CREATE ROLE relay_api_v1 LOGIN IN ROLE relay_api;
CREATE ROLE relay_worker_v1 LOGIN IN ROLE relay_worker;
CREATE ROLE relay_operator_v1 LOGIN IN ROLE relay_operator;
ALTER ROLE relay_api_v1 SET search_path = relay_data;
ALTER ROLE relay_worker_v1 SET search_path = relay_data;
ALTER ROLE relay_operator_v1 SET search_path = relay_data;
COMMIT;
