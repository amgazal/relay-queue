// The Compose port mapping binds this service to host loopback only.
import http from "node:http";
import { readFile } from "node:fs/promises";
const origin = "http://127.0.0.1:4180";
const types = {
  html: "text/html; charset=utf-8",
  js: "text/javascript",
  css: "text/css",
  json: "application/json"
};
const send = (res, status, data) => {
  res.writeHead(status, {
    "Content-Type": types.json
  });
  res.end(JSON.stringify(data));
};
let lastSeen = null;
async function worker() {
  const probe = path => fetch("http://worker:9092/" + path, {
    redirect: "error",
    signal: AbortSignal.timeout(1600)
  });
  try {
    const [health, metrics] = await Promise.all([probe("readyz"), probe("metrics")]);
    if (!metrics.ok) throw Error();
    const data = await metrics.text();
    const capacity = data.match(/^relay_worker_concurrency\{worker="([^"]+)"\} (\d+)$/m);
    const metric = name => Number(data.match(new RegExp("^relay_" + name + " ([0-9+.e-]+)$", "m"))?.[1]);
    if (!capacity) throw Error();
    lastSeen = new Date().toISOString();
    return {
      id: capacity[1],
      state: health.ok ? "ready" : "unready",
      concurrency: +capacity[2],
      active: metric("active_handlers"),
      expired: metric("expired_attempts_recovered_total"),
      lastSeen
    };
  } catch {
    return {
      state: "unreachable",
      lastSeen
    };
  }
}
const service = http.createServer(async (req, res) => {
  res.setHeader("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'");
  res.setHeader("Cache-Control", "no-store");
  res.setHeader("Referrer-Policy", "no-referrer");
  res.setHeader("X-Content-Type-Options", "nosniff");
  if (req.headers.host !== "127.0.0.1:4180" || req.headers.origin && req.headers.origin !== origin) return send(res, 403, {});
  const [path] = req.url.split("?");
  try {
    if (req.method === "GET" && (path === "/" || path === "/openapi.json" || /^\/assets\/[\w.-]+\.(css|js)$/.test(path))) {
      const file = path === "/" ? "dist/index.html" : path === "/openapi.json" ? "openapi.json" : "dist" + path;
      const data = await readFile(new URL(file, import.meta.url));
      res.writeHead(200, {
        "Content-Type": types[file.split(".").pop()]
      });
      return res.end(data);
    }
    if (!/^\/v1\/[a-z0-9/-]+$/i.test(path) && path !== "/observer") return send(res, 404, {});
    if (!req.headers.authorization || req.headers["x-relay-ui"] !== "1") return send(res, 401, {});
    if (req.method !== "GET" && req.headers.origin !== origin) return send(res, 403, {});
    let size = 0;
    const chunks = [];
    for await (const part of req) {
      size += part.length;
      if (size > 1048576) return send(res, 413, {});
      chunks.push(part);
    }
    const response = await fetch("http://api:8080" + req.url, {
      method: req.method,
      redirect: "error",
      headers: {
        Authorization: req.headers.authorization,
        "Content-Type": "application/json"
      },
      signal: AbortSignal.timeout(6000),
      body: size ? Buffer.concat(chunks) : undefined
    });
    const data = await response.json();
    if (response.ok && path === "/observer") data.workers = [await worker()];
    // Keep raw schedule payloads and arbitrary handler messages out of the console.
    for (const row of [data, ...(Array.isArray(data.schedules) ? data.schedules : []), ...(data.jobs || [])]) {
      if (!path.endsWith("/attempts")) delete row.payload;
      delete row.last_error;
    }
    send(res, response.status, data);
  } catch {
    send(res, 503, {
      error: {
        message: "Relay is unreachable. Check the API and database."
      }
    });
  }
});
service.requestTimeout = 10000;
service.listen(4180);
