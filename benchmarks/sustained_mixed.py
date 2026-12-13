"""Finite open-loop mixed workloads on a fresh, disposable Compose database."""
import argparse
import os
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import time
import uuid
import urllib.error
import urllib.request

from mixed import tenant
from run import Lab, command, percentile


def request(client, path, data=None, method=None):
    req = urllib.request.Request(client.base+"/v1/"+path, method=method,
        data=None if data is None else json.dumps(data).encode(),
        headers={"Authorization":"Bearer "+client.env["RELAY_API_KEY"],"Content-Type":"application/json"})
    try:
        with urllib.request.urlopen(req,timeout=10) as res:
            return res.status,json.load(res)
    except urllib.error.HTTPError as err:
        with err:
            return err.code,json.load(err)


def traffic(client, name, route, hz, seconds, start, chains=False, priority=0):
    def post(i,parent):
        began=time.monotonic()
        body={"type":"demo.sleep","priority":priority,"queue":route,"payload":{},
            "delay_seconds":int(i%10==0),"idempotency_key":f"{name}-{i}"}
        if parent is not None:
            previous=parent.result()
            assert previous[0] in (200,201)
            body["predecessor_id"]=previous[1]
        waiting=1000*(time.monotonic()-began)
        for retry in range(5):
            status,data=request(client,"jobs",body)
            if status!=503:
                break
            time.sleep(.1*2**retry)
        return status,data.get("id"),1000*(time.monotonic()-began),retry,round(began-start,3),round(waiting,2)
    work=[]
    with ThreadPoolExecutor(16) as pool:
        for i in range(hz*seconds):
            time.sleep(max(0,start+i/hz-time.monotonic()))
            work.append(pool.submit(post,i,work[-1] if chains and 1<=i%10<=4 else None))
    results=[f.result() for f in work]
    counts=Counter(row[0] for row in results)
    assert set(counts)<={200,201,429}, counts
    ids={row[1] for row in results if row[0] in (200,201)}
    assert len(ids)==counts[201]+counts[200]
    return ids,dict(status=dict(counts),retried_503=sum(r[3] for r in results), admissions_s=round(len(ids)/seconds,2),
                    slowest_posts=[dict(elapsed_s=r[4],ms=round(r[2],2),parent_ms=r[5],retries=r[3])
                        for r in sorted(results,key=lambda r:-r[2])[:12]],
                    enqueue_ms=[percentile([r[2] for r in results if r[0] in (200,201)],p) for p in (.5,.95,.99)])


