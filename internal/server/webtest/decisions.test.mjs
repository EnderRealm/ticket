import assert from 'node:assert/strict'
import test from 'node:test'
import {currentReceipts, decide, gaps, reading} from '../web/decisions.js'
import {filtered, initialFilters, workspace} from '../web/model.js'
import {Shuttle} from '../web/shuttle.js'

const at = day => `2026-12-${String(day).padStart(2,'0')}T10:00:00Z`
const row = (id, {revision = 'r1', ...fields} = {}) => ({revision, has_criteria:true,
  ticket:{id, title:id, status:'ready', type:'feature', priority:2, created:at(1), updated:at(10), ...fields}})
const run = (run_id, ticket, fields = {}) => ({run_id, ticket, project:ticket.split('/')[0], state:'active',
  phase:'running', segment:1, question_id:null, ...fields})
const asked = (question_id, run_id, ticket, fields = {}) => ({question_id, run_id, ticket, segment:1, attempt:1,
  state:'pending', text:'Which one?', asked_at:at(9), ...fields})
const served = row => ({project:row.id.split('/')[0], status:'backlog', updated:at(10), report:null, observer:null, run:null, entry:null, ...row})
const report = (state, fields = {}) => ({id:'rep', state, words:'It is broken', groomed_at:at(8), decided:null, ...fields})

function provider(fields = {}) {
  return {state:'ready', host:'h', capabilities:new Map(), issues:[], failed:new Set(), runs:[], questions:[],
    queue:[], catalog:new Map(), ...fields}
}
function load(tickets, shuttle, options) {
  const ws = workspace({snapshot:'s', complete:true, namespaces:['ticket','loom'], tickets}, options)
  // Providers attach after the graph, as they do in the app.
  ws.shuttle = shuttle
  ws.decisions = decide(ws)
  return ws
}
const list = (ws, filters) => filtered(ws,'inbox',{...initialFilters('inbox'), ...filters}).result
const kinds = ws => Object.fromEntries(ws.decisions.map(item => [item.id,item.kind]))

test('answers lead, then priority, kind and the longest wait', () => {
  const ws = load([
    row('ticket/groom', {priority:1}), row('ticket/test', {priority:1, status:'testing'}),
    row('ticket/late', {priority:0, status:'backlog'}), row('ticket/old', {priority:1, status:'backlog'}),
    row('ticket/new', {priority:1, status:'backlog'}), row('ticket/ask', {priority:4, status:'open'}),
    row('ticket/none', {priority:undefined})
  ], provider({
    runs:[run('r-1','ticket/ask',{state:'blocked', phase:'parked', question_id:'q-1'})],
    questions:[asked('q-1','r-1','ticket/ask')],
    catalog:new Map([['ticket',[
      served({id:'ticket/new', report:report('groomed',{groomed_at:at(9)})}),
      served({id:'ticket/old', report:report('groomed',{groomed_at:at(3)})})]]])
  }))
  assert.deepEqual(list(ws).map(item => item.id),
    ['ask','late','test','old','new','groom','none'].map(id => 'ticket/' + id))
  assert.deepEqual(list(ws,{sort:'age'}).map(item => item.id).slice(0,3),['ticket/old','ticket/ask','ticket/new'])
})

test('a ticket is one decision whichever sources name it', () => {
  const tickets = [row('ticket/a', {status:'backlog', question:'Old wording', report:'rep', 'report-state':'groomed', 'report-groomed-at':at(3)})]
  const all = provider({
    runs:[run('r-1','ticket/a',{state:'blocked', phase:'parked', question_id:'q-1'})],
    questions:[asked('q-1','r-1','ticket/a')], catalog:new Map([['ticket',[served({id:'ticket/a', report:report('groomed')})]]])
  })
  const ws = load(tickets,all)
  assert.deepEqual(kinds(ws),{'ticket/a':'answer'})
  assert.equal(ws.decisions[0].question,'Which one?')
  assert.equal(ws.decisions[0].job.id,'h/r-1')
  // A question from an earlier segment belongs to no waiting job.
  const stale = load([row('ticket/a')],provider({...all, questions:[asked('q-1','r-1','ticket/a',{segment:3})]}))
  assert.deepEqual(kinds(stale),{})
  // An answer in the queue has been given.
  const sent = load(tickets,provider({...all, queue:[{entry_id:'e', kind:'answer', state:'waiting', run_id:'r-1', ticket:'ticket/a', project:'ticket'}]}))
  assert.deepEqual(kinds(sent),{})
})

