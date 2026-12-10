"""Compare two database-authenticated tenants alone and on the same four workers."""
import argparse
import concurrent.futures
import copy
import json
from pathlib import Path
import urllib.error
import urllib.request

from run import Lab, command, percentile


def tenant(lab, name, budget):
    client = copy.copy(lab)
    admin = ["exec", "-T", "api", "/relay-admin"]
    owner = lab.dc(*admin, "create", name)
    key = lab.dc(*admin, "issue", owner).split()[1]
    client.env = dict(lab.env, RELAY_API_KEY=key)
    lab.sql(f"update applications set submissions_per_minute={budget} where id='{owner}'")
    return client


def measure(client, prefix, count):
    rows = client.load(prefix, count, "demo.noop")
    admitted = [r for r in rows if r[1] == 201]
    span = (max(r[4] for r in rows)-min(r[4]-r[3] for r in rows))/1000
    predicate = f"starts_with(idempotency_key,'{prefix}-')"
    client.wait(lambda: int(client.sql(f"select count(*) from jobs where {predicate} and state='succeeded'")) == count)
    times = json.loads(client.sql(f"""
      select json_build_object('waiting_ms',percentile_cont(array[0.5,0.95,0.99]) within group
        (order by extract(epoch from a.started_at-j.created_at)*1000),
        'e2e_ms',percentile_cont(array[0.5,0.95,0.99]) within group
        (order by extract(epoch from j.completed_at-j.created_at)*1000),
        'completions_per_second',count(*)/extract(epoch from max(j.completed_at)-min(j.created_at)))
      from jobs j join job_attempts a on j.id=a.job_id and a.attempt_number=1 where {predicate}
    """))
    return dict(prefix=prefix, accepted=count, admissions_per_second=round(count/span,2),
                enqueue_ms=[percentile([r[3] for r in admitted],p) for p in (.5,.95,.99)], **times)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    lab = Lab()
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=4")
        lab.base = "http://"+lab.dc("port","api","8080")
        clients = [tenant(lab, name, 10000) for name in ("A","B")]
        report = {"jobs_per_burst":1000,"budget_per_app_per_minute":10000,"workers":4,"slots_per_worker":4}
        for i,c in enumerate(clients):
            measure(c,f"warm{i}",50)
        report["alone"]=[measure(c,f"solo{i}",1000) for i,c in enumerate(clients)]
        with concurrent.futures.ThreadPoolExecutor(2) as pool:
            futures=[pool.submit(measure,c,f"mixed{i}",1000) for i,c in enumerate(clients)]
            report["resource_sample"]=command(["docker","stats","--no-stream","--format",
                "{{.Name}} {{.CPUPerc}} {{.MemUsage}}",*lab.dc("ps","-q","api","db","worker").splitlines()])
            report["shared"]=[f.result() for f in futures]
        low=tenant(lab,"quota-probe",1)
        low.api("demo.noop","probe-1")
        try:
            low.api("demo.noop","probe-2")
            raise AssertionError("second request exceeded budget")
        except urllib.error.HTTPError as err:
            assert err.code==429
            report["second_request_with_budget_one"]=err.code
        report["claim_plan"]=lab.sql("""begin;
          insert into jobs(kind,payload) select 'demo.noop','{}' from generate_series(1,500);
          analyze jobs;
          explain(analyze,buffers) select id from jobs where queue_name=any(array['default']) and state='queued'
          and available_at<=statement_timestamp() and attempt_count<max_attempts order by priority desc,available_at,id
          limit 1 for update skip locked; rollback;""")
        args.output.write_text(json.dumps(report,indent=2)+"\n")
    finally:
        lab.dc("down","--volumes")


if __name__=="__main__":
    main()
