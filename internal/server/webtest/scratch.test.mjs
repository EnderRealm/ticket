import assert from 'node:assert/strict'
import test from 'node:test'
import {filtered, initialFilters, padEntries, reorder, setPad, workspace} from '../web/model.js'

const [a, b, c, d] = ['ticket/job-0001','other/job-0001','ticket/job-0003','loom/job-0001']
const scratch = [a,b,c,d].map((id, i) => ({id, edited:'2026-01-01T00:00:00Z', comment:i === 2 ? 'Call tomorrow' : ''}))
const data = {snapshot:'a', complete:true, namespaces:['ticket','loom','other'], tickets:scratch.map(({id}) => ({
  ticket:{id, title:id, status:'ready', priority:1, type:'feature'}
}))}

test('adopt a filtered sort only on move, retaining every hidden slot and comment', () => {
  const ws = workspace(data, {scratch})
  const filter = values => filtered(ws, 'scratch', {...initialFilters('scratch'), ...values}).result
  const ids = rows => rows.map(t => t.id)
  assert.deepEqual(ids(filter({query:'tomorrow'})), [c])
  assert.deepEqual(ids(filter({})), [a,c,d])
  const sorted = filter({sort:'id'})
  assert.deepEqual(ids(sorted), [d,a,c])
  assert.deepEqual(ids(ws.scratch), [a,b,c,d])
  const moved = reorder(ws.scratch, sorted, c, a)
  assert.deepEqual(ids(moved), [d,b,c,a])
  setPad(ws, moved)
  assert.deepEqual(ids(reorder(moved, filter({project:'ticket'}), c, a)), [d,b,a,c])
  assert.equal(moved[2].comment, 'Call tomorrow')
  assert.deepEqual(padEntries([...moved, null, {}, moved[0]]), moved)
  assert.deepEqual(ids(workspace(data, {scratch:moved, selected:data.namespaces}).saved), [d,b,c,a])
  assert.deepEqual(workspace(data).saved, [])
})
