import assert from 'node:assert/strict'
import test from 'node:test'
import {allowedActions, costSummary, jobs, runCost} from '../web/run-model.js'
import {commandBody} from '../web/run-actions.js'

const ticket = 'ticket/x-1234'
const run = {ticket, project:'ticket', origin:'hosted',run_id:'r-1',id:'host/r-1',
  state:'over', created_at:'2026-01-01',phase:'ended',outcome:'stopped',revision:5,settlement:{state:'not_applicable'}}
const capabilities = new Map(['history','cleanup','control','questions'].map(id => [id,{state:'served'}]))

test('attempts stay reachable when the board reduces history to one job per qualified ticket', () => {
  const older = {...run,full:{...run,stages:[{stage:'verify',spend:{usd:2,priced:1}}]}}
  const latest = {...run,id:'host/r-2',run_id:'r-2',created_at:'2026-01-02',state:'active',phase:'running',outcome:null,
    full:{stages:[{stage:'review',spend:{usd:0,priced:0,unpriced:1}}],liveness:{stalled:true}}}
  const other = {...run,id:'host/r-3',run_id:'r-3',project:'loom',ticket:'loom/x-1234',outcome:'failed'}
  const queued = {ticket:'loom/y-1234',project:'loom',entry_id:'e-1',state:'waiting'}
  const data = jobs({records:new Map(), shuttle:{host:'host',runs:[latest,older,other],queue:[queued]}})
  assert.equal(data.all.length,4)
  assert.deepEqual(data.latest.map(r => r.id),['host/r-2','host/r-3','host/queue/e-1'])
  assert.equal(data.latest[0].stage,'review')
  assert.equal(data.attention,3)
  assert.deepEqual(costSummary(data.all),{usd:2,missing:2})
  assert.deepEqual(runCost({stages:[{spend:{usd:0,priced:1,unpriced:0}}]}),{usd:0,missing:false})
})

test('commands carry exact question, revision and fresh-work authorization and respect host capabilities', () => {
  const row = {full:run}
  assert.deepEqual(allowedActions({capabilities},row),['resume'])
  assert.deepEqual(allowedActions({capabilities:new Map()},row),[])
  assert.deepEqual(commandBody(row,'resume'),{revision:5})
  const fresh = {full:{...run,action_required:{options:['fresh']},head:'commit',worktree:'/local/path'}}
  assert.deepEqual(allowedActions({capabilities},fresh),['fresh'])
  assert.deepEqual(commandBody(fresh,'fresh'),{revision:5,authorized_head:'commit',authorized_worktree:'/local/path'})
  const question = {question_id:'q-2',ticket,run_id:'r-1',segment:2,state:'pending',questions:[
    {header:'Which?',options:[{label:'One'},{label:'Two'}]}
  ]}
  const parked = {full:{...run,phase:'parked',question},segment:2,question_id:'q-2'}
  assert.deepEqual(allowedActions({capabilities},parked),['stop','answer'])
  assert.deepEqual(allowedActions({capabilities},{...parked,segment:1}),['stop'])
  const form = new URLSearchParams({'option-0':'1','other-0':'','notes-0':'Check the time'})
  assert.deepEqual(commandBody(parked,'answer',form),{question_id:'q-2',answers:[
    {header:'Which?',selected:['Two'],other:null,notes:'Check the time'}
  ]})
})
