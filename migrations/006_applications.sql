CREATE TABLE applications (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL CHECK (btrim(name) <> '' AND octet_length(name)<=128),
    submissions_per_minute integer NOT NULL DEFAULT 1200 CHECK(submissions_per_minute >= 0),
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled')),
    created_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO applications(id,name,submissions_per_minute) VALUES ('00000000-0000-0000-0000-000000000000','Legacy',0);
CREATE TABLE application_keys (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id uuid NOT NULL REFERENCES applications(id),
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest)=32),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);
ALTER TABLE schedules ADD application_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000' REFERENCES applications,
    ADD queue_name text NOT NULL DEFAULT 'default' CHECK(queue_name ~ '^[a-z][a-z0-9_-]{0,62}$'),
    ADD UNIQUE(application_id,id);
ALTER TABLE jobs ADD application_id uuid NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000' REFERENCES applications,
    ADD queue_name text NOT NULL DEFAULT 'default' CHECK(queue_name ~ '^[a-z][a-z0-9_-]{0,62}$'),
    ADD FOREIGN KEY(application_id,schedule_id) REFERENCES schedules(application_id,id),
    DROP CONSTRAINT jobs_idempotency_key_key, ADD UNIQUE(application_id,idempotency_key);
CREATE INDEX jobs_application_page ON jobs(application_id,created_at DESC,id DESC);
CREATE INDEX schedules_application_page ON schedules(application_id,created_at DESC,id DESC);
CREATE INDEX jobs_queue_ready ON jobs(queue_name,priority DESC,available_at,id) WHERE state='queued';
