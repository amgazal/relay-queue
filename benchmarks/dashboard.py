"""Synthetic retained history, exclusively in a new Lab database."""
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import time

from mixed import tenant
from run import Lab, command, percentile
from sustained_mixed import request


def seed(lab, start, end):
    for a in range(start, end, 50000):
        b = min(a+50000, end)
        lab.sql(f"""
        WITH source AS (
          SELECT i, (ARRAY['dead','cancelled','queued','running'])[i%100] AS special,
            now()-interval '1 second'*(30*(i-{start})+60) AS t,
            (ARRAY(SELECT id FROM applications WHERE name LIKE 'sample%' ORDER BY name))[1+(i/100)%4] AS app
          FROM generate_series({a+1},{b}) i),
        added AS (
          INSERT INTO jobs(kind,payload,application_id,queue_name,state,attempt_count,created_at,updated_at,
           available_at,completed_at,lease_owner,lock_token,lease_expires_at,idempotency_key,max_attempts)
          SELECT 'demo.sleep',jsonb_build_object('record',i,'note',repeat('a',100)),app,'fixture',
           coalesce(special,'succeeded'),CASE WHEN special IN ('queued','cancelled') THEN 0 WHEN i%10=0 THEN 2 ELSE 1 END,
           t,t+interval '2 seconds',t,CASE WHEN special IS NULL THEN t+interval '2 seconds' END,
           CASE WHEN special='running' THEN 'fixture' END,CASE WHEN special='running' THEN gen_random_uuid() END,
           CASE WHEN special='running' THEN now()+interval '1 day' END,'sample-'||i,CASE WHEN special='dead' THEN 1 ELSE 5 END
          FROM source RETURNING *)
        INSERT INTO job_attempts(job_id,attempt_number,worker_id,lock_token,started_at,finished_at,outcome)
        SELECT id,n,'fixture',coalesce(lock_token,gen_random_uuid()),created_at+interval '1 second'*(n-0.8),
         CASE WHEN state<>'running' THEN created_at+interval '1 second'*n END,
         CASE WHEN n<attempt_count OR state='dead' THEN 'failed' ELSE state END FROM added,
         LATERAL generate_series(1,attempt_count) n;
        """)
    lab.sql(f"""UPDATE jobs SET state='cancelled' WHERE state='queued' AND queue_name='fixture'
     AND id IN (SELECT id FROM jobs WHERE state='queued' AND queue_name='fixture' ORDER BY created_at DESC LIMIT {(end-start)//200});
     ANALYZE jobs; ANALYZE job_attempts; ANALYZE management_events;""")


def measure(client, path):
    t = time.perf_counter()
    code, _ = request(client, path)
    assert code == 200, (path, code)
    return round((time.perf_counter()-t)*1000, 2)


def traffic(client, prefix):
    ids = []
    times = []
    for i in range(50):
        t = time.perf_counter()
        ids.append(client.api("demo.noop", prefix+str(i)))
        times.append((time.perf_counter()-t)*1000)
        time.sleep(.015)
    client.wait(lambda: int(client.sql(f"SELECT count(*) FROM jobs WHERE starts_with(idempotency_key,'{prefix}') AND state='succeeded'"))==len(ids))
    waits = client.sql(f"""SELECT percentile_cont(.95) WITHIN GROUP(ORDER BY extract(epoch FROM started_at-created_at)*1000)
     FROM jobs JOIN job_attempts ON job_id=id WHERE starts_with(idempotency_key,'{prefix}')""")
    return dict(accepted=len(ids), submit_p95_ms=percentile(times,.95), wait_p95_ms=float(waits))


def run(lab):
    lab.dc("up","--build","-d","--wait")
    lab.base = "http://"+lab.dc("port","api","8080")
    clients = [tenant(lab, "sample"+str(i), 0) for i in range(4)]
    lab.sql("""INSERT INTO schedules(application_id,name,kind,cron,payload,next_run,queue_name)
      SELECT id,'weekly','demo.sleep','5 0 * * 1','{}',now()+interval '5 days','fixture'
      FROM applications,generate_series(1,25) WHERE name LIKE 'sample%'""")
    owner = lab.sql("SELECT id FROM applications WHERE name='sample0'")
    query = Path("internal/api/inspect.go").read_text().split("func (s server) overview")[1].split("`")[1]
    query = query.replace("$1",f"'{owner}'::uuid").replace("$2","60")
    claim = Path("internal/queue/queue.go").read_text().split("WITH candidates AS (")[1].split(" ), claimed")[0]
    claim = claim.replace("`+routeFilter+`","queue_name='default'").replace("$1","1")
    code,parent=request(clients[0],"jobs",dict(type="demo.noop",payload={},delay_seconds=86400,queue="fixture"))
    assert code==201
    for _ in range(32):
        assert request(clients[0],"jobs",dict(type="demo.noop",payload={},queue="fixture",predecessor_id=parent["id"]))[0]==201
    rows = []
    start = 0
    for end in [10000,100000,1000000]:
        seed(lab,start,end)
        start=end
        job=lab.sql(f"SELECT id FROM jobs WHERE application_id='{owner}' AND attempt_count=2 LIMIT 1")
        paths=["overview","overview?range=7d","stats","jobs?limit=10","jobs/"+job+"/attempts","audit","jobs/"+parent["id"]+"/dependencies"]
        data=dict(target=end, storage=json.loads(lab.sql("""SELECT json_build_object('database',pg_database_size(current_database()),
         'indexes',sum(pg_indexes_size(relid)),'audit',(SELECT count(*) FROM management_events),
         'attempts',(SELECT count(*) FROM job_attempts)) FROM pg_stat_user_tables""")))
        data["ms"]={path.replace(job,"id").replace(parent["id"],"id"):[measure(clients[0],path) for _ in range(5)] for path in paths}
        data["children_index_bytes"]=int(lab.sql("SELECT pg_relation_size('jobs_children')"))
        data["plans"]={}
        for name,sql in dict(overview=query, claim=claim, listing=f"SELECT * FROM jobs WHERE application_id='{owner}' ORDER BY created_at DESC,id DESC LIMIT 10",
             history=f"SELECT * FROM job_attempts WHERE job_id='{job}' ORDER BY attempt_number DESC LIMIT 50",
             audit=f"SELECT * FROM management_events WHERE application_id='{owner}' ORDER BY id DESC LIMIT 26").items():
            data["plans"][name]=json.loads(lab.sql("EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+sql))
        data["quiet"]=traffic(clients[0], f"quiet-{end}-")
        db=lab.dc("ps","-q","db")
        with ThreadPoolExecutor(4) as pool:
            stats=pool.submit(command,["docker","stats","--no-stream","--format","{{.CPUPerc}} {{.MemUsage}}",db])
            future=pool.submit(traffic,clients[0],f"loaded-{end}-")
            data["reads_ms"]=list(pool.map(lambda i:measure(clients[i%2],paths[i%3]),range(18)))
            data["loaded"]=future.result()
            data["db_sample"]=stats.result()
        rows.append(data)
        print(end,data["ms"],data["loaded"],flush=True)
        Path("benchmarks/phase17-dashboard.json").write_text(json.dumps(rows,indent=2)+"\n")


if __name__=="__main__":
    lab=Lab()
    try:
        run(lab)
    finally:
        lab.dc("down","--volumes","--remove-orphans")
