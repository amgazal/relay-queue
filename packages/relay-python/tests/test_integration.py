"""Runs against a real Relay API chosen by RELAY_URL and RELAY_API_KEY."""

import os
import threading
import time
import unittest

from relay_queue import PermanentError, Relay, RelayError, Worker

relay = Relay(os.environ["RELAY_URL"], os.environ["RELAY_API_KEY"])
KIND = f"py.{time.time_ns()}"
FAST = dict(retry_initial_seconds=1, retry_max_seconds=1)


class WorkerTest(unittest.TestCase):
    def start(self, **options):
        worker = Worker(relay, **options)
        thread = threading.Thread(target=worker.run)
        self.addCleanup(lambda: (worker.stop(), thread.join(15), self.assertFalse(thread.is_alive())))
        return worker, thread

    def test_outcomes(self):
        worker, thread = self.start(concurrency=2)

        @worker.handler(f"{KIND}.add")
        def add(payload, job):
            return sum(payload)

        @worker.handler(f"{KIND}.flaky")
        def flaky(payload, job):
            if job.attempt == 1:
                raise ValueError("first try fails")

        @worker.handler(f"{KIND}.bad")
        def bad(payload, job):
            raise PermanentError("unsupported file")

        @worker.handler(f"{KIND}.nan")
        def nan(payload, job):
            return float("nan")

        thread.start()
        self.assertEqual(relay.wait(relay.submit(f"{KIND}.add", [1, 2, 3])["id"])["result"], 6)
        done = relay.wait(relay.submit(f"{KIND}.flaky", {}, **FAST)["id"])
        self.assertEqual((done["status"], done["attempt_count"], done.get("result")), ("succeeded", 2, None))
        dead = relay.wait(relay.submit(f"{KIND}.bad", {}, **FAST)["id"])
        self.assertEqual((dead["status"], dead["attempt_count"], dead["last_error"]), ("dead", 1, "unsupported file"))
        self.assertEqual(relay.wait(relay.submit(f"{KIND}.nan", {}, max_attempts=1)["id"])["status"], "dead")
        flow = relay.submit_workflow("py", [
            {"key": "a", "type": f"{KIND}.add", "payload": [1]},
            {"key": "b", "type": f"{KIND}.add", "payload": [2], "after": ["a"]},
        ])
        last = next(j for j in flow["jobs"] if j["key"] == "b")
        self.assertEqual(relay.wait(last["id"])["result"], 2)

    def test_long_handler_keeps_its_lease(self):
        worker, thread = self.start(lease_seconds=5)

        @worker.handler(f"{KIND}.long")
        def long(payload, job):
            time.sleep(7)
            return job.lost.is_set()

        thread.start()
        done = relay.wait(relay.submit(f"{KIND}.long", {})["id"])
        self.assertEqual((done["status"], done["attempt_count"], done["result"]), ("succeeded", 1, False))

    def test_batch(self):
        jobs = [{"type": f"{KIND}.batch", "payload": i, "idempotency_key": f"{KIND}-{i}"} for i in range(50)]
        first = relay.submit_many(jobs)
        self.assertTrue(all(job["created"] for job in first))
        self.assertEqual([job["id"] for job in relay.submit_many(jobs)], [job["id"] for job in first])
        with self.assertRaises(RelayError) as caught:
            relay.submit_many([*jobs, {"type": f"{KIND}.batch"}])
        self.assertIn("jobs[50]", str(caught.exception))

    def test_errors(self):
        with self.assertRaises(RelayError) as caught:
            relay.submit("", {})
        self.assertEqual(caught.exception.kind, "validation")
        for url in ("http://example.com", "ftp://localhost", "https://localhost/x"):
            with self.assertRaises(RelayError):
                Relay(url, "key")
        wrong = Worker(Relay(os.environ["RELAY_URL"], "x" * 40))
        wrong.handler("a")(lambda payload, job: None)
        with self.assertRaises(RelayError) as caught:
            wrong.run()
        self.assertEqual(caught.exception.kind, "authentication")


if __name__ == "__main__":
    unittest.main()
