"""pip install ../../packages/relay-python && python worker.py"""

import logging
import os
import signal

from relay_queue import PermanentError, Relay, Worker

logging.basicConfig(level=logging.INFO)
relay = Relay(os.environ.get("RELAY_URL", "http://127.0.0.1:8080"), os.environ.get("RELAY_API_KEY", "local-development-key"))
worker = Worker(relay, concurrency=2)


@worker.handler("text.count")
def count(payload, job):
    if not isinstance(payload.get("text"), str):
        raise PermanentError("text must be a string")
    logging.info("counting, attempt %d", job.attempt)
    return {"words": len(payload["text"].split())}


signal.signal(signal.SIGTERM, lambda *_: worker.stop())
signal.signal(signal.SIGINT, lambda *_: worker.stop())
print("submitted", relay.submit("text.count", {"text": "a job from my own code"})["id"], "(press Ctrl+C to stop)")
worker.run()
