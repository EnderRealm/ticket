import test from 'node:test'
import assert from 'node:assert/strict'
import {activity} from '../web/activity.js'
import {events, intervals, invocationAttempts, jobAttempts, totals} from '../web/insights.js'
import {sessionRow} from '../web/loom.js'
import {invocationRuns, metrics} from '../web/metrics.js'
import {resourceFilters, resourceRows} from '../web/resource.js'
import {costSummary, dollars, runCost} from '../web/run-model.js'

const hour = 3600000
const now = Date.UTC(2026,11,25,12)
const at = n => new Date(now + hour*n).toISOString()
const ticket = 'ticket/a-0001'
const selection = new Set(['ticket','loom'])
function model() {
  return {selection,asOf:now,loom:{rows:[],byID:new Map()},jobs:{all:[]},tickets:[],records:new Map()}
}

test('activity counts overlapping sessions once per interval and instantaneous commits in one interval', () => {
  const ws = model()
  const commit = {hash:'sha',ticket,committed_at:at(-1),subject:'Landed'}
  const base = {agent:'codex-cli',project:'ticket',tickets:[{id:ticket}],commits:[commit]}
  ws.loom.rows = [[-3,-1],[-1.5,-.5],[-25,-24],[0,1]].map(([start,end],i) =>
    sessionRow({...base,session_id:'s'+i,start:at(start),end:at(end)},selection))
  ws.tickets.push({id:ticket,project:'ticket',title:'Ticket',created:at(-24),updated:at(-1)})
  const f = resourceFilters(activity)
  const result = resourceRows(ws,activity,f)
  assert.equal(result.length,6)
  assert.equal(events(ws).filter(e=>e.kind==='commit').length,1)
  const bins = intervals(result,ws.asOf,'day')
  assert.equal(bins.length,24)
  assert.equal(bins[0].total,2)
  assert.equal(bins[22].session,2)
  assert.equal(bins[22].commit,0)
  assert.equal(bins[23].commit,1)
  assert.equal(bins[23].session,2)
  assert.equal(resourceRows(ws,activity,{...f,interval:'23'}).length,bins[23].total)
  assert.equal(resourceRows(ws,activity,{...f,kind:'session',query:'s2'})[0].session.session_id,'s2')
  assert.equal(resourceRows(ws,activity,{...f,project:'loom'}).length,0)
})

test('sub-cent charges do not display as a measured zero', () => {
  assert.equal(dollars(0.001504),'$0.001504')
  assert.equal(dollars(0),'$0.00')
  assert.notEqual(dollars(null),dollars(0))
})

test('job cost and processing time count retries, not queue entries or a second copy of the summary', () => {
  const ws = model()
  const stage = (usd,i) => ({stage:'work',backend:'codex',attempt:i,processing_ms:usd == null ? null : i*1000,
    spend:{usd,priced:usd == null ? 0 : 1,unpriced:usd == null ? 1 : 0}})
  const add = (id,stages,summary) => {
    const full = {stages,summary}
    ws.jobs.all.push({id,run_id:id,project:'ticket',ticket,full,created_at:at(-1),...runCost(full)})
  }
  add('old',[stage(1,1),stage(2,2)])
  add('new',[stage(0,1)],{report:{metrics:{state:'available',cost_usd:4,telemetry:'complete'}}})
  add('partial',[stage(0,1),stage(null,2)])
  add('unknown',[stage(null,1)])
  ws.jobs.all.push({id:'queued'})
  const rows = jobAttempts(ws)
  assert.equal(rows.length,4)
  assert.deepEqual(totals(rows),{usd:7,missing:2,elapsed:5000,untimed:2})
  const f = {...resourceFilters(metrics),agent:'codex',project:'ticket'}
  assert.deepEqual(costSummary(resourceRows(ws,metrics,f)),costSummary(ws.jobs.all.filter(j=>j.run_id)))
  assert.equal(totals([rows[2]]).usd,0)
  assert.equal(totals([rows[3]]).usd,null)
})

test('invocation totals preserve unknown prices, separate agent identities and reject ambiguous run joins', () => {
  const ws = model()
  const ref = {agent:'claude-code',session_id:'same',ticket}
  const runs = [{...ref,invoked_at:at(-25),cost_usd:2,subagent_cost_usd:1},
    {...ref,invoked_at:at(-4),cost_usd:0,subagent_cost_usd:0},
    {...ref,invoked_at:at(-2),cost_usd:null,subagent_cost_usd:null},
    {...ref,agent:'codex-cli',invoked_at:at(-2),cost_usd:1,subagent_cost_usd:null},
    {...ref,ticket:'elsewhere/a-0001',cost_usd:100}]
  ws.loom.costs = {runs}
  ws.loom.byID.set('claude-code/same',{runs:[
    {run_id:'record',origin:'record',ticket,started_at:at(-3.95)},
    {run_id:'transcript',origin:'transcript',ticket,started_at:at(-2)}
  ]})
  const items = invocationAttempts(ws)
  assert.equal(items.length,4)
  assert.equal(totals(items).usd,4)
  const f = {...resourceFilters(metrics),provider:'loom',period:'day',agent:'claude-code'}
  const filtered = resourceRows(ws,metrics,f)
  assert.equal(filtered.length,2)
  assert.equal(totals(filtered).usd,0)
  assert.equal(totals(filtered).missing,1)
  assert.deepEqual(invocationRuns(ws,items[1]),['record'])
  assert.deepEqual(invocationRuns(ws,items[2]),['transcript'])
  runs.push({...runs[1]})
  assert.deepEqual(invocationRuns(ws,items[1]),[])
})
