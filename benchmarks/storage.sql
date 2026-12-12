-- Disposable local PostgreSQL only. Include indexes, avoid the live queue.
\set ON_ERROR_STOP on
begin;
create temporary table sample_job (like public.jobs including all);
create temporary table sample_attempt (like public.job_attempts including all);
create temporary table sample_schedule (like public.schedules including all);
create temporary table growth (scenario text, jobs_bytes bigint, attempts_bytes bigint);
do $$
declare
  scenario text;
  prior_jobs bigint;
  prior_attempts bigint;
  budget int;
begin
  foreach scenario in array array['unkeyed','keyed','dead','scheduled'] loop
    prior_jobs := pg_total_relation_size('sample_job');
    prior_attempts := pg_total_relation_size('sample_attempt');
    budget := case when scenario='dead' then 5 else 1 end;
    with batch as (
      insert into sample_job(kind,payload,state,attempt_count,idempotency_key,completed_at,
                             schedule_id,occurrence_at)
      select 'webhook.deliver',jsonb_build_object('destination','events','event_type','created.v1',
             'event_id',gen_random_uuid(),'data',jsonb_build_object('id',gen_random_uuid())),
             case when scenario='dead' then 'dead' else 'succeeded' end,budget,
             case when scenario in ('keyed','dead') then gen_random_uuid()::text end,
             case when scenario<>'dead' then now() end,
             case when scenario='scheduled' then '10000000-0000-0000-0000-000000000001'::uuid end,
             case when scenario='scheduled' then now()-i*interval '1 minute' end
        from generate_series(1,10000) i returning id
    )
    insert into sample_attempt(job_id,attempt_number,worker_id,lock_token,finished_at,outcome,error_message)
    select id,a,'sample-worker',gen_random_uuid(),now(),
           case when scenario='dead' then 'failed' else 'succeeded' end,
           case when scenario='dead' then 'webhook HTTP 503' end
    from batch cross join generate_series(1,budget) a;
    insert into growth values(scenario, pg_total_relation_size('sample_job')-prior_jobs,
                              pg_total_relation_size('sample_attempt')-prior_attempts);
  end loop;
end $$;
select *, (jobs_bytes+attempts_bytes)/10000.0 as bytes_per_submission from growth;
insert into sample_schedule(name,cron,kind,payload,next_run)
select 'fixture','* * * * *','demo.noop','{}',now() from generate_series(1,10000);
select pg_total_relation_size('sample_schedule') as bytes_for_10000_definitions;
rollback;
