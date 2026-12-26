"""Client and worker for Relay. Standard library only."""

from __future__ import annotations

import json
import logging
import os
import random
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from typing import Any, Callable, Iterable, Mapping

__all__ = ["Relay", "Worker", "Job", "RelayError", "PermanentError"]
__version__ = "1.2.0"
log = logging.getLogger("relay_queue")

_KINDS = {400: "validation", 401: "authentication", 403: "authorization", 404: "missing", 409: "conflict", 413: "validation", 429: "rate_limit"}
_LOCAL = {"localhost", "127.0.0.1", "::1"}


class RelayError(Exception):
    """A failed call. ``kind`` says why; ``status`` is the HTTP code if there was one."""

    def __init__(self, kind: str, message: str = "", status: int | None = None):
        super().__init__(message or f"Relay request failed ({kind})")
        self.kind, self.status = kind, status


class PermanentError(Exception):
    """Raise this from a handler when another attempt cannot help."""


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    # Following one could hand the key to another host.
    def redirect_request(self, *args: Any, **kwargs: Any) -> None:
        return None


class Relay:
    def __init__(self, url: str, api_key: str, *, timeout: float = 5, allow_insecure_http: bool = False):
        parts = urllib.parse.urlsplit(url)
        secure = parts.scheme == "https" or (parts.scheme == "http" and (allow_insecure_http or parts.hostname in _LOCAL))
        if not secure or parts.path not in ("", "/") or parts.query or parts.username or not api_key or any(c.isspace() for c in api_key):
            raise RelayError("configuration", "Use an https URL without a path, and a key. Plain http needs localhost or allow_insecure_http=True.")
        self._base, self._key, self._timeout = f"{parts.scheme}://{parts.netloc}", api_key, timeout
        self._open = urllib.request.build_opener(_NoRedirect).open

    def request(self, method: str, path: str, body: Any = None, *, extra: float = 0) -> Any:
        data = None if body is None else json.dumps(body, allow_nan=False).encode()
        call = urllib.request.Request(self._base + path, data, method=method, headers={"Authorization": f"Bearer {self._key}", "Content-Type": "application/json"})
        try:
            with self._open(call, timeout=self._timeout + extra) as response:
                raw = response.read()
                return json.loads(raw) if raw else None
        except urllib.error.HTTPError as error:
            with error:
                try:
                    message = json.loads(error.read(65536))["error"]["message"]
                except Exception:
                    message = ""
            raise RelayError(_KINDS.get(error.code, "api"), message, error.code) from None
        except (urllib.error.URLError, TimeoutError, ConnectionError, OSError) as error:
            raise RelayError("transport", f"Cannot reach Relay: {getattr(error, 'reason', error)}") from None
        except ValueError:
            raise RelayError("protocol") from None

    def submit(self, type: str, payload: Any, **options: Any) -> dict:
        """Submit a job. Options: queue, priority, delay_seconds, max_attempts,
        retry_initial_seconds, retry_max_seconds, idempotency_key, predecessor_id."""
        return self.request("POST", "/v1/jobs", {"type": type, "payload": payload, **options})

    def submit_many(self, jobs: Iterable[Mapping[str, Any]]) -> list[dict]:
        """Submit up to 500 jobs in one request. All are kept or none are, and
        results are in the order given. Each job has type, payload and submit's options."""
        return self.request("POST", "/v1/jobs/batch", {"jobs": list(jobs)})["jobs"]

    def submit_workflow(self, name: str, jobs: Iterable[Mapping[str, Any]], *, idempotency_key: str | None = None) -> dict:
        body: dict[str, Any] = {"name": name, "jobs": list(jobs)}
        if idempotency_key:
            body["idempotency_key"] = idempotency_key
        return self.request("POST", "/v1/workflows", body)

    def get(self, job_id: str) -> dict:
        return self.request("GET", f"/v1/jobs/{urllib.parse.quote(job_id, safe='')}")

    def cancel(self, job_id: str) -> dict:
        return self.request("POST", f"/v1/jobs/{urllib.parse.quote(job_id, safe='')}/cancel")

    def retry(self, job_id: str) -> dict:
        return self.request("POST", f"/v1/jobs/{urllib.parse.quote(job_id, safe='')}/retry")

    def wait(self, job_id: str, timeout: float = 30, poll: float = 0.1) -> dict:
        """Return the job once it finishes. Handy in scripts and tests."""
        end = time.monotonic() + timeout
        while True:
            job = self.get(job_id)
            if job["status"] in ("succeeded", "dead", "cancelled"):
                return job
            if time.monotonic() >= end:
                raise RelayError("timeout", f"Job {job_id} is still {job['status']}.")
            time.sleep(poll)


