// Optional local check. Supply the installed axe bundle as the only argument.
import fs from 'node:fs'
import {chromium} from 'playwright'
const browser=await chromium.launch()
try {
const p=await browser.newPage({bypassCSP:true})
async function check(name){
 await p.addScriptTag({path:process.argv[2]})
 const v=await p.evaluate(async()=> (await axe.run(document,{runOnly:['wcag2a','wcag2aa','wcag21a','wcag21aa']})).violations.map(v=>[v.id,v.nodes[0].target]))
 console.log(name,v)
 if (v.length) process.exitCode=1
}
async function narrow(name){
 await p.setViewportSize({width:390,height:844})
 await check('Mobile '+name)
 if(await p.evaluate(()=>document.documentElement.scrollWidth>390))throw Error('Overflow in '+name)
 await p.setViewportSize({width:1280,height:920})
}
await p.goto('http://127.0.0.1:4180')
await check('Access')
await p.getByLabel('Access key').fill(fs.readFileSync('../.local/sandbox','utf8').trim())
await p.getByRole('button',{name:'Connect'}).click()
await p.locator('tbody tr').first().waitFor()
await check('Overview')
await p.locator('tbody button').first().click()
await p.getByRole('region',{name:'Job connections'}).waitFor()
await p.setViewportSize({width:390,height:844})
await check('Dependency path')
if (await p.evaluate(()=>document.documentElement.scrollWidth>390)) throw Error('Horizontal overflow')
await p.setViewportSize({width:1280,height:920})
for(const v of ['Jobs','Schedules','Queues','Recovery','Audit','API reference']){
 await p.getByRole('button',{name:v,exact:true}).click()
 await p.waitForTimeout(350)
 await check(v)
 if(v==='Recovery')await narrow(v)
}
await p.goto('http://127.0.0.1:4180')
await p.getByRole('combobox').selectOption('Observer')
await p.getByLabel('Access key').fill(fs.readFileSync('../.local/observer','utf8').trim())
await p.getByRole('button',{name:'Connect'}).click()
for (const v of ['Applications','Workers','Retention','Audit']){
 await p.getByRole('button',{name:v,exact:true}).click()
 await p.waitForTimeout(350)
 await check('Observer '+v)
 if(v==='Retention')await narrow(v)
}
await p.goto('http://127.0.0.1:4181')
await p.locator('article').first().waitFor()
await check('Reports')
await p.setViewportSize({width:390,height:844})
await check('Mobile reports')
if (await p.evaluate(()=>document.documentElement.scrollWidth>390)) throw Error('Horizontal overflow')
}finally{await browser.close()}
