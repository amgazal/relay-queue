"""Run only on a fresh disposable Lab. Clock and eligibility come from PostgreSQL."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import json
import time
import urllib.request

from mixed import tenant
from run import Lab, command
from sustained_mixed import request


def submit(client, key, parent=None, kind="demo.sleep", **fields):
    body = dict(type=kind,payload=fields.pop("payload",{}),idempotency_key=key,**fields)
    if parent:
        body["predecessor_id"]=parent
    status,data=request(client,"jobs",body)
    assert status==201,(key,status)
    return data["id"]


def metrics(lab,urls):
    counters={}
    for i,url in enumerate(urls):
        with urllib.request.urlopen(url,timeout=4) as response:
            for line in response.read().decode().splitlines():
                key,_,value=line.rpartition(" ")
                if key.startswith(("relay_db_pool_","relay_auth_lookup_seconds_sum","relay_claim_duration_seconds_sum",
                    "relay_submit_","relay_scheduler_operation_duration_seconds_sum",
                    "relay_active_handlers","relay_http_request_duration_seconds_sum")) and "_bucket" not in key:
                    counters[f"{i}:{key}"]=float(value)
    return dict(epoch=time.time(),metrics=counters,
        locks=json.loads(lab.sql("""SELECT json_build_object('waiting',count(*) FILTER(WHERE wait_event_type='Lock'),
        'active',count(*) FILTER(WHERE state='active'),
        'waits',array_agg(DISTINCT wait_event) FILTER(WHERE state='active' AND wait_event IS NOT NULL),
        'checkpoints',(SELECT num_timed+num_requested FROM pg_stat_checkpointer),
        'autovacuum',(SELECT coalesce(sum(autovacuum_count),0) FROM pg_stat_user_tables),
        'temp_bytes',(SELECT temp_bytes FROM pg_stat_database WHERE datname=current_database()),
        'slow',count(*) FILTER(WHERE state='active' AND now()-query_start>interval '100 ms'))
        FROM pg_stat_activity WHERE datname=current_database()""")))


def finish(lab,ids,prefix):
    scope=f"starts_with(idempotency_key,'{prefix}-')"
    lab.wait(lambda:int(lab.sql(f"SELECT count(*) FROM jobs WHERE {scope} AND state='succeeded'"))==len(ids),60)
    assert set(lab.sql(f"SELECT id FROM jobs WHERE {scope}").splitlines())==set(ids)
    row=json.loads(lab.sql(f"""WITH cohort AS (SELECT * FROM jobs WHERE {scope}),
        runs AS (SELECT j.id,j.created_at,j.completed_at,p.completed_at AS released,j.predecessor_id,
          a.started_at,a.finished_at,a.attempt_number,j.delay_seconds
          FROM cohort j LEFT JOIN jobs p ON j.predecessor_id=p.id JOIN job_attempts a ON a.job_id=j.id),
        span AS (SELECT extract(epoch FROM max(completed_at)-min(created_at)) AS seconds FROM cohort)
        SELECT json_build_object('accepted',{len(ids)},'completed',count(distinct id),
         'attempts',count(*),'premature',count(*) FILTER(WHERE predecessor_id IS NOT NULL AND (released IS NULL OR started_at<released)),
         'wall_ms',seconds*1000,'jobs_s',count(distinct id)/seconds,
         'lease_occupancy',sum(extract(epoch FROM finished_at-started_at))/(4*seconds),
         'release_to_start_ms',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch FROM started_at-released)*1000)
           FILTER(WHERE attempt_number=1 AND released IS NOT NULL),
         'eligible_wait_ms',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY
           extract(epoch FROM started_at-greatest(created_at+delay_seconds*interval '1 second',released))*1000)
           FILTER(WHERE attempt_number=1))
        FROM runs CROSS JOIN span GROUP BY seconds"""))
    assert row["premature"]==0
    return row


def burst(lab,clients,mode):
    def chain(index):
        ids=[]
        client=clients[index%len(clients)]
        for i in range(5 if mode in ("short","tenants") else 33 if mode=="long" else 65):
            parent=None if not ids or mode=="independent" else ids[0] if mode=="fanout" else ids[-1]
            ids.append(submit(client,f"{mode}-{index}-{i}",parent))
        return ids
    with ThreadPoolExecutor(8) as pool:
        ids=sum(pool.map(chain,range(8 if mode=="tenants" else 1)),[])
    return finish(lab,ids,mode)


def fault(lab,client,mode):
    root=submit(client,mode+"-root",kind="demo.wait",payload={"duration":"2s"})
    child=submit(client,mode+"-child",root,delay_seconds=5 if mode=="after" else 0)
    lab.wait(lambda:lab.history(root)==["running"])
    if mode=="after":
        lab.wait(lambda:lab.history(root)==["succeeded"])
    if mode=="disconnect":
        # Suspend the parent's success UPDATE inside its open transaction.
        # Session termination rolls back the completed attempt as well.
        lab.sql(f"""CREATE FUNCTION pause_success() RETURNS trigger LANGUAGE plpgsql AS $$
          BEGIN PERFORM pg_sleep(30); RETURN NEW; END $$;
          CREATE TRIGGER pause_success BEFORE UPDATE OF state ON jobs FOR EACH ROW
          WHEN (NEW.id='{root}' AND NEW.state='succeeded') EXECUTE FUNCTION pause_success();""")
        lab.wait(lambda:lab.sql("SELECT count(*) FROM pg_stat_activity WHERE wait_event='PgSleep'")=="1",10)
        assert lab.sql("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE wait_event='PgSleep'")=="t"
        lab.sql("DROP TRIGGER pause_success ON jobs; DROP FUNCTION pause_success()")
    else:
        lab.dc("kill","-s","SIGKILL","worker")
        assert lab.history(child)==[]
        lab.scale(2)
    row=finish(lab,[root,child],mode)
    row["root"]=lab.history(root)
    assert row["root"]==(["succeeded"] if mode=="after" else ["expired","succeeded"])
    return row


def archive(lab):
    # No change to source rows. This projection is only for a size estimate.
    return json.loads(lab.sql("""BEGIN;
      CREATE TEMP TABLE evidence AS SELECT id,application_id,idempotency_key,predecessor_id,dependency_depth,
       schedule_id,occurrence_at,state,completed_at,
       encode(sha256(convert_to(jsonb_build_array(kind,payload,priority,queue_name,requested_at,delay_seconds,
         coalesce(original_max_attempts,max_attempts),retry_initial_seconds,retry_max_seconds,predecessor_id)::text,'UTF8')),'hex') AS fingerprint
       FROM jobs WHERE state='succeeded' LIMIT 500;
      SELECT json_build_object('rows',count(*),'bytes',sum(pg_column_size(e)),
       'original_bytes',sum(pg_column_size(j)),'lost_links',count(*) FILTER(WHERE j.predecessor_id IS DISTINCT FROM e.predecessor_id))
       FROM evidence e JOIN jobs j USING(id);
      ROLLBACK;"""))


def run(lab):
    lab.env.update(RELAY_CONCURRENCY="2",RELAY_LEASE="4s")
    lab.dc("up","--build","-d","--wait","--scale","worker=2")
    lab.base="http://"+lab.dc("port","api","8080")
    clients=[tenant(lab,n,10000) for n in ("first","second")]
    data={"images":command(["docker","inspect","--format","{{.Name}} {{.Image}}",*lab.dc("ps","-q").splitlines()]).splitlines()}
    def record(key,row):
        data[key]=row
        Path("benchmarks/phase17-workflows.json").write_text(json.dumps(data,indent=2)+"\n")
        print(key,flush=True)
    urls=lab.urls(2)
    for mode in ("independent","short","long","fanout","tenants"):
        start=metrics(lab,urls)
        row=burst(lab,clients,mode)
        record(mode,dict(row,start=start,end=metrics(lab,urls)))
    for mode in ("before","after","disconnect"):
        record(mode,fault(lab,clients[0],mode))
    root=submit(clients[0],"failure-root",kind="demo.fail",max_attempts=2)
    child=submit(clients[0],"failure-child",root)
    lab.wait(lambda:lab.history(root)==["failed","failed"],12)
    graph=request(clients[0],"jobs/"+child+"/dependencies")[1]
    assert [r["eligibility"] for r in graph["lineage"]]==["dead","dependency"]
    assert lab.history(child)==[]
    record("failure",dict(parent=lab.history(root),child=lab.history(child),held=1))
    record("projection",archive(lab))


if __name__=="__main__":
    lab=Lab()
    try:
        run(lab)
    finally:
        lab.dc("down","--volumes","--remove-orphans")
