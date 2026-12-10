"""Attribute enqueue-only work to normalized SQL on two local revisions."""
import argparse
import json
from pathlib import Path
import tempfile
import run
from run import Lab, percentile


def profile(root, override):
    run.ROOT = root.resolve()
    lab = Lab()
    lab.compose.extend(["-f",override])
    try:
        lab.dc("up","--build","--wait","-d","api")
        lab.base = "http://"+lab.dc("port","api","8080")
        lab.sql("create extension pg_stat_statements")
        lab.load("warm",200,"demo.noop")
        trials=[]
        for i in range(2):
            lab.sql("select pg_stat_statements_reset()")
            rows=lab.load(f"trial{i}",2000,"demo.noop")
            span=(max(r[4] for r in rows)-min(r[4]-r[3] for r in rows))/1000
            statements=json.loads(lab.sql("""select json_agg(row_to_json(q)) from (
              select left(query,160) as statement,calls,round(total_exec_time::numeric,2) as execution_ms,
                shared_blks_hit,shared_blks_read from pg_stat_statements
              where calls>=100 and dbid=(select oid from pg_database where datname=current_database())
              order by total_exec_time desc) q"""))
            trials.append(dict(admissions_s=round(2000/span,1),enqueue_p99_ms=percentile([r[3] for r in rows if r[1]==201],.99),
                               statements=statements))
        owned = lab.sql("select to_regclass('applications') is not null")=="t"
        params = "text,uuid" if owned else "text"
        scope = " and application_id=$2" if owned else ""
        values = "'trial1-70'" + (",'00000000-0000-0000-0000-000000000000'" if owned else "")
        # Reproduce a parameterized replay lookup without regenerating the returned JSON.
        statement = (f"set plan_cache_mode=force_generic_plan; prepare replay({params}) as select id,kind,payload,state "
                     f"from jobs where idempotency_key=$1{scope}; explain(analyze,buffers) execute replay({values});")
        before = lab.sql(statement)
        lab.sql("analyze jobs")
        after = lab.sql(statement)
        return {"commit":run.command(["git","rev-parse","HEAD"]),"trials":trials,
                "replay_plan_before_analyze":before,"replay_plan_after_analyze":after}
    finally:
        lab.dc("down","--volumes")


if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("historical",type=Path)
    p.add_argument("--output",required=True,type=Path)
    a=p.parse_args()
    current=run.ROOT
    with tempfile.NamedTemporaryFile(mode="w",suffix=".yaml") as f:
        f.write("services:\n  db:\n    command: [postgres, -c, shared_preload_libraries=pg_stat_statements]\n")
        f.flush()
        result=[profile(root,f.name) for root in [a.historical,current]]
    a.output.write_text(json.dumps(result,indent=2)+"\n")
