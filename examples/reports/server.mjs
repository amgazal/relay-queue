// A separate application. Only its publisher has a Relay bearer. SQLite is private to uid 1000.
import { workflows } from "./workflow.mjs";
import http from "node:http";
import https from "node:https";
import { createHmac, randomUUID, timingSafeEqual } from "node:crypto";
import { DatabaseSync } from "node:sqlite";
import { readFileSync } from "node:fs";
process.umask(0o077);
const {
  APP_KEY: key,
  SIGNING_SECRET: secret
} = process.env;
if (!key || !secret || secret.length < 32) throw Error("Missing local report configuration");
const db = new DatabaseSync("/data/reports.db");
db.exec(`
 CREATE TABLE IF NOT EXISTS requests(id TEXT PRIMARY KEY,mode TEXT,relay_id TEXT UNIQUE);
 CREATE TABLE IF NOT EXISTS deliveries(id TEXT PRIMARY KEY,n INTEGER);
 CREATE TABLE IF NOT EXISTS reports(id TEXT PRIMARY KEY,request_id TEXT,csv TEXT,created TEXT DEFAULT CURRENT_TIMESTAMP);
 CREATE TABLE IF NOT EXISTS sales(id INTEGER PRIMARY KEY,region TEXT,cents INTEGER);
 INSERT OR IGNORE INTO sales VALUES(1,'East',32500),(2,'West',12100),(3,'East',14500),(4,'North',76000);`);
const all = sql => db.prepare(sql).all();
const send = (res, status, data) => {
  res.writeHead(status, {
    "Content-Type": "application/json",
    "Cache-Control": "no-store"
  });
  res.end(JSON.stringify(data));
};
async function read(req) {
  let size = 0;
  const parts = [];
  for await (const chunk of req) {
    size += chunk.length;
    if (size > 16384) throw Error();
    parts.push(chunk);
  }
  return Buffer.concat(parts);
}
const flow=workflows(db,relay);
https.createServer({
  key: readFileSync("/private/key.pem"),
  cert: readFileSync("/trust/reports.pem")
}, async (req, res) => {
  if (req.method !== "POST" || req.url !== "/events") return send(res, 404);
  try {
    const raw = await read(req);
    const stamp = req.headers["x-relay-timestamp"],
      id = req.headers["x-relay-event-id"];
    const sig = req.headers["x-relay-signature"] || "";
    const digest = createHmac("sha256", secret).update(stamp + "." + id + ".").update(raw).digest();
    if (!/^\d+$/.test(stamp) || Math.abs(Date.now() / 1000 - Number(stamp)) > 300 || !/^sha256=[a-f0-9]{64}$/.test(sig) || !timingSafeEqual(digest, Buffer.from(sig.slice(7), "hex"))) return send(res, 401);
    const event = JSON.parse(raw);
    if (event.event_id === id && event.event_type === "sales.stage") return send(res,flow.receive(event));
    if (event.event_id !== id || event.event_type !== "sales.requested") return send(res, 400);
    const request = db.prepare("SELECT * FROM requests WHERE id=?").get(event.data.request);
    if (!request || request.mode !== "recurring" && request.id !== id) return send(res, 422);
    if (process.env.SIMULATE_REPORT_COST === "1") await new Promise(resolve => setTimeout(resolve, 400));
    const count = db.prepare("INSERT INTO deliveries VALUES(?,1) ON CONFLICT(id) DO UPDATE SET n=n+1 RETURNING n").get(id).n;
    // The report itself is the durable receipt. An ambiguous first response exercises replay after commit.
    const rows = all("SELECT region,sum(cents) AS revenue FROM sales GROUP BY region ORDER BY region");
    const csv = ["region,revenue_usd", ...rows.map(r => r.region + "," + (r.revenue / 100).toFixed(2))].join("\n");
    db.prepare("INSERT INTO reports(id,request_id,csv) VALUES(?,?,?) ON CONFLICT(id) DO NOTHING").run(id, request.id, csv);
    send(res, request.mode === "recover" && count === 1 ? 503 : 204);
  } catch {
    send(res, 500);
  }
}).listen(8443);
async function relay(path, method = "GET", body) {
  const response = await fetch("http://api:8080/v1/" + path, {
    method,
    signal: AbortSignal.timeout(5000),
    redirect: "error",
    headers: {
      Authorization: "Bearer " + key,
      "Content-Type": "application/json"
    },
    body: JSON.stringify(body)
  });
  if (!response.ok) throw Error();
  return response.json();
}
http.createServer(async (req, res) => {
  const origin = "http://127.0.0.1:4181";
  if (req.headers.host !== "127.0.0.1:4181" || req.headers.origin && req.headers.origin !== origin) return send(res, 403);
  res.setHeader("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'");
  try {
    if (req.method === "GET" && ["/", "/ui.js"].includes(req.url)) {
      res.setHeader("Content-Type", req.url === "/" ? "text/html; charset=utf-8" : "text/javascript");
      return res.end(readFileSync(new URL(req.url === "/" ? "index.html" : "ui.js", import.meta.url)));
    }
    if (req.method === "GET" && req.url === "/state") {
      const requests = all("SELECT * FROM requests ORDER BY rowid DESC LIMIT 12");
      await Promise.all(requests.map(async r => {
        if (!r.relay_id) {
          r.status = "unconfirmed";
          return;
        }
        const schedule = r.mode === "recurring";
        const j = await relay((schedule ? "schedules/" : "jobs/") + r.relay_id);
        r.status = schedule ? j.enabled ? "active" : "paused" : j.status;
        r.attempts = j.attempt_count;
      }));
      return send(res, 200, {
        flows:await flow.list(),
        requests,
        reports: all("SELECT reports.*,n FROM reports JOIN deliveries USING(id) ORDER BY reports.rowid DESC LIMIT 12")
      });
    }
    if (req.method !== "POST" || req.headers.origin !== origin || req.headers["x-reports"] !== "1") return send(res, 403);
    const {
      mode,
      id
    } = JSON.parse(await read(req));
    if (req.url === "/workflow") return send(res,200,await flow.change(mode,id));
    if (req.url === "/pause" && db.prepare("SELECT 1 FROM requests WHERE relay_id=? AND mode='recurring'").get(id)) {
      await relay("schedules/" + id, "DELETE");
      return send(res, 200, {});
    }
    if (req.url !== "/request" || !["immediate", "delayed", "recurring", "recover"].includes(mode)) return send(res, 400);
    const request = randomUUID(),
      recurring = mode === "recurring";
    db.prepare("INSERT INTO requests VALUES(?,?,NULL)").run(request, mode);
    const body = {
      type: "webhook.deliver",
      queue: "reports",
      payload: {
        destination: "generate",
        event_type: "sales.requested",
        event_id: recurring ? "$occurrence" : request,
        data: {
          request
        }
      }
    };
    const result = await relay(recurring ? "schedules" : "jobs", "POST", recurring ? {
      ...body,
      name: "Sales by region",
      cron: "* * * * *"
    } : {
      ...body,
      retry_initial_seconds: 1,
      retry_max_seconds: 3,
      idempotency_key: request,
      delay_seconds: mode === "delayed" ? 5 : 0
    });
    db.prepare("UPDATE requests SET relay_id=? WHERE id=?").run(result.id, request);
    send(res, 201, {
      id: result.id
    });
  } catch {
    send(res, 503, {
      error: "Check Relay and reconcile any unconfirmed requests before resubmitting."
    });
  }
}).listen(4181);
