// npm install && node worker.js
import { RelayClient, RelayWorker, PermanentError } from "@amgazal/relay-sdk";

const relay = new RelayClient({
  baseUrl: process.env.RELAY_URL ?? "http://127.0.0.1:8080",
  apiKey: process.env.RELAY_API_KEY ?? "local-development-key"
});

const worker = new RelayWorker(relay, {
  async "text.count"({ text }, { attempt }) {
    if (typeof text !== "string") throw new PermanentError("text must be a string");
    console.log(`counting, attempt ${attempt}`);
    return { words: text.split(/\s+/).filter(Boolean).length };
  }
}, { onError: (error, job) => console.error(job?.id ?? "relay", error.message) });

for (const signal of ["SIGINT", "SIGTERM"]) process.once(signal, () => worker.stop());

const job = await relay.submit({ type: "text.count", payload: { text: "a job from my own code" } });
console.log("submitted", job.id, "(press Ctrl+C to stop)");
await worker.run();
