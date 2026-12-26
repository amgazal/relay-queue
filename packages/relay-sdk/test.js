import {test} from "node:test";
import assert from "node:assert/strict";
import {createServer} from "node:http";
import {RelayClient,RelayError} from "./index.js";

test("wire contract, errors, aborts and explicit replays",async()=>{
  const id="00000000-0000-4000-8000-000000000001";
  const job={id,type:"demo.noop",queue:"default",status:"queued",priority:0,attempt_count:0,max_attempts:5,scheduled_at:new Date().toISOString()};
  let status=200, reply=JSON.stringify(job), hang=false;
  const requests=[];
  const server=createServer(async(req,res)=>{
    let body=""; for await(const chunk of req) body+=chunk;
    requests.push([req.method,req.url,req.headers.authorization,body]);
    if(!hang) res.writeHead(status).end(reply);
  });
  await new Promise(resolve=>server.listen(0,"127.0.0.1",resolve));
  const options={baseUrl:"http://127.0.0.1:"+server.address().port,apiKey:"private-fixture"};
  const client=new RelayClient(options);
  try {
    const input={type:"demo.noop",payload:{x:1},idempotency_key:"stable",delay_seconds:4};
    for(let i=0;i<2;i++) assert.equal((await client.submit(input)).id,id);
    assert.deepEqual(requests[0],["POST","/v1/jobs","Bearer private-fixture",JSON.stringify(input)]);
    assert.deepEqual(requests[0],requests[1]);
    await client.cancel(id); await client.retry(id);await client.get(id);
    assert.deepEqual(requests.slice(2).map(r=>r.slice(0,2)),[["POST","/v1/jobs/"+id+"/cancel"],["POST","/v1/jobs/"+id+"/retry"],["GET","/v1/jobs/"+id]]);
    reply=JSON.stringify({jobs:[job],next_cursor:null});
    assert.equal((await client.list({limit:2})).jobs.length,1);
    await client.attempts(id,5);
    await client.stats();
    await client.createSchedule({type:"demo.sleep",cron:"0 0 * * *",name:"night",payload:{}});
    await client.schedules({limit:4});
    await client.schedule(id,"pause");
    await client.schedule(id,"resume");
    assert.deepEqual(requests.slice(-6).map(r=>r.slice(0,2)),[
      ["GET","/v1/jobs/"+id+"/attempts?before=5"],["GET","/v1/stats"],
      ["POST","/v1/schedules"],["GET","/v1/schedules?limit=4"],
      ["DELETE","/v1/schedules/"+id],["POST","/v1/schedules/"+id+"/resume"]]);
    reply=JSON.stringify({...job,predecessor_id:id});
    await client.submit({...input,predecessor_id:id});
    assert.equal(JSON.parse(requests.at(-1)[3]).predecessor_id,id);
    await client.dependencies(id,id);
    assert.equal(requests.at(-1)[1],"/v1/jobs/"+id+"/dependencies?after="+id);
    await client.overview("24h");
    await client.audit({action:"job.cancel",before:"42"});
    assert.deepEqual(requests.slice(-2).map(r=>r.slice(0,2)),[
      ["GET","/v1/overview?range=24h"],["GET","/v1/audit?action=job.cancel&before=42"]]);
    for(const [s,kind] of [[403,"authorization"],[401,"authentication"],[429,"rate_limit"],[400,"validation"],[503,"api"]]){
      status=s;reply="private-fixture";await assert.rejects(client.get(id),e=>e instanceof RelayError && e.kind===kind && !e.message.includes(reply));
    }
    status=400;reply=JSON.stringify({error:{code:"INVALID",message:"Use a predecessor job UUID."}});
    await assert.rejects(client.get(id),/validation\): Use a predecessor job UUID/);
    assert.throws(()=>new RelayClient({baseUrl:"http://example.com",apiKey:"x"}),/use an https URL/);
    status=200;
    for(reply of ["{","{}"]) await assert.rejects(client.get(id),{kind:"protocol"});
    hang=true;
    await assert.rejects(new RelayClient({...options,timeoutMs:30}).get(id),{kind:"timeout"});
    await assert.rejects(client.get(id,AbortSignal.abort()),{kind:"cancelled"});
  } finally {server.closeAllConnections(); await new Promise(resolve=>server.close(resolve));}
});

test("workflow contract",async()=>{
  const id="00000000-0000-4000-8000-000000000001";
  const flow={id,name:"nightly",status:"running",created_at:new Date().toISOString(),completed_at:null,counts:{queued:2},jobs:[]};
  let reply=flow;
  const seen=[];
  const server=createServer(async(req,res)=>{
    let body=""; for await(const chunk of req) body+=chunk;
    seen.push([req.method,req.url,body]);
    res.writeHead(200).end(JSON.stringify(reply));
  });
  await new Promise(resolve=>server.listen(0,"127.0.0.1",resolve));
  const client=new RelayClient({baseUrl:"http://127.0.0.1:"+server.address().port,apiKey:"private-fixture"});
  try {
    const input={name:"nightly",jobs:[{key:"a",type:"demo.noop",payload:{}},{key:"b",type:"demo.noop",payload:{},after:["a"]}]};
    assert.equal((await client.submitWorkflow(input)).id,id);
    await client.workflow(id); await client.workflow(id,"cancel"); await client.workflow(id,"retry");
    assert.deepEqual(seen,[["POST","/v1/workflows",JSON.stringify(input)],["GET","/v1/workflows/"+id,""],
      ["POST","/v1/workflows/"+id+"/cancel",""],["POST","/v1/workflows/"+id+"/retry",""]]);
    reply={workflows:[flow],next_cursor:null};
    assert.equal((await client.workflows({limit:1})).workflows.length,1);
    reply={...flow,status:"unknown"};
    await assert.rejects(client.workflow(id),e=>e instanceof RelayError&&e.kind==="protocol");
    await assert.rejects(client.workflow(id,"delete"),e=>e.kind==="validation");
  } finally { server.close(); }
});
