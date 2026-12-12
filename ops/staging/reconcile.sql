-- Run from a private evidence directory containing the load generator's accepted.csv.
-- Pass -v run=UUID from the generator's stderr. Only the temporary table is written.
\set ON_ERROR_STOP on
BEGIN ISOLATION LEVEL REPEATABLE READ;
CREATE TEMP TABLE accepted(tenant text, key text UNIQUE, id uuid PRIMARY KEY, enqueue_ms numeric, retries int);
\copy accepted from 'accepted.csv' with (format csv, header true)
SELECT tenant,count(*) accepted, count(*) filter(where j.state='succeeded') completed,
    count(*) filter(where j.id is null) unaccounted,
    count(*) filter(where j.state='dead') dead,
    sum(retries) client_retries,
    percentile_cont(.99) within group (order by enqueue_ms) enqueue_ms_p99,
    percentile_cont(.99) within group (order by greatest(0,extract(epoch from a.started_at-j.created_at)-j.delay_seconds)*1000)
      filter(where a.started_at is not null) eligible_ms_p99,
    percentile_cont(.99) within group (order by extract(epoch from j.completed_at-j.created_at)*1000) end_to_end_ms_p99,
    count(j.completed_at)/nullif(extract(epoch from max(j.completed_at)-min(j.created_at)),0) completions_per_second
FROM accepted x LEFT JOIN relay_data.jobs j ON j.id=x.id AND j.idempotency_key=x.key
LEFT JOIN relay_data.job_attempts a ON j.id=a.job_id AND a.attempt_number=1
GROUP BY tenant ORDER BY tenant;
SELECT j.id,j.state FROM relay_data.jobs j
WHERE starts_with(j.idempotency_key,:'run'||'-')
  AND NOT EXISTS(SELECT FROM accepted x WHERE j.id=x.id AND j.idempotency_key=x.key);
ROLLBACK;
