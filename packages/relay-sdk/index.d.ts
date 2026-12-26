export type JSONValue = null | boolean | number | string | JSONValue[] | {[key:string]:JSONValue};
export type JobStatus = "queued"|"running"|"succeeded"|"dead"|"cancelled";
export interface Submission {
  predecessor_id?:string;
  type:string; payload:JSONValue; queue?:string; priority?:number; delay_seconds?:number;
  retry_initial_seconds?:number; retry_max_seconds?:number; max_attempts?:number; idempotency_key?:string;
}
export interface Job {
  workflow_id?:string; workflow_key?:string; waiting_on?:number;
  predecessor_id?:string;
  id:string; type:string; queue:string; status:JobStatus; priority:number; attempt_count:number;
  max_attempts:number; scheduled_at:string; retry_initial_seconds?:number; retry_max_seconds?:number; schedule_id?:string; occurrence_at?:string; lease_expires_at?:string; created_at?:string; completed_at?:string; last_error?:string;
  /** What the handler returned. Present when reading one finished job. */
  result?:JSONValue;
}
export type ErrorKind = "configuration"|"transport"|"timeout"|"cancelled"|"authentication"|"authorization"|
  "validation"|"rate_limit"|"missing"|"conflict"|"api"|"protocol";
export class RelayError extends Error {
  constructor(kind:ErrorKind,status?:number,detail?:string);
  readonly kind:ErrorKind; readonly status?:number;
}
export class RelayClient {
  constructor(options:{baseUrl:string;apiKey:string;timeoutMs?:number;/** Permit plain HTTP to a private network name, such as a Compose service. */allowInsecureHttp?:boolean});
  submit(input:Submission,signal?:AbortSignal):Promise<Job>;
  /** Up to 500 jobs in one request. All are kept or none are, and results are in the order given. */
  submitMany(jobs:Omit<Submission,"predecessor_id">[],signal?:AbortSignal):Promise<(Job & {created:boolean})[]>;
  get(id:string,signal?:AbortSignal):Promise<Job>;
  cancel(id:string,signal?:AbortSignal):Promise<Job>;
  retry(id:string,signal?:AbortSignal):Promise<Job>;
  submitWorkflow(input:WorkflowSubmission,signal?:AbortSignal):Promise<Workflow>;
  workflow(id:string,action?:"get"|"cancel"|"retry",signal?:AbortSignal):Promise<Workflow>;
  workflows(filters?:{limit?:number;cursor?:string},signal?:AbortSignal):Promise<WorkflowPage>;
  overview(range?:"1h"|"24h"|"7d",signal?:AbortSignal):Promise<Overview>;
  recovery(filters?:{reason?:HoldReason;blocker?:string;after?:string},signal?:AbortSignal):Promise<RecoveryPage>;
  audit(filters?:{action?:string;resource_id?:string;before?:string;from?:string;to?:string},signal?:AbortSignal):Promise<{events:AuditEvent[];next_cursor:string|null}>;
  claim(input:{worker:string;types:string[];queues?:string[];limit?:number;lease_seconds?:number;wait_seconds?:number},signal?:AbortSignal):Promise<ClaimedJob[]>;
  heartbeat(id:string,leaseToken:string,leaseSeconds?:number,signal?:AbortSignal):Promise<{lease_expires_at:string}>;
  complete(id:string,leaseToken:string,result?:JSONValue,signal?:AbortSignal):Promise<void>;
  fail(id:string,leaseToken:string,error:string,retry?:boolean,signal?:AbortSignal):Promise<void>;
  stats(signal?:AbortSignal):Promise<{counts:Record<JobStatus,number>;queue_depth:number;completions_last_60s:number}>;
  dependencies(id:string,cursor?:string,signal?:AbortSignal):Promise<Dependencies>;
  attempts(id:string,before?:number,signal?:AbortSignal):Promise<{attempts:Attempt[];application_id:string;payload:JSONValue}>;
  createSchedule(input:ScheduleInput,signal?:AbortSignal):Promise<Schedule>;
  schedules(filters?:{limit?:number;cursor?:string},signal?:AbortSignal):Promise<{schedules:Schedule[];next_cursor:string|null}>;
  schedule(id:string,action?:"get"|"pause"|"resume",signal?:AbortSignal):Promise<Schedule>;
  list(filters?:{id?:string;schedule_id?:string;created_from?:string;created_to?:string;scheduled_from?:string;scheduled_to?:string;status?:JobStatus;type?:string;limit?:number;cursor?:string},signal?:AbortSignal):
    Promise<{jobs:Job[];next_cursor:string|null}>;
}
export interface Attempt {number:number;started_at:string;finished_at:string|null;outcome:string;failure:string|null;duration_ms:number|null}
export interface ScheduleInput {name:string;cron:string;type:string;queue?:string;payload:JSONValue}
export interface Schedule extends ScheduleInput {id:string;enabled:boolean;next_run:string}

