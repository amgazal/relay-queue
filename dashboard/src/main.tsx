import React, { useEffect, useState, FormEvent } from 'react';
import { createRoot } from 'react-dom/client';
import './style.css';
import type { Job, Attempt, Schedule, JobStatus } from '../../packages/relay-sdk/index';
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
  jobs?: Detail[];
  schedules?: Schedule[];
  next_cursor: string | null;
};
type Overview = {
  name: string;
  application_id: string;
  limit: number;
  schedules: number;
  as_of: string;
  activity: {
    failed: number;
    expired: number;
    retries: number;
    queue_ms: number | null;
    execution_ms: number | null;
  };
  queues: {
    name: string;
    pending: number;
    running: number;
  }[];
  buckets: {
    start: string;
    completed: number;
  }[];
};
type Stats = {
  counts: Record<JobStatus, number>;
  completions_last_60s: number;
};
type Fleet = {
  applications: {
    id: string;
    name: string;
    active_keys: number;
    status: string;
    total: number;
    submissions_per_minute: number;
    schedules: number;
    queued: number;
    running: number;
  }[];
  workers: {
    id?: string;
    lastSeen?: string;
    state: string;
    active: number;
    concurrency: number;
    expired: number;
  }[];
};
type Request = <T>(path: string, method?: string, data?: unknown) => Promise<T>;
const states = ['queued', 'running', 'succeeded', 'dead', 'cancelled'];
const stamp = (t?: string | null) => t ? new Date(t).toLocaleString('en-GB', {
  timeZone: 'UTC',
  dateStyle: 'medium',
  timeStyle: 'medium'
}) : '—';
const clock = (t: string) => new Date(t).toISOString().slice(11, 16);
const ms = (n: number | null) => n == null ? '—' : n.toFixed(1) + ' ms';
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
  const views = operator ? ['Applications', 'Workers'] : ['Overview', 'Jobs', 'Schedules', 'Queues', 'API reference'];
  const [search, find] = useState('');
  const [view, go] = useState(views[0]),
    [range, setRange] = useState('1h'),
    [tick, update] = useState(0);
  const [info, summary] = useState<Overview>(),
    [stats, count] = useState<Stats>(),
    [fleet, observe] = useState<Fleet>();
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
        if (operator) {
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
            const [j, h] = await Promise.all([api<Detail>(base + 'jobs/' + job.id), api<History>(base + 'jobs/' + job.id + '/attempts')]);
            if (live) {
              inspect(j);
              record(h);
            }
          } else if (view !== 'Queues') {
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
          <span aria-hidden>{(operator ? ['▥', '◉'] : ['⊞', '☷', '◷', '≋', '⌘'])[i]}</span>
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
            <p>{operator ? 'Read-only fleet snapshot' : info ? 'Updated ' + stamp(info.as_of) + ' UTC · ' + (info.limit || 'Unlimited') + ' submissions/min' : 'Application access'}</p>
          </div>
          {connected && !operator && !job && view !== 'API reference' && <button className="primary" onClick={() => open(schedules ? 'schedule' : 'job')}>＋ {schedules ? 'New schedule' : 'Submit job'}</button>}
        </div>
        {error && <div role="alert">{error} {info || fleet ? 'Displayed data may be stale.' : ''}</div>}
        {notice && <p role="status">{notice}</p>}
        {busy && <small role="status">Refreshing…</small>}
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
          <details>
            <summary>How metrics are counted</summary>
            <p>Cards count retained jobs now. Queue depth includes delayed work. Execution uses attempts started in the selected window. Retries count starts after the first. Mean execution covers finished attempts. Queue wait measures creation to first start minus requested delay. A dash means no samples.</p>
          </details>
          <section>
            <div className="row">
              <h2>Recent jobs</h2>
              <button className="link" onClick={() => navigate('Jobs')}>View all →</button>
            </div>
            {table}
          </section>
        </>}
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
            <p>Eligibility · {stamp(job.scheduled_at)} UTC　Lease expires · {stamp(job.lease_expires_at)}</p>
            {job.schedule_id && <p>Schedule {job.schedule_id} · occurrence {stamp(job.occurrence_at)} UTC</p>}
            <p>Sanitized payload · other values withheld</p>
            <pre>{JSON.stringify(history?.payload, null, 2)}</pre>
          </section>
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
              {history?.attempts.slice().reverse().map(a => <li key={a.number}>
                <strong>Attempt {a.number} · {a.outcome}</strong>　
                {ms(a.duration_ms)}
                <p>{stamp(a.started_at)} → {stamp(a.finished_at)}</p>
                {a.failure && <strong>{a.failure}</strong>}
              </li>)}
              {history?.cancelled_at && <li>{stamp(history.cancelled_at)} · Cancelled</li>}
              {job.completed_at && <li>{stamp(job.completed_at)} · Completed</li>}
            </ol>
            {job.status === 'queued' && <p>{job.attempt_count ? 'Waiting for another attempt' : 'Waiting for the first claim'}. Check eligibility and worker routes.</p>}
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
        {(schedules || view === 'Jobs' && !job) && <div className="actions">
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
            <p>{a.total} jobs · {a.queued} queued · {a.running} running · {a.schedules} active schedules</p>
            <small>{a.active_keys} unrevoked keys · {a.submissions_per_minute || 'Unlimited'} submissions/min</small>
          </article>)}
        </section>}
        {view === 'Workers' && connected && fleet?.workers.map((w, i) => <section key={i}>
          <h2>Studio worker　
            <Badge value={w.state} />
          </h2>
          <p>{w.id}</p>
          {w.id && <p>{w.active} / {w.concurrency} active handlers　·　{w.expired} expired attempts recovered since start</p>}
          <p>Last successful scrape · {stamp(w.lastSeen)} UTC</p>
          <small>Readiness and metrics sampled every five seconds. Process availability can change after sampling.</small>
        </section>)}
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
