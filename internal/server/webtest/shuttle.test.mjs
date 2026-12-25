import assert from 'node:assert/strict'
import test from 'node:test'
import {scopeShuttle, served, Shuttle} from '../web/shuttle.js'

const host = 'h-studio-12345678'
const origin = 'http://studio.test'
const selection = new Set(['ticket'])
const discovery = {service:{host_name:'Studio', service_versions:['weft-service/v2'],
  capabilities:['history','queue','questions'].map(id => ({id,state:'served'}))}}
const pending = {run_id:'r-1', ticket:'ticket/check-1001', question_id:'q-current', segment:2,
  attempt:3, state:'pending', text:'Proceed?'}
const history = {runs:[{project:'ticket', run_id:'r-1',ticket:pending.ticket, question_id:pending.question_id,segment:2}],
  page:{next_before:'r-1'}}
function connect(overrides = {}) {
  const pages = {service:discovery, runs:history, questions:{questions:[pending]},
    'runs?before=r-1':{runs:[{project:'warp',run_id:'r-2',ticket:'warp/check-1001'}],page:{next_before:null}},
    queue:{queue:{entries:[{ticket:pending.ticket,project:'ticket'},{ticket:'warp/check-1001',project:'warp'}]}}, ...overrides}
  const shuttle = new Shuttle(async (op,body,signal,headers) => {
    assert.equal(headers['X-Weaver-Shuttle-Token'],'shuttle-only')
    assert.equal(headers['X-Weaver-Shuttle-Origin'],origin)
    assert.equal(headers['X-Weaver-Shuttle-Host'],op === 'shuttle/service' ? undefined : host)
    assert.equal(body,undefined)
    const page = pages[op.slice(8)]
    if (page instanceof Error) throw page
    return {host_id:host,as_of:32,contract_version:'weft-service/v2',...page}
  })
  shuttle.configure(origin,'shuttle-only')
  return shuttle
}

test('scope paginated history, join only the exact pending occurrence, and discard on origin change', async () => {
  const provider = connect()
  await provider.refresh(origin)
  assert.equal(provider.data.state,'ready')
  assert.equal(provider.data.runs.length,2)
  assert(served(provider.data,'history'))
  const view = scopeShuttle(provider.data,selection)
  assert.deepEqual(view.runs.map(run => run.id),[host+'/r-1'])
  assert.equal(view.queue.length,1)
  assert.equal(view.runs[0].question.attempt,3)
  for (const change of [{segment:1},{ticket:'warp/check-1001'},{run_id:'r-2'},{question_id:'q-old'}]) {
    const changed = {...provider.data, questions:[{...pending,...change}]}
    assert.deepEqual(scopeShuttle(changed,selection).questions,[])
  }
  await provider.refresh('http://different.test')
  assert.equal(provider.connected,false)
  assert.equal(provider.data.state,'disconnected')
  assert.equal(provider.data.runs.length,0)
})

test('partial pages, unavailable features, incompatible versions and mixed hosts differ from an empty queue', async () => {
  const partial = connect({'runs?before=r-1':new Error('Unavailable'),queue:{queue:{entries:[]}}})
  await partial.refresh(origin)
  assert.equal(partial.data.state,'partial')
  assert.equal(partial.data.runs.length,1)
  assert.match(partial.data.issues[0],/history/)
  const changed = connect({queue:{host_id:'h-other'}})
  await changed.refresh(origin)
  assert.equal(changed.data.state,'unavailable')
  assert.equal(changed.data.runs.length,0)
  const old = connect({service:{contract_version:'weft-remote/v1'}})
  await old.refresh(origin)
  assert.equal(old.data.state,'incompatible')
  const unsupported = connect({service:{service:{...discovery.service,capabilities:[]}}})
  await unsupported.refresh(origin)
  assert.equal(unsupported.data.state,'partial')
  assert.equal(unsupported.data.issues.length,3)
})
