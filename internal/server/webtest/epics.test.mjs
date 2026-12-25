import assert from 'node:assert/strict'
import test from 'node:test'
import {filtered, initialFilters, workspace} from '../web/model.js'
import {detail} from '../web/reader.js'
import {summaries} from '../web/directory.js'

const parent = '_root/shared-1000'
const data = {
  snapshot:'graph', namespaces:['_root','ticket','loom','other'], complete:false,
  tickets:[
    {id:parent, type:'epic'}, {id:'loom/shared-1000', type:'epic'},
    {id:'ticket/task-1001', status:'closed', parent}, {id:'loom/task-1001', parent},
    {id:'other/hidden-1002', title:'Secret title', parent, status:'done'},
    {id:'loom/ref-1002', deps:[parent], links:[parent]},
    {id:'loom/bad-1003', raw:parent}
  ].map(({raw, ...row}) => ({parent:row.parent, revision:'v1', ticket:{
    type:'feature', title:'Scope', priority:2, status:'open', deps:[], links:[],
    created:'2026-01-01', parent:raw, ...row
  }}))
}

test('selected epic progress agrees with the member drill-down and preserves server status', () => {
  const ws = workspace(data)
  const group = ws.members.get(parent)
  const epic = ws.records.get(parent)
  assert.equal(group.hidden, true)
  assert.equal(group.complete, 1)
  assert.equal(epic.progress, 0.5)
  assert.equal(summaries(ws).get('_root').members, 2)
  const rows = (page, fields) => filtered(ws, page, {...initialFilters(page), ...fields}).result.map(t => t.id)
  assert.deepEqual(rows('epics', {stage:'partial', project:'_root', status:'open', priority:'2'}), [parent])
  assert.deepEqual(rows('epics', {stage:'empty'}), ['loom/shared-1000'])
  assert.deepEqual(rows('tickets', {parent, status:''}), ['loom/task-1001','ticket/task-1001'])
  const result = detail(ws, epic, {...epic, precondition:'v1'})
  assert.match(result, /1 finished · 1 remaining/)
  assert.match(result, /Partial data/)
  assert.match(result, /Other projects have members/)
  assert.doesNotMatch(result, /Secret title|hidden-1002/)
  assert.equal(ws.records.get(parent).status, 'open')
})
