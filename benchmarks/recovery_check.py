"""Exercise live fleet gauges, tenant filters and single-job cancellation."""
import urllib.request
from mixed import tenant
from run import Lab
from sustained_mixed import request
from workflows import submit


def check(lab):
    lab.dc("up", "--build", "-d", "--wait")
    lab.base = "http://" + lab.dc("port", "api", "8080")
    client = tenant(lab, "held", 100)
    other = tenant(lab, "other", 100)
    dead = submit(client, "dead", kind="demo.fail", max_attempts=1)
    stopped = submit(client, "stop", delay_seconds=600)
    first = submit(client, "first", dead)
    second = submit(client, "second", stopped)
    third = submit(client, "third", second)
    assert request(client, "jobs/"+stopped+"/cancel", {})[0] == 200
    lab.wait(lambda: lab.history(dead) == ["failed"])
    assert request(other, "recovery?blocker="+dead)[1]["total"] == 0
    assert request(client, "recovery?reason=dead")[1]["total"] == 1
    assert request(client, "recovery?reason=cancelled")[1]["total"] == 2

    def read():
        with urllib.request.urlopen(lab.urls(1)[0], timeout=5) as res:
            return dict(line.split() for line in res.read().decode().splitlines()
                        if line.startswith("relay_recovery_snapshot{"))

    values = read()
    for label, expected in [("held", 3), ("dead_parents", 1), ("cancelled_parents", 1),
                            ("parent_actions_1h", 1)]:
        assert int(values['relay_recovery_snapshot{measure="'+label+'"}']) == expected
    assert request(other, "jobs/"+first+"/cancel", {})[0] == 404
    for job in [first, second, third]:
        assert request(client, "jobs/"+job+"/cancel", {})[0] == 200
        assert lab.history(job) == []
    assert read()['relay_recovery_snapshot{measure="held"}'] == "0"
    assert request(client, "recovery")[1]["total"] == 0
    print("PASS scoped inventory, direct blocker gauges, actions and cancellations")


if __name__ == "__main__":
    lab = Lab()
    try:
        check(lab)
    finally:
        lab.dc("down", "--volumes", "--remove-orphans")
