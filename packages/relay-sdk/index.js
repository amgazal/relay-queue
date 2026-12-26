const uuid = /^[\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12}$/i;
const states = new Set(["queued","running","succeeded","dead","cancelled"]);
const record = value => value !== null && typeof value === "object" && !Array.isArray(value);

export class RelayError extends Error {
  constructor(kind, status, detail) {
    super("Relay request failed (" + kind + ")" + (detail ? ": " + detail : ""));
    this.name = "RelayError";
    this.kind = kind;
    this.status = status;
  }
}

function job(value) {
  if (!record(value) || typeof value.id !== "string" || !uuid.test(value.id) || typeof value.type !== "string" ||
      typeof value.queue !== "string" || !states.has(value.status) ||
      !Number.isInteger(value.priority) || !Number.isInteger(value.attempt_count) ||
      !Number.isInteger(value.max_attempts) || typeof value.scheduled_at !== "string" || !Number.isFinite(Date.parse(value.scheduled_at))) {
    throw new RelayError("protocol");
  }
  for (const field of ["created_at","completed_at","last_error"]) {
    if (value[field] !== undefined && typeof value[field] !== "string") throw new RelayError("protocol");
  }
  return value;
}

function workflow(value) {
  if (!record(value) || typeof value.id !== "string" || !uuid.test(value.id) || typeof value.name !== "string" ||
      !["running","succeeded","failed","cancelled"].includes(value.status) || !record(value.counts) ||
      (value.jobs !== undefined && !Array.isArray(value.jobs))) throw new RelayError("protocol");
  return value;
}

function path(id) {
  if (typeof id !== "string" || !uuid.test(id)) throw new RelayError("validation");
  return "/v1/jobs/" + id;
}

export class RelayClient {
  #origin;
  #key;
  #timeout;
  constructor({baseUrl, apiKey, timeoutMs = 5000, allowInsecureHttp = false}) {
    let url;
    try { url = new URL(baseUrl); } catch { throw new RelayError("configuration", undefined, "baseUrl is not a URL"); }
    if (url.username || url.password || url.search || url.hash || url.pathname !== "/" ||
        !(url.protocol === "https:" || (url.protocol === "http:" &&
          (allowInsecureHttp || ["localhost","127.0.0.1","[::1]"].includes(url.hostname)))) ||
        typeof apiKey !== "string" || !apiKey || /\s/.test(apiKey) ||
        !Number.isInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2147483647) throw new RelayError("configuration", undefined,
          "use an https URL without a path, and a key. Plain http needs localhost or allowInsecureHttp");
    this.#origin = url.origin;
    this.#key = apiKey;
    this.#timeout = timeoutMs;
  }

