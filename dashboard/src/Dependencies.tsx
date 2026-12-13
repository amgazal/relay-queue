import React, { useEffect, useState } from 'react';
import type { Dependencies, DependencyNode } from '../../packages/relay-sdk/index';

function label(n:DependencyNode) {
  const reason = {
    dependency:'Waiting for predecessor', scheduled:'Waiting for scheduled time',
    restricted:'Restricted by policy', capacity:'At application limit',
    eligible:'Eligible · awaiting claim', running:'Running', dead:'Permanently failed',
    cancelled:'Cancelled', succeeded:'Succeeded', queued:'Queued'
  }[n.eligibility];
  return n.status==='queued' && n.attempt_count ? 'Retry pending · '+reason : reason;
}

type Props = {
  id:string;
  refresh:number;
  read:<T>(path:string)=>Promise<T>;
  select:(id:string)=>void;
};

export function DependencyPanel({id,refresh,read,select}:Props) {
  const [graph,setGraph]=useState<Dependencies>();
  const [error,setError]=useState(false);
  const [pages,setPages]=useState(['']);
  useEffect(()=>{
    let live=true;
    setError(false);
    setGraph(undefined);
    const cursor=pages[pages.length-1];
    read<Dependencies>('/v1/jobs/'+id+'/dependencies'+(cursor?'?after='+encodeURIComponent(cursor):''))
      .then(data=>{if(live)setGraph(data)})
      .catch(()=>{if(live)setError(true)});
    return ()=>{live=false};
  },[id,refresh,pages]);
  if(error) return <p role="alert">Dependency state unavailable. Refresh to try again.</p>;
  if(!graph) return <p>Checking eligibility…</p>;
  const blocker=graph.lineage.slice(0,-1).find(n=>n.status==='dead'||n.status==='cancelled');
  function stage(n:DependencyNode) {
    return <li key={n.id} data-state={n.status}>
      <small>Step {n.depth+1} · {n.type}</small>
      {n.id===id ? <strong>Current job · {id.slice(0,8)}</strong> :
        <button className="link mono" title={n.id} onClick={()=>select(n.id)}>{n.id.slice(0,8)} ↗</button>}
      <span>{label(n)}</span>
      {n.completed_at && <small>Finished {new Date(n.completed_at).toISOString()}</small>}
    </li>;
  }
  return <section className="dependencies" aria-label="Job connections">
    <h2>Dependency path</h2>
    <p>Root to current job · {new Date(graph.as_of).toISOString()}</p>
    <ol>{graph.lineage.map(stage)}</ol>
    {blocker && graph.lineage.at(-1)?.status==='queued' && <p role="status">{blocker.status==='dead' ?
      'A predecessor failed. Verify its receipt before retrying. Success releases pending work.' :
      'A predecessor was cancelled. Cancel pending descendants and submit a replacement chain.'}</p>}
    {!!graph.children.length && <>
      <h3>Direct dependents</h3>
      <p>Each branch waits for this job. Siblings may run in parallel.</p>
      <ul>{graph.children.map(stage)}</ul>
    </>}
    {(pages.length>1 || graph.next_cursor) && <div className="actions">
      <button disabled={pages.length===1} onClick={()=>setPages(pages.slice(0,-1))}>Previous branches</button>
      <button disabled={!graph.next_cursor} onClick={()=>setPages([...pages,graph.next_cursor!])}>More branches</button>
    </div>}
    {graph.lineage.at(-1)?.eligibility==='eligible' && <small>Worker availability and claim order are unknown.</small>}
  </section>;
}