test('work in flight, reports being groomed, epics and generic tickets are not grooming', () => {
  const tickets = ['run','queued','landing','cleanup','grooming','rework','kept','finding','plain'].map(id => row('ticket/' + id, {status:'backlog'}))
  tickets.push(row('ticket/epic',{type:'epic'}), row('ticket/generic',{workflow_kind:'generic'}))
  const entry = (ticket, kind) => ({entry_id:kind, kind, state:'waiting', ticket, project:'ticket'})
  const ws = load(tickets,provider({
    runs:[run('r-1','ticket/run'), run('r-2','ticket/landing',{state:'over', landing:'reconciling'}), run('r-3','ticket/plain',{state:'over', phase:'ended'})],
    queue:[entry('ticket/queued','launch'), entry('ticket/cleanup','cleanup')],
    catalog:new Map([['ticket',[
      served({id:'ticket/grooming', report:report('grooming',{groomed_at:null})}),
      served({id:'ticket/rework', report:report('rework')}),
      served({id:'ticket/kept', report:report('groomed',{decided:{move:'keep', at:at(9)}})}),
      served({id:'ticket/finding', observer:{kind:'finding', facts:[], reading:'Three misses', state:'groomed', groomed_at:at(4), decided:null}})
    ]]])
  }))
  assert.deepEqual(kinds(ws),{'ticket/cleanup':'grooming','ticket/finding':'report','ticket/plain':'grooming'})
  assert.equal(ws.decisions.find(item => item.id === 'ticket/finding').report.finding,true)
})

test('deferred decisions keep the order they were deferred in, last', () => {
  const tickets = ['a','b','c','d'].map((id,i) => row('ticket/' + id,{priority:i}))
  const later = ['grooming|ticket/c|r1','grooming|ticket/a|r1']
  const ws = load(tickets,provider(),{later})
  assert.deepEqual(list(ws).map(item => item.id),['ticket/b','ticket/d','ticket/c','ticket/a'])
  assert.deepEqual(list(ws,{sort:'title', direction:-1}).map(item => item.id),['ticket/d','ticket/b','ticket/c','ticket/a'])
  tickets[2].revision = 'r2'
  assert.deepEqual(list(load(tickets,provider(),{later})).map(item => item.id),['ticket/b','ticket/c','ticket/d','ticket/a'])
})

test('a revision ends its receipts and a failed or partial read does not', () => {
  const groomed = new Set(['grooming|ticket/a|r1','grooming|ticket/b|r1','grooming|ticket/gone|r1'])
  const tickets = [row('ticket/a'), row('ticket/b',{revision:'r2'})]
  const ws = load(tickets,provider({state:'unavailable', host:undefined, issues:['Down']}),{groomed})
  assert.deepEqual(kinds(ws),{'ticket/b':'grooming'})
  assert.deepEqual(currentReceipts(groomed,ws),['grooming|ticket/a|r1'])
  ws.data.complete = false
  assert.deepEqual(currentReceipts(groomed,ws),['grooming|ticket/a|r1','grooming|ticket/gone|r1'])
})

test('one project’s failed read leaves other decisions and is named', async () => {
  const origin = 'http://studio.test'
  const pages = {
    service:{service:{host_name:'Studio', service_versions:['weft-service/v2'],
      capabilities:['history','queue','questions','catalog'].map(id => ({id,state:'served'}))}},
    runs:{runs:[], page:{next_before:null}}, questions:{questions:[]}, queue:{queue:{entries:[]}},
    'tickets?project=ticket':{tickets:[served({id:'ticket/a', report:report('groomed')})]},
    'tickets?project=loom':new Error('Unavailable')
  }
  const paths = []
  const shuttle = new Shuttle(async op => {
    const path = op.slice(8), page = pages[path]
    paths.push(path)
    if (page instanceof Error) throw page
    return {host_id:'h-1', as_of:3, contract_version:'weft-service/v2', ...page}
  })
  shuttle.configure(origin,'token')
  await shuttle.refresh(origin,['_root','ticket','loom'])
  assert.equal(shuttle.data.state,'partial')
  assert(!paths.some(path => path.includes('_root')))
  // The graph still says that Loom's ticket is a report, not grooming.
  const tickets = [row('ticket/a',{status:'backlog'}), row('ticket/b'),
    row('loom/c',{status:'backlog', report:'rep', 'report-state':'groomed', 'report-groomed-at':at(3)})]
  const ws = load(tickets,shuttle.data)
  assert.deepEqual(kinds(ws),{'ticket/a':'report','ticket/b':'grooming','loom/c':'report'})
  assert.deepEqual(gaps(ws),['reports in loom · Unavailable'])
  // Rows of the wrong shape are a failed read, not an empty project.
  pages['tickets?project=loom'] = {tickets:[served({id:'warp/x'})]}
  await shuttle.refresh(origin,['ticket','loom'])
  assert.match(gaps(load(tickets,shuttle.data))[0],/loom · Invalid ticket data/)
  // Decisions stay while a refresh is out.
  const next = shuttle.refresh(origin,['ticket','loom'])
  assert.equal(shuttle.data.state,'loading')
  assert.equal(kinds(load(tickets,shuttle.data))['ticket/a'],'report')
  await next
})

