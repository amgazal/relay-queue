import { Recovery, Retention, type Preview } from './Recovery';
import type { RecoveryPage } from '../../packages/relay-sdk/index';
import React, { useEffect, useState, FormEvent } from 'react';
import { createRoot } from 'react-dom/client';
import './style.css';
import { Workflows } from './Workflows';
import { DependencyPanel } from './Dependencies';
import type { AuditEvent, Overview, Job, Attempt, Schedule, JobStatus } from '../../packages/relay-sdk/index';
type Detail = Job & {
  schedule_id?: string;
  occurrence_at?: string;
  lease_expires_at?: string;
  retry_initial_seconds: number;
  retry_max_seconds: number;
};
type History = {
  attempts: Attempt[];
  payload: unknown;
  application_id: string;
  cancelled_at: string | null;
};
type Page = {
  events?: AuditEvent[];
  jobs?: Detail[];
  schedules?: Schedule[];
  next_cursor: string | null;
};
type Stats = {
  counts: Record<JobStatus, number>;
  completions_last_60s: number;
};
type Fleet = {
  applications: {
    id: string;
    name: string;
    max_concurrent: number;
    max_priority: number;
    active_keys: number;
    status: string;
    total: number;
    submissions_per_minute: number;
    schedules: number;
    queued: number;
    running: number;
  }[];
  workers: {
    id: string;
    worker: string;
    version: string;
    lastSeen?: string;
    state: string;
    active: number;
    concurrency: number;

  }[];
};
type Request = <T>(path: string, method?: string, data?: unknown) => Promise<T>;
const actions:Record<string,string> = {
  'job.link':'Predecessor linked','job.retry':'Job retried','job.cancel':'Job cancelled','schedule.create':'Schedule created',
  'schedule.edit':'Schedule changed','schedule.pause':'Schedule paused','schedule.resume':'Schedule resumed',
  'credential.issue':'Credential issued','credential.revoke':'Credential revoked','application.policy':'Application policy changed'
};
const states = ['queued', 'running', 'succeeded', 'dead', 'cancelled'];
const stamp = (t?: string | null) => t ? new Date(t).toLocaleString('en-GB', {
  timeZone: 'UTC',
  dateStyle: 'medium',
  timeStyle: 'medium'
}) : '—';
const clock = (t: string) => new Date(t).toISOString().slice(11, 16);
const ms = (n: number | null) => n == null ? '—' : n.toFixed(1) + ' ms';
const rate = (n:number,total:number) => total ? (100*n/total).toFixed(1)+'%' : '—';
const fields = (e: FormEvent<HTMLFormElement>) => Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>;
const logo = <div className="logo">
    <svg width="30" height="30" viewBox="0 0 30 30" aria-hidden="true">
      <path fill="#96f2d2" d="M1 4h17l10 11-10 11H1l10-11z" />
      <path fill="#192332" d="M1 9h9l5 6-5 6H1l6-6z" />
    </svg>Relay
  </div>;