@dataclass(frozen=True)
class Job:
    id: str
    type: str
    attempt: int
    max_attempts: int
    lost: threading.Event
    """Set when Relay may have given the job to another worker. Stop side effects."""


Handler = Callable[[Any, Job], Any]


class Worker:
    """Runs handlers in threads and renews each job's lease while its handler runs."""

    def __init__(self, relay: Relay, *, queues: Iterable[str] = ("default",), concurrency: int = 4, lease_seconds: int = 30, name: str | None = None):
        if concurrency < 1 or not 5 <= lease_seconds <= 900:
            raise RelayError("configuration", "Use concurrency of at least 1 and a lease of 5 to 900 seconds.")
        self.relay, self.queues, self.concurrency, self.lease = relay, list(queues), concurrency, lease_seconds
        self.name = name or f"python-{os.getpid()}"
        self._handlers: dict[str, Handler] = {}
        self._stop = threading.Event()

    def handler(self, type: str) -> Callable[[Handler], Handler]:
        def register(function: Handler) -> Handler:
            if type in self._handlers:
                raise RelayError("configuration", f"{type} already has a handler.")
            self._handlers[type] = function
            return function
        return register

    def stop(self) -> None:
        """Take no new work. ``run`` returns after current handlers finish."""
        self._stop.set()

    def run(self) -> None:
        if not self._handlers:
            raise RelayError("configuration", "Register at least one handler.")
        free = threading.Semaphore(self.concurrency)
        failures = 0
        with ThreadPoolExecutor(self.concurrency, thread_name_prefix="relay") as pool:
            while not self._stop.is_set():
                if not free.acquire(timeout=0.5):
                    continue
                slots = 1
                while slots < min(self.concurrency, 32) and free.acquire(blocking=False):
                    slots += 1
                idle = slots == self.concurrency
                jobs: list[dict] = []
                try:
                    wait = 5 if idle else 1
                    jobs = self.relay.request("POST", "/v1/claims", {"worker": self.name, "queues": self.queues, "types": list(self._handlers), "limit": min(slots, 32), "lease_seconds": self.lease, "wait_seconds": wait}, extra=wait)["jobs"]
                    failures = 0
                except RelayError as error:
                    if error.kind in ("authentication", "authorization", "validation"):
                        raise
                    failures = min(failures + 1, 6)
                    log.warning("Relay is unavailable: %s", error)
                    self._stop.wait(random.uniform(0.25, 0.5) * 2**failures)
                finally:
                    if slots > len(jobs):
                        free.release(slots - len(jobs))
                for job in jobs:
                    pool.submit(self._execute, job).add_done_callback(lambda _: free.release())

    def _execute(self, raw: dict) -> None:
        token, path = raw["lease_token"], f"/v1/jobs/{raw['id']}"
        job = Job(raw["id"], raw["type"], raw["attempt"], raw["max_attempts"], threading.Event())
        finished = threading.Event()
        deadline = [time.monotonic() + self.lease]

        def renew() -> None:
            while not finished.wait(self.lease / 3):
                try:
                    self.relay.request("POST", f"{path}/heartbeat", {"lease_token": token, "lease_seconds": self.lease})
                    deadline[0] = time.monotonic() + self.lease
                except RelayError as error:
                    if error.kind == "conflict" or time.monotonic() >= deadline[0]:
                        job.lost.set()
                        return

        beat = threading.Thread(target=renew, daemon=True)
        beat.start()
        try:
            try:
                result = self._handlers[job.type](raw["payload"], job)
                action, body = "complete", {"lease_token": token} if result is None else {"lease_token": token, "result": result}
                json.dumps(body, allow_nan=False)
            except Exception as error:
                log.warning("Job %s (%s) failed on attempt %d: %s", job.id, job.type, job.attempt, error)
                action, body = "fail", {"lease_token": token, "error": (str(error) or type(error).__name__)[:1000], "retry": not isinstance(error, PermanentError)}
            if not job.lost.is_set():
                self._settle(f"{path}/{action}", body, deadline)
        finally:
            finished.set()
            beat.join()

    def _settle(self, path: str, body: dict, deadline: list[float]) -> None:
        # Recording an outcome is safe to repeat while the lease lasts.
        pause = 0.2
        while True:
            try:
                self.relay.request("POST", path, body)
                return
            except RelayError as error:
                if error.kind not in ("transport", "api") or time.monotonic() + pause >= deadline[0]:
                    log.warning("Outcome not recorded; Relay will retry the job: %s", error)
                    return
            time.sleep(pause)
            pause *= 2
