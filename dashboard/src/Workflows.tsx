import React, { useEffect, useState } from 'react';
import type { Workflow, WorkflowJob, WorkflowPage } from '../../packages/relay-sdk/index';

const box = { width: 152, height: 62, column: 194, row: 82 };

// Column = longest chain of prerequisites. Rows keep each job near its parents.
export function arrange(jobs: WorkflowJob[]) {
  const byKey = new Map(jobs.map(j => [j.key, j]));
  const depth = new Map<string, number>();
  const level = (key: string): number => {
    if (!depth.has(key)) depth.set(key, Math.max(-1, ...byKey.get(key)!.after.map(level)) + 1);
    return depth.get(key)!;
  };
  jobs.forEach(j => level(j.key));
  const columns: string[][] = [];
  for (const j of jobs) (columns[depth.get(j.key)!] ??= []).push(j.key);
  const place = new Map<string, { x: number; y: number }>();
  const tallest = Math.max(...columns.map(c => c.length));
  columns.forEach((keys, x) => {
    const pull = (key: string) => {
      const parents = byKey.get(key)!.after.map(p => place.get(p)!.y);
      return parents.length ? parents.reduce((a, b) => a + b, 0) / parents.length : 0;
    };
    if (x) keys.sort((a, b) => pull(a) - pull(b));
    keys.forEach((key, i) => place.set(key, { x: x * box.column, y: (i + (tallest - keys.length) / 2) * box.row }));
  });
  return { place, width: (columns.length - 1) * box.column + box.width, height: (tallest - 1) * box.row + box.height };
}

const elapsed = (from?: string | null, to?: string | null) => {
  if (!from) return '';
  const n = Math.max(0, (to ? Date.parse(to) : Date.now()) - Date.parse(from));
  return n < 1000 ? Math.round(n) + ' ms' : (n / 1000).toFixed(1) + ' s';
};
function describe(j: WorkflowJob) {
  if (j.status === 'queued') return j.waiting_on ? 'Waiting on ' + j.waiting_on : j.attempt_count ? 'Retrying soon' : 'Ready';
  if (j.status === 'dead') return 'Failed after ' + j.attempt_count + (j.attempt_count === 1 ? ' try' : ' tries');
  return (j.status === 'succeeded' ? 'Done' : j.status === 'running' ? 'Running' : 'Cancelled') + (j.started_at ? ' · ' + elapsed(j.started_at, j.completed_at) : '');
}

export function Graph({ workflow, select }: { workflow: Workflow; select: (id: string) => void }) {
  const jobs = workflow.jobs || [];
  const { place, width, height } = arrange(jobs);
  const path = workflow.critical_path || [];
  const critical = (a: string, b: string) => path.indexOf(a) >= 0 && path.indexOf(b) === path.indexOf(a) + 1;
  return <div className="scroll"><div className="graph" style={{ width, height }}>
    <svg width={width} height={height} aria-hidden="true">
      {jobs.flatMap(j => j.after.map(parent => {
        const a = place.get(parent)!, b = place.get(j.key)!;
        const x1 = a.x + box.width, y1 = a.y + box.height / 2, x2 = b.x, y2 = b.y + box.height / 2, mid = (x1 + x2) / 2;
        const done = jobs.find(p => p.key === parent)!.status === 'succeeded';
        return <path key={parent + '>' + j.key} className={critical(parent, j.key) ? 'critical' : done ? 'done' : ''} d={`M${x1} ${y1}C${mid} ${y1} ${mid} ${y2} ${x2} ${y2}`} />;
      }))}
    </svg>
    <ol>{jobs.map(j => <li key={j.key} style={{ left: place.get(j.key)!.x, top: place.get(j.key)!.y, width: box.width, height: box.height }}>
      <button data-state={j.status === 'queued' && j.waiting_on ? 'held' : j.status} className={path.includes(j.key) ? 'critical' : ''} onClick={() => select(j.id)}
        aria-label={`${j.key}, ${j.type}, ${describe(j)}${j.after.length ? ', after ' + j.after.join(' and ') : ''}`}>
        <strong>{j.key}</strong><small>{describe(j)}</small>
      </button>
    </li>)}</ol>
  </div></div>;
}

