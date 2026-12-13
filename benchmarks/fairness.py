"""Warm finite bursts. Delay admission, then release both cohorts on a DB clock."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import time
import urllib.request

from mixed import tenant
from run import Lab, command, percentile
from sustained_mixed import request


def sample(lab, urls):
    result = {"utc": time.time()}
    for i, url in enumerate(urls):
        with urllib.request.urlopen(url, timeout=3) as response:
            for line in response.read().decode().splitlines():
                key, _, value = line.rpartition(" ")
                if key.startswith(("relay_db_pool_wait", "relay_claim_duration_seconds_sum",
                                   "relay_claim_duration_seconds_count")):
                    result[f"{i}:{key}"] = float(value)
    result["lock_waiters"] = int(lab.sql("SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock'"))
    return result


def trial(lab, clients, mode, repeat, controls):
    prefix = f"{mode}-{repeat}-"
    cap = 3 if controls and mode not in ("single", "alone", "change") else 0
    if mode=="equalcap":
        cap=2
    if controls:
        lab.sql(f"UPDATE applications SET max_concurrent={cap} WHERE name='bulk'")
    large, small = (0 if mode == "alone" else 40 if mode in ("equal", "long", "crash") else 120,
                    0 if mode == "single" else 40 if mode == "equal" else 8)

    def post(i):
        short = i >= large
        start = time.time()
        status, data = request(clients[int(short)], "jobs", {
            "type": "demo.wait", "delay_seconds": 180,
            "payload": {"duration": "350ms" if not short and mode in ("long", "crash") else "60ms"},
            "idempotency_key": prefix+str(i), "priority": int((mode == "priority" and not short) or (mode == "favor" and short))})
        assert status == 201, status
        return data["id"], start, (time.time()-start)*1000

    with ThreadPoolExecutor(8) as pool:
        posts = list(pool.map(post, range(large+small)))
    where = f"starts_with(idempotency_key,'{prefix}')"
    urls = lab.urls(2)
    samples = [sample(lab, urls)]
    release = lab.sql(f"""WITH moved AS (UPDATE jobs SET available_at=statement_timestamp()+
      CASE WHEN application_id=(SELECT id FROM applications WHERE name='bulk')
      THEN interval '0' ELSE interval '1 ms' END WHERE {where} RETURNING available_at)
      SELECT min(available_at) FROM moved""")
    events = {}
    if mode in ("change", "crash"):
        lab.wait(lambda: int(lab.sql(f"SELECT count(*) FROM jobs WHERE {where} AND state='running'")) > 0, 8)
        if mode == "change" and controls:
            events["reduction"] = lab.sql("""UPDATE applications SET max_concurrent=2 WHERE name='bulk'
             RETURNING clock_timestamp(),(SELECT count(*) FROM jobs WHERE application_id=applications.id AND state='running')""")
        if mode == "crash":
            events["kill"] = time.time()
            command(["docker","kill",lab.dc("ps","-q","worker").splitlines()[0]])
            lab.scale(2)
            events["restart"] = time.time()
            urls = lab.urls(2)

    def done():
        samples.append(sample(lab, urls))
        return int(lab.sql(f"SELECT count(*) FROM jobs WHERE {where} AND state='succeeded'")) == len(posts)
    lab.wait(done, 60)
    assert set(lab.sql(f"SELECT id FROM jobs WHERE {where}").splitlines()) == {p[0] for p in posts}
    data = json.loads(lab.sql(f"""WITH history AS (
      SELECT name,attempt_number,started_at,finished_at,outcome,completed_at,
       '{release}'::timestamptz AS release FROM jobs j JOIN applications ON application_id=applications.id
       JOIN job_attempts ON job_id=j.id WHERE {where}),
      edges AS (SELECT name,started_at AS t,1 AS d FROM history UNION ALL SELECT name,finished_at,-1 FROM history),
      slots AS (SELECT name,sum(d) OVER(PARTITION BY name ORDER BY t) AS n FROM edges),
      span AS (SELECT extract(epoch FROM max(completed_at)-min(release)) AS seconds,
        sum(extract(epoch FROM finished_at-started_at)) AS occupied FROM history),
      groups AS (SELECT name,count(*) AS jobs,
       count(*)/(SELECT seconds FROM span) AS jobs_s,
       (SELECT max(n) FROM slots s WHERE s.name=h.name) AS peak,
       percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM started_at-release)*1000) AS wait_ms,
       percentile_cont(array[.5,.95,.99,1]) WITHIN GROUP(ORDER BY extract(epoch FROM completed_at-release)*1000) AS end_ms
       FROM history h WHERE attempt_number=1 GROUP BY name ORDER BY name)
      SELECT json_build_object('tenants',(SELECT json_agg(groups) FROM groups),'seconds',seconds,
       'expired',(SELECT count(*) FROM history WHERE outcome='expired'),
       'occupied_slot_s',occupied,'unused_slot_s',4*seconds-occupied) FROM span"""))
    if cap:
        assert data["tenants"][0]["peak"] <= cap
    if mode == "crash":
        assert data["expired"] > 0
    slow = max(posts, key=lambda p:p[2])
    return dict(mode=mode, repeat=repeat, cap=cap, accepted=len(posts), missing=0,
                release=release, samples=samples, events=events, slowest_submission=slow[1:],
                submit_ms=[percentile([p[2] for p in posts], q) for q in (.5,.95,.99)], **data)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--controls", action="store_true")
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--candidates",action="store_true",help="Compare priority for small jobs and a two-slot bulk cap")
    args = parser.parse_args()
    if args.candidates and not args.controls:
        parser.error("--candidates requires --controls")
    lab = Lab()
    lab.env.update(RELAY_CONCURRENCY="2")
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=2")
        lab.base = "http://"+lab.dc("port","api","8080")
        clients = [tenant(lab, name, 10000) for name in ("bulk","small")]
        evidence = {"images": command(["docker","inspect","--format","{{.Name}} {{.Image}}",
                                        *lab.dc("ps","-q").splitlines()]).splitlines(), "runs":[]}
        for repeat in range(2):
            modes=("alone","shared","equal","long","priority","single","change","crash")
            for mode in modes+(("favor","equalcap") if args.candidates else ()) :
                row = trial(lab, clients, mode, repeat, args.controls)
                evidence["runs"].append(row)
                print(mode, row["seconds"], flush=True)
                args.output.write_text(json.dumps(evidence, indent=2)+"\n")
    finally:
        lab.dc("down","--volumes","--remove-orphans")
