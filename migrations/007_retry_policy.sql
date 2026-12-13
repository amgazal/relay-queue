ALTER TABLE jobs
    ADD COLUMN retry_initial_seconds integer NOT NULL DEFAULT 1,
    ADD COLUMN retry_max_seconds integer NOT NULL DEFAULT 300,
    ADD CHECK (retry_initial_seconds BETWEEN 1 AND retry_max_seconds AND retry_max_seconds <= 3600);
