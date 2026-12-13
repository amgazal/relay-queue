"""Offline restore between two disposable Compose projects with synthetic data."""
import subprocess
import tempfile
import time

from mixed import tenant
from run import Lab, ROOT
from sustained_mixed import request


def fingerprint(lab):
    # Compare every column, including tokens, original requests and key digests.
    return {table: lab.sql(f"""select count(*) || ':' ||
        md5(string_agg(to_jsonb(t)::text,'' order by to_jsonb(t)::text))
        from {table} t""") for table in (
        "applications", "application_keys", "schema_migrations", "schedules", "jobs", "job_attempts", "management_events", "worker_instances")}


def drill(src, dst):
    src.env.update(RELAY_LEASE="45s")
    src.dc("up", "--build", "-d", "--wait", "api", "worker")
    src.base = "http://" + src.dc("port", "api", "8080")
    dst.dc("up", "-d", "--wait", "db")
    dst.dc("build", "api", "worker")
    client = tenant(src, "recovery", 321)
    owner = src.sql("select id from applications where name='recovery'")
    admin = ["exec", "-T", "api", "/relay-admin"]
    retired, old = src.dc(*admin, "issue", owner).split()
    src.dc(*admin, "revoke", retired)

    dead = client.api("demo.fail", "failed", maximum=1)
    src.wait(lambda: src.history(dead) == ["failed"])
    active, expired = [client.api("demo.wait", key, {"duration": "8s"}) for key in ("active", "expired")]
    src.wait(lambda: all(src.history(job) == ["running"] for job in (active, expired)))
    src.dc("kill", "-s", "SIGKILL", "worker")
    pending = dict(type="demo.noop", idempotency_key="pending", payload={})
    code, job = request(client, "jobs", pending)
    assert code == 201
    code, delayed = request(client, "jobs", dict(pending, idempotency_key="later", delay_seconds=30))
    assert code == 201
    code, schedule = request(client, "schedules", dict(name="restore", cron="0 0 * * *", type="demo.noop", payload={}))
    assert code == 201
    chain=[active]
    for i in range(4):
        code,step=request(client,"jobs",dict(pending,idempotency_key=f"child-{i}",predecessor_id=chain[-1]))
        assert code==201
        chain.append(step["id"])
    assert request(client,"jobs/"+chain[-1]+"/dependencies")[1]["lineage"][-1]["eligibility"]=="dependency"
    src.dc("stop", "api")
    src.sql(f"""update jobs set lease_expires_at=now() where id='{expired}';
        update schedules set next_run=now()-interval '2 hours';""")
    before = fingerprint(src)
    start = time.monotonic()
    with tempfile.TemporaryFile() as archive:
        subprocess.run(src.compose + ["exec", "-T", "db", "pg_dump", "-U", "relay", "-Fc", "relay"],
                       cwd=ROOT, env=src.env, stdout=archive, check=True)
        dumped = time.monotonic()
        size = archive.tell()
        archive.seek(0)
        subprocess.run(dst.compose + ["exec", "-T", "db", "pg_restore", "-U", "relay",
                       "--exit-on-error", "--single-transaction", "-d", "relay"],
                       cwd=ROOT, env=dst.env, stdin=archive, check=True)
    restored = time.monotonic()
    assert before == fingerprint(dst)
    print(f"{size} bytes, dump {dumped-start:.3f}s, restore {restored-dumped:.3f}s", flush=True)
    dst.dc("up", "-d", "--wait", "api", "worker")
    client.base = "http://" + dst.dc("port", "api", "8080")
    assert dst.sql(f"select lease_expires_at>now() from jobs where id='{active}'") == "t"
    assert dst.history(active) == ["running"]
    code, replay = request(client, "jobs", pending)
    assert code == 200 and replay["id"] == job["id"]
    assert request(client, "jobs", dict(pending, payload={"changed": True}))[0] == 409
    current_key=client.env["RELAY_API_KEY"]
    client.env["RELAY_API_KEY"] = old
    assert request(client, "jobs")[0] == 401
    dst.wait(lambda: dst.history(active) == ["expired", "succeeded"], seconds=90)
    dst.wait(lambda: dst.history(chain[-1])==["succeeded"],seconds=15)
    assert all(dst.history(step)==["succeeded"] for step in chain[1:])
    assert dst.sql("""SELECT count(*) FROM jobs c JOIN jobs p ON c.predecessor_id=p.id
        JOIN job_attempts a ON a.job_id=c.id WHERE a.started_at>=p.completed_at""")=="4"
    client.env["RELAY_API_KEY"]=current_key
    # Preserve the predecessor on replay after the entire restored chain drains.
    linked=dict(pending,idempotency_key="child-3",predecessor_id=chain[-2])
    code,replayed=request(client,"jobs",linked)
    assert code==200 and replayed["id"]==chain[-1]
    assert request(client,"jobs",dict(linked,predecessor_id=chain[0]))[0]==409
    assert dst.history(expired) == ["expired", "succeeded"]
    assert dst.history(job["id"]) == ["succeeded"]
    assert dst.history(delayed["id"]) == ["succeeded"]
    assert dst.sql(f"select started_at>=created_at+interval '30 seconds' from jobs join job_attempts on id=job_id where id='{delayed['id']}'") == "t"
    assert dst.sql(f"select count(*) from jobs where schedule_id='{schedule['id']}' and state='succeeded'") == "1"
    assert dst.sql(f"select state from jobs where id='{dead}'") == "dead"
    assert dst.history(dead) == ["failed"]
    print(f"PASS after {time.monotonic()-start:.2f}s including lease expiry and handler execution")


if __name__ == "__main__":
    source, target = Lab(), Lab()
    try:
        drill(source, target)
    finally:
        for lab in (source, target):
            lab.dc("down", "--volumes")
