"""Test production settings and separate runtime logins on local TLS PostgreSQL."""
import argparse
import secrets
import subprocess
import csv
import io
import uuid
import urllib.request
from pathlib import Path
import tempfile
import json

from run import Lab, ROOT, command
from sustained_mixed import request


def check(lab, directory, release):
    lab.dc("up", "-d", "--wait", "db")
    if release:
        lab.sql((ROOT/"ops/staging/bootstrap.sql").read_text())
        # Set only inside the disposable cluster so the lab's SQL assertions use the same schema.
        lab.sql("ALTER ROLE relay SET search_path=relay_data")
        lab.dc("run","--rm","--no-deps","-v",str(ROOT/"ops")+":/ops:ro","migrate",
               "psql","-X","-v","ON_ERROR_STOP=1","-f","/migrations/apply.psql","-f","/ops/staging/grants.sql")
    else:
        lab.dc("run","--rm","--no-deps","migrate")
    lab.dc("exec", "-T", "-u", "postgres", "db", "sh", "-ec", """
        cd "$PGDATA"
        umask 077
        openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=db \\
          -addext subjectAltName=DNS:db -keyout server.key -out server.crt
    """)
    lab.sql("ALTER SYSTEM SET ssl='on'; SELECT pg_reload_conf();")
    cert = directory / "db.crt"
    cert.write_text(lab.dc("exec", "-T", "db", "sh", "-c", 'cat "$PGDATA/server.crt"')+"\n")
    cert.chmod(0o444)  # Public test certificate must be readable by UID 65532.
    if not release:
        lab.sql("CREATE ROLE relay_api; CREATE ROLE relay_worker;")
        lab.sql((ROOT/"ops/runtime-grants.sql").read_text())
    services = {}
    for role in ("api", "worker"):
        password = secrets.token_hex(24)
        if release:
            lab.sql(f"ALTER ROLE relay_{role}_v1 PASSWORD '{password}'")
        else:
            lab.sql(f"CREATE ROLE test_{role} LOGIN PASSWORD '{password}' IN ROLE relay_{role};")
        services[role] = dict(volumes=[f"{cert}:/db.crt:ro"], environment=dict(
            RELAY_ENV="production", RELAY_API_KEY="", RELAY_QUEUES="default,canary", PGUSER=f"relay_{role}_v1" if release else "test_"+role,
            PGPASSWORD=password, RELAY_WEBHOOK_DESTINATIONS="",
            RELAY_DATABASE_URL="postgres://db/relay?sslmode=verify-full&sslrootcert=/db.crt&pool_max_conns=4"))
    override = directory / "runtime.json"
    override.write_text(json.dumps(dict(services=services)))
    lab.compose.extend(["-f", str(override)])
    lab.dc("up", "--build", "-d", "--wait", "api", "worker")
    lab.base = "http://" + lab.dc("port", "api", "8080")
    operator_password=secrets.token_hex(24)
    if release:
        lab.sql(f"ALTER ROLE relay_operator_v1 PASSWORD '{operator_password}'")
    # The operator runs separately. Never give an API replica the issuance login.
    def admin(*args):
        if release:
            return command(["docker","run","--rm","--network",lab.project+"_default",
                "-v",str(cert)+":/db.crt:ro","-e","RELAY_DATABASE_URL","-e","PGPASSWORD",
                "relay-operator:check", *args],dict(lab.env,PGPASSWORD=operator_password,
                    RELAY_DATABASE_URL="postgres://relay_operator_v1@db/relay?sslmode=verify-full&sslrootcert=/db.crt"))
        return lab.dc("run", "--rm", "--no-deps", "-e", "PGUSER=relay", "-e", "PGPASSWORD",
                      "--entrypoint", "/relay-admin", "api", *args)
    lab.env["PGPASSWORD"] = lab.env["POSTGRES_PASSWORD"]
    owner = admin("create", "runtime")
    ident, key = admin("issue", owner).split()
    lab.env["RELAY_API_KEY"] = key
    admin("policy",owner,"--concurrency","2","--priority","100","--queues","default,canary")
    assert request(lab,"overview")[1]["max_concurrent"]==2
    assert request(lab,"audit?action=application.policy")[1]["events"][0]["resulting"]["priority"]==100
    assert request(lab,"jobs",dict(type="demo.noop",priority=101,payload={}))[0]==403
    lab.wait(lambda: lab.sql("SELECT count(*) FROM worker_instances WHERE status='reporting'")=="1",15)
    job = lab.api("demo.noop", "one")
    lab.wait(lambda: lab.history(job) == ["succeeded"], seconds=15)
    assert request(lab, "jobs/"+job)[0] == 200
    code,child=request(lab,"jobs",dict(type="demo.noop",payload={},predecessor_id=job))
    assert code==201
    lab.wait(lambda: lab.history(child["id"])==["succeeded"],15)
    assert request(lab,"jobs/"+job+"/dependencies")[1]["children"][0]["id"]==child["id"]
    code, schedule = request(lab, "schedules", dict(name="runtime",cron="0 0 * * *",type="demo.noop",payload={}))
    assert code == 201
    lab.sql("update schedules set next_run=now()")
    lab.wait(lambda: lab.sql(f"select state from jobs where schedule_id='{schedule['id']}'")=="succeeded", seconds=15)
    api_user,worker_user=[services[k]["environment"]["PGUSER"] for k in ("api","worker")]
    if release:
        assert lab.sql("""select has_table_privilege('relay_operator_v1','jobs','SELECT')
            or has_column_privilege('relay_operator_v1','application_keys','digest','SELECT')""")=="f"
    assert lab.sql(f"""select count(distinct usename) from pg_stat_activity join pg_stat_ssl using(pid)
        where usename in ('{api_user}','{worker_user}') and ssl""")=="2"
    assert lab.sql(f"""select has_table_privilege('{worker_user}','application_keys','SELECT')
        or has_table_privilege('{api_user}','application_keys','INSERT')
        or has_table_privilege('{api_user}','management_events','INSERT,UPDATE,DELETE')
        or has_table_privilege('{worker_user}','management_events','INSERT,UPDATE,DELETE')
        or has_column_privilege('{api_user}','applications','max_concurrent','UPDATE')
        or has_column_privilege('{worker_user}','applications','max_concurrent','UPDATE')
        or has_table_privilege('{api_user}','jobs','DELETE')""")=="f"
    if release:
        # Same network and login as the successful create, with broken trust or hostname.
        for host,ca in (("db",""),(lab.project+"-db-1","&sslrootcert=/db.crt")):
            url=f"postgres://relay_operator_v1@{host}/relay?sslmode=verify-full{ca}"
            rejection=subprocess.run(["docker","run","--rm","--network",lab.project+"_default",
                "-v",str(cert)+":/db.crt:ro","-e","RELAY_DATABASE_URL","-e","PGPASSWORD",
                "relay-operator:check","create","must-be-rejected"],timeout=20,capture_output=True,
                env=dict(lab.env,PGPASSWORD=operator_password,RELAY_DATABASE_URL=url))
            assert rejection.returncode==1 and b"administrative operation failed" in rejection.stderr
            assert operator_password.encode() not in rejection.stderr
        assert lab.sql("select count(*) from applications where name='must-be-rejected'")=="0"
        print("PASS untrusted CA and mismatched PostgreSQL hostname rejected")
        second=admin("create","independent canary")
        _,other=admin("issue",second).split()
        check_generator(lab,key,other)
    admin("revoke", ident)
    assert request(lab, "jobs")[0] == 401
    logs = lab.dc("logs", "api", "worker")
    for secret in [key, lab.env["PGPASSWORD"], *(s["environment"]["PGPASSWORD"] for s in services.values())]:
        assert secret not in logs
    if release:
        lab.env["RELAY_API_KEY"] = other
        release_check(lab, directory, services, cert)
    print("PASS local TLS, runtime grants, admission, scheduling, execution, revocation and log checks")


