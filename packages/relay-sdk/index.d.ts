export type JSONValue = null | boolean | number | string | JSONValue[] | {[key:string]:JSONValue};
export type JobStatus = "queued"|"running"|"succeeded"|"dead"|"cancelled";
export interface Submission {
  type:string; payload:JSONValue; queue?:string; priority?:number; delay_seconds?:number;
  retry_initial_seconds?:number; retry_max_seconds?:number; max_attempts?:number; idempotency_key?:string;
}
export interface Job {
  id:string; type:string; queue:string; status:JobStatus; priority:number; attempt_count:number;
  max_attempts:number; scheduled_at:string; retry_initial_seconds?:number; retry_max_seconds?:number; schedule_id?:string; occurrence_at?:string; lease_expires_at?:string; created_at?:string; completed_at?:string; last_error?:string;
}
export type ErrorKind = "configuration"|"transport"|"timeout"|"cancelled"|"authentication"|"authorization"|
  "validation"|"rate_limit"|"missing"|"conflict"|"api"|"protocol";
export class RelayError extends Error {
  constructor(kind:ErrorKind,status?:number);
  readonly kind:ErrorKind; readonly status?:number;
}
export class RelayClient {
  constructor(options:{baseUrl:string;apiKey:string;timeoutMs?:number});
  submit(input:Submission,signal?:AbortSignal):Promise<Job>;
  get(id:string,signal?:AbortSignal):Promise<Job>;
  cancel(id:string,signal?:AbortSignal):Promise<Job>;
  retry(id:string,signal?:AbortSignal):Promise<Job>;
  stats(signal?:AbortSignal):Promise<{counts:Record<JobStatus,number>;queue_depth:number;completions_last_60s:number}>;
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
