"""Run against a running local Compose stack with a worker consuming 'default'."""
import json
import subprocess
import time
from urllib import error, request


def compose(*args):
    return subprocess.check_output(["docker", "compose", *args], text=True).strip()


def admin(*args):
    return compose("exec", "-T", "api", "/relay-admin", *args)


def run():
    base = "http://" + compose("port", "api", "8080") + "/v1/jobs"

    def call(key, path="", body=None, expected=200):
        req = request.Request(base + path, headers={
            "Authorization": "Bearer " + key, "Content-Type": "application/json"},
            data=None if body is None else json.dumps(body).encode())
        try:
            response = request.urlopen(req, timeout=6)
        except error.HTTPError as exc:
            response = exc
        with response:
            assert response.status == expected, (path, response.status, expected)
            return json.load(response)

    def wait(key, job, state):
        for _ in range(150):
            result = call(key, "/" + job)
            if result["status"] == state:
                return result
            time.sleep(.2)
        raise RuntimeError("Timed out waiting for " + state)

    apps = []
    try:
        keys = []
        for name in ("Example A", "Example B"):
            apps.append(admin("create", name))
            _, key = admin("issue", apps[-1]).split()
            keys.append(key)
        body = {"type": "demo.noop", "payload": {}, "queue": "default",
                "idempotency_key": "same-business-event"}
        jobs = [call(key, body=body, expected=201)["id"] for key in keys]
        assert jobs[0] != jobs[1]
        for key, job in zip(keys, jobs):
            assert call(key, body=body)["id"] == job
            wait(key, job, "succeeded")
        call(keys[0], "/" + jobs[1], expected=404)
        failure = call(keys[0], body={"type": "demo.fail", "payload": {},
                                      "max_attempts": 2}, expected=201)
        assert wait(keys[0], failure["id"], "dead")["attempt_count"] == 2
        print("Two independent jobs succeeded. Cross-application access returned 404."
              " The failure reached dead after two attempts.")
    finally:
        for app in apps:
            admin("disable", app)


if __name__ == "__main__":
    run()