  async #request(method, route, body, signal, extraMs = 0) {
    const deadline = AbortSignal.timeout(this.#timeout + extraMs);
    const combined = signal ? AbortSignal.any([signal,deadline]) : deadline;
    let serialized;
    try { serialized = body === undefined ? undefined : JSON.stringify(body); }
    catch { throw new RelayError("validation"); }
    try {
      const response = await fetch(this.#origin + route, { method, body: serialized, signal: combined,
        redirect:"manual", headers:{Authorization:"Bearer "+this.#key, "Content-Type":"application/json"} });
      if (!response.ok) {
        const status=response.status;
        // Relay's own explanation, such as which field was wrong. A proxy may answer with something else.
        const detail = await response.json().then(body => body?.error?.message, () => undefined);
        const kind = ({400:"validation",401:"authentication",403:"authorization",404:"missing",
          409:"conflict",413:"validation",429:"rate_limit"})[status] ?? "api";
        throw new RelayError(kind,status,typeof detail === "string" ? detail.slice(0,500) : undefined);
      }
      return response.status === 204 ? undefined : await response.json();
    } catch (err) {
      if (err instanceof RelayError) throw err;
      if (combined.aborted) throw new RelayError(signal?.aborted ? "cancelled":"timeout");
      throw new RelayError(err instanceof SyntaxError ? "protocol":"transport");
    }
  }

  async submit(input, signal) { return job(await this.#request("POST","/v1/jobs",input,signal)); }
  /** Up to 500 jobs in one request. All are kept or none are, and results are in the order given. */
  async submitMany(jobs, signal) {
    const page = await this.#request("POST","/v1/jobs/batch",{jobs},signal);
    if (!record(page) || !Array.isArray(page.jobs) || page.jobs.length !== jobs.length) throw new RelayError("protocol");
    return page.jobs.map(job);
  }
  async get(id, signal) { return job(await this.#request("GET",path(id),undefined,signal)); }
  async cancel(id, signal) { return job(await this.#request("POST",path(id)+"/cancel",undefined,signal)); }
  async retry(id, signal) { return job(await this.#request("POST",path(id)+"/retry",undefined,signal)); }
  async list(filters = {}, signal) {
    const params = new URLSearchParams();
    for (const [k,v] of Object.entries(filters)) if (v !== undefined) params.set(k,String(v));
    const page = await this.#request("GET","/v1/jobs?"+params,undefined,signal);
    if (!record(page) || !Array.isArray(page.jobs) ||
        !(page.next_cursor === null || typeof page.next_cursor === "string")) throw new RelayError("protocol");
    return {jobs:page.jobs.map(job),next_cursor:page.next_cursor};
  }
  overview(range="1h", signal) {
    return this.#request("GET","/v1/overview?range="+encodeURIComponent(range),undefined,signal);
  }
  recovery(filters={}, signal) {
    return this.#request("GET","/v1/recovery?"+new URLSearchParams(filters),undefined,signal);
  }
  audit(filters={}, signal) {
    return this.#request("GET","/v1/audit?"+new URLSearchParams(filters),undefined,signal);
  }
  async submitWorkflow(input, signal) { return workflow(await this.#request("POST","/v1/workflows",input,signal)); }
  async workflow(id, action="get", signal) {
    if (!["get","cancel","retry"].includes(action)) throw new RelayError("validation");
    const route = path(id).replace("/jobs/","/workflows/");
    return workflow(await this.#request(action==="get"?"GET":"POST",route+(action==="get"?"":"/"+action),undefined,signal));
  }
  async workflows(filters={}, signal) {
    const page = await this.#request("GET","/v1/workflows?"+new URLSearchParams(filters),undefined,signal);
    if (!record(page) || !Array.isArray(page.workflows)) throw new RelayError("protocol");
    return {workflows:page.workflows.map(workflow),next_cursor:page.next_cursor};
  }
  /** Low-level worker calls. Most code should use RelayWorker. */
  async claim(input, signal) {
    const page = await this.#request("POST","/v1/claims",input,signal,(input?.wait_seconds ?? 0) * 1000);
    if (!record(page) || !Array.isArray(page.jobs) || page.jobs.some(j => !record(j) || !uuid.test(j.id) || !uuid.test(j.lease_token))) throw new RelayError("protocol");
    return page.jobs;
  }
  heartbeat(id, lease_token, lease_seconds, signal) { return this.#request("POST",path(id)+"/heartbeat",{lease_token,lease_seconds},signal); }
  complete(id, lease_token, result, signal) { return this.#request("POST",path(id)+"/complete",{lease_token,result},signal); }
  fail(id, lease_token, error, retry = true, signal) { return this.#request("POST",path(id)+"/fail",{lease_token,error,retry},signal); }
  stats(signal) { return this.#request("GET","/v1/stats",undefined,signal); }
  dependencies(id, cursor, signal) {
    const q = cursor ? "?after="+encodeURIComponent(cursor) : "";
    return this.#request("GET",path(id)+"/dependencies"+q,undefined,signal);
  }
  attempts(id, before, signal) {
    const q = before === undefined ? "" : "?before="+encodeURIComponent(before);
    return this.#request("GET",path(id)+"/attempts"+q,undefined,signal);
  }
  createSchedule(input, signal) { return this.#request("POST","/v1/schedules",input,signal); }
  schedules(filters={}, signal) {
    return this.#request("GET","/v1/schedules?"+new URLSearchParams(filters),undefined,signal);
  }
  schedule(id, action="get", signal) {
    if (!["get","pause","resume"].includes(action)) throw new RelayError("validation");
    const route = path(id).replace("/jobs/","/schedules/") + (action==="resume"?"/resume":"");
    return this.#request(({get:"GET",pause:"DELETE",resume:"POST"})[action],route,undefined,signal);
  }
}

/** Throw this from a handler when another attempt cannot help. */
export class PermanentError extends Error {
  constructor(message) { super(message); this.name = "PermanentError"; }
}

// Without this, a failing handler would look like a worker that does nothing.
const report = (error, job) => console.error(job ? `Job ${job.id} (${job.type}) failed on attempt ${job.attempt}:` : "Relay worker:", error);

const pause = (ms, signal) => new Promise(resolve => {
  if (signal.aborted) return resolve();
  const timer = setTimeout(done, ms);
  function done() { clearTimeout(timer); signal.removeEventListener("abort", done); resolve(); }
  signal.addEventListener("abort", done);
});

/**
 * Runs handlers from your own code. Jobs are leased: the worker keeps renewing
 * while a handler runs, and Relay hands the job to someone else if it stops.
 */
export class RelayWorker {
  #client; #handlers; #options; #active = new Set(); #running;
  #closing = new AbortController(); #killed = new AbortController();
  constructor(client, handlers, options = {}) {
    const {queues = ["default"], concurrency = 4, leaseSeconds = 30, name = "node-" + process.pid, onError = report, waitSeconds = 20} = options;
    const types = Object.keys(handlers ?? {});
    if (!(client instanceof RelayClient) || !types.length || types.some(t => typeof handlers[t] !== "function") ||
        !Number.isInteger(concurrency) || concurrency < 1 || !Number.isInteger(leaseSeconds) || leaseSeconds < 5 || leaseSeconds > 900) throw new RelayError("configuration", undefined,
          "pass a RelayClient, at least one handler function, concurrency of 1 or more, and leaseSeconds from 5 to 900");
    this.#client = client; this.#handlers = handlers;
    this.#options = {queues, concurrency, leaseSeconds, name, onError, waitSeconds, types};
  }

  /** Resolves after stop() once running handlers have finished. */
  run() { return this.#running ??= this.#loop(); }

  /** Takes no new work, then waits for handlers. After graceMs they are abandoned and Relay retries them. */
  async stop(graceMs = 20000) {
    this.#closing.abort();
    const timer = setTimeout(() => this.#killed.abort(), graceMs);
    try { await this.#running; } finally { clearTimeout(timer); }
  }

  async #loop() {
    const {queues, concurrency, leaseSeconds, name, onError, waitSeconds, types} = this.#options;
    const closing = this.#closing.signal;
    let failures = 0;
    while (!closing.aborted) {
      const free = concurrency - this.#active.size;
      if (!free) { await Promise.race([...this.#active, pause(1000, closing)]); continue; }
      try {
        // While work is running, ask briefly so a finished slot is not left idle.
        const jobs = await this.#client.claim({worker:name, queues, types, limit:Math.min(free,32), lease_seconds:leaseSeconds,
          wait_seconds:this.#active.size ? Math.min(1,waitSeconds) : waitSeconds}, closing);
        failures = 0;
        for (const job of jobs) {
          const task = this.#execute(job).catch(onError).finally(() => this.#active.delete(task));
          this.#active.add(task);
        }
      } catch (error) {
        if (closing.aborted) break;
        onError(error);
        if (["authentication","authorization","validation","configuration"].includes(error.kind)) throw error;
        failures = Math.min(failures + 1, 6);
        await pause((0.5 + Math.random() / 2) * 500 * 2 ** failures, closing);
      }
    }
    await Promise.race([Promise.allSettled([...this.#active]), new Promise(r => this.#killed.signal.addEventListener("abort", r, {once:true}))]);
  }

  async #execute(job) {
    const {leaseSeconds, onError} = this.#options;
    const lost = new AbortController();
    let deadline = Date.now() + leaseSeconds * 1000;
    const timer = setInterval(async () => {
      try { await this.#client.heartbeat(job.id, job.lease_token, leaseSeconds); deadline = Date.now() + leaseSeconds * 1000; }
      catch (error) { if (error.kind === "conflict" || Date.now() >= deadline) lost.abort(error); }
    }, leaseSeconds * 1000 / 3);
    const signal = AbortSignal.any([lost.signal, this.#killed.signal]);
    try {
      const result = await this.#handlers[job.type](job.payload, {id:job.id, attempt:job.attempt, maxAttempts:job.max_attempts, signal});
      if (!signal.aborted) await this.#settle(() => this.#client.complete(job.id, job.lease_token, result), () => deadline);
    } catch (error) {
      if (signal.aborted || error?.kind === "conflict") return;
      onError(error, job);
      const message = String(error?.message || error || "handler failed").slice(0, 1000);
      await this.#settle(() => this.#client.fail(job.id, job.lease_token, message, !(error instanceof PermanentError)), () => deadline);
    } finally { clearInterval(timer); }
  }

  // Recording an outcome is safe to repeat while the lease lasts.
  async #settle(call, deadline) {
    for (let wait = 200; ; wait *= 2) {
      try { return await call(); }
      catch (error) {
        if (!["transport","timeout","api"].includes(error.kind) || Date.now() + wait >= deadline()) throw error;
        await new Promise(r => setTimeout(r, wait));
      }
    }
  }
}
