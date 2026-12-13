"""Local-only studio. No user-supplied endpoints, SQL, volumes or project names."""
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import urllib.request
import uuid

root = Path(__file__).resolve().parents[2]
os.chdir(root)
os.umask(0o077)
state = root / ".local"
state.mkdir(exist_ok=True)
if state.is_symlink():
    raise SystemExit("Refusing linked state directory")
state.chmod(0o700)


def secret(name):
    path = state/name
    if not path.exists():
        path.write_text(secrets.token_hex(32))
    return path.read_text().strip()


if not subprocess.check_output(["docker","context","inspect","--format","{{.Endpoints.docker.Host}}"],
                               text=True).strip().startswith("unix://") or os.environ.get("DOCKER_HOST"):
    raise SystemExit("Select a local Unix socket Docker context and unset DOCKER_HOST")
env = dict(os.environ, POSTGRES_USER="relay", POSTGRES_DB="relay", POSTGRES_PORT="0",
           POSTGRES_PASSWORD=secret("postgres"), RELAY_API_PORT="8180", RELAY_API_KEY="",
           LOCAL_OBSERVER=secret("observer"), REPORT_SECRET=secret("signing"),
           RELAY_WORKER_METRICS_ADDR=":9092", RELAY_QUEUES="default,reports",
           RELAY_LEASE="8s", RELAY_REAP_INTERVAL="500ms", RELAY_WEBHOOK_DESTINATIONS="{}")
compose = ["docker","compose","-p","relay-studio","--env-file","/dev/null",
           "-f","compose.yaml","-f","ops/local/compose.yaml"]


def dc(*args, capture=False):
    return subprocess.run(compose+list(args),env=env,check=True,text=True,
                          stdout=subprocess.PIPE if capture else None).stdout


def provision(name):
    path = state/name
    if not path.exists():
        admin = ["exec","-T","api","/relay-admin"]
        app = dc(*admin,"create",name,capture=True).strip()
        key = dc(*admin,"issue",app,capture=True).split()[1]
        (state/(name+".id")).write_text(app)
        path.write_text(key)
    return (state/(name+".id")).read_text(), path.read_text()


action = sys.argv[1]
if action == "down":
    dc("down")
elif action == "logs":
    dc("logs","--tail","60","api","worker","console","reports")
elif action == "seed":
    # Only the loopback port of our own running Compose container. Never follow redirects.
    if dc("port","api","8080",capture=True).strip() != "127.0.0.1:8180":
        raise SystemExit("Start the isolated studio first")
    class Local(urllib.request.HTTPRedirectHandler):
        def redirect_request(self,*args):
            return None
    client = urllib.request.build_opener(urllib.request.ProxyHandler({}),Local())
    for i in range(28):
        kind = ["demo.noop","demo.sleep","demo.wait","demo.fail"][i%4]
        data = dict(type=kind,payload={"duration":"1s"},max_attempts=2,
                    idempotency_key=str(uuid.uuid4()),delay_seconds=600 if i%7==0 else 0)
        request = urllib.request.Request("http://127.0.0.1:8180/v1/jobs",json.dumps(data).encode(),
            {"Authorization":"Bearer "+(state/"sandbox").read_text(),"Content-Type":"application/json"})
        with client.open(request,timeout=5) as response:
            assert response.status == 201
elif action in ("studio","reports","core"):
    dc("up","--build","-d","--wait","api")
    provision("sandbox")
    app,key = provision("reports")
    env.update(REPORT_KEY=key,RELAY_WEBHOOK_DESTINATIONS=json.dumps({app+"/generate":{
        "url":"https://reports.test:8443/events","secret":env["REPORT_SECRET"]}}))
    dc("up","--build","-d","--wait","--scale","worker=2","worker")
    if action != "core":
        dc("up","-d","--force-recreate", "console" if action=="studio" else "reports")
    print("API http://127.0.0.1:8180 • local keys in .local/sandbox and .local/observer")
else:
    raise SystemExit("Use studio, core, reports, logs, seed or down")