export interface AuditEvent {
  id:string; occurred_at:string; actor:string; application_id:string; action:string;
  resource_id:string; previous:JSONValue; resulting:JSONValue; outcome:string;
}
export interface Overview {
  name:string; application_id:string; limit:number; schedules:number; as_of:string;
  max_concurrent:number; max_priority:number; allowed_queues:string[]; active:number; eligible:number;
  activity:{attempts:number; failed:number; expired:number; retries:number; queue_ms:number|null;
    execution_ms:number|null; queue_percentiles:number[]|null; execution_percentiles:number[]|null};
  queues:{name:string;pending:number;running:number}[];
  buckets:{start:string;completed:number}[];
}

export interface DependencyNode {
  id:string; predecessor_id:string|null; depth:number; type:string; status:JobStatus;
  eligibility:JobStatus|"dependency"|"scheduled"|"restricted"|"capacity"|"eligible";
  attempt_count:number; scheduled_at:string; completed_at:string|null;
}
export interface Dependencies {
  as_of:string; lineage:DependencyNode[]; children:DependencyNode[]; next_cursor:string|null;
}

/** Jobs start once every job named in `after` has succeeded. */
export interface WorkflowSubmission {
  name:string; idempotency_key?:string;
  jobs:(Omit<Submission,"predecessor_id"|"idempotency_key"> & {key:string; after?:string[]})[];
}
export interface WorkflowJob {
  id:string; key:string; after:string[]; type:string; queue:string; status:JobStatus; waiting_on:number;
  attempt_count:number; max_attempts:number; scheduled_at:string; started_at:string|null; completed_at:string|null;
}
export interface Workflow {
  id:string; name:string; status:"running"|"succeeded"|"failed"|"cancelled"; created_at:string; completed_at:string|null;
  counts:Record<JobStatus,number>; critical_path?:string[]; jobs?:WorkflowJob[];
}
export interface WorkflowPage {workflows:Workflow[]; next_cursor:string|null}

export type HoldReason="dead"|"cancelled"|"waiting";
export interface RecoveryPage {
  as_of:string; application_id:string; total:number; oldest_seconds:number; next_cursor:string|null;
  jobs:{id:string; predecessor_id:string; blocker:string; blocker_status:JobStatus;
    attempt_count:number; age_seconds:number; affected:number; reason:HoldReason}[];
}

export interface ClaimedJob {
  id:string; type:string; queue:string; payload:JSONValue; attempt:number; max_attempts:number;
  lease_token:string; lease_expires_at:string;
}
export interface HandlerContext {
  id:string; attempt:number; maxAttempts:number;
  /** Aborts when Relay may have given the job to another worker. Stop side effects when it does. */
  signal:AbortSignal;
}
export type Handler = (payload:any,context:HandlerContext)=>JSONValue|void|Promise<JSONValue|void>;
export class PermanentError extends Error { constructor(message:string); }
export class RelayWorker {
  constructor(client:RelayClient,handlers:Record<string,Handler>,options?:{
    queues?:string[]; concurrency?:number; leaseSeconds?:number; name?:string; waitSeconds?:number;
    onError?:(error:Error,job?:ClaimedJob)=>void;
  });
  run():Promise<void>;
  stop(graceMs?:number):Promise<void>;
}
