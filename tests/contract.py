"""Route parity and response shapes on the isolated local studio."""
import json
from pathlib import Path
import re
import urllib.request
import urllib.error

spec=json.loads(Path("docs/openapi.json").read_text())
schemas=spec["components"]["schemas"]
routes={(p,m.lower()) for m,p in re.findall(r'handle\("([A-Z]+) (/[^{"]*(?:\{id\}[^"]*)?)"',Path("internal/api/api.go").read_text())}
assert routes=={(path,verb) for path,methods in spec["paths"].items() for verb in methods}, routes
def validate(value,s):
    if "$ref" in s:
        return validate(value,schemas[s["$ref"].split("/")[-1]])
    if "type" in s:
        t=s["type"]
        types=t if isinstance(t,list) else [t]
        assert any({ "string":type(value)==str,"integer":type(value)==int,"number":type(value) in (int,float),
          "array":type(value)==list,"object":type(value)==dict,"boolean":type(value)==bool,"null":value is None
        }[k] for k in types), (type(value),types)
    if "enum" in s: assert value in s["enum"]
    if "properties" in s:
        assert set(s.get("required",[]))<=value.keys()
        for k,v in value.items():
            assert k in s["properties"], k
            validate(v,s["properties"][k])
    if "items" in s and value is not None:
        for v in value:validate(v,s["items"])

class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,*args):
        return None

client=urllib.request.build_opener(urllib.request.ProxyHandler({}),NoRedirect())
def check(path,method="get",body=None,ident="",code=200):
    req=urllib.request.Request("http://127.0.0.1:8180"+path.replace("{id}",ident),
        method=method.upper(),data=json.dumps(body).encode() if body else None,
        headers={"Authorization":"Bearer "+Path(".local/observer" if path.startswith("/observer") else ".local/sandbox").read_text(),"Content-Type":"application/json"})
    try:
        response=client.open(req,timeout=6)
    except urllib.error.HTTPError as err:
        response=err
    assert response.status==code, (method,path,response.status)
    data=json.load(response)
    validate(data,spec["paths"][path][method]["responses"][str(code)]["content"]["application/json"]["schema"])
    return data

jobs="/v1/jobs"
item=jobs+"/{id}"
schedules="/v1/schedules"
one=schedules+"/{id}"
for path in ["/healthz","/readyz","/v1/stats","/v1/overview",jobs,schedules]:check(path)
job=check(jobs,"post",dict(type="demo.sleep",payload={},delay_seconds=60),code=201)["id"]
check(item,ident=job)
dependent=check(jobs,"post",dict(type="demo.sleep",payload={},predecessor_id=job),code=201)
assert check(item+"/dependencies",ident=job)["children"][0]["id"]==dependent["id"]
assert check(item+"/dependencies",ident=dependent["id"])["lineage"][-1]["eligibility"]=="dependency"
inventory=check("/v1/recovery")
assert inventory["total"]>=1
# Owner-scoped filters cannot turn a known foreign UUID into a graph lookup.
for name,n in [("sandbox",1),("reports",0)]:
    req=urllib.request.Request("http://127.0.0.1:8180/v1/recovery?blocker="+job,
        headers={"Authorization":"Bearer "+Path(".local/"+name).read_text().strip()})
    with client.open(req,timeout=6) as response:
        filtered=json.load(response)
        assert filtered["total"]==len(filtered["jobs"])==n
        if n:
            assert filtered["jobs"][0]["reason"]=="waiting"
            assert filtered["jobs"][0]["id"]==dependent["id"]
check("/observer/retention")
check(item+"/cancel","post",ident=dependent["id"])
check(item+"/cancel","post",ident=job)
check(item+"/attempts",ident=job)
check(item+"/retry","post",ident=job,code=409)
sid=check(schedules,"post",dict(name="Contract test",type="demo.sleep",payload={},cron="0 0 1 1 *"),code=201)["id"]
check(one,ident=sid)
check(one,"patch",dict(cron="0 0 1 2 *"),sid)
check(one,"delete",ident=sid)
check(one+"/resume","post",ident=sid)
check(one,"delete",ident=sid)
for path in ["/v1/audit","/observer","/observer/audit"]:check(path)
print(len(routes),"public operations matched, studio response shapes passed")
