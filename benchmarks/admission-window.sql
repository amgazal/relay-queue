-- Run only on disposable benchmark data. All rows and statistics roll back.
begin;
insert into applications(name) values ('retained-history-profile') returning id as owner \gset
insert into jobs(application_id,kind,payload,state,created_at,completed_at)
select :'owner','demo.noop','{}','succeeded', now()-interval '2 days',now()-interval '2 days'
from generate_series(1,100000);
insert into jobs(application_id,kind,payload)
select :'owner','demo.noop','{}' from generate_series(1,100);
analyze jobs;
explain(analyze,buffers) select count(*) from jobs where application_id=:'owner'
  and created_at>=clock_timestamp()-interval '1 minute';
explain(analyze,buffers) select count(*) from jobs where application_id=:'owner'
  and created_at>=statement_timestamp()-interval '1 minute';
rollback;