def check_generator(lab,first,second):
    env=dict(lab.env,STAGING_RELAY_ORIGIN=lab.base,APPROVED_LOAD_ORIGIN=lab.base,
             STAGING_KEY_A=first,STAGING_KEY_B=second)
    ledger=command(["node","benchmarks/staging.mjs"],env)
    rows=list(csv.DictReader(io.StringIO(ledger)))
    assert {r["tenant"] for r in rows}=={"A","B"}
    run=str(uuid.UUID(rows[0]["key"][:36]))
    lab.wait(lambda: int(lab.sql(f"select count(*) from jobs where starts_with(idempotency_key,'{run}-') and state='succeeded'"))==len(rows),15)
    # Use psql's actual client-side CSV import in the throwaway container.
    lab.dc("exec","-T","db","mkdir","-m","700","/tmp/reconcile")
    command(lab.compose+["exec","-T","db","sh","-ec","cat > /tmp/reconcile/accepted.csv"],
            lab.env,ledger+"\n")
    report=command(lab.compose+["exec","-T","-w","/tmp/reconcile","db","psql","-XqAt","-U","relay","-v","run="+run],
                   lab.env,(ROOT/"ops/staging/reconcile.sql").read_text())
    summary=[line.split("|") for line in report.splitlines()]
    assert len(summary)==2
    for tenant,accepted,completed,missing,dead,*_ in summary:
        assert int(accepted)==sum(r["tenant"]==tenant for r in rows)
        assert accepted==completed and missing==dead=="0"
    print("PASS local SDK generator and two-tenant SQL reconciliation")


