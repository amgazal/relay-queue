"""Finite open-loop mixed workloads on a fresh, disposable Compose database."""
import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import time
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


def traffic(client, name, route, hz, seconds, start):
    def post(i):
        began=time.monotonic()
        status,data=request(client,"jobs",{"type":"demo.sleep","queue":route,"payload":{},
            "delay_seconds":int(i%10==0),"idempotency_key":f"{name}-{i}"})
        return status,data.get("id"),1000*(time.monotonic()-began)
    work=[]
    with ThreadPoolExecutor(16) as pool:
        for i in range(hz*seconds):
            time.sleep(max(0,start+i/hz-time.monotonic()))
            work.append(pool.submit(post,i))
    results=[f.result() for f in work]
    counts=Counter(row[0] for row in results)
    assert set(counts)<={201,429}, counts
    ids={row[1] for row in results if row[0]==201}
    assert len(ids)==counts[201]
    return ids,dict(status=dict(counts), admissions_s=round(len(ids)/seconds,2),
                    enqueue_ms=[percentile([r[2] for r in results if r[0]==201],p) for p in (.5,.95,.99)])


def scenario(lab,name,rates,routes,budgets,seconds,recover=False):
    clients=[tenant(lab,name+str(i),budget) for i,budget in enumerate(budgets)]
    schedules=[]
    for c,route in zip(clients,routes):
        status,body=request(c,"schedules",{"name":name,"cron":"* * * * *","type":"demo.sleep","queue":route,"payload":{}})
        assert status==201
        schedules.append(body["id"])
        lab.sql(f"update schedules set next_run=now() where id='{body['id']}'")
    samples=[]
    worker_urls=lab.urls(2)[1:]
    start=time.monotonic()+1
    with ThreadPoolExecutor(2) as pool:
        futures=[pool.submit(traffic,c,name+str(i),routes[i],rates[i],seconds,start) for i,c in enumerate(clients)]
        killed=False
        while time.monotonic()<start+seconds:
            if recover and not killed and time.monotonic()>=start+seconds/2:
                lab.dc("kill","-s","SIGKILL","worker")
                lab.dc("up","-d","--wait","--scale","worker=2","worker")
                worker_urls=lab.urls(2)[1:]
                killed=True
            samples.append(json.loads(lab.sql(f"""select json_build_object('db_epoch',extract(epoch from clock_timestamp()),'locks',
                (select count(*) from pg_stat_activity where wait_event_type='Lock'),
                'tenants',(select json_object_agg(a.name,json_build_object('oldest_outstanding_s',
                coalesce(extract(epoch from now()-j.oldest),0),'running',j.running,'done',j.done))
                from applications a cross join lateral(select min(created_at) filter(where state in ('queued','running')) oldest,
                count(*) filter(where state='running') running,count(*) filter(where state='succeeded') done
                from jobs where application_id=a.id) j where a.name in ('{name}0','{name}1')))""")))
            with urllib.request.urlopen("http://"+lab.dc("port","api","9091")+"/metrics",timeout=5) as resp:
                for line in resp.read().decode().splitlines():
                    if line.startswith("relay_db_pool_"):
                        key,value=line.split()
                        samples[-1][key]=float(value)
            active=0
            for url in worker_urls:
                with urllib.request.urlopen(url,timeout=5) as response:
                    for line in response.read().decode().splitlines():
                        if line.startswith("relay_active_handlers "):
                            active+=float(line.split()[1])
            samples[-1]["active_handlers"]=active
            samples[-1]["elapsed_seconds"]=round(time.monotonic()-start,2)
            time.sleep(3)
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
            'completion_s',count(*)/extract(epoch from max(completed_at)-min(created_at)),
            'longest_completion_gap_s',(select max(gap) from (select extract(epoch from completed_at-lag(completed_at) over(order by completed_at,id)) gap from jobs where {where}) gaps),
            'first_attempt_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from a.finished_at-a.started_at)*1000),
            'eligible_wait_ms',percentile_cont(array[.5,.95,.99]) within group(order by greatest(0,extract(epoch from a.started_at-j.created_at)*1000-j.delay_seconds*1000)),
            'wait_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from a.started_at-j.created_at)*1000),
            'e2e_ms',percentile_cont(array[.5,.95,.99]) within group(order by extract(epoch from j.completed_at-j.created_at)*1000))
            from jobs j join job_attempts a on a.job_id=j.id and attempt_number=1 where {where}""")))
        results.append(row)
    lab.wait(lambda: int(lab.sql(f"select count(distinct schedule_id) from jobs where schedule_id in ('{schedules[0]}','{schedules[1]}') and state='succeeded'"))==2)
    return dict(scenario=name,rates=rates,queues=routes,budgets=budgets,seconds=seconds,samples=samples,results=results,
                expired_attempts=int(lab.sql(f"select count(*) from job_attempts a join jobs j on j.id=a.job_id where outcome='expired' and starts_with(idempotency_key,'{name}')")))


if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("--seconds",type=int,default=90)
    p.add_argument("--output",type=Path,required=True)
    p.add_argument("--scenario",choices=["all","equal","asymmetric","routed"],default="all")
    args=p.parse_args()
    if not 30<=args.seconds<=600: p.error("use 30 to 600 seconds per scenario")
    lab=Lab()
    lab.env["RELAY_QUEUES"]="default,fast,slow"
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=2")
        lab.base="http://"+lab.dc("port","api","8080")
        info=json.loads(command(["docker","info","--format","{{json .}}"]))
        report=dict(arch=info["Architecture"],docker_cpus=info["NCPU"],docker_memory=info["MemTotal"],
                    postgres=lab.sql("select version()"),settings=json.loads(lab.sql("select json_object_agg(name,setting) from pg_settings where name in ('shared_buffers','max_connections','fsync','synchronous_commit','work_mem')")),
                    workers=2,slots_per_worker=4,scenarios=[])
        for settings in [("equal",[20,20],["default","default"],[10000,10000],False),
                         ("asymmetric",[70,5],["default","default"],[10000,10000],True),
                         ("routed",[50,5],["fast","slow"],[600,10000],False)]:
            name,rates,routes,budgets,recover=settings
            if args.scenario not in ("all",name): continue
            report["scenarios"].append(scenario(lab,name,rates,routes,budgets,args.seconds,recover))
            args.output.write_text(json.dumps(report,indent=2)+"\n")
    finally:
        lab.dc("down","--volumes")
