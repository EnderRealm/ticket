import assert from 'node:assert/strict'
import test from 'node:test'
import {archive, directory, matchesStatus, move, percent, pin, summaries} from '../web/directory.js'

test('rail and grid keep manual order through a partial read, archive and restore', () => {
  const projects = ['_root', 'ticket', 'loom', 'warp', 'weft', 'storage', 'sidecar']
  const initial = directory(projects)
  assert(!initial.selected.includes('sidecar'))
  move(initial, 'ticket', 0, 'loom', true)
  assert.deepEqual(initial.groups[0].projects, ['warp', 'loom', 'ticket', 'weft'])
  initial.sizes.ticket = 'large'
  archive(initial, 'ticket', true)
  const partial = directory(['warp', 'storage'], JSON.parse(JSON.stringify(initial)))
  move(partial, 'warp', 1, 'storage')
  const restored = directory(projects, JSON.parse(JSON.stringify(partial)))
  assert(restored.archived.includes('ticket'))
  pin(restored, 'ticket', true)
  assert(!restored.selected.includes('ticket'))
  archive(restored, 'ticket', false)
  assert(!restored.selected.includes('ticket'))
  assert.equal(restored.sizes.ticket, 'large')
  assert.deepEqual(restored.groups[0].projects, ['loom', 'ticket', 'weft'])
  assert.deepEqual(restored.groups[1].projects.slice(-2), ['warp', 'storage'])
  assert.equal(restored.groups.at(-1).projects.filter(p => p === 'sidecar').length, 1)
})

test('project figures, availability and drill-downs agree across a seven-day boundary', () => {
  const asOf = Date.parse('2026-12-25T00:00:00Z')
  const cutoff = '2026-12-18T00:00:00Z'
  const day = '2026-12-19T09:00:00Z'
  const rows = [
    {id: 'ticket/a', status: 'backlog', created: cutoff},
    {id: 'ticket/b', status: 'testing', created: day},
    {id: 'ticket/c', status: 'done', created: day, closed: day},
    {id: 'ticket/d', status: 'done', created: cutoff, closed: cutoff},
    {id: 'ticket/e', status: 'closed', created: day, closed: day},
    {id: 'ticket/f', status: 'ready', blocked: true, deps: ['hidden/blocker']},
    {id: 'hidden/blocker', status: 'open'},
    {id: 'loom/a', status: 'ready', frontier: true, priority: 2},
    {id: 'loom/c', status: 'ready', frontier: true, priority: 1},
    {id: 'loom/b', status: 'ready', frontier: true, priority: 1},
    {id: '_root/b', type: 'epic', status: 'open'},
    {id: 'loom/d', parent: '_root/b', status: 'done'},
    {id: 'hidden/c', parent: '_root/b', status: 'ready'}
  ]
  const ws = {
    data: {namespaces: ['ticket', 'loom', '_root', 'hidden', 'empty']},
    records: new Map(rows.map(t => [t.id, {...t, project: t.id.split('/')[0]}])),
    selection: new Set(['ticket', 'loom', '_root']), asOf
  }
  const cards = summaries(ws)
  const project = cards.get('ticket')
  assert.equal(project.ready, 1)
  assert.equal(project.status, 'blocked')
  assert.equal(project.opened, 3)
  assert.equal(project.finished, 1)
  for (const key of ['backlog', 'ready', 'testing', 'opened', 'finished', 'blocked', 'frontier']) {
    const shown = rows.filter(t => t.id.startsWith('ticket/') && matchesStatus(t, key, asOf))
    assert.equal(shown.length, project[key])
  }
  assert.equal(cards.get('loom').next.id, 'loom/b')
  assert.equal(cards.get('loom').status, 'frontier')
  assert.equal(cards.get('empty').status, 'nofront')
  assert.equal(cards.get('_root').members, 1)
  assert.equal(cards.get('_root').complete, 1)
  assert.equal(percent(2, 3), '66.7%')
  assert.equal(percent(0, 0), '—')
  assert.equal(percent(3, 0), '—')
})
