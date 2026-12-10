export type JSONValue = null | boolean | number | string | JSONValue[] | {[key:string]:JSONValue};
export type JobStatus = "queued"|"running"|"succeeded"|"dead"|"cancelled";
export interface Submission {
  type:string; payload:JSONValue; queue?:string; priority?:number; delay_seconds?:number;
  max_attempts?:number; idempotency_key?:string;
}
export interface Job {
  id:string; type:string; queue:string; status:JobStatus; priority:number; attempt_count:number;
  max_attempts:number; scheduled_at:string; created_at?:string; completed_at?:string; last_error?:string;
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
  list(filters?:{status?:JobStatus;type?:string;limit?:number;cursor?:string},signal?:AbortSignal):
    Promise<{jobs:Job[];next_cursor:string|null}>;
}
