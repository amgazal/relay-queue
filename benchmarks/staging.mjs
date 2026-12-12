// Approved scratch deployment only. No fault injection or infrastructure credentials.
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";
import { RelayClient } from "../packages/relay-sdk/index.js";

const {STAGING_RELAY_ORIGIN: origin, APPROVED_LOAD_ORIGIN: approved,
       STAGING_KEY_A: a, STAGING_KEY_B: b} = process.env;
const local = /^http:\/\/127\.0\.0\.1:\d+$/.test(origin);
if (!origin || approved !== origin || !a || !b || a === b ||
    (!local && !/^https:\/\/[a-z0-9-]+-staging\.fly\.dev$/.test(origin)) ||
    process.env.NODE_TLS_REJECT_UNAUTHORIZED === "0") {
  throw new Error("Expected approved staging origin and two independent synthetic credentials");
}
const clients = [a,b].map(apiKey => new RelayClient({baseUrl:origin,apiKey}));
const run = randomUUID();
const seconds = local ? 8 : 1800;
const start = performance.now();
const stop = start + seconds*1000;
const abort = new AbortController();
const ids = new Set();
console.error(JSON.stringify({run,seconds,started:new Date()}));
console.log("tenant,key,id,enqueue_ms,retries");

async function publish(client, tenant, interval) {
  let next = start;
  for (let i=0; next < stop && !abort.signal.aborted; i++) {
    await sleep(Math.max(0,next-performance.now()));
    const now = performance.now();
    if (now >= stop || abort.signal.aborted) break;
    next = now + interval; // Never catch up a missed tick with a burst.
    const key = run+"-"+tenant+"-"+i;
    const input = {type:"demo.sleep",queue:"canary",payload:{},delay_seconds:i%10===0?1:0,idempotency_key:key};
    let job;
    for (let retries=0; retries<4; retries++) {
      try {
        job = await client.submit(input,abort.signal);
        if (ids.has(job.id)) throw new Error("unexpected duplicate job");
        ids.add(job.id);
        console.log([tenant,key,job.id,(performance.now()-now).toFixed(2),retries].join(","));
        break;
      } catch (err) {
        const transient = ["timeout","transport","rate_limit"].includes(err.kind) || err.status>=500 || err.status===408;
        if (!transient || retries===3) {
          console.error(JSON.stringify({unresolved:key,status:err.status}));
          throw new Error("Stop and reconcile the run prefix before retrying");
        }
        await sleep(500*2**retries);
      }
    }
    if (i===0) {
      try {
        await clients[tenant==="A"?1:0].get(job.id,abort.signal);
        throw new Error("Credentials must belong to separate applications");
      } catch (err) {
        if (err.status!==404) throw err;
      }
    }
  }
}
try {
  await Promise.all([publish(clients[0],"A",1000),publish(clients[1],"B",4000)]);
  console.error(JSON.stringify({run,accepted:ids.size,ended:new Date()}));
} finally {
  abort.abort();
}