def scenario(lab,name,rates,routes,budgets,seconds,recover=False,faults=False,rolling=False,rehearsal=False,bulk_cap=0,chains=False,pressure=None):
    clients=[tenant(lab,name+str(i),budget) for i,budget in enumerate(budgets)]
    if bulk_cap:
        owner=lab.sql(f"SELECT id FROM applications WHERE name='{name}0'")
        lab.dc("exec","-T","api","/relay-admin","policy",owner,"--concurrency",str(bulk_cap))
    schedules=[]
    for c,route in zip(clients,routes):
        status,body=request(c,"schedules",{"name":name,"cron":"* * * * *","type":"demo.sleep","queue":route,"payload":{}})
        assert status==201
        schedules.append(body["id"])
        lab.sql(f"update schedules set next_run=now() where id='{body['id']}'")
    controls={"bulk_cap":bulk_cap,"pressure":pressure}
    if faults:
        dead=lab.api("demo.fail","control-dead",maximum=2)
        event=str(uuid.uuid4())
        webhook=lab.api("webhook.deliver","control-hook",dict(destination="demo",event_id=event,event_type="test",data={}))
    extended=rehearsal or seconds>=1800
    samples=[]
    worker_urls=lab.urls(2)[1:]
    start=time.monotonic()+1
    with ThreadPoolExecutor(2) as pool:
        futures=[pool.submit(traffic,c,name+str(i),routes[i],rates[i],seconds,start,chains,int(i==1 and pressure=="favor")) for i,c in enumerate(clients)]
        restarted=False
        while time.monotonic()<start+seconds:
            if rehearsal and "pause_to_ready_s" not in controls and time.monotonic()>=start+seconds*.75:
                began=time.monotonic()
                lab.dc("pause","api")
                try:
                    time.sleep(2)
                finally:
                    lab.dc("unpause","api")
                with urllib.request.urlopen(lab.base+"/readyz",timeout=5) as response:
                    assert response.status==200
                controls["pause_to_ready_s"]=time.monotonic()-began
            if faults and 'disconnected' not in controls and time.monotonic()>=start+seconds/3:
                began=time.monotonic()
                controls["disconnect_start_s"]=round(began-start,3)
                controls["disconnected"]=int(lab.sql("""with targets as materialized (select pid from pg_stat_activity
                    where datname=current_database() and backend_type='client backend'
                    and pid<>pg_backend_pid()) select count(*) from targets where pg_terminate_backend(pid)"""))
                assert controls["disconnected"]>0
                def ready():
                    try:
                        with urllib.request.urlopen(lab.base+"/readyz",timeout=2) as res:
                            return res.status==200
                    except urllib.error.URLError:
                        return False
                lab.wait(ready,15)
                controls["disconnect_to_ready_s"]=time.monotonic()-began
            if extended and faults and 'crash_seconds' not in controls and time.monotonic()>=start+seconds/4:
                began=time.monotonic()
                controls["crash_start_s"]=round(began-start,3)
                probe=lab.api("demo.wait","crash-probe",{"duration":"4s"})
                lab.wait(lambda: lab.history(probe)==["running"],10)
                lab.dc("kill","-s","SIGKILL","worker")
                lab.dc("up","-d","--wait","--scale","worker=2","worker")
                worker_urls=lab.urls(2)[1:]
                lab.wait(lambda: lab.history(probe)==["expired","succeeded"],60)
                controls["crash_seconds"]=time.monotonic()-began
            if recover and not restarted and time.monotonic()>=start+seconds/2:
                if rolling:
                    controls["roll_start_s"]=round(time.monotonic()-start,3)
                    replicas=lab.dc("ps","-q","worker").splitlines()
                    assert len(replicas)==2
                    def workers_ready():
                        for url in lab.urls(2)[1:]:
                            try:
                                with urllib.request.urlopen(url.replace("/metrics","/readyz"),timeout=2) as res:
                                    if res.status!=200:
                                        return False
                            except urllib.error.URLError:
                                return False
                        return True
                    for replica in replicas:
                        command(["docker","restart","--timeout","35",replica])
                        lab.wait(workers_ready,15)
                    controls["roll_end_s"]=round(time.monotonic()-start,3)
                    controls["rolling_restarts"]=len(replicas)
                else:
                    lab.dc("kill","-s","SIGKILL","worker")
                    lab.dc("up","-d","--wait","--scale","worker=2","worker")
                worker_urls=lab.urls(2)[1:]
                restarted=True
            samples.append(json.loads(lab.sql(f"""select json_build_object('db_epoch',extract(epoch from clock_timestamp()),'locks',
                (select count(*) from pg_stat_activity where wait_event_type='Lock'),
                'checkpoints',(select num_timed+num_requested from pg_stat_checkpointer),
                'autovacuum',(select sum(autovacuum_count) from pg_stat_user_tables),
                'wait_events',(select array_agg(distinct wait_event) from pg_stat_activity where state='active' and wait_event is not null),
                'active_claims',(select count(*) from pg_stat_activity where state='active' and query like 'WITH candidates%'),
                'db_blocks_read',(select blks_read from pg_stat_database where datname=current_database()),
                'deadlocks',(select deadlocks from pg_stat_database where datname=current_database()),
                'connections',(select count(*) from pg_stat_activity where datname=current_database()),
                'jobs_bytes',pg_total_relation_size('jobs'),
                'attempts_bytes',pg_total_relation_size('job_attempts'),
                'tenants',(select json_object_agg(a.name,json_build_object('oldest_outstanding_s',
                coalesce(extract(epoch from now()-j.oldest),0),'running',j.running,'done',j.done))
                from applications a cross join lateral(select min(created_at) filter(where state in ('queued','running')) oldest,
                count(*) filter(where state='running') running,count(*) filter(where state='succeeded') done
                from jobs where application_id=a.id) j where a.name in ('{name}0','{name}1')))""")))
            with urllib.request.urlopen("http://"+lab.dc("port","api","9091")+"/metrics",timeout=5) as resp:
                for line in resp.read().decode().splitlines():
                    if line.startswith(("relay_db_pool_","relay_auth_lookup_seconds_sum ","relay_submit_transaction_seconds_sum ","relay_submit_begin_seconds_sum ","relay_submit_write_seconds_sum ","relay_submit_policy_seconds_sum ","relay_scheduler_operation_duration_seconds_sum ","relay_claim_duration_seconds_sum ","relay_claim_duration_seconds_count ")):
                        key,value=line.split()
                        samples[-1][key]=float(value)
            active=0
            samples[-1]["workers"]=[]
            for url in worker_urls:
                worker={}
                samples[-1]["workers"].append(worker)
                with urllib.request.urlopen(url,timeout=5) as response:
                    for line in response.read().decode().splitlines():
                        if line.startswith(("relay_db_pool_","relay_auth_lookup_seconds_sum ","relay_submit_transaction_seconds_sum ","relay_submit_begin_seconds_sum ","relay_submit_write_seconds_sum ","relay_submit_policy_seconds_sum ","relay_scheduler_operation_duration_seconds_sum ","relay_claim_duration_seconds_sum ","relay_claim_duration_seconds_count ")):
                            key,value=line.split()
                            worker[key]=float(value)
                        if line.startswith("relay_active_handlers "):
                            active+=float(line.split()[1])
            samples[-1]["load_average"]=os.getloadavg()
            samples[-1]["active_handlers"]=active
            samples[-1]["elapsed_seconds"]=round(time.monotonic()-start,2)
            if extended:
                ids=lab.dc("ps","-q","api","worker","db").splitlines()
                assert len(ids)==4
                rows=command(["docker","stats","--no-stream","--format","{{json .}}",*ids])
                samples[-1]["cpu_memory"]=[{k:v for k,v in json.loads(line).items()
                    if k in ("Name","Service","CPUPerc","MemUsage","CPU","Memory","MemPerc","BlockIO")} for line in rows.splitlines()]
            time.sleep(15 if seconds>=1800 else 3)
        submissions=[f.result() for f in futures]
    for c,s in zip(clients,schedules):
        assert request(c,"schedules/"+s,method="DELETE")[0]==200
    results=[]
    for i,(ids,row) in enumerate(submissions):
        prefix=f"{name}{i}-"
        where=f"starts_with(idempotency_key,'{prefix}')"
        lab.wait(lambda: int(lab.sql(f"select count(*) from jobs where {where} and state='succeeded'"))==len(ids))
        assert set(lab.sql(f"select id from jobs where {where}").splitlines())==ids
        row.update(json.loads(lab.sql(f"""select json_build_object(
            'completion_s',count(*)/extract(epoch from max(j.completed_at)-min(j.created_at)),
            'longest_completion_gap_s',(select max(gap) from (select extract(epoch from completed_at-lag(completed_at) over(order by completed_at,id)) gap from jobs where {where}) gaps),
            'first_attempt_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from a.finished_at-a.started_at)*1000),
            'eligible_wait_ms',percentile_cont(array[.5,.95,.99]) within group(order by greatest(0,extract(epoch from a.started_at-greatest(j.created_at+j.delay_seconds*interval '1 second',p.completed_at))*1000)),
            'wait_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from a.started_at-j.created_at)*1000),
            'e2e_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from j.completed_at-j.created_at)*1000))
            from jobs j join job_attempts a on a.job_id=j.id and attempt_number=1 left join jobs p on j.predecessor_id=p.id where starts_with(j.idempotency_key,'{prefix}')""")))
        if extended:
            row["slowest_claims"]=json.loads(lab.sql(f"""SELECT json_agg(x) FROM (
                SELECT round(extract(epoch FROM j.created_at-min(j.created_at) over()),3) AS submitted_s,
                       a.worker_id,extract(epoch from a.started_at) as start_epoch,
                       j.delay_seconds,round(greatest(0,extract(epoch FROM a.started_at-greatest(j.created_at+j.delay_seconds*interval '1 second',p.completed_at)))*1000,2) AS eligible_ms
                FROM jobs j JOIN job_attempts a ON j.id=a.job_id AND a.attempt_number=1 LEFT JOIN jobs p ON j.predecessor_id=p.id
                WHERE starts_with(j.idempotency_key,'{prefix}') ORDER BY eligible_ms DESC LIMIT 12) x"""))
        results.append(row)
    lab.wait(lambda: int(lab.sql(f"select count(distinct schedule_id) from jobs where schedule_id in ('{schedules[0]}','{schedules[1]}') and state='succeeded'"))==2)
    if faults:
        controls.update(dead=lab.history(dead),webhook=lab.history(webhook))
        assert controls["dead"]==["failed","failed"]
        assert controls["webhook"]==["failed","succeeded"]
        assert lab.sql(f"select state from jobs where id='{dead}'")=="dead"
        assert lab.sql(f"select count(*) from demo_received_events where event_id='{event}'")=="1"
    if chains:
        controls["dependencies"]=json.loads(lab.sql("""SELECT json_build_object(
            'edges',count(*),'early_or_missing',count(*) FILTER(WHERE p.completed_at IS NULL OR a.started_at IS NULL OR a.started_at<p.completed_at),
            'chain_ms',percentile_cont(array[.5,.95,.99]) WITHIN GROUP(ORDER BY extract(epoch FROM c.completed_at-root.created_at)*1000)
              FILTER(WHERE c.dependency_depth=4))
            FROM jobs c JOIN jobs p ON p.id=c.predecessor_id LEFT JOIN job_attempts a ON a.job_id=c.id AND a.attempt_number=1
            LEFT JOIN jobs b ON p.predecessor_id=b.id LEFT JOIN jobs d ON b.predecessor_id=d.id
            LEFT JOIN jobs root ON d.predecessor_id=root.id"""))
        assert controls["dependencies"]["early_or_missing"]==0
        assert controls["dependencies"]["edges"]==sum(sum(1<=i%10<=4 for i in range(hz*seconds)) for hz in rates)
    if bulk_cap:
        controls["bulk_peak"]=int(lab.sql(f"""WITH events AS (
            SELECT started_at AS t,1 AS n FROM job_attempts JOIN jobs ON job_id=id WHERE application_id='{owner}'
            UNION ALL SELECT finished_at,-1 FROM job_attempts JOIN jobs ON job_id=id WHERE application_id='{owner}')
            SELECT max(running) FROM (SELECT sum(n) OVER(ORDER BY t) running FROM events) e"""))
        assert controls["bulk_peak"]<=bulk_cap
    controls["rows"]=json.loads(lab.sql("""select json_build_object(
        'jobs',count(*),'attempts',(select count(*) from job_attempts),
        'scheduled',count(*) filter(where schedule_id is not null),
        'jobs_bytes',pg_total_relation_size('jobs'),'attempts_bytes',pg_total_relation_size('job_attempts'))
        from jobs"""))
    return dict(controls=controls,scenario=name,rates=rates,queues=routes,budgets=budgets,seconds=seconds,samples=samples,results=results,
                expired_attempts=int(lab.sql(f"select count(*) from job_attempts a join jobs j on j.id=a.job_id where outcome='expired' and starts_with(idempotency_key,'{name}')")))


