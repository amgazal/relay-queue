"""Isolated Phase 16/17 comparison. Run from either source tree."""
import json, sys, time, secrets
from pathlib import Path
import urllib.request
from dashboard import seed, measure
from mixed import tenant
from run import Lab, command
from sustained_mixed import request
from workflows import metrics, submit, finish

def run(lab):
    lab.env.update(RELAY_CONCURRENCY="2",LAB_OBSERVER=secrets.token_hex(32))
    lab.dc("up","--build","-d","--wait","--scale","worker=2")
    lab.base="http://"+lab.dc("port","api","8080")
    clients=[tenant(lab,"sample"+str(i),10000) for i in range(4)]
    c=clients[0]
    data=dict(images=command(["docker","inspect","--format","{{.Name}} {{.Image}}",*lab.dc("ps","-q").splitlines()]).splitlines())
    seed(lab,0,1000000)
    root=submit(c,"blocked",kind="demo.fail",max_attempts=1)
    lab.wait(lambda:lab.history(root)==["failed"])
    cancelled=submit(clients[1],"cancel",delay_seconds=3600)
    assert request(clients[1],"jobs/"+cancelled+"/cancel",{})[0]==200
    for parent,n in [(root,5000),(cancelled,1000)]:
        lab.sql(f"""INSERT INTO jobs(kind,payload,application_id,predecessor_id,priority)
        SELECT 'demo.noop','{{}}',application_id,id,10 FROM jobs,generate_series(1,{n}) WHERE id='{parent}'""")
    last=root
    for i in range(64):
        last=submit(c,"deep-"+str(i),last)
    lab.sql("ANALYZE jobs")
    data["storage"]=lab.sql("SELECT pg_total_relation_size('jobs'),pg_indexes_size('jobs'),pg_relation_size('jobs_children')")
    sql=Path("internal/queue/queue.go").read_text().split("WITH candidates AS (")[1].split(" ), claimed")[0]
    sql=sql.replace("`+routeFilter+`","queue_name='default'").replace("$1","1")
    data["plan"]=lab.sql("EXPLAIN (ANALYZE, BUFFERS) "+sql)
    urls=lab.urls(2)
    def sample():
        row=metrics(lab,urls)
        row["calls"]=0
        for url in urls[1:]:
            with urllib.request.urlopen(url,timeout=5) as response:
                row["calls"]+=sum(int(float(x.split()[1])) for x in response.read().decode().splitlines()
                                  if x.startswith("relay_claim_duration_seconds_count "))
        return row
    data["start"]=sample()
    time.sleep(6)
    data["end"]=sample()
    for label,ident in [("wide",root),("deep",last)]:
        data[label]=[measure(c,"jobs/"+ident+"/dependencies") for _ in range(5)]
    status,page=request(c,"recovery?reason=dead")
    if status==200:
        assert page["total"]==5064,page["total"]
        data["held"]=[measure(c,"recovery?reason=dead") for _ in range(5)]
        assert request(clients[1],"recovery?reason=cancelled")[1]["total"]==1000
    else:
        assert status==404
    data["bursts"]=[]
    for repeat in range(5):
        time.sleep(1)
        times=[]
        ids=[]
        prefix=f"probe{repeat}"
        for i in range(40):
            t=time.monotonic()
            ids.append(submit(c,f"{prefix}-{i}"))
            times.append(round((time.monotonic()-t)*1000,3))
        data["bursts"].append(dict(submit_ms=times,probe=finish(lab,ids,prefix)))
    assert lab.sql("SELECT count(*) FROM jobs WHERE predecessor_id IS NOT NULL AND attempt_count>0")=="0"
    if status==200:
        for length in (128,4096,65536):
            lab.sql(f"""INSERT INTO jobs(application_id,kind,payload,state,attempt_count,completed_at,created_at,updated_at)
                SELECT application_id,'size-{length}',jsonb_build_object('data',
                (SELECT string_agg(md5((n+i)::text),'') FROM generate_series(1,{length//32}) n)),
                'succeeded',1,now()-interval '90 days',now()-interval '91 days',now()-interval '90 days'
                FROM jobs,generate_series(1,100) i WHERE id='{root}'""")
        data["payloads"]=lab.sql("SELECT kind,count(*),sum(pg_column_size(payload)) FROM jobs WHERE kind LIKE 'size-%' GROUP BY 1 ORDER BY 1")
        query=urllib.request.Request(lab.base+"/observer/retention?days=30",headers={"Authorization":"Bearer "+lab.env["LAB_OBSERVER"]})
        t=time.monotonic()
        with urllib.request.urlopen(query,timeout=8) as res:
            data["preview"]=json.load(res)
        data["preview_ms"]=round(1000*(time.monotonic()-t),2)
        assert all(row["candidates"]==0 for row in data["preview"]["states"] if row["state"]!="succeeded")
    return data

if __name__=="__main__":
    lab=Lab()
    try:
        Path(sys.argv[1]).write_text(json.dumps(run(lab),indent=2)+"\n")
    finally:
        lab.dc("down","--volumes","--remove-orphans")
