-- A handler may keep a small result with its job. It is written once, in the
-- same statement as the success, and never appears for an unfinished job.
ALTER TABLE jobs ADD result jsonb
    CHECK (result IS NULL OR (state = 'succeeded' AND octet_length(result::text) <= 65536));
