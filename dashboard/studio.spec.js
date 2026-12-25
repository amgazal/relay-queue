import { test, expect } from '@playwright/test';
import { readFileSync, unlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { execFileSync } from 'node:child_process';
const base = 'http://127.0.0.1:4180',
  app = 'http://127.0.0.1:4181';
const key = name => readFileSync('../.local/' + name, 'utf8').trim();
const cli = (...args) => JSON.parse(execFileSync('../relay', [...args, '--json'], {
  env: {
    ...process.env,
    RELAY_URL: 'http://127.0.0.1:8180',
    RELAY_API_KEY_FILE: '../.local/sandbox'
  }
}));
const button = (p, name) => p.getByRole('button', {
  name,
  exact: true
});
async function login(page, observer = false) {
  await page.goto(base);
  if (observer) await page.getByRole('combobox').selectOption('Observer');
  await page.getByLabel('Access key').fill(key(observer ? 'observer' : 'sandbox'));
  await button(page, 'Connect').click();
  await expect(page.getByText('connected', {
    exact: true
  })).toBeVisible();
}
async function shot(page, name) {
  if (process.env.CAPTURE && name.startsWith('phase17')) await page.screenshot({
    path: '../docs/screenshots/' + name + '.png',
    fullPage: name !== 'reports'
  });
}
test.use({
  viewport: {
    width: 1360,
    height: 920
  }
});
test('job controls, navigation, retry history and schedules', async ({
  page
}) => {
  page.on('dialog', d => d.accept());
  await login(page);
  await expect(page.locator('tbody:not(.percentiles) tr')).toHaveCount(5);
  await shot(page, 'overview');
  await button(page, 'Jobs').click();
  await button(page, 'Next').click();
  await expect(page.getByText('Page 2', {
    exact: true
  })).toBeVisible();
  await button(page, 'Previous').click();
  await page.getByLabel('Status').selectOption('dead');
  await button(page, 'Apply filters').click();
  await expect(page.locator('tbody:not(.percentiles) tr').first()).toContainText('dead');
  await page.locator('tbody button').first().click();
  await expect(page.getByText('intentional demonstration failure').first()).toBeVisible();
  await shot(page, 'attempts');
  await button(page, 'Retry job').click();
  await expect(page.getByText(/accepted/)).toBeVisible();
  await button(page, 'Jobs').click();
  await page.getByRole('button', {
    name: /Submit job/
  }).click();
  await page.getByLabel('Delay (s)').fill('60');
  await button(page, 'Confirm').click();
  const id = (await page.getByText(/accepted/).innerText()).slice(-36);
  await page.getByLabel('Job ID', {
    exact: true
  }).fill(id);
  await button(page, 'Apply filters').click();
  await expect(page.locator('tbody:not(.percentiles) tr')).toHaveCount(1);
  await page.locator('tbody button').click();
  await button(page, 'Cancel job').click();
  await expect(page.getByText('cancelled', {
    exact: true
  })).toBeVisible();
  await button(page, 'Schedules').click();
  await page.getByRole('button', {
    name: /New schedule/
  }).click();
  const name = 'Nightly export ' + Date.now();
  await page.getByLabel('Name', {
    exact: true
  }).fill(name);
  await button(page, 'Confirm').click();
  const card = page.locator('section').filter({
    hasText: name
  }).first();
  await button(card, 'Pause').click();
  await expect(button(card, 'Resume')).toBeVisible();
  await button(card, 'Edit cron').click();
  await page.getByLabel('Cron · UTC').fill('0 2 * * *');
  await button(page, 'Confirm').click();
  await expect(card.locator('code')).toHaveText('0 2 * * *');
  await button(card, 'Resume').click();
  await button(card, 'Pause').click();
  await expect(button(card, 'Resume')).toBeVisible();
  await page.setViewportSize({
    width: 390,
    height: 844
  });
  await button(page, 'Overview').click();
  await expect(page.locator('tbody:not(.percentiles) tr')).toHaveCount(5);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await shot(page, 'mobile');
  await button(page,'Audit').click();
  await page.getByRole('combobox',{name:'Action'}).selectOption('schedule.pause');
  await button(page,'Filter events').click();
  await expect(page.locator('article').getByText('Schedule paused',{exact:true}).first()).toBeVisible();
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBe(390);
  await page.setViewportSize({width:1360,height:920});
  await shot(page,'audit');
  expect(cli('audit','--action','schedule.pause').events[0].action).toBe('schedule.pause');
  expect(cli('overview').max_priority).toBe(1000);
  await button(page, 'Disconnect').click();
  expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
});
test('observer access and cross-tenant restrictions', async ({
  page,
  request
}) => {
  await login(page, true);
  await expect(page.getByText('sandbox', {
    exact: true
  })).toBeVisible();
  await button(page, 'Workers').click();
  await expect(page.getByText('reporting', {exact:true})).toHaveCount(2);
  await shot(page, 'workers');
  const headers = {
    'X-Relay-UI': '1',
    Authorization: 'Bearer ' + key('sandbox')
  };
  expect((await request.get(base + '/observer', {
    headers
  })).status()).toBe(401);
  expect((await request.get(base + '/v1/overview')).status()).toBe(401);
  expect((await request.post(base + '/v1/jobs', {
    headers: {
      ...headers,
      Origin: 'http://evil.invalid'
    }
  })).status()).toBe(403);
  const job = cli('submit', 'demo.noop', '--delay', '2');
  const foreign = {
    ...headers,
    Authorization: 'Bearer ' + key('reports')
  };
  for (const suffix of ['', '/attempts','/dependencies']) expect((await request.get(base + '/v1/jobs/' + job.id + suffix, {
    headers: foreign
  })).status()).toBe(404);
  expect(cli('list', '--limit', '1').jobs.length).toBe(1);
  await expect.poll(() => cli('get', job.id).status, {
    timeout: 8000
  }).toBe('succeeded');
  expect(cli('attempts', job.id).attempts[0].outcome).toBe('succeeded');
});
test('report commits once and recovers after lost response', async ({
  page,
  request
}) => {
  await page.goto(app);
  await page.getByLabel('Delivery').selectOption('recover');
  const status = page.getByRole("status");
  await button(page, 'Request report').click();
  await expect(status).toContainText("Request accepted");
  const id = (await status.innerText()).slice(-36);
  await expect.poll(async () => {
    const data = await (await request.get(app + '/state')).json();
    const row = data.requests.find(r => r.relay_id === id);
    const reports = data.reports.filter(r => r.request_id === row.id);
    return [row.status, row.attempts, reports.length, reports[0]?.n];
  }, {
    timeout: 12000
  }).toEqual(['succeeded', 2, 1, 2]);
  await expect(page.locator('#reports article').first()).toContainText('2 deliveries');
  const download = page.waitForEvent('download');
  await page.getByText('Download CSV').first().click();
  const csv = readFileSync(await (await download).path(), 'utf8');
  expect(csv).toContain('East,470.00');
  await shot(page, 'reports');
});
test('developer commands and API reference', async ({
  page
}) => {
  const j = cli('submit', 'demo.sleep', '--delay', '90', '--key', 'cli-' + Date.now());
  expect(cli('cancel', j.id, '--yes').status).toBe('cancelled');
  const failed = cli('submit', 'demo.fail', '--attempts', '1');
  await expect.poll(() => cli('get', failed.id).status).toBe('dead');
  expect(cli('retry', failed.id, '--yes').max_attempts).toBe(2);
  const s = cli('schedule', 'CLI example', '0 0 1 1 *', 'demo.sleep');
  expect(cli('schedules').schedules.some(x => x.id === s.id)).toBeTruthy();
  expect(cli('pause', s.id, '--yes').enabled).toBeFalsy();
  expect(cli('resume', s.id, '--yes').enabled).toBeTruthy();
  cli('pause', s.id, '--yes');
  await login(page);
  await button(page, 'API reference').click();
  await page.locator('summary').filter({
    hasText: 'GET /v1/overview'
  }).click();
  await expect(page.getByText(/twelve completion buckets/).last()).toBeVisible();
});

test('Ledger immediate, delayed and recurring CSVs use independent receipts', async ({request})=>{
  test.setTimeout(105000);
  const headers={Origin:app,'X-Reports':'1'};
  const create=async mode=>{
    const response=await request.post(app+'/request',{headers,data:{mode}});
    expect(response.status()).toBe(201);
    return (await response.json()).id;
  };
  const immediate=await create('immediate');
  const start=Date.now();
  const delayed=await create('delayed');
  const schedule=await create('recurring');
  const delivered=async id=>{
    const state=await (await request.get(app+'/state')).json();
    const row=state.requests.find(r=>r.relay_id===id);
    return state.reports.some(r=>r.request_id===row.id && r.csv.includes('East,470.00'));
  };
  try {
    expect(await delivered(delayed)).toBe(false);
    await expect.poll(()=>delivered(immediate),{timeout:12000}).toBe(true);
    await expect.poll(()=>delivered(delayed),{timeout:15000}).toBe(true);
    expect(Date.now()-start).toBeGreaterThanOrEqual(5000);
    await expect.poll(()=>delivered(schedule),{timeout:76000,intervals:[2000]}).toBe(true);
  } finally {
    expect((await request.post(app+'/pause',{headers,data:{id:schedule}})).ok()).toBe(true);
  }
});

test('workflow links, branch navigation and CLI dependency replay', async ({page})=>{
  const root=cli('submit','demo.noop','--delay','300');
  const child=cli('submit','demo.noop','--after',root.id);
  const leaf=cli('submit','demo.sleep','--after',child.id);
  const sibling=cli('submit','demo.wait','--after',child.id);
  try {
    const graph=cli('dependencies',child.id);
    expect(graph.children).toHaveLength(2);
    expect(graph.lineage[1].eligibility).toBe('dependency');
    await login(page);
    await button(page,'Jobs').click();
    await page.getByLabel('Job ID',{exact:true}).fill(child.id);
    await button(page,'Apply filters').click();
    await page.locator('tbody button').first().click();
    const panel=page.getByRole('region',{name:'Job connections'});
    await expect(panel.locator('ul li')).toHaveCount(2);
    await shot(page,'workflow-branches');
    await panel.getByTitle(leaf.id).click();
    await expect(panel.locator('ol li')).toHaveCount(3);
    await panel.getByTitle(root.id).click();
    await expect(panel.locator('ol li')).toHaveCount(1);
  } finally {
    for (const job of [leaf,sibling,child,root]) cli('cancel',job.id,'--yes');
  }
});

test('workflow receipts, retries, manual repair and CSV', async ({page,request})=>{
  test.setTimeout(90000);
  await page.goto(app);
  for(const mode of ['normal','retry','repair','lost']) {
    await page.getByLabel('Run scenario').selectOption(mode);
    await button(page,'Start workflow').click();
    const card=page.locator('#flows article').first();
    const latest=async()=> (await (await request.get(app+'/state')).json()).flows[0];
    await expect.poll(async()=> (await latest())?.scenario).toBe(mode);
    const id=(await latest()).id;
    await expect(card).toContainText(id);
    if(mode==='repair'){
      await expect(button(card,'Repair and retry report')).toBeVisible();
      const failed=await latest();
      expect(failed.steps.map(s=>s.node.eligibility)).toEqual(['succeeded','succeeded','dead','dependency','dependency']);
      expect(failed.steps[3].deliveries).toBe(0);
      await shot(page,'workflow-held');
      await button(card,'Repair and retry report').click();
    }
    await expect.poll(async()=> (await latest()).steps.map(s=>s.node?.status),{timeout:16000}).toEqual(Array(5).fill('succeeded'));
    const flow=await latest();
    expect(new Set(flow.steps.map(s=>s.event)).size).toBe(5);
    expect(flow.steps.every(s=>s.receipt)).toBe(true);
    for(let i=1;i<5;i++) expect(flow.steps[i].node.predecessor_id).toBe(flow.steps[i-1].job);
    if(mode!=='normal')expect(flow.steps[{retry:1,repair:2,lost:3}[mode]].deliveries).toBe(2);
    await expect(card).toContainText('Regional sales export ready');
    const download=page.waitForEvent('download');
    await card.getByText('Download workflow CSV').click();
    expect(readFileSync(await (await download).path(),'utf8')).toContain('East,470.00');
    if(mode==='lost')await shot(page,'workflow-ledger');
  }
});

test('Ledger repair in the recovery center and read-only fleet preview',async({page,request})=>{
  test.setTimeout(60000);
  const last=async()=> (await (await request.get(app+'/state')).json()).flows[0];
  const old=(await last())?.id;
  await page.goto(app);
  await page.getByLabel('Run scenario').selectOption('repair');
  await button(page,'Start workflow').click();
  await expect.poll(async()=> (await last())?.id).not.toBe(old);
  await expect(button(page.locator('#flows article').first(),'Repair only')).toBeVisible();
  const flow=await last(), id=flow.steps[2].job;
  const tab=await page.context().newPage();
  await tab.goto(base);
  await tab.getByLabel('Access key').fill(key('reports'));
  await button(tab,'Connect').click();
  await button(tab,'Recovery').click();
  await tab.getByLabel('Blocking status').selectOption('dead');
  const inspect=button(tab,'Inspect '+id.slice(0,8));
  await expect(inspect).toHaveCount(2);
  await shot(tab,'phase17-recovery');
  await button(page.locator('#flows article').first(),'Repair only').click();
  await expect.poll(async()=> (await last()).repaired).toBe(1);
  await inspect.first().click();
  tab.once('dialog',d=>d.accept());
  await button(tab,'Retry job').click();
  await expect.poll(async()=> (await last()).steps.map(s=>s.node?.status),{timeout:16000}).toEqual(Array(5).fill('succeeded'));
  expect((await last()).steps.filter(s=>s.receipt)).toHaveLength(5);
  await button(tab,'Recovery').click();
  await expect(tab.getByText('Held work',{exact:true})).toBeVisible();
  await expect(inspect).toHaveCount(0);
  await login(page,true);
  await button(page,'Retention').click();
  await expect(page.getByText(/Candidate payload estimate/)).toBeVisible();
  await expect(button(page,'Retry job')).toHaveCount(0);
  await shot(page,'phase17-retention');
  expect(cli('recovery','--reason','dead').jobs).toBeDefined();
});

test('a workflow graph shows a failure, holds later jobs and finishes after a retry', async ({page})=>{
  const file=`${tmpdir()}/relay-workflow-${Date.now()}.json`;
  writeFileSync(file,JSON.stringify({name:'Console graph',jobs:[
    {key:'load',type:'demo.noop',payload:{}},
    {key:'check',type:'demo.fail',payload:{},max_attempts:1,after:['load']},
    {key:'chart',type:'demo.noop',payload:{},after:['load']},
    {key:'publish',type:'demo.noop',payload:{},after:['check','chart']}
  ]}));
  const flow=cli('workflow','submit',file);
  unlinkSync(file);
  await expect.poll(()=>cli('workflow','get',flow.id).status).toBe('failed');
  await login(page);
  await button(page,'Workflows').click();
  await page.getByRole('button',{name:'Console graph'}).first().click();
  await expect(page.getByRole('button',{name:/^check, demo.fail, Failed after 1 try/})).toBeVisible();
  await expect(page.getByRole('button',{name:/^publish, demo.noop, Waiting on 1, after/})).toBeVisible();
  page.once('dialog',d=>d.accept());
  await page.getByRole('button',{name:'Cancel remaining'}).click();
  await expect(page.getByRole('button',{name:/^publish, demo.noop, Cancelled/})).toBeVisible();
});
