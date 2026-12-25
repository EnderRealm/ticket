import test from 'node:test'
import assert from 'node:assert/strict'
import {Loom, relatedJob, sessionRow} from '../web/loom.js'
import {renderReviews, stageSession} from '../web/evidence.js'
import {sessions} from '../web/sessions.js'
import {resourceFilters, resourceRows} from '../web/resource.js'

const ticket = 'ticket/a-0001'
const selection = new Set(['ticket','loom'])
const stage = {segment:1, stage:'work', occurrence:1, attempt:2, session:'same'}
const run = {run_id:'worker',ticket,kind:'stage',stage:'work',stage_occurrence:1,attempt:2,execution_id:'work-2'}
const job = {id:'host/job',ticket,full:{ticket,segments:[{segment:1,worker_run_id:'worker'}]}}
const s = {agent:'codex-cli',session_id:'same',project:'loom',tickets:[{id:ticket}],runs:[run]}
const ambiguous = {...run,unresolved:true,transcript_basis:'transcript'}
const row = sessionRow(s,selection)
const other = sessionRow({...s,agent:'claude-code',runs:[ambiguous],tickets:[]},selection)
const ws = {jobs:{all:[job]},loom:{state:'ready',rows:[row,other],byID:new Map([[row.id,row],[other.id,other]])}}

test('sessions keep runtime identity, multiple projects and exact retry coordinates', () => {
  assert.equal(row.state,'unknown')
  assert.equal(other.state,'unlinked')
  assert.equal(relatedJob(ws,ambiguous),undefined)
  assert.equal(relatedJob(ws,run),job)
  assert.equal(relatedJob(ws,{...run,ticket:'loom/a-0001'}),undefined)
  assert.match(stageSession(ws,job.full,stage),/#sessions\/codex-cli\/same/)
  for (const change of [{attempt:1},{occurrence:2},{session:'elsewhere'},{segment:2}]) {
    assert.doesNotMatch(stageSession(ws,job.full,{...stage,...change}),/href/)
  }
  const f = resourceFilters(sessions)
  assert.equal(resourceRows(ws,sessions,{...f,project:'ticket'}).length,1)
  assert.equal(resourceRows(ws,sessions,{...f,query:'same',project:'loom'}).length,2)
  assert.equal(sessionRow({...s,project:null,tickets:[{id:'hidden/b-0002'}]},selection),undefined)
})

test('a page failure preserves scoped rows and selection changes discard cached reports', async () => {
  const graph = {loom_available:true}
  const loom = new Loom(async (name,args) => {
    assert.deepEqual(args.projects,['ticket'])
    if (args.cursor) throw new Error('offline')
    return {state:'ok',sessions:[s,{...s,project:'hidden',tickets:[]}],next_cursor:'more'}
  })
  const first = loom.select(graph,['ticket'])
  await loom.load()
  assert.equal(first.state,'partial')
  assert.deepEqual(first.rows.map(r=>r.id),[row.id])
  assert.equal(loom.select(graph,['ticket']),first)
  assert.equal(loom.select(graph,[]).rows.length,0)
  assert.equal(loom.select(null,[]).state,'disabled')
})

test('review rounds retain attempts, unavailable telemetry and missing transcript associations', async () => {
  const node = {}
  const signal = new AbortController().signal
  const loom = new Loom(async () => ({run:{run_id:'worker',ticket},telemetry:{state:'partial',gaps:['missing']},
    executions:[{execution_id:'review',kind:'lens',lens:'quality',round:1,attempt:2,transcript:s}],
    lenses:[{lens:'quality',round:1,attempts:[{attempt:1},{attempt:2,execution_id:'review',verdict:'revise',superseded:true}]},
      {lens:'contract',round:2,attempts:[{attempt:1,verdict:'pass'}]}]}))
  loom.select({loom_available:true},['ticket'])
  await renderReviews(node,ws,job,{loom,signal})
  assert.match(node.innerHTML,/Telemetry · partial/)
  assert.match(node.innerHTML,/Round 1 · quality · Attempt 2/)
  assert.match(node.innerHTML,/superseded/)
  assert.match(node.innerHTML,/Round 2 · contract/)
  assert.match(node.innerHTML,/Session not confirmed/)
  assert.match(node.innerHTML,/codex-cli\/same/)
  await assert.rejects(loom.report('other',ticket,signal))
  await assert.rejects(loom.report('worker','loom/a-0001',signal))
})