type Props = {
  refresh: number;
  id: string;
  open: (id: string) => void;
  call: <T>(path: string, method?: string, data?: unknown) => Promise<T>;
  select: (id: string) => void;
};
export function Workflows({ refresh, id, open, call, select }: Props) {
  const [page, setPage] = useState<WorkflowPage>();
  const [stack, setStack] = useState(['']);
  const [flow, setFlow] = useState<Workflow>();
  const [error, setError] = useState('');
  const [again, tick] = useState(0);
  const [busy, setBusy] = useState(false);
  const cursor = stack[stack.length - 1];
  useEffect(() => {
    let live = true, timer = 0;
    const load = id ? call<Workflow>('/v1/workflows/' + id).then(v => {
      if (!live) return;
      setFlow(v);
      if (v.status === 'running') timer = window.setTimeout(() => tick(n => n + 1), 1000);
    }) : call<WorkflowPage>('/v1/workflows?limit=10' + (cursor ? '&cursor=' + encodeURIComponent(cursor) : '')).then(v => { if (live) setPage(v); });
    load.then(() => { if (live) setError(''); }).catch(e => { if (live) setError((e as Error).message); });
    return () => { live = false; clearTimeout(timer); };
  }, [id, cursor, refresh, again]);
  async function change(action: 'cancel' | 'retry') {
    if (!confirm(action === 'cancel' ? 'Cancel every job that has not started?' : 'Give each failed job one more attempt?')) return;
    setBusy(true);
    try { setFlow(await call<Workflow>('/v1/workflows/' + id + '/' + action, 'POST')); tick(n => n + 1); }
    catch (e) { setError((e as Error).message); }
    finally { setBusy(false); }
  }
  if (id) {
    if (!flow || flow.id !== id) return error ? <p role="alert">{error}</p> : <p>Loading workflow…</p>;
    return <>
      <button onClick={() => { setFlow(undefined); open(''); }}>← Workflows</button>
      {error && <p role="alert">{error}</p>}
      <section>
        <div className="row">
          <h2>{flow.name}　<span className={'badge ' + tone(flow.status)}>{flow.status}</span></h2>
          <div className="actions">
            {flow.counts.dead > 0 && <button disabled={busy} onClick={() => change('retry')}>Retry failed jobs</button>}
            {flow.counts.queued > 0 && <button disabled={busy} onClick={() => change('cancel')}>Cancel remaining</button>}
          </div>
        </div>
        <p role="status">{flow.counts.succeeded} of {flow.jobs!.length} jobs done{flow.completed_at && ' in ' + elapsed(flow.created_at, flow.completed_at)}
          {flow.status === 'failed' && '. Jobs after the failure are held until it succeeds.'}</p>
        <Graph workflow={flow} select={select} />
        {!!flow.critical_path && flow.critical_path.length > 1 && <p>The highlighted chain set the finish time: {flow.critical_path.join(' → ')}</p>}
      </section>
    </>;
  }
  return <section>
    {error && <p role="alert">{error}</p>}
    {!page && !error && <p>Loading workflows…</p>}
    {page?.workflows.map(w => {
      const total = Object.values(w.counts).reduce((a, b) => a + b, 0);
      return <article key={w.id} className="row">
        <div><button className="link" onClick={() => open(w.id)}>{w.name}</button><small> {new Date(w.created_at).toISOString().slice(0, 19).replace('T', ' ')} UTC</small></div>
        <div className="progress" role="img" aria-label={`${w.counts.succeeded} of ${total} jobs done`}><i style={{ width: 100 * w.counts.succeeded / total + '%' }} /><b style={{ width: 100 * w.counts.dead / total + '%' }} /></div>
        <span className={'badge ' + tone(w.status)}>{w.status}</span>
      </article>;
    })}
    {page && !page.workflows.length && <p>No workflows yet. Submit one with <code>./relay workflow submit examples/workflow.json</code></p>}
    <div className="actions">
      <button disabled={stack.length === 1} onClick={() => setStack(stack.slice(0, -1))}>Newer</button>
      <button disabled={!page?.next_cursor} onClick={() => setStack([...stack, page!.next_cursor!])}>Older</button>
    </div>
  </section>;
}
const tone = (status: string) => status === 'failed' ? 'dead' : status;
