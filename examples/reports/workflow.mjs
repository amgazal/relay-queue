// Relay orders executions. Ledger owns every input, intermediate and receipt.
import { randomUUID } from "node:crypto";

const stages = ["Snapshot","Aggregate","Report","Export","Notify"];
export function workflows(db, relay) {
  db.exec(`
    CREATE TABLE IF NOT EXISTS flows(id TEXT PRIMARY KEY,scenario TEXT,repaired INTEGER DEFAULT 0);
    CREATE TABLE IF NOT EXISTS steps(event TEXT PRIMARY KEY,flow TEXT,position INTEGER,job TEXT UNIQUE,
      deliveries INTEGER DEFAULT 0,receipt TEXT,UNIQUE(flow,position));
    CREATE TABLE IF NOT EXISTS snapshots(flow TEXT,order_id INTEGER,region TEXT,cents INTEGER,PRIMARY KEY(flow,order_id));
    CREATE TABLE IF NOT EXISTS totals(flow TEXT,region TEXT,cents INTEGER,PRIMARY KEY(flow,region));
    CREATE TABLE IF NOT EXISTS documents(flow TEXT PRIMARY KEY,body TEXT);
    CREATE TABLE IF NOT EXISTS exports(flow TEXT PRIMARY KEY,csv TEXT);
    CREATE TABLE IF NOT EXISTS notices(flow TEXT PRIMARY KEY,message TEXT);`);
  const one = (sql,...values) => db.prepare(sql).get(...values);
  const run = (sql,...values) => db.prepare(sql).run(...values);
  const steps = id => db.prepare("SELECT * FROM steps WHERE flow=? ORDER BY position").all(id);
  function atomic(fn) {
    db.exec("BEGIN IMMEDIATE");
    try {
      const result = fn();
      db.exec("COMMIT");
      return result;
    } catch (err) {
      db.exec("ROLLBACK");
      throw err;
    }
  }
  async function publish(id) {
    let predecessor;
    for (const step of steps(id)) {
      if (!step.job) {
        const job = await relay("jobs","POST",{
          type:"webhook.deliver", queue:"reports", predecessor_id:predecessor,
          idempotency_key:step.event, retry_initial_seconds:1, retry_max_seconds:3,
          payload:{destination:"generate",event_type:"sales.stage",event_id:step.event,
            data:{flow:id,stage:step.position}}
        });
        run("UPDATE steps SET job=? WHERE event=?",job.id,step.event);
        step.job=job.id;
      }
      predecessor=step.job;
    }
  }
  function execute(flow, position) {
    switch(position) {
      case 0:
        run("INSERT INTO snapshots SELECT ?,id,region,cents FROM sales",flow);
        break;
      case 1:
        run("INSERT INTO totals SELECT flow,region,sum(cents) FROM snapshots WHERE flow=? GROUP BY flow,region",flow);
        break;
      case 2: {
        const rows=db.prepare("SELECT region,cents FROM totals WHERE flow=? ORDER BY region").all(flow);
        if (!rows.length) throw Error("Missing totals");
        run("INSERT INTO documents VALUES(?,?)",flow,JSON.stringify({currency:"USD",rows}));
        break;
      }
      case 3: {
        const doc=JSON.parse(one("SELECT body FROM documents WHERE flow=?",flow).body);
        const lines=doc.rows.map(r=>r.region+","+(r.cents/100).toFixed(2));
        run("INSERT INTO exports VALUES(?,?)",flow,["region,revenue_"+doc.currency.toLowerCase(),...lines].join("\n"));
        break;
      }
      case 4:
        if (!one("SELECT 1 FROM exports WHERE flow=?",flow)) throw Error("Missing export");
        run("INSERT INTO notices VALUES(?,?)",flow,"Regional sales export ready");
        break;
    }
  }
  function receive(event) {
    return atomic(()=>{
      const {flow,stage}=event.data;
      const step=one("SELECT * FROM steps WHERE event=?",event.event_id);
      if (!step || step.flow!==flow || step.position!==stage) return 422;
      run("UPDATE steps SET deliveries=deliveries+1 WHERE event=?",step.event);
      if (step.receipt) return 204;
      if (stage && !one("SELECT receipt FROM steps WHERE flow=? AND position=?",flow,stage-1)?.receipt) return 503;
      const config=one("SELECT * FROM flows WHERE id=?",flow);
      if (stage===1 && config.scenario==="retry" && !step.deliveries) return 503;
      if (stage===2 && config.scenario==="repair" && !config.repaired) return 422;
      execute(flow,stage);
      run("UPDATE steps SET receipt=strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE event=?",step.event);
      // Simulate an unavailable acknowledgement after the export is durable.
      return stage===3 && config.scenario==="lost" ? 503 : 204;
    });
  }
  async function change(mode,id) {
    if (["normal","retry","repair","lost"].includes(mode)) {
      id=randomUUID();
      atomic(()=>{
        run("INSERT INTO flows(id,scenario) VALUES(?,?)",id,mode);
        stages.forEach((_,i)=>run("INSERT INTO steps(event,flow,position) VALUES(?,?,?)",randomUUID(),id,i));
      });
    } else if (!one("SELECT 1 FROM flows WHERE id=?",id)) throw Error("Unknown flow");
    if (mode==="resume" || mode==="fix") {
      const step=steps(id)[2];
      if ((await relay("jobs/"+step.job)).status!=="dead") throw Error("Refresh required");
      run("UPDATE flows SET repaired=1 WHERE id=?",id);
      if(mode==="resume") await relay("jobs/"+step.job+"/retry","POST");
    } else await publish(id);
    return {id};
  }
  async function list() {
    const rows=db.prepare("SELECT * FROM flows ORDER BY rowid DESC LIMIT 4").all();
    return Promise.all(rows.map(async f=>{
      const items=steps(f.id);
      const last=items.filter(s=>s.job).at(-1);
      const graph=last ? await relay("jobs/"+last.job+"/dependencies") : null;
      const details=items.map(s=>({...s,name:stages[s.position],node:graph?.lineage.find(j=>j.id===s.job)}));
      const notice=one("SELECT message FROM notices WHERE flow=?",f.id);
      return {...f,steps:details,notice:notice?.message,
        csv:notice && one("SELECT csv FROM exports WHERE flow=?",f.id).csv};
    }));
  }
  return {receive,change,list};
}
