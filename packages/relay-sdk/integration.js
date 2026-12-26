// Runs the SDK worker against a real Relay API.
// RELAY_URL and RELAY_API_KEY select it. CI starts one.
import {test} from "node:test";
import assert from "node:assert/strict";
import {setTimeout as sleep} from "node:timers/promises";
import {RelayClient,RelayWorker,PermanentError} from "./index.js";

const client=new RelayClient({baseUrl:process.env.RELAY_URL,apiKey:process.env.RELAY_API_KEY});
const kind="sdk."+Date.now();
const settled=async id=>{for(;;){const j=await client.get(id);if(["succeeded","dead"].includes(j.status))return j;await sleep(25);}};
const once=(type,payload,more={})=>client.submit({type:kind+"."+type,payload,retry_initial_seconds:1,retry_max_seconds:1,...more});

test("a worker runs, retries, gives up and stops cleanly",{timeout:40000},async()=>{
  const errors=[]; let running=0,peak=0;
  const worker=new RelayWorker(client,{
    [kind+".add"]:({a,b})=>a+b,
    [kind+".flaky"]:(_,{attempt})=>{if(attempt===1)throw new Error("first try fails");return {attempt};},
    [kind+".bad"]:()=>{throw new PermanentError("unsupported file");},
    [kind+".slow"]:async()=>{peak=Math.max(peak,++running);await sleep(120);running--;}
  },{concurrency:3,leaseSeconds:5,name:"sdk-test",onError:e=>errors.push(e.message)});
  const done=worker.run();
  const add=await settled((await once("add",{a:2,b:3})).id);
  assert.equal(add.result,5);
  const flaky=await settled((await once("flaky",{})).id);
  assert.deepEqual([flaky.status,flaky.attempt_count,flaky.result],["succeeded",2,{attempt:2}]);
  const bad=await settled((await once("bad",{})).id);
  assert.deepEqual([bad.status,bad.attempt_count,bad.last_error],["dead",1,"unsupported file"]);
  assert.deepEqual(errors,["first try fails","unsupported file"]);
  const slow=await Promise.all(Array.from({length:9},(_,i)=>once("slow",i)));
  await Promise.all(slow.map(j=>settled(j.id)));
  assert.equal(peak,3);
  const last=await once("slow",1); await sleep(60);
  await worker.stop(); await done;
  assert.equal((await client.get(last.id)).status,"succeeded");
});

test("a batch is kept whole and can be sent again",async()=>{
  const jobs=Array.from({length:120},(_,i)=>({type:kind+".batch",payload:i,idempotency_key:kind+"-"+i}));
  const first=await client.submitMany(jobs);
  assert.ok(first.every(j=>j.created));
  const again=await client.submitMany(jobs);
  assert.deepEqual(again.map(j=>[j.id,j.created]),first.map(j=>[j.id,false]));
  await assert.rejects(client.submitMany([{type:kind+".lost",payload:1},{type:"",payload:1}]),{kind:"validation",message:/jobs\[1\]/});
  assert.equal((await client.list({type:kind+".lost"})).jobs.length,0);
  await Promise.all(first.map(j=>client.cancel(j.id)));
});

test("a long handler keeps its lease",{timeout:20000},async()=>{
  const worker=new RelayWorker(client,{[kind+".long"]:async(_,{signal})=>{await sleep(7000);assert.equal(signal.aborted,false);return "kept";}},{leaseSeconds:5});
  const done=worker.run();
  const job=await settled((await once("long",{})).id);
  assert.deepEqual([job.status,job.attempt_count,job.result],["succeeded",1,"kept"]);
  await worker.stop(); await done;
});

test("a wrong key stops the worker instead of looping",async()=>{
  const wrong=new RelayClient({baseUrl:process.env.RELAY_URL,apiKey:"x".repeat(40)});
  await assert.rejects(new RelayWorker(wrong,{a(){}}).run(),{kind:"authentication"});
});
