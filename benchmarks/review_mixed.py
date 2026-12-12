"""Check and summarize the saved Phase 13 asymmetric trials.

The original harness verifies ID equality and the receiver effect in PostgreSQL
before writing a report. Those facts cannot be re-derived from aggregates.
"""
import json
import sys
from pathlib import Path


def check(ok, message):
    if not ok:
        raise ValueError(message)


def review(path):
    report = json.loads(path.read_text())
    trial, = report["scenarios"]
    control = trial["controls"]
    duration = trial["seconds"]
    check(trial["rates"] == [8, 1] and len(trial["results"]) == 2, "unexpected workload")
    check(control["disconnected"] > 0 and control["disconnect_to_ready_s"] > 0, "disconnect")
    check(control["crash_seconds"] > 0 and control["rolling_restarts"] == 2, "worker recovery")
    check(control["dead"] == ["failed", "failed"], "retry exhaustion")
    check(control["webhook"] == ["failed", "succeeded"], "webhook recovery")
    if duration < 1800:
        check(control["pause_to_ready_s"] >= 2, "missing API pause")
    rows = control["rows"]
    check(rows["scheduled"] >= 2 and rows["jobs"] == 9*duration + rows["scheduled"] + 3,
          "job totals do not cover direct admissions, schedules and three controls")
    print(path, duration, "seconds", control, "expired direct attempts", trial["expired_attempts"])
    for rate, result in zip(trial["rates"], trial["results"]):
        check(result["status"] == {"201": rate*duration}, "unexpected admission outcomes")
        print(rate, "jobs/s", result["status"], "completion/s", round(result["completion_s"], 3))
        for metric in ("enqueue_ms", "eligible_wait_ms", "e2e_ms"):
            values = result[metric]
            check(len(values) == 3 and 0 <= values[0] <= values[1] <= values[2], metric)
            print(metric, "p50/p95/p99", [round(q, 2) for q in values])
    samples = trial["samples"]
    print(len(samples), "samples, max connections", max(s["connections"] for s in samples),
          "max lock waiters", max(s["locks"] for s in samples))
    print("max acquired per process", max(p["relay_db_pool_acquired"] for s in samples
          for p in [s, *s["workers"]]), "API pool wait delta (s)",
          round(samples[-1]["relay_db_pool_wait_seconds_total"] -
                samples[0]["relay_db_pool_wait_seconds_total"], 4))
    for name in ("api-1", "worker-1", "worker-2", "db-1"):
        records = [r for s in samples for r in s["cpu_memory"] if r["Name"].endswith("-"+name)]
        check(len(records) == len(samples), "missing resource samples")
        print(name, "sampled peak CPU %", max(float(r["CPUPerc"].rstrip("%")) for r in records),
              "peak MiB", max(float(r["MemUsage"].split("MiB")[0]) for r in records))


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit("usage: python3 benchmarks/review_mixed.py benchmarks/phase13-*.json")
    for argument in sys.argv[1:]:
        review(Path(argument))
