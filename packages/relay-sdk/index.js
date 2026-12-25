const uuid = /^[\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12}$/i;
const states = new Set(["queued","running","succeeded","dead","cancelled"]);
const record = value => value !== null && typeof value === "object" && !Array.isArray(value);

export class RelayError extends Error {
  constructor(kind, status) {
    super("Relay request failed (" + kind + ")");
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
  constructor({baseUrl, apiKey, timeoutMs = 5000}) {
    let url;
    try { url = new URL(baseUrl); } catch { throw new RelayError("configuration"); }
    if (url.username || url.password || url.search || url.hash || url.pathname !== "/" ||
        !(url.protocol === "https:" || (url.protocol === "http:" &&
          ["localhost","127.0.0.1","[::1]"].includes(url.hostname))) ||
        typeof apiKey !== "string" || !apiKey || /\s/.test(apiKey) ||
        !Number.isInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2147483647) throw new RelayError("configuration");
    this.#origin = url.origin;
    this.#key = apiKey;
    this.#timeout = timeoutMs;
  }

  async #request(method, route, body, signal) {
    const deadline = AbortSignal.timeout(this.#timeout);
    const combined = signal ? AbortSignal.any([signal,deadline]) : deadline;
    let serialized;
    try { serialized = body === undefined ? undefined : JSON.stringify(body); }
    catch { throw new RelayError("validation"); }
    try {
      const response = await fetch(this.#origin + route, { method, body: serialized, signal: combined,
        redirect:"manual", headers:{Authorization:"Bearer "+this.#key, "Content-Type":"application/json"} });
      if (!response.ok) {
        const status=response.status;
        await response.body?.cancel();
        const kind = ({400:"validation",401:"authentication",403:"authorization",404:"missing",
          409:"conflict",413:"validation",429:"rate_limit"})[status] ?? "api";
        throw new RelayError(kind,status);
      }
      return await response.json();
    } catch (err) {
      if (err instanceof RelayError) throw err;
      if (combined.aborted) throw new RelayError(signal?.aborted ? "cancelled":"timeout");
      throw new RelayError(err instanceof SyntaxError ? "protocol":"transport");
    }
  }

  async submit(input, signal) { return job(await this.#request("POST","/v1/jobs",input,signal)); }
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
