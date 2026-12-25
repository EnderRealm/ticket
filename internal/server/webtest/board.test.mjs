import assert from 'node:assert/strict'
import test from 'node:test'
import {moveIssue} from '../web/board.js'
import {filtered, initialFilters, workspace} from '../web/model.js'
import {statuses} from '../web/ui.js'

test('board uses filtered order and keeps derived and manual decisions out of status moves', () => {
  assert.deepEqual(statuses, ['testing','open','ready','backlog','done','closed'])
  const ticket = {type:'feature', status:'testing', revision:'r1'}
  assert.match(moveIssue({...ticket, type:'epic'}, 'open'), /members/)
  assert.match(moveIssue({...ticket, revision:''}, 'open'), /Refresh/)
  for (const dest of ['ready', 'done']) assert.match(moveIssue(ticket, dest), /test result/)
  assert.equal(moveIssue({...ticket, status:'open'}, 'testing'), '')
  const ws = workspace({snapshot:'x', complete:true, namespaces:['ticket','loom'], tickets:['ticket/a','ticket/b','loom/x'].map(id => ({
    ticket:{...ticket, id, title:id, priority:1}
  }))})
  const f = {...initialFilters('tickets'), project:'ticket', sort:'title'}
  assert.deepEqual(filtered(ws,'tickets',f).result.map(t => t.id), ['ticket/b','ticket/a'])
})