def release_check(lab, directory, services, cert):
    # Tests use a private temporary directory and disposable credentials.
    # Docker Desktop and Linux bind mounts must permit UID 65532 to read files.
    secrets_dir=directory/"secrets"
    secrets_dir.mkdir(mode=0o700)
    for name,settings in services.items():
        password=settings["environment"]["PGPASSWORD"]
        (secrets_dir/(name+"_url")).write_text(
            f"postgres://relay_{name}_v1:{password}@db/relay?sslmode=verify-full&sslrootcert=/run/secrets/db_ca&pool_max_conns=4")
    (secrets_dir/"destinations").write_text("{}")
    (secrets_dir/"db_ca").write_bytes(cert.read_bytes())
    for path in secrets_dir.iterdir():
        path.chmod(0o444)
    overlay=directory/"network.json"
    overlay.write_text(json.dumps({"networks":{"default":{"external":True,"name":lab.project+"_default"}}}))
    env=dict(lab.env,SECRET_DIR=str(secrets_dir),API_PORT="0",RELAY_QUEUES="notifications")
    args=["docker","compose","--env-file","/dev/null","-p",lab.project+"-release",
          "-f","ops/staging/compose.yaml","-f",str(overlay)]
    def dc(*parts):
        return command(args+list(parts),env)
    lab.dc("stop","api","worker")
    try:
        dc("up","-d","--wait","--wait-timeout","60")
        # Compose can stringify a transiently absent binding as "invalid IP".
        # Use the engine's actual mapping and verify loopback before sending a bearer.
        ports=json.loads(command(["docker","inspect","--format","{{json .NetworkSettings.Ports}}",dc("ps","-q","api")]))
        binding,=ports["8080/tcp"]
        if binding["HostIp"]!="127.0.0.1":
            raise RuntimeError("Expected a loopback-only API")
        base="http://127.0.0.1:"+str(int(binding["HostPort"]))
        with urllib.request.urlopen(base+"/readyz",timeout=3) as res:
            assert res.status==200
        lab.base = base
        assert request(lab, "jobs")[0] == 200
        assert request(lab, "jobs", {"type":"demo.noop","payload":{}})[0] == 400
        assert request(lab, "schedules", {"name":"blocked","cron":"* * * * *",
                                        "type":"demo.noop","payload":{}})[0] == 400
        for worker in ("worker-a","worker-b"):
            dc("exec","-T",worker,"/relay-worker","ready")
        assert lab.sql("""select count(distinct pid)>=3 from pg_stat_activity join pg_stat_ssl using(pid)
            where usename in ('relay_api_v1','relay_worker_v1') and ssl""")=="t"
        for target in ("api","worker-a","worker-b"):
            assert all(settings["environment"]["PGPASSWORD"] not in dc("logs",target)
                       for settings in services.values())
        print("PASS hosted containers, mounted secrets, TLS and two worker probes")
    finally:
        dc("down")


if __name__ == "__main__":
    parser=argparse.ArgumentParser()
    parser.add_argument("--release",action="store_true")
    args=parser.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        lab = Lab()
        try:
            check(lab, Path(tmp), args.release)
        finally:
            lab.dc("down", "--volumes")
