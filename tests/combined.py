"""Run the pinned Resolve pilot with a second independent, synthetic workload.

Keep the canonical pilot and all its assertions intact. Insert test hooks into a
temporary Git archive, rejecting any unreviewed revision of the pilot.
"""
from concurrent.futures import ThreadPoolExecutor
import hashlib
import subprocess
import tempfile
import json
from pathlib import Path
import secrets
import sys
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[1]


def configure(env, compose, issue, owner):
    ledger, key = issue("Ledger")
    env.update(REPORT_KEY=key, REPORT_SECRET=secrets.token_hex(32),
               RELAY_QUEUES="notifications,reports", RELAY_CONCURRENCY="4")
    destinations = json.loads(env["RELAY_WEBHOOK_DESTINATIONS"])
    destinations[ledger+"/generate"] = dict(url="https://reports.test:8443/events",secret=env["REPORT_SECRET"])
    env["RELAY_WEBHOOK_DESTINATIONS"] = json.dumps(destinations)
    for app, queue, cap in [(ledger,"reports","3"), (owner,"notifications","1")]:
        compose("exec","-T","api","/relay-admin","policy",app,"--queues",queue,
                "--concurrency",cap,"--priority","0")


def burst(compose):
    compose("up","-d","--wait","reports")
    # Re-arm the pilot proxy's one-time lost response for the browser ticket.
    compose("restart","proxy")
    base = "http://"+compose("port","reports","4181")
    assert base.startswith("http://127.0.0.1:")
    time.sleep(2)

    def send(_):
        req = urllib.request.Request(base+"/request", b'{"mode":"immediate"}',
            {"Origin":"http://127.0.0.1:4181","Host":"127.0.0.1:4181","X-Reports":"1"})
        with urllib.request.urlopen(req,timeout=8) as response:
            assert response.status==201
            return json.load(response)["id"]

    def workflow(body=None):
        req=urllib.request.Request(base+("/workflow" if body else "/state"),
            json.dumps(body).encode() if body else None,
            {"Origin":"http://127.0.0.1:4181","Host":"127.0.0.1:4181","X-Reports":"1"})
        with urllib.request.urlopen(req,timeout=10) as response:
            return json.load(response)
    flow=workflow({"mode":"repair"})["id"]
    for _ in range(60):
        steps=workflow()["flows"][0]["steps"]
        if steps[2]["node"]["status"]=="dead":
            break
        time.sleep(.25)
    assert [s["node"]["eligibility"] for s in steps][-3:]==["dead","dependency","dependency"]
    with ThreadPoolExecutor(6) as pool:
        ids=set(pool.map(send,range(240)))
    assert len(ids)==240
    workflow({"mode":"resume","id":flow})


def verify(compose):
    def query(sql):
        return compose("exec","-T","db","psql","-XqAt","-U","relay","-c",sql)
    for _ in range(100):
        if query("SELECT count(*) FROM jobs WHERE queue_name='reports' AND state='succeeded'")=="245":
            break
        time.sleep(1)
    else:
        raise RuntimeError("Ledger failed to drain")
    report=json.loads(query("""WITH attempts AS (
      SELECT queue_name,started_at,finished_at,attempt_number,outcome,created_at
      FROM jobs JOIN job_attempts ON id=job_id WHERE kind='webhook.deliver'),
      edges AS (SELECT started_at AS t,1 AS d FROM attempts WHERE queue_name='reports'
        UNION ALL SELECT finished_at,-1 FROM attempts WHERE queue_name='reports'),
      slots AS (SELECT sum(d) OVER(ORDER BY t) AS n FROM edges)
      SELECT json_build_object('ledger_peak',(SELECT max(n) FROM slots),
        'tickets',json_agg(json_build_object('attempt',attempt_number,'outcome',outcome,
         'since_creation_ms',extract(epoch FROM started_at-created_at)*1000,
         'ledger_running',(SELECT count(*) FROM attempts l WHERE l.queue_name='reports'
           AND l.started_at<=a.started_at AND l.finished_at>a.started_at)) ORDER BY started_at))
      FROM attempts a WHERE queue_name='notifications'"""))
    report["csv_count"]=int(compose("exec","-T","reports","node","-e",
        """const db=new (require('node:sqlite').DatabaseSync)('/data/reports.db',{readOnly:true});
        console.log(db.prepare('SELECT count(*) n FROM reports').get().n)"""))
    report["recovered_steps"]=int(compose("exec","-T","reports","node","-e",
        """const db=new (require('node:sqlite').DatabaseSync)('/data/reports.db',{readOnly:true});
        for(const t of ['documents','exports','notices']) if(db.prepare('SELECT count(*) n FROM '+t).get().n!==1)process.exit(1);
        console.log(db.prepare('SELECT count(*) n FROM steps WHERE receipt IS NOT NULL').get().n)"""))
    assert report["recovered_steps"]==5
    print(report,flush=True)
    assert report["csv_count"]==240 and report["ledger_peak"]<=3
    assert any(t["ledger_running"] and t["attempt"]==1 for t in report["tickets"])
    assert report["tickets"][-1]["outcome"]=="succeeded" and report["tickets"][-1]["attempt"]>=2
    (ROOT/"benchmarks/phase17-combined.json").write_text(json.dumps(report,indent=2)+"\n")


if __name__=="__main__":
    resolve=Path(sys.argv[1]).resolve()
    checkout=tempfile.TemporaryDirectory()
    tree=Path(checkout.name)
    archive=subprocess.check_output(["git","-C",resolve,"archive","588d98bf7c2798a7050c768bbd72c0be04e4014e"])
    subprocess.run(["tar","-xf","-","-C",tree],input=archive,check=True)
    (tree/"node_modules").symlink_to(resolve/"node_modules",target_is_directory=True)
    pilot=tree/"tests/relay/pilot.py"
    # Keep the browser fixture alive through redelivery before afterAll deletes
    # the ticket. Verify the rendered acknowledgement again after the retry.
    requester=tree/"tests/relay/requester.ts"
    requester.write_text(requester.read_text().replace("  return reference;", """
  await expect.poll(async () => (await fetch("http://127.0.0.1:55882/metrics").then(r => r.text())))
    .toMatch(/resolve_relay_receiver_duplicates_total [1-9]/);
  await page.getByRole("button", {name: "Refresh", exact: true}).click();
  await expect(page.getByRole("status").filter({hasText:"Loading requests"})).toHaveCount(0);
  await expect(acknowledgement).toHaveCount(1);
  return reference;"""))
    raw=pilot.read_bytes()
    if hashlib.sha256(raw).hexdigest()!="3d48aea97e68dba05e9c7cbd64e1ae35d32c9c9f33354b33e14060947b6d5e96":
        raise SystemExit("Review the pilot hooks for this Resolve revision")
    script=raw.decode().replace("    def compose(", '    dc.extend(["-f",str(RELAY/"tests/combined.yaml")])\n    def compose(')
    script=script.replace("        passwords={}", "        configure(env,compose,issue,owner)\n        passwords={}")
    script=script.replace("                browser_env=", "                burst(compose)\n                browser_env=")
    script=script.replace("            finally:\n                publisher.terminate()", "                verify(compose)\n            finally:\n                publisher.terminate()")
    pilot.write_text("import sys\nsys.path.insert(0,"+repr(str(ROOT/"tests"))+")\nfrom combined import configure,burst,verify\n"+script)
    subprocess.run([sys.executable,"-B",pilot,ROOT,Path(sys.argv[2]).resolve(),"--restore"],cwd=tree,check=True)
