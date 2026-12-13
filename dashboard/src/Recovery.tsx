import React from 'react';
import type {RecoveryPage} from '../../packages/relay-sdk/index';

export type Preview = {
  days:number; as_of:string; database_bytes:number; attempts_bytes:number; audit_bytes:number; workers_bytes:number;
  states:{state:string; records:number; oldest:string; aged:number; candidates:number; estimated_bytes:number; active_parents:number}[];
};
const bytes=(n:number)=>n.toLocaleString()+' B';
const age=(s:number)=>s<60?s+'s':s<3600?Math.floor(s/60)+'m':Math.floor(s/3600)+'h '+Math.floor(s%3600/60)+'m';

export function Retention({data,change}:{data:Preview;change:(days:string)=>void}) {
  const totals=data.states.reduce((sum,row)=>sum+row.estimated_bytes,0);
  return <section className="recovery">
    <h2>Retention preview</h2>
    <p>Read only · Fleet snapshot at {new Date(data.as_of).toLocaleString()}</p>
    <label>Time since last update
      <select value={data.days} onChange={e=>change(e.target.value)}>
        {[1,7,30,90,365].map(n=><option key={n} value={n}>{n} days</option>)}
      </select>
    </label>
    <div className="cards">
      <article>Database<strong>{bytes(data.database_bytes)}</strong></article>
      <article>Candidate payload estimate<strong>{bytes(totals)}</strong></article>
      <article>Attempt history<strong>{bytes(data.attempts_bytes)}</strong></article>
      <article>Audit history<strong>{bytes(data.audit_bytes)}</strong></article>
    </div>
    <p>Only older successful jobs without active children qualify for review. Estimates exclude indexes and do not predict reclaimed disk space. Identity and replay data must remain available.</p>
    {!data.states.length && <p>No job history.</p>}
    {data.states.map(r=><article key={r.state}>
      <h3>{r.state} · {r.records.toLocaleString()} jobs</h3>
      <p>{r.aged} older than cutoff · {r.active_parents} with active children · {r.candidates} candidates · {bytes(r.estimated_bytes)} estimated</p>
      <small>Oldest update {new Date(r.oldest).toLocaleString()} · {r.state==='dead'?'Keep for manual retry':r.state==='cancelled'?'Preserve cancellation and dependency history':r.state==='succeeded'?'Keep successful identities for future dependencies':'Execution is still pending'}</small>
    </article>)}
    <p>Worker observations use {bytes(data.workers_bytes)}. Attempts, audit and worker records are excluded from payload estimates.</p>
  </section>;
}

export function Recovery({data,filters,change,select}:{data:RecoveryPage;filters:string;change:(s:string)=>void;select:(id:string)=>void}){
  const q=new URLSearchParams(filters);
  return <section className="recovery">
    <h2>Held work</h2>
    <small>Application {data.application_id} · {new Date(data.as_of).toLocaleString()}</small>
    <p>Normal waits resolve automatically. For a dead prerequisite, check its attempts and receiver receipt before retrying. Cancelled prerequisites require replacement work.</p>
    <label>Blocking status
      <select value={q.get('reason')||''} onChange={e=>change('reason='+e.target.value)}>
        <option value="">All held work</option><option value="waiting">Normal wait</option>
        <option value="dead">Failed prerequisite</option><option value="cancelled">Cancelled prerequisite</option>
      </select>
    </label>
    {q.has('blocker') && <button onClick={()=>change('')}>Clear blocker filter</button>}
    <h3>{data.total} held · oldest wait {age(data.oldest_seconds)}</h3>
    {!data.jobs.length && <p>No held jobs on this page.</p>}
    {data.jobs.map(j=><article key={j.id}>
      <strong>{j.reason==='waiting'?'Waiting':j.reason==='dead'?'Failed prerequisite':'Cancelled prerequisite'} · {age(j.age_seconds)}</strong>
      <p>Held job <button className="link mono" onClick={()=>select(j.id)}>{j.id}</button></p>
      <p>Predecessor <button className="link mono" onClick={()=>select(j.predecessor_id)}>{j.predecessor_id}</button></p>
      <p>Blocker · {j.blocker_status} · {j.attempt_count} {j.attempt_count===1?'attempt':'attempts'}</p>
      <div className="actions">
        <button onClick={()=>select(j.blocker)}>Inspect {j.blocker.slice(0,8)}</button>
        <button onClick={()=>change('blocker='+j.blocker)}>View {j.affected} affected</button>
      </div>
    </article>)}
  </section>;
}
