"""Counter deltas and request timing around controlled local disturbances."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import json
import time
import os

from mixed import tenant
from run import Lab, command, percentile
from sustained_mixed import request
from workflows import metrics


def measure(lab,client,urls,mode):
    kind=mode.split("-")[0]
    hz=160 if kind in ("burst","saturation") else 20
    ids=lab.dc("ps","-q","api","worker","db").splitlines()
    start=time.monotonic()
    def call(path,i):
        is_job=path=="jobs"
        body=dict(type="demo.sleep",payload={},idempotency_key=f"{mode}-{i}") if is_job else None
        t=time.monotonic()
        code,data=request(client,path,body)
        assert code==(201 if is_job else 200)
        return dict(path=path,at=round(t-start,4),ms=round(1000*(time.monotonic()-t),3),
                    id=data.get("id"))
    snapshots=[]
    def sample():
        row=metrics(lab,urls)
        row["load"]=os.getloadavg()
        row["at"]=round(time.monotonic()-start,4)
        snapshots.append(row)
    sample()
    posts=[]
    probes=[]
    injection=None
    with ThreadPoolExecutor(20) as pool:
        stats=pool.submit(command,["docker","stats","--no-stream","--format","{{.Name}} {{.CPUPerc}} {{.MemUsage}} {{.BlockIO}}",*ids])
        for i in range(160):
            time.sleep(max(0,start+1+i/hz-time.monotonic()))
            if kind=="pressure" and i==40:
                # Bounded external sort on the disposable DB, 64 MiB spill ceiling.
                injection=pool.submit(lab.sql,"""SET work_mem='1MB'; SET temp_file_limit='64MB';
                  SELECT count(*) FROM (SELECT md5(i::text) FROM generate_series(1,350000) i ORDER BY 1) t;
                  CHECKPOINT;""")
            if kind=="schedule" and i==40:
                injection=pool.submit(lab.sql,"UPDATE schedules SET next_run=now() WHERE enabled")
            if kind in ("lock","saturation") and i==60:
                # Transaction in this lab only. No policy is modified.
                injection=pool.submit(lab.sql,"""BEGIN;
                  SELECT id FROM applications WHERE name='timing' FOR NO KEY UPDATE;
                  SELECT pg_sleep(0.8); COMMIT;""")
            posts.append(pool.submit(call,"jobs",i))
            if kind=="dashboard" and i%2==0:
                probes.append(pool.submit(call,"overview",i))
            if i%8==0:
                probes.append(pool.submit(sample))
        if injection:
            injection.result()
        submitted=[f.result() for f in posts]
        reads=[row for f in probes if (row:=f.result()) is not None]
    where=f"starts_with(idempotency_key,'{mode}-')"
    lab.wait(lambda:int(lab.sql(f"SELECT count(*) FROM jobs WHERE {where} AND state='succeeded'"))==160)
    assert set(lab.sql(f"SELECT id FROM jobs WHERE {where}").splitlines())=={r.pop("id") for r in submitted}
    sample()
    waits=json.loads(lab.sql(f"""SELECT json_agg(extract(epoch FROM started_at-created_at)*1000 ORDER BY created_at)
      FROM jobs JOIN job_attempts ON job_id=id AND attempt_number=1 WHERE {where}"""))
    return dict(containers=stats.result().splitlines(),submit=[percentile([r["ms"] for r in submitted],p) for p in (.5,.95,.99,1)],
        wait=[percentile(waits,p) for p in (.5,.95,.99,1)],requests=submitted,reads=reads,
        samples=sorted(snapshots,key=lambda r:r["at"]))


if __name__=="__main__":
    lab=Lab()
    lab.env.update(RELAY_CONCURRENCY="2")
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=2")
        lab.base="http://"+lab.dc("port","api","8080")
        urls=lab.urls(2)
        client=tenant(lab,"timing",10000)
        data={"images":command(["docker","inspect","--format","{{.Name}} {{.Image}}",*lab.dc("ps","-q").splitlines()]).splitlines()}
        for i in range(12):
            assert request(client,"schedules",dict(name=f"clock-{i}",cron="0 0 1 1 *",type="demo.sleep",payload={}))[0]==201
        for mode in (f"{kind}-{i}" for i in range(2) for kind in ("quiet","dashboard","lock","burst","saturation","pressure","schedule")):
            data[mode]=measure(lab,client,urls,mode)
            Path("benchmarks/phase17-timing.json").write_text(json.dumps(data,indent=2)+"\n")
            print(mode,data[mode]["submit"],flush=True)
    finally:
        lab.dc("down","--volumes","--remove-orphans")