if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("--seconds",type=int,default=90)
    p.add_argument("--output",type=Path,required=True)
    p.add_argument("--scenario",choices=["all","equal","asymmetric","routed"],default="all")
    p.add_argument("--faults",action="store_true",help="disconnect clients and inject handler and webhook failures during asymmetric load")
    p.add_argument("--rolling",action="store_true",help="restart one worker at a time with readiness checks instead of killing both")
    p.add_argument("--rehearsal",action="store_true",help="8+1 jobs/s, crash, disconnect, rolling restart and two-second API pause")
    p.add_argument("--bulk-cap", type=int,default=0)
    p.add_argument("--pressure",choices=["equal","favor"],help="30 s asymmetric overload with equal priority or higher minority priority")
    p.add_argument("--chains",action="store_true",help="five linked jobs in every group of ten")
    args=p.parse_args()
    if args.pressure and (args.scenario!="asymmetric" or args.seconds!=30 or args.faults or not args.chains):
        p.error("pressure requires --scenario asymmetric --seconds 30 --chains without faults")
    if args.chains and args.scenario!="asymmetric": p.error("--chains requires --scenario asymmetric")
    if args.rehearsal and (not args.rolling or args.seconds<120):
        p.error("--rehearsal requires --rolling and at least 120 seconds")
    if args.rolling and not args.faults: p.error("--rolling requires --faults")
    if args.faults and args.scenario!="asymmetric": p.error("--faults requires --scenario asymmetric")
    if not 30<=args.seconds<=1800: p.error("use 30 to 1800 seconds per scenario")
    lab=Lab()
    if args.faults: lab.env["RELAY_DEMO_FAIL_FIRST"]="true"
    lab.env["RELAY_QUEUES"]="default,fast,slow"
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=2")
        lab.base="http://"+lab.dc("port","api","8080")
        info=json.loads(command(["docker","info","--format","{{json .}}"]))
        report=dict(images=command(["docker","inspect","--format","{{.Name}} {{.Image}}",*lab.dc("ps","-q").splitlines()]).splitlines(),arch=info["Architecture"],docker_cpus=info["NCPU"],docker_memory=info["MemTotal"],
                    postgres=lab.sql("select version()"),settings=json.loads(lab.sql("select json_object_agg(name,setting) from pg_settings where name in ('shared_buffers','max_connections','fsync','synchronous_commit','work_mem')")),
                    workers=2,slots_per_worker=4,scenarios=[])
        for settings in [("equal",[20,20],["default","default"],[10000,10000],False),
                         ("asymmetric",[8,1] if args.rehearsal or args.seconds>=1800 else [70,5],["default","default"],[10000,10000],True),
                         ("routed",[50,5],["fast","slow"],[600,10000],False)]:
            name,rates,routes,budgets,recover=settings
            if args.scenario not in ("all",name): continue
            if args.pressure:
                rates,recover=[165,20],False
            report["scenarios"].append(scenario(lab,name,rates,routes,budgets,args.seconds,recover,args.faults,args.rolling,args.rehearsal,args.bulk_cap,args.chains,args.pressure))
            args.output.write_text(json.dumps(report,indent=2)+"\n")
    finally:
        lab.dc("down","--volumes")