const origin = 'http://studio.test'
const page = (path, rows = []) => ({
  service:{service:{host_name:'Studio', service_versions:['weft-service/v2'],
    capabilities:['history','queue','questions','catalog'].map(id => ({id,state:'served'}))}},
  runs:{runs:[], page:{next_before:null}}, questions:{questions:[]}, queue:{queue:{entries:[]}}
})[path] || {tickets:rows}
function connect(respond) {
  const paths = []
  const shuttle = new Shuttle(async (op, body, signal) => {
    paths.push(op.slice(8))
    return {host_id:'h-1', as_of:3, contract_version:'weft-service/v2', ...await respond(op.slice(8),signal)}
  })
  shuttle.configure(origin,'token')
  return {shuttle, paths}
}
const aborted = signal => new Promise((_, reject) => signal.addEventListener('abort',() => reject(signal.reason)))

test('a refresh that cuts the first read short does not present it as complete', async () => {
  let hold = true
  const {shuttle} = connect((path, signal) => hold && path !== 'service' && path !== 'runs' ? aborted(signal) : page(path))
  const first = shuttle.refresh(origin,['ticket'])
  await new Promise(setImmediate)
  assert.equal(shuttle.data.host,'h-1')
  hold = false
  const second = shuttle.refresh(origin,['ticket'])
  assert.equal(shuttle.data.last,undefined)
  const ws = load([row('ticket/a')],shuttle.data)
  assert.equal(reading(ws),true)
  assert.deepEqual(gaps(ws),[])
  await Promise.all([first,second])
  assert.equal(shuttle.data.state,'ready')
  // A completed read is carried through any number of refreshes.
  const complete = shuttle.data
  hold = true
  const third = shuttle.refresh(origin,['ticket'])
  await new Promise(setImmediate)
  hold = false
  const fourth = shuttle.refresh(origin,['ticket'])
  assert.equal(shuttle.data.last,complete)
  await Promise.all([third,fourth])
})

test('a project selected during a refresh is read after it, and a failure there is named', async () => {
  const {shuttle, paths} = connect(path => {
    if (path.endsWith('warp')) throw Object.assign(new Error('Shuttle refused its token'),{kind:'shuttle_token'})
    return page(path,path.endsWith('loom') ? [served({id:'loom/a', observer:{kind:'finding', facts:[], reading:'Misses', state:'groomed', groomed_at:at(4), decided:null}})] : [])
  })
  await shuttle.refresh(origin,['ticket'])
  const tickets = [row('loom/a',{status:'backlog'})]
  assert.deepEqual(kinds(load(tickets,shuttle.data)),{'loom/a':'grooming'})
  assert.equal(await shuttle.tickets(['ticket','loom']),true)
  assert.deepEqual(paths.filter(path => path.startsWith('tickets')),['tickets?project=ticket','tickets?project=loom'])
  assert.deepEqual(kinds(load(tickets,shuttle.data)),{'loom/a':'report'})
  assert.equal(await shuttle.tickets(['ticket','loom']),false)
  await assert.rejects(shuttle.tickets(['warp']),{kind:'shuttle_token'})
  assert.equal(shuttle.data.state,'partial')
  assert.deepEqual(gaps(load(tickets,shuttle.data)),['reports in warp · Shuttle refused its token'])
})
