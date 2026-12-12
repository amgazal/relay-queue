"""Test production settings and separate runtime logins on local TLS PostgreSQL."""
import secrets
from pathlib import Path
import tempfile
import json

from run import Lab, ROOT
from sustained_mixed import request


def check(lab, directory):
    lab.dc("up", "-d", "--wait", "db")
    lab.dc("run", "--rm", "--no-deps", "migrate")
    lab.dc("exec", "-T", "-u", "postgres", "db", "sh", "-ec", """
        cd "$PGDATA"
        umask 077
        openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=db \\
          -addext subjectAltName=DNS:db -keyout server.key -out server.crt
    """)
    lab.sql("ALTER SYSTEM SET ssl='on'; SELECT pg_reload_conf();")
    cert = directory / "db.crt"
    cert.write_text(lab.dc("exec", "-T", "db", "sh", "-c", 'cat "$PGDATA/server.crt"')+"\n")
    lab.sql("CREATE ROLE relay_api; CREATE ROLE relay_worker;")
    lab.sql((ROOT/"ops/runtime-grants.sql").read_text())
    services = {}
    for role in ("api", "worker"):
        password = secrets.token_hex(24)
        lab.sql(f"CREATE ROLE test_{role} LOGIN PASSWORD '{password}' IN ROLE relay_{role};")
        services[role] = dict(volumes=[f"{cert}:/db.crt:ro"], environment=dict(
            RELAY_ENV="production", RELAY_API_KEY="", PGUSER="test_"+role,
            PGPASSWORD=password, RELAY_WEBHOOK_DESTINATIONS="",
            RELAY_DATABASE_URL="postgres://db/relay?sslmode=verify-full&sslrootcert=/db.crt&pool_max_conns=4"))
    override = directory / "runtime.json"
    override.write_text(json.dumps(dict(services=services)))
    lab.compose.extend(["-f", str(override)])
    lab.dc("up", "--build", "-d", "--wait", "api", "worker")
    lab.base = "http://" + lab.dc("port", "api", "8080")
    # The operator runs separately. Never give an API replica the issuance login.
    def admin(*args):
        return lab.dc("run", "--rm", "--no-deps", "-e", "PGUSER=relay", "-e", "PGPASSWORD",
                      "--entrypoint", "/relay-admin", "api", *args)
    lab.env["PGPASSWORD"] = lab.env["POSTGRES_PASSWORD"]
    owner = admin("create", "runtime")
    ident, key = admin("issue", owner).split()
    lab.env["RELAY_API_KEY"] = key
    job = lab.api("demo.noop", "one")
    lab.wait(lambda: lab.history(job) == ["succeeded"], seconds=15)
    assert request(lab, "jobs/"+job)[0] == 200
    code, schedule = request(lab, "schedules", dict(name="runtime",cron="0 0 * * *",type="demo.noop",payload={}))
    assert code == 201
    lab.sql("update schedules set next_run=now()")
    lab.wait(lambda: lab.sql(f"select state from jobs where schedule_id='{schedule['id']}'")=="succeeded", seconds=15)
    assert lab.sql("""select count(distinct usename) from pg_stat_activity join pg_stat_ssl using(pid)
        where usename in ('test_api','test_worker') and ssl""")=="2"
    assert lab.sql("""select has_table_privilege('test_worker','application_keys','SELECT')
        or has_table_privilege('test_api','application_keys','INSERT')
        or has_table_privilege('test_api','jobs','DELETE')""")=="f"
    admin("revoke", ident)
    assert request(lab, "jobs")[0] == 401
    logs = lab.dc("logs", "api", "worker")
    for secret in [key, lab.env["PGPASSWORD"], *(s["environment"]["PGPASSWORD"] for s in services.values())]:
        assert secret not in logs
    print("PASS local TLS, runtime grants, admission, scheduling, execution, revocation and log checks")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        lab = Lab()
        try:
            check(lab, Path(tmp))
        finally:
            lab.dc("down", "--volumes")