function Badge({
  value
}: {
  value: string;
}) {
  return <span className={'badge ' + value}>{value}</span>;
}
function App() {
  const [key, setKey] = useState(''),
    [operator, setOperator] = useState(false);
  if (!key) return <main className="login">
    <form onSubmit={e => {
      e.preventDefault();
      const v = fields(e);
      setOperator(v.access === 'Observer');
      setKey(v.key.trim());
    }}>
      {logo}
      <h1>Open your console</h1>
      <p>Local workspace · 127.0.0.1</p>
      <label>Access
        <select name="access">
          <option>Application</option>
          <option>Observer</option>
        </select>
      </label>
      <label>Access key
        <input name="key" type="password" autoComplete="off" required />
      </label>
      <button className="primary">Connect</button>
      <small>Keys stay in memory until you disconnect or reload. Use an observer key for read-only fleet access.</small>
    </form>
  </main>;
  return <Console token={key} operator={operator} exit={() => setKey('')} />;
}
function Console({
  token,
  operator,
  exit
}: {
  token: string;
  operator: boolean;
  exit: () => void;
}) {
  const views = operator ? ['Applications', 'Workers', 'Audit','Retention'] : ['Overview', 'Jobs', 'Workflows', 'Schedules', 'Queues', 'Audit', 'API reference','Recovery'];
  const [search, find] = useState('');
  const [flow, openFlow] = useState('');
  const [view, go] = useState(views[0]),
    [range, setRange] = useState('1h'),
    [tick, update] = useState(0);
  const [info, summary] = useState<Overview>(),
    [stats, count] = useState<Stats>(),
    [fleet, observe] = useState<Fleet>();
  const [held,setHeld]=useState<RecoveryPage>();
  const [preview,setPreview]=useState<Preview>();
  const [page, show] = useState<Page>(),
    [stack, paginate] = useState(['']),
    [filters, filter] = useState('');
  const [job, inspect] = useState<Detail>(),
    [history, record] = useState<History>(),
    [error, warn] = useState(''),
    [connected, online] = useState(false);
  const [busy, working] = useState(false),
    [modal, open] = useState(''),
    [notice, say] = useState('');
  const [pending, submitting] = useState(false),
    [docs, spec] = useState<Record<string, Record<string, {
      summary: string;
    }>>>();
  const api: Request = async (path, method = 'GET', data) => {
    const res = await fetch(path, {
      method,
      headers: {
        Authorization: 'Bearer ' + token,
        'X-Relay-UI': '1',
        'Content-Type': 'application/json'
      },
      body: JSON.stringify(data),
      signal: AbortSignal.timeout(8500)
    });
    const result = await res.json();
    if (res.status === 401) {
      online(false);
      setHeld(undefined); setPreview(undefined);
      summary(undefined);
      count(undefined);
      observe(undefined);
      show(undefined);
      inspect(undefined);
      record(undefined);
      open('');
    }
    if (!res.ok) throw Error(result.error?.message || 'Access denied or Relay is unavailable.');
    return result;
  };
  function navigate(v: string, query = '') {
    setHeld(undefined); setPreview(undefined);
    openFlow('');
    go(v);
    filter(query);
    paginate(['']);
    show(undefined);
    inspect(undefined);
    record(undefined);
    warn('');
    say('');
    update(i => i + 1);
  }
  const base = '/v1/',
    schedules = view === 'Schedules',
    cursor = stack[stack.length - 1];
  useEffect(() => {
    let live = true;
    async function refresh() {
      working(true);
      try {
        if (view==='Recovery'){
          const params=new URLSearchParams(filters);
          if(cursor)params.set('after',cursor);
          const data=await api<RecoveryPage>(base+'recovery?'+params);
          if(live)setHeld(data);
        } else if (view==='Retention'){
          const data=await api<Preview>('/observer/retention?'+filters);
          if(live)setPreview(data);
        } else if (view === 'Audit') {
          const params = new URLSearchParams(filters);
          if (cursor) params.set('before',cursor);
          const data = await api<Page>((operator ? '/observer/' : base) + 'audit?' + params);
          if (live) show(data);
        } else if (operator) {
          const data = await api<Fleet>('/observer');
          if (live) observe(data);
        } else {
          const [o, s] = await Promise.all([api<Overview>(base + 'overview?range=' + range), api<Stats>(base + 'stats')]);
          if (!live) return;
          summary(o);
          count(s);
          if (view === 'API reference') {
            const schema = await (await fetch('/openapi.json')).json();
            if (live) spec(schema.paths);
          } else if (job) {
            const [audit, j, h] = await Promise.all([api<Page>(base + "audit?resource_id=" + job.id),api<Detail>(base + 'jobs/' + job.id), api<History>(base + 'jobs/' + job.id + '/attempts')]);
            if (live) {
              inspect(j);
              record(h);
              show(audit);
            }
          } else if (schedules && filters.startsWith('id=')) {
            const schedule = await api<Schedule>(base+'schedules/'+filters.slice(3));
            if (live) show({schedules:[schedule],next_cursor:null});
          } else if (view !== 'Queues' && view !== 'Workflows') {
            const params = new URLSearchParams(filters);
            params.set('limit', view === 'Overview' ? '5' : '10');
            if (cursor) params.set('cursor', cursor);
            const data = await api<Page>(base + (schedules ? 'schedules' : 'jobs') + '?' + params);
            if (live) show(data);
          }
        }
        if (live) {
          warn('');
          online(true);
        }
      } catch (e) {
        if (live) {
          warn((e as Error).message);
          online(false);
        }
      } finally {
        if (live) working(false);
      }
    }
    refresh();
    return () => {
      live = false;
    };
  }, [tick, view, range, cursor, filters, job?.id]);
  useEffect(() => {
    if (view !== 'Workers') return;
    const timer = setInterval(() => update(i => i + 1), 5000);
    return () => clearInterval(timer);
  }, [view]);
  async function mutate(path: string, method: string, data: unknown, message: string) {
    if (pending || !confirm(message)) return;
    submitting(true);
    try {
      const item = await api<{
        id: string;
      }>(base + path, method, data);
      open('');
      say(message.split('?')[0] + ' · accepted · ' + item.id);
      if (data && !job) {
        paginate(['']);
        filter('');
      }
      update(i => i + 1);
    } catch (e) {
      warn((e as Error).message);
      if (modal) alert((e as Error).message);
    } finally {
      submitting(false);
    }
  }
  function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const v = fields(e);
    if (modal.startsWith('edit')) return mutate('schedules/' + modal.slice(4), 'PATCH', {
      cron: v.cron
    }, 'Replace the UTC expression and recompute the next run?');
    try {
      const common = {
        type: v.type,
        queue: v.queue,
        payload: JSON.parse(v.payload)
      };
      if (modal === 'schedule') return mutate('schedules', 'POST', {
        ...common,
        name: v.name,
        cron: v.cron
      }, 'Create this recurring schedule?');
      return mutate('jobs', 'POST', {
        ...common,
        predecessor_id: v.parent?.trim() || undefined,
        delay_seconds: +v.delay,
        max_attempts: +v.attempts,
        priority: +v.priority,
        retry_initial_seconds: +v.initial,
        retry_max_seconds: +v.maximum,
        idempotency_key: v.key
      }, 'Submit this job?');
    } catch {
      alert('Enter valid JSON in Payload.');
    }
  }
  const buckets = info?.buckets || [],
    peak = Math.max(1, ...buckets.map(b => b.completed));
  const list = page?.jobs || [],
    selected = page?.schedules?.find(s => 'edit' + s.id === modal);
  const table = <div className="scroll">
    <table>
      <thead>
        <tr>{['Job ID', 'Type', 'Status', 'Queue', 'Attempts', 'Created · UTC'].map(s => <th key={s}>{s}</th>)}</tr>
      </thead>
      <tbody>{list.map(j => <tr key={j.id}>
          <td>
            <button className="link mono" title={j.id} onClick={() => {
              go('Jobs');
              inspect(j);
              record(undefined);
              say('');
            }}>{j.id.slice(0, 8)} ↗</button>
          </td>
          <td>{j.type}</td>
          <td>
            <Badge value={j.status} />
          </td>
          <td>{j.queue}</td>
          <td>{j.attempt_count} / {j.max_attempts}</td>
          <td>{stamp(j.created_at)}</td>
        </tr>)}</tbody>
    </table>
    {!list.length && <p>{busy ? 'Loading jobs…' : 'No jobs match this view.'}</p>}
  </div>;
  return <div className="layout">
    <aside>
      {logo}
      <small>{operator ? 'Operations' : 'Workspace'}</small>
      <nav>{views.map((v, i) => <button key={v} aria-current={v === view ? 'page' : undefined} onClick={() => navigate(v)}>
          <span aria-hidden>{(operator ? ['▥', '◉', '≡','◷'] : ['⊞', '☷', '⋔', '◷', '≋', '≡', '⌘','↻'])[i]}</span>
          {v}
        </button>)}</nav>
      <footer>
        <small>Connection</small>
        <strong>{operator ? 'Observer' : info?.name || 'Application'}</strong>
        <button onClick={exit}>Disconnect</button>
      </footer>
    </aside>
    <main>
      <header>
        <div>Relay
          <b>/</b>
          {operator ? 'Fleet' : info?.name || 'Application'}
          <b>/</b>
          {view}
        </div>
        <div>
          <Badge value={connected ? 'connected' : busy ? 'connecting' : 'disconnected'} />
          <button disabled={busy} onClick={() => update(i => i + 1)}>↻ Refresh</button>
        </div>
      </header>
      <div className="body">
        <div className="title">
          <div>
            <h1>{job ? 'Job details' : view}</h1>
            <p>{operator ? 'Read-only fleet snapshot' : view==='Recovery' ? 'Dependency waiting and intervention' : info ? 'Updated ' + stamp(info.as_of) + ' UTC · ' + (info.limit || 'Unlimited') + ' submissions/min' : 'Application access'}</p>
          </div>
          {connected && !operator && !job && view !== 'Recovery' && view !== 'Workflows' && view !== 'Audit' && view !== 'API reference' && <button className="primary" onClick={() => open(schedules ? 'schedule' : 'job')}>＋ {schedules ? 'New schedule' : 'Submit job'}</button>}
        </div>
        {error && <div role="alert">{error} {info || fleet ? 'Displayed data may be stale.' : ''}</div>}
        {notice && <p role="status">{notice}</p>}
        {busy && <small role="status">Refreshing…</small>}
        {view==='Retention' && preview && <Retention data={preview} change={d=>navigate('Retention','days='+d)}/>}
        {view==='Recovery' && held && <>
          <Recovery data={held} filters={filters} change={q=>navigate('Recovery',q)} select={async id=>{
            try {
              const j=await api<Detail>(base+'jobs/'+id);
              navigate('Jobs');
              inspect(j);
            } catch(e){warn((e as Error).message)}
          }}/>
          <div className="actions">
            <button disabled={stack.length===1} onClick={()=>paginate(stack.slice(0,-1))}>Previous held jobs</button>
            <span>Page {stack.length}</span>
            <button disabled={!held.next_cursor} onClick={()=>paginate([...stack,held.next_cursor!])}>More held jobs</button>
          </div>
        </>}
        {view === 'Overview' && stats && info && <>
          <div className="cards">{Object.entries({
              Total: Object.values(stats.counts).reduce((a, b) => a + b, 0),
              queued: stats.counts.queued,
              running: stats.counts.running,
              succeeded: stats.counts.succeeded,
              dead: stats.counts.dead,
              cancelled: stats.counts.cancelled
            }).map(([k, n]) => <button key={k} onClick={() => navigate('Jobs', k === 'Total' ? '' : 'status=' + k)}>
              <span>{k === 'queued' ? 'Queued' : k}</span>
              <strong>{n.toLocaleString()}</strong>
            </button>)}</div>
          <div className="panels">
            <section>
              <div className="row">
                <h2>Completions</h2>
                <select aria-label="Activity window" value={range} onChange={e => setRange(e.target.value)}>{['1h', '24h', '7d'].map(x => <option key={x}>{x}</option>)}</select>
              </div>
              <p>{stats.completions_last_60s} successful jobs in the last minute</p>
              <svg viewBox="0 0 520 156" role="img" aria-label="Successful jobs in twelve UTC intervals">
 {[0, 1, 2].map(i => <path key={i} d={'M0 ' + (14 + 56 * i) + 'h520'} stroke="#e4e9f2" strokeDasharray="4 3" />)}
 {buckets.map((b, i) => {
                  const h = 100 * b.completed / peak;
                  return <g key={i}>
                  <title>{stamp(b.start)} UTC · {b.completed} completions</title>
                  <rect x={8 + i * 43} width="28" y={126 - h} height={h} rx="4" fill="#5456d7" />
                  <text x={22 + i * 43} y={119 - h} textAnchor="middle">{b.completed}</text>
                  {i % 2 === 0 && <text x={22 + i * 43} y="148" textAnchor="middle">{range === '7d' ? b.start.slice(5, 10) : clock(b.start)}</text>}
                </g>;
                })}</svg>
              <small>UTC · {range === '1h' ? '5 min' : range === '24h' ? '2 h' : '14 h'} buckets</small>
            </section>
            <section>
              <h2>Execution · {range}</h2>
              <dl>{Object.entries({
                  'Failed attempts': info.activity.failed,
                  'Retry attempts': info.activity.retries,
                  'Expired attempts': info.activity.expired,
                  'Mean queue wait': ms(info.activity.queue_ms),
                  'Mean execution': ms(info.activity.execution_ms),
                  'Active schedules · now': info.schedules
                }).map(([k, v]) => <React.Fragment key={k}>
                  <dt>{k}</dt>
                  <dd>{v}</dd>
                </React.Fragment>)}</dl>
            </section>
          </div>
          <section>
            <div className="row"><h2>Execution capacity</h2><Badge value={info.max_concurrent && info.active >= info.max_concurrent ? 'At limit' : 'Within policy'} /></div>
            <p>{info.active} running · {info.max_concurrent ? info.max_concurrent+' allowed · '+Math.max(0,info.max_concurrent-info.active)+' available under policy · '+Math.round(100*info.active/info.max_concurrent)+'% used' : 'No application cap'} · {info.eligible} eligible queued</p>
            <p>Priority ceiling {info.max_priority} · Routes {info.allowed_queues.join(', ') || 'All'}</p>
            <small>Physical worker availability is separate. Running includes leases awaiting recovery.</small>
          </section>
          <section>
            <h2>Attempt latency · {range}</h2>
            <div className="scroll"><table><thead><tr><th>Duration</th><th>p50</th><th>p95</th><th>p99</th></tr></thead>
            <tbody className="percentiles">{[info.activity.queue_percentiles,info.activity.execution_percentiles].map((series,i)=>
              <tr key={i}><th>{i ? 'Execution' : 'Eligible wait'}</th>{[0,1,2].map(n=><td key={n}>{ms(series?.[n] ?? null)}</td>)}</tr>)}</tbody></table></div>
            <p>{info.activity.attempts} starts · {rate(info.activity.retries,info.activity.attempts)} retries · {rate(info.activity.failed,info.activity.attempts)} failed</p>
          </section>
          <details>
            <summary>How metrics are counted</summary>
            <p>Cards count retained jobs now. Queue depth includes delayed work. Execution uses attempts started in the selected window. Retries count starts after the first. Mean execution covers finished attempts. Shares use all starts in the window. Queue wait measures the later of parent success and initial due time to first start, including overdue occurrences. Execution includes finished attempts through recorded closure, including expiry. A dash means no samples.</p>
          </details>
          <section>
            <div className="row">
              <h2>Recent jobs</h2>
              <button className="link" onClick={() => navigate('Jobs')}>View all →</button>
            </div>
            {table}
          </section>
        </>}
        {view === 'Workflows' && !job && <Workflows refresh={tick} id={flow} open={openFlow} call={api} select={async id => {
          try {
            const next = await api<Detail>(base + 'jobs/' + id);
            navigate('Jobs');
            inspect(next);
          } catch (e) { warn((e as Error).message); }
        }}/>}
        {view === 'Queues' && info && <section>
          <h2>Routes · first 50 by depth</h2>
          {info.queues.map(q => <p key={q.name}>
            <strong>{q.name}</strong>　
            {q.pending} queued　
            {q.running} running
          </p>)}
          {!info.queues.length && <p>No routes used yet.</p>}
          <p>Queued includes delayed jobs. A route can exist without a matching worker.</p>
        </section>}
        {view === 'Jobs' && !job && <>
          <form key={filters} className="filters" onSubmit={e => {
            e.preventDefault();
            const query = new URLSearchParams();
            for (const [k, v] of Object.entries(fields(e))) if (v.trim()) query.set(k, k.includes('_from') || k.includes('_to') ? new Date(v).toISOString() : v.trim());
            navigate('Jobs', query.toString());
          }}>
            {['id', 'type', 'status', 'schedule_id', 'created_from', 'created_to', 'scheduled_from', 'scheduled_to'].map((k, i) => {
              const v = new URLSearchParams(filters).get(k) || '';
              return <label key={k}>{['Job ID', 'Type', 'Status', 'Schedule ID', 'Created from', 'Created before', 'Scheduled from', 'Scheduled before'][i]}
 {i === 2 ? <select name={k} defaultValue={v}>
                <option value="">All states</option>
                {states.map(s => <option key={s}>{s}</option>)}
              </select> : <input type={i > 3 ? 'datetime-local' : 'text'} name={k} defaultValue={v && i > 3 ? new Date(Date.parse(v) - new Date(v).getTimezoneOffset() * 60000).toISOString().slice(0, 16) : v} />}</label>;
            })}
            <button>Apply filters</button>
            <button type="button" onClick={() => navigate('Jobs')}>Reset</button>
            <small>Dates use browser local time. Application fixed by key.</small>
          </form>
          <section>{table}</section>
        </>}
        {job && <>
          <button onClick={() => navigate('Jobs', filters)}>← Jobs</button>
          <section>
            <div className="row">
              <h2>
                {job.type}　
                <Badge value={job.status} />
              </h2>
              {['queued', 'dead'].includes(job.status) && <button disabled={pending} onClick={() => mutate('jobs/' + job.id + (job.status === 'dead' ? '/retry' : '/cancel'), 'POST', undefined, job.status === 'dead' ? 'Retry this same job with one extra attempt?' : 'Cancel this queued job?')}>{job.status === 'dead' ? 'Retry job' : 'Cancel job'}</button>}
            </div>
            <p className="mono">{job.id}</p>
            <p>Application {info?.name} · {history?.application_id}</p>
            <p>Route {job.queue} · priority {job.priority} · {job.attempt_count} of {job.max_attempts} attempts · equal jitter from a {job.retry_initial_seconds}s base to a {job.retry_max_seconds}s cap</p>
            <p>Scheduled time · {stamp(job.scheduled_at)} UTC　Lease expires · {stamp(job.lease_expires_at)}</p>
            {job.workflow_id && <p>Workflow job <strong>{job.workflow_key}</strong>　<button className="link" onClick={() => { const id = job.workflow_id!; navigate('Workflows'); openFlow(id); }}>Open workflow</button></p>}
            {job.schedule_id && <p>Schedule {job.schedule_id} · occurrence {stamp(job.occurrence_at)} UTC</p>}
            <p>Sanitized payload · other values withheld</p>
            <pre>{JSON.stringify(history?.payload, null, 2)}</pre>
          </section>
          {!job.workflow_id && <DependencyPanel key={job.id} id={job.id} read={api} refresh={tick} select={async id=>{
            try {
              const next=await api<Detail>(base+'jobs/'+id);
              show(undefined);
              record(undefined);
              inspect(next);
              say('');
            } catch { warn('Could not open related job.'); }
          }}/>}
          <section>
            <h2>{job.type === 'webhook.deliver' ? 'Webhook delivery' : 'Execution'} timeline · UTC</h2>
            <ol>
              <li>{stamp(job.created_at)} · Created</li>
              {history && history.attempts.at(-1)?.number! > 1 && <li>
                <button onClick={async () => {
                  try {
                    const h = await api<History>(base + 'jobs/' + job.id + '/attempts?before=' + history.attempts.at(-1)?.number);
                    record(old => old === history ? {
                      ...old,
                      attempts: [...old.attempts, ...h.attempts]
                    } : old);
                  } catch {
                    warn('Older attempts unavailable');
                  }
                }}>Earlier attempts</button>
              </li>}
              {[...(history?.attempts || []).map(a => ({at:a.started_at,node:<li key={a.number}>
                <strong>Attempt {a.number} · {a.outcome}</strong>　
                {ms(a.duration_ms)}
                <p>{stamp(a.started_at)} → {stamp(a.finished_at)}</p>
                {a.failure && <strong>{a.failure}</strong>}
              </li>})), ...(page?.events || []).map(e=>({at:e.occurred_at,node:<li key={'event'+e.id}>{stamp(e.occurred_at)} · {e.action} · {e.actor}</li>}))]
                .sort((a,b)=>Date.parse(a.at)-Date.parse(b.at)).map(item=>item.node)}
              {history?.cancelled_at && !page?.events?.some(e=>e.action==='job.cancel') && <li>{stamp(history.cancelled_at)} · Cancelled</li>}
              {job.completed_at && <li>{stamp(job.completed_at)} · Completed</li>}
            </ol>
            {page?.next_cursor && <button onClick={()=>navigate('Audit','resource_id='+job.id)}>All management events</button>}

            {job.status === 'dead' && <p>Automatic execution stopped. Check the receiver’s receipt before retrying.</p>}
          </section>
        </>}
        {schedules && <>{page?.schedules?.map(s => <section key={s.id}>
            <div className="row">
              <h2>
                {s.name}　
                <Badge value={s.enabled ? 'active' : 'paused'} />
              </h2>
              <code>{s.cron}</code>
            </div>
            <p>{s.type} · {s.queue} · {s.enabled ? 'Next ' + stamp(s.next_run) + ' UTC' : 'Paused'} </p>
            <p className="mono">{s.id}</p>
            <div className="actions">
              <button onClick={() => navigate('Jobs', 'schedule_id=' + s.id)}>Occurrences</button>
              <button onClick={() => navigate('Jobs', 'schedule_id=' + s.id + '&status=dead')}>Dead jobs</button>
              <button onClick={() => open('edit' + s.id)}>Edit cron</button>
              <button disabled={pending} onClick={() => mutate('schedules/' + s.id + (s.enabled ? '' : '/resume'), s.enabled ? 'DELETE' : 'POST', undefined, s.enabled ? 'Pause future runs?' : 'Resume from the next UTC match?')}>{s.enabled ? 'Pause' : 'Resume'}</button>
            </div>
          </section>)}{page?.schedules && !page.schedules.length && <p>No schedules yet.</p>}</>}
        {view === 'Audit' && <>
          <form className="filters" key={filters} onSubmit={e=>{
            e.preventDefault();
            const params=new URLSearchParams();
            for (const [k,v] of Object.entries(fields(e))) if(v) params.set(k,['from','to'].includes(k)?v+':00Z':v);
            navigate('Audit',params.toString());
          }}>
            <label>Action<select name="action" defaultValue={new URLSearchParams(filters).get('action')||''}>
              <option value="">All actions</option>
              {Object.keys(actions).map(k=><option key={k} value={k}>{actions[k]}</option>)}
            </select></label>
            {['resource_id',...(operator ? ['application_id'] : []),'from','to'].map(k=><label key={k}>
              {({resource_id:'Resource UUID',application_id:'Application UUID',from:'From UTC',to:'Before UTC'} as Record<string,string>)[k]}
              <input name={k} type={k.endsWith('_id')?'text':'datetime-local'} defaultValue={(new URLSearchParams(filters).get(k)||'').replace(/:00Z$/,'')}/>
            </label>)}
            <button>Filter events</button><button type="button" onClick={()=>navigate('Audit')}>Reset</button>
          </form>
          <section><h2>Management history · UTC</h2>
            {page?.events?.map(e=><article key={e.id}>
              <div className="row"><strong>{actions[e.action] || e.action}</strong><small>{stamp(e.occurred_at)}</small></div>
              <p>{operator && 'Application '+e.application_id+' · '}Actor {e.actor}</p>
              {!operator && /^(job|schedule)\./.test(e.action)
                ? <button className="link mono" onClick={()=>navigate(e.action.startsWith('job.')?'Jobs':'Schedules','id='+e.resource_id)}>{e.resource_id}</button>
                : <code>{e.resource_id}</code>}
              <details><summary>Event {e.id} · {e.outcome}</summary><pre>{JSON.stringify({before:e.previous,after:e.resulting},null,2)}</pre></details>
            </article>)}
            {page?.events?.length===0 && <p>No matching management events.</p>}
          </section>
        </>}
        {(view === 'Audit' || schedules || view === 'Jobs' && !job) && <div className="actions">
          <button disabled={busy || stack.length === 1} onClick={() => paginate(stack.slice(0, -1))}>Previous</button>
          <span>Page {stack.length}</span>
          <button disabled={busy || !page?.next_cursor} onClick={() => paginate([...stack, page!.next_cursor!])}>Next</button>
        </div>}
        {view === 'Applications' && fleet && <section>
          <h2>Newest 100 applications</h2>
          <label>Find application
            <input value={search} onChange={e => find(e.target.value)} />
          </label>
          {fleet.applications.filter(a => (a.name + " " + a.id).toLowerCase().includes(search.toLowerCase())).map(a => <article key={a.id}>
            <strong>{a.name}</strong>　
            <Badge value={a.status} />
            <p>{a.id}</p>
            <p>{a.total} jobs · {a.queued} queued · {a.running} running · cap {a.max_concurrent || 'unlimited'} · priority ≤ {a.max_priority} · {a.schedules} active schedules</p>
            <small>{a.active_keys} unrevoked keys · {a.submissions_per_minute || 'Unlimited'} submissions/min</small>
          </article>)}
        </section>}
        {view === 'Workers' && connected && fleet && <>
          <section>
            <h2>{fleet.workers.filter(w=>w.state==='reporting').reduce((n,w)=>n+w.concurrency,0)} configured slots on reporting workers</h2>
            <small>Heartbeat every 2 seconds · stale after 6 seconds · last 24 hours shown. Reporting confirms contact only. Counts are last observed.</small>
          </section>
          {fleet.workers.map(w => <section key={w.id}>
            <div className="row"><h2>{w.worker}</h2><Badge value={w.state} /></div>
            <p>{w.active} / {w.concurrency} active handlers · {stamp(w.lastSeen)} UTC</p>
            <small>Instance {w.id} · {w.version}</small>
          </section>)}
        </>}
        {view === 'API reference' && <section>
          <h2>Application API</h2>
          <p>Expand a method for its contract.
            <a href="/openapi.json">OpenAPI JSON</a>
          </p>
          {Object.entries(docs || {}).map(([path, methods]) => Object.entries(methods).map(([method, operation]) => <details key={path + method}>
            <summary>
              <code>{method.toUpperCase()} {path}</code>　
              {operation.summary}
            </summary>
            <pre>{JSON.stringify(operation, null, 2)}</pre>
          </details>))}
        </section>}
      </div>
    </main>
    {modal && <dialog ref={el => {
      if (el && !el.open) el.showModal();
    }} onCancel={() => open('')} aria-label="Configure work">
      <form onSubmit={submit}>
        <h2>{selected ? 'Edit schedule' : modal === 'job' ? 'Submit job' : 'Create schedule'}</h2>
        {modal === 'schedule' && <label>Name
          <input name="name" required />
        </label>}
        {modal !== 'job' && <label>Cron · UTC
          <input name="cron" defaultValue={selected?.cron || '0 9 * * 1-5'} required />
        </label>}
        {!selected && <>
          <div className="pair">
            <label>Job type
              <select name="type">{['demo.noop', 'demo.wait', 'demo.sleep', 'demo.fail', 'webhook.deliver'].map(k => <option key={k}>{k}</option>)}</select>
            </label>
            <label>Queue
              <input name="queue" defaultValue="default" required />
            </label>
          </div>
          <label>Payload · JSON
            <textarea name="payload" defaultValue="{}" required />
          </label>
          {modal === 'job' && <>
            <label>Predecessor UUID (optional)
              <input name="parent" pattern="[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}" title="Use a job UUID from this application" />
            </label>
            <label>Idempotency key
              <input name="key" defaultValue={crypto.randomUUID()} required />
            </label>
            <div className="pair">{['Delay (s)', 'Max attempts', 'Retry base (s)', 'Retry cap (s)', 'Priority'].map((s, i) => <label key={s}>
                {s}
                <input type="number" name={['delay', 'attempts', 'initial', 'maximum', 'priority'][i]} defaultValue={[0, 5, 1, 300, 0][i]} min={[0, 1, 1, 1, -1000][i]} max={[31536000, 1000, 3600, 3600, 1000][i]} required />
              </label>)}</div>
          </>}
        </>}
        <div className="actions">
          <button type="button" onClick={() => open('')}>Close</button>
          <button className="primary" disabled={pending}>Confirm</button>
        </div>
      </form>
    </dialog>}
  </div>;
}
createRoot(document.getElementById('root')!).render(<App />);
