"""Summarize reports from run.py: median and range across trials, one line per version and workload."""
import json
from pathlib import Path
from statistics import median
import sys


def summarize(paths):
    groups = {}
    for path in paths:
        name = Path(path).stem.rsplit("-", 1)[0]
        for run in json.loads(Path(path).read_text())["runs"]:
            groups.setdefault((name, run["mode"], run["load_jobs"]), []).append(run)
    out = []
    for (name, mode, jobs), runs in groups.items():
        def of(pick):
            values = [pick(r) for r in runs]
            return [round(median(values), 2), round(min(values), 2), round(max(values), 2)]
        out.append(dict(version=name, workload=mode, jobs=jobs, trials=len(runs),
                        completed_per_second=of(lambda r: r["completion_rps"]),
                        admitted_per_second=of(lambda r: r["admitted_rps"]),
                        enqueue_p50_ms=of(lambda r: r["enqueue_ms"][0]), enqueue_p99_ms=of(lambda r: r["enqueue_ms"][2]),
                        end_to_end_p50_ms=of(lambda r: r["e2e_ms"][0]), end_to_end_p95_ms=of(lambda r: r["e2e_ms"][1]),
                        end_to_end_p99_ms=of(lambda r: r["e2e_ms"][2]), drain_s=of(lambda r: r["drain_s"]),
                        accepted=sum(r["accepted"] for r in runs), succeeded=sum(r["succeeded"] for r in runs),
                        dead=sum(r["dead"] for r in runs), expired=sum(r["expired"] for r in runs),
                        http_rejections=sum(r["http_rejections"] for r in runs),
                        peak_queued=max((s.get('relay_queue_depth{state="queued"}', 0) for r in runs for s in r["samples"]), default=0)))
    return out


if __name__ == "__main__":
    print(json.dumps(summarize(sys.argv[1:]), indent=1))
