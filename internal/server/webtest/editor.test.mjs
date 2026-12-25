import assert from 'node:assert/strict'
import test from 'node:test'
import {workspace} from '../web/model.js'

globalThis.location = {origin: 'http://localhost'}
const {draftChange, reconcile} = await import('../web/editor.js')

const before = {id:'ticket/save-0021', title:'My plan', status:'backlog', type:'feature', priority:2,
  acceptance_criteria:'- Test', deps:['a-0001'], parent:'p-0001', tags:['plan'], precondition:'v1'}
const draft = {title:'New title', priority:'2', tags:'', description:'', acceptance:'- Test', design:'Design',
  deps:'ticket/a-0001', parent:''}

test('conflicts require decisions only for divergent fields, preserving changes from both drafts', () => {
  const current = {...before, precondition:'v2', title:'Their title', description:'Other text', deps:['loom/a-0001']}
  const {merged, conflicts} = reconcile(before, draft, current)
  assert.deepEqual(conflicts, ['title'])
  assert.equal(merged.description, 'Other text')
  assert.equal(merged.deps, 'loom/a-0001')
  assert.deepEqual(draftChange(current, merged), {id:before.id, precondition:'v2', title:'New title',
    design:'Design', clear_fields:['tags'], parent:''})
  assert.throws(() => draftChange({...before,precondition:''}, draft))
})

test('grooming decisions are local to one qualified ID and revision', () => {
  const data = {snapshot:'a', complete:true, namespaces:['ticket','loom'],
    tickets:['ticket','loom'].map(p => ({ticket:{...before,id:p+'/save-0021'}, revision:'v1', has_criteria:true}))}
  const initial = workspace(data)
  initial.groomed.add(initial.decisions[0].key)
  assert.deepEqual(workspace(data, initial).decisions.map(t => t.id), ['loom/save-0021'])
  data.tickets[0].revision = 'v2'
  assert.equal(workspace(data, initial).decisions.length, 2)
})
