"""Disposable local Compose only. Compare low-volume waits behind a finite burst."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
from mixed import tenant
from run import Lab, command
from sustained_mixed import request


def trial(lab, tenants, mode, repeat):
    prefix = f"{mode}-{repeat}-"
    split = mode == "reserved"
    workers = []
    def publish(i):
        small = i >= 120
        status, result = request(tenants[int(small)], "jobs", {
            "type":"demo.sleep", "payload":{}, "idempotency_key":prefix+str(i),
            "queue":"short" if small and split else "default",
            "priority":1 if small and mode=="priority" else 0})
        if status != 201:
            raise ValueError(status)
        return result["id"]
    try:
        with ThreadPoolExecutor(8) as pool:
            ids = list(pool.map(publish, range(120))) if mode!="alone" else []
            ids.extend(pool.map(publish,range(120,128)))
        # Hold total execution slots fixed. Start after the burst to fix arrival order.
        for route in ["default","short" if split else "default"]:
            workers.append(lab.dc("run","--rm","-d","--no-deps","-e","RELAY_CONCURRENCY=2",
                                  "-e","RELAY_QUEUES="+route,"worker"))
        where = f"starts_with(idempotency_key,'{prefix}')"
        lab.wait(lambda:int(lab.sql(f"SELECT count(*) FROM jobs WHERE {where} AND state='succeeded'"))==len(ids),30)
        assert set(lab.sql(f"SELECT id FROM jobs WHERE {where}").splitlines())==set(ids)
        rows=json.loads(lab.sql(f"""SELECT json_agg(x) FROM (
          SELECT name,count(*) completed,
          round((percentile_cont(.5) within group(order by extract(epoch FROM started_at-j.created_at)*1000))::numeric,2) median_ms,
          round((percentile_cont(.95) within group(order by extract(epoch FROM started_at-j.created_at)*1000))::numeric,2) p95_ms
          FROM jobs j JOIN applications ON applications.id=j.application_id
          JOIN job_attempts ON job_id=j.id AND attempt_number=1 WHERE {where} GROUP BY name ORDER BY name) x"""))
        return dict(mode=mode,repeat=repeat,tenants=rows)
    finally:
        for worker in workers:
            command(["docker","stop",worker])


if __name__ == "__main__":
    parser=argparse.ArgumentParser()
    parser.add_argument("--output",type=Path,required=True)
    args=parser.parse_args()
    lab=Lab()
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=0")
        lab.dc("build","worker")
        lab.base="http://"+lab.dc("port","api","8080")
        tenants=[tenant(lab,name,10000) for name in ["bulk","small"]]
        rows=[trial(lab,tenants,mode,i) for i in range(3) for mode in ("alone","shared","priority","reserved")]
        args.output.write_text(json.dumps(rows,indent=2)+"\n")
    finally:
        lab.dc("down","--volumes","--remove-orphans")
