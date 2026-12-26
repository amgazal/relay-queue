# relay-queue

Client and worker for [Relay](https://github.com/amgazal/relay-queue). Python 3.10 or later, no dependencies.

```python
from relay_queue import Relay, Worker

relay = Relay("http://127.0.0.1:8080", "local-development-key")
worker = Worker(relay, concurrency=4)

@worker.handler("report.build")
def build(payload, job):
    return {"rows": len(payload["ids"])}

relay.submit("report.build", {"ids": [1, 2, 3]}, idempotency_key="report-1")
relay.submit_many([{"type": "report.build", "payload": {"ids": [i]}} for i in range(200)])  # one request, all or none
worker.run()
```

Handlers run in threads. Raise any exception to have the job retried, or `PermanentError` to stop. See the [worker guide](https://github.com/amgazal/relay-queue/blob/main/docs/WORKERS.md).
