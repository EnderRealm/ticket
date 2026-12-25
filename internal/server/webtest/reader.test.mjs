import assert from 'node:assert/strict'
import test from 'node:test'
import {filtered, initialFilters, workspace} from '../web/model.js'
import {detail, relationships} from '../web/reader.js'
import {prose} from '../web/ui.js'

function graph() {
  const tickets = [
    {id: '_root/plan-1000', type: 'epic'},
    {id: 'ticket/read-1001', parent: '_root/plan-1000', deps: ['gate-1002', 'loom/gate-1002', 'other/wait-1005', 'missing-1006'],
      links: ['see-1003']},
    {id: 'loom/read-1001', deps: ['_root/plan-1000'], links: ['ticket/read-1001']},
    {id: 'ticket/gate-1002', status: 'testing'},
    {id: 'loom/gate-1002'},
    {id: 'ticket/see-1003', status: 'done'},
    {id: 'other/wait-1005', title: 'Unselected record', parent: '_root/plan-1000'}
  ].map(row => ({
    revision: 'initial', parent: row.parent,
    ticket: {status: 'ready', type: 'feature', title: 'Example', priority: 1, created: '2026-01-01T00:00:00Z',
      deps: [], links: [], ...row}
  }))
  return workspace({snapshot: 'sample', complete: true, namespaces: ['ticket', 'loom', '_root', 'other'], tickets})
}

test('resolve dependencies in the owner namespace and membership only through the canonical parent', () => {
  const ws = graph()
  const groups = id => Object.fromEntries(relationships(ws, ws.records.get(id)).map(g => [g.label, {
    ids: g.visible.map(row => row.id), hidden: g.hidden, missing: g.missing
  }]))
  const source = groups('ticket/read-1001')
  assert.deepEqual(source['Parent epic'].ids, ['_root/plan-1000'])
  assert.deepEqual(source['Blocking dependencies'], {ids: ['loom/gate-1002'], hidden: true, missing: true})
  assert.deepEqual(source['Satisfied dependencies'].ids, ['ticket/gate-1002'])
  assert.deepEqual(source['Linked tickets'].ids, ['ticket/see-1003'])
  assert.deepEqual(groups('loom/gate-1002')['Required by'].ids, ['ticket/read-1001'])
  const epic = groups('_root/plan-1000')
  assert.deepEqual(epic.Members, {ids: ['ticket/read-1001'], hidden: true, missing: false})
  assert.deepEqual(epic['Required by'].ids, ['loom/read-1001'])
})

test('ticket prose, history and links remain scoped, copyable and escaped', () => {
  const ws = graph()
  const t = ws.records.get('ticket/read-1001')
  const record = {
    ...t, precondition: t.revision, description: 'Start with gate-1002 and loom/gate-1002.',
    design: 'Use <b>safe text</b>', acceptance_criteria: '- One\n  test: Confirm it\n- Two',
    notes: [{timestamp: '2026-01-02T00:00:00Z', text: '<script>old</script>'}],
    actions: [{kind: 'land', source: 'watch', outcome: 'testing', at: '2026-01-03T00:00:00Z', commit: 'abc123'}]
  }
  const body = detail(ws, t, record)
  assert.match(body, /href="#tickets\/_root\/plan-1000"/)
  assert.match(body, /outside your selection/)
  assert.match(body, /referenced ticket is unavailable/)
  assert.match(body, /&lt;b&gt;safe text/)
  assert.match(body, /<li class="prose">One\n  test: Confirm it<\/li>/)
  assert.match(body, /abc123.*&lt;script&gt;old.*Created/s)
  assert.doesNotMatch(body, /<script>|Unselected record|other\/wait-1005/)
  const text = prose(record.description, ws.records, t.project)
  assert.match(text, /data-value="ticket\/gate-1002".*>gate-1002<\/button>/s)
  assert.match(text, /data-value="loom\/gate-1002"/)
  const stale = detail(ws, t, {...record, precondition: 'changed'})
  assert.match(stale, /Refresh/)
  assert.doesNotMatch(stale, /abc123|Start with/)
})

test('a duplicate bare ID never outranks a project filter or expands scope', () => {
  const ws = graph()
  const f = {...initialFilters('tickets'), query: 'READ-1001', sort: 'title'}
  const ids = () => filtered(ws, 'tickets', f).result.map(row => row.id)
  assert.deepEqual(ids(), ['loom/read-1001', 'ticket/read-1001'])
  f.project = 'ticket'
  assert.deepEqual(ids(), ['ticket/read-1001'])
  f.query = 'loom/read-1001'
  assert.deepEqual(ids(), [])
  f.project = ''
  f.query = 'other/wait-1005'
  assert.deepEqual(ids(), [])
})
