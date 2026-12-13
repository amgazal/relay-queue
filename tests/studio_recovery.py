"""Explicit opt-in disruption of only the local relay-studio Compose project."""
import json
from pathlib import Path
import os
import subprocess
import sys
import time
import urllib.request

if sys.argv[1:] != ["--local-studio"] or os.environ.get("DOCKER_HOST"):
    raise SystemExit("Run with --local-studio and a local Docker context")
if not subprocess.check_output(["docker","context","inspect","--format","{{.Endpoints.docker.Host}}"],text=True).startswith("unix://"):
    raise SystemExit("Local socket required")
for name in ("worker","console","api","reports"):
    labels=subprocess.check_output(["docker","inspect","--format",
        '{{index .Config.Labels "com.docker.compose.project"}} {{index .Config.Labels "com.docker.compose.service"}}',
        f"relay-studio-{name}-1"],text=True).strip()
    if labels != "relay-studio "+name:
        raise SystemExit("Wrong local fixture")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args):
        return None


http=urllib.request.build_opener(urllib.request.ProxyHandler({}),NoRedirect())
def get(port,path,token):
    request=urllib.request.Request(f"http://127.0.0.1:{port}/"+path,
        headers={"X-Relay-UI":"1","Authorization":"Bearer "+Path(".local/"+token).read_text().strip()})
    with http.open(request,timeout=4) as response:
        return json.load(response)


def ready(condition):
    for _ in range(40):
        try:
            if condition():
                return
        except OSError:
            pass
        time.sleep(.5)
    raise TimeoutError("Studio did not recover")


def workers():
    return {w["id"]:w["state"] for w in get(4180,"observer","observer")["workers"]}


def reporting():
    return {key for key,value in workers().items() if value=="reporting"}


def docker(op,name):
    subprocess.run(["docker",op,"relay-studio-"+name+"-1"],check=True)


ready(lambda:len(reporting())==2)
for operation,state in [("stop","stopped"),("kill","stale")]:
    prior=reporting()
    try:
        docker(operation,"worker")
        ready(lambda:len(prior & reporting())==1)
        missing,=prior-reporting()
        assert workers()[missing]==state
    finally:
        docker("start","worker")
    ready(lambda:len(reporting())==2 and len(reporting()-prior)==1)
try:
    docker("stop","console")
    env=dict(os.environ,RELAY_API_KEY_FILE=".local/sandbox",RELAY_URL="http://127.0.0.1:8180")
    env.pop("RELAY_API_KEY",None)
    job=json.loads(subprocess.check_output(["./relay","submit","demo.sleep","--json"],env=env))
    for _ in range(4):
        job=json.loads(subprocess.check_output(["./relay","submit","demo.sleep","--after",job["id"],"--json"],env=env))
    ready(lambda:get(8180,"v1/jobs/"+job["id"],"sandbox")["status"]=="succeeded")
    assert len(get(8180,"v1/jobs/"+job["id"]+"/dependencies","sandbox")["lineage"])==5
finally:
    docker("start","console")
ready(lambda:get(4180,"v1/jobs/"+job["id"],"sandbox")["status"]=="succeeded")
print("Worker probe and independent job completion during console outage passed")
