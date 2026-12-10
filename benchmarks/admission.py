"""Isolate credential lookup and per-application admission policy on one Phase 9 stack."""
import argparse
import json
from pathlib import Path

from mixed import measure, tenant
from run import Lab


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    lab = Lab()
    try:
        lab.dc("up","--build","-d","--wait","--scale","worker=4")
        lab.base = "http://"+lab.dc("port","api","8080")
        issued = tenant(lab, "admission-profile", 0)
        measure(lab,"warm-legacy",100)
        measure(issued,"warm-issued",100)
        trials=[]
        for i, mode in enumerate(["legacy","issued","budget","budget","issued","legacy"]):
            budget = 10000 if mode=="budget" else 0
            lab.sql(f"update applications set submissions_per_minute={budget} where name='admission-profile'")
            result=measure(lab if mode=="legacy" else issued,f"profile-{i}",1000)
            trials.append(dict(mode=mode,budget=budget,**result))
        plans=lab.sql("""begin; analyze jobs; analyze application_keys;
          explain(analyze,buffers) select a.id from application_keys k join applications a on a.id=k.application_id
          where k.digest=decode(repeat('00',32),'hex') and k.revoked_at is null and a.status='active';
          explain(analyze,buffers) select count(*) from jobs where application_id=(select id from applications
          where name='admission-profile') and created_at>=statement_timestamp()-interval '1 minute';
          rollback;""")
        args.output.write_text(json.dumps({"jobs_per_trial":1000,"trials":trials,"plans":plans},indent=2)+"\n")
    finally:
        lab.dc("down","--volumes")


if __name__=="__main__":
    main()
