-- Read-only inventory. No job has automatic deletion eligibility under the current contract.
begin read only;
select state, count(*) as retained, count(idempotency_key) as keyed, 0 as eligible_for_cleanup
from jobs group by state order by state;
select id,application_id,state,created_at from jobs
where idempotency_key is not null order by created_at,id limit 100;
rollback;
