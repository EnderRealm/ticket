import assert from 'node:assert/strict'
import test from 'node:test'

globalThis.location = {origin:'http://localhost'}
const {blocked, changes, clearReports, corrections, draftKey, moveBody, openDraft, reportDraft, returnDraft, rounds, sendMove} =
  await import('../web/report.js')
const {Shuttle} = await import('../web/shuttle.js')

const id = 'ticket/check-1001', key = draftKey('h-1',id)
const proposal = {title:'Name', description:'Words', acceptance:'- One.\n- Two.\n  test: Look.'}
const ticket = (fields = {}) => ({id, updated:'2026-12-28T10:00:00.000Z', status:'backlog', ...proposal,
  report:{words:'Broken', state:'groomed', groomed_at:'2026-12-28T10:00:00Z', decided:null}, ...fields})
const provider = (...served) => ({capabilities:new Map(served.map(id => [id,{state:'served'}]))})
const all = provider('report_moves','rework_notes','ticket_correct')
const person = {finding:false}

test('unapplied corrections block promotion and every other move', () => {
  clearReports()
  const draft = openDraft(key,ticket())
  assert.equal(blocked(all,draft,person,'promote'),'')
  assert.equal(reportDraft(key),'')
  draft.edit.title = 'Better name'
  assert.deepEqual(corrections(draft),['title'])
  assert.equal(reportDraft(key),'Unsaved')
  for (const action of ['promote','keep','rework']) assert.match(blocked(all,draft,person,action),/corrections are not applied/)
  assert.equal(blocked(all,draft,person,'correct'),'')
  assert.deepEqual(moveBody(draft,'correct'),{title:'Better name', description:null, acceptance:null, read_updated:ticket().updated})
  // A host that cannot apply them says so, and promotion stays blocked.
  const older = provider('report_moves')
  older.capabilities.set('ticket_correct',{state:'not_served', reason:'Needs a newer host.'})
  assert.equal(blocked(older,draft,person,'correct'),'Needs a newer host.')
  assert.match(blocked(older,draft,person,'promote'),/not applied/)
  draft.edit.title = '  '
  assert.match(blocked(all,draft,person,'correct'),/Title can’t be blank/)
})

test('feedback goes with a rework only, within its bound and where the host takes it', () => {
  clearReports()
  const draft = openDraft(key,ticket())
  draft.note = ' Say what happens on a tie. '
  for (const action of ['promote','keep']) assert.match(blocked(all,draft,person,action),/feedback is not sent/)
  assert.equal(blocked(all,draft,person,'rework'),'')
  assert.deepEqual(moveBody(draft,'rework'),{action:'rework', note:'Say what happens on a tie.', read_updated:ticket().updated})
  assert.match(blocked(provider('report_moves'),draft,person,'rework'),/rework_notes/)
  assert.match(blocked(all,draft,{finding:true},'rework'),/finding/)
  draft.note = 'é'.repeat(2049)
  assert.match(blocked(all,draft,person,'rework'),/4096 bytes/)
  draft.note = ''
  assert.deepEqual(moveBody(draft,'rework'),{action:'rework', read_updated:ticket().updated})
  assert.match(blocked(provider(),draft,person,'keep'),/report_moves/)
})

function connect(respond) {
  const sent = []
  const shuttle = new Shuttle(async (path, body, signal, headers) => {
    sent.push({path, body, key:headers['Idempotency-Key']})
    return {contract_version:'weft-service/v2', host_id:'h-1', as_of:1, ...respond(sent.length)}
  })
  shuttle.configure('http://studio.test','token')
  return {shuttle, sent}
}
const failure = (status, kind) => Object.assign(new Error('The ticket changed'),{status, kind})

test('a concurrent revision keeps the draft and sends nothing again by itself', async () => {
  clearReports()
  const draft = openDraft(key,ticket())
  draft.edit.title = 'Better name'
  const {shuttle, sent} = connect(() => { throw failure(409,'shuttle_revision_conflict') })
  assert.equal(await sendMove(shuttle,'h-1',id,draft,'correct'),false)
  assert.equal(reportDraft(key),'Not sent')
  assert.equal(draft.request,undefined)
  assert(draft.stale)
  // Their description is taken up. The person's title waits for a new decision.
  const next = openDraft(key,ticket({updated:'2026-12-28T11:00:00.000Z', title:'Renamed', description:'New words'}))
  assert.equal(next,draft)
  assert.deepEqual([draft.edit.title,draft.edit.description,draft.base.title],['Better name','New words','Renamed'])
  assert(draft.earlier)
  assert.equal(sent.length,1)
  assert.equal(moveBody(draft,'correct').read_updated,'2026-12-28T11:00:00.000Z')
})

test('an unknown outcome repeats the same request, and a new revision ends it', async () => {
  clearReports()
  const draft = openDraft(key,ticket())
  draft.note = 'Look again'
  const {shuttle, sent} = connect(attempt => {
    if (attempt === 1) throw new Error('Could not reach the server')
    if (attempt === 2) throw failure(500,'shuttle_malformed')
    return {ticket:ticket({report:{...ticket().report, state:'grooming'}})}
  })
  assert.equal(await sendMove(shuttle,'h-1',id,draft,'rework'),false)
  assert.equal(reportDraft(key),'Not confirmed')
  // The action asked for now is ignored. Only the pending one can be sent.
  assert.equal(await sendMove(shuttle,'h-1',id,draft,'keep'),false)
  assert.equal(await sendMove(shuttle,'h-1',id,draft,'keep'),true)
  assert.equal(new Set(sent.map(item => item.key)).size,1)
  assert(sent.every(item => item.body.action === 'rework' && item.path === 'shuttle/tickets/' + id + '/report'))

  clearReports()
  const other = openDraft(key,ticket())
  const lost = connect(() => { throw new Error('Could not reach the server') })
  await sendMove(lost.shuttle,'h-1',id,other,'keep')
  assert(other.request)
  openDraft(key,ticket({updated:'2026-12-28T11:00:00.000Z'}))
  assert.equal(other.request,undefined)
  assert.match(other.error,/changed since/)
})

test('an in-flight refusal and a reply about something else are not a decision', async () => {
  clearReports()
  const draft = openDraft(key,ticket())
  const busy = connect(() => { throw failure(409,'shuttle_ticket_in_flight') })
  assert.equal(await sendMove(busy.shuttle,'h-1',id,draft,'promote'),false)
  assert(draft.stale)
  const wrong = connect(() => ({ticket:ticket()}))
  draft.stale = false
  assert.equal(await sendMove(wrong.shuttle,'h-1',id,draft,'promote'),false)
  assert(draft.request)
})

test('a refused return can be sent again after a refresh at the same revision', async () => {
  clearReports()
  const row = ticket({report:{...ticket().report, state:'rework'}})
  const {shuttle, sent} = connect(attempt => {
    if (attempt === 1) throw failure(409,'shuttle_ticket_in_flight')
    if (attempt === 2) throw new Error('Could not reach the server')
    return {ticket:ticket()}
  })
  const refusedDraft = returnDraft(key + '|return',row)
  assert.equal(await sendMove(shuttle,'h-1',id,refusedDraft,'return'),false)
  // A redraw of the same read keeps the refusal in view.
  assert(returnDraft(key + '|return',row).stale)
  const next = returnDraft(key + '|return',{...row})
  assert(!next.stale && !next.error && !next.request)
  assert.equal(await sendMove(shuttle,'h-1',id,next,'return'),false)
  // An unconfirmed request outlives the refresh.
  const pending = returnDraft(key + '|return',{...row})
  assert(pending.request && pending.error)
  assert.equal(await sendMove(shuttle,'h-1',id,pending,'return'),true)
  assert.notEqual(sent[0].key,sent[1].key)
  assert.equal(sent[1].key,sent[2].key)
})

test('criteria compare by content and rounds show missing wording with its reason', () => {
  assert.deepEqual(changes(proposal,{...proposal, acceptance:'- One.\n- Between.\n- Two.\n  test: Look.'}),
    [{name:'Acceptance criteria', before:'', after:'- Between.'}])
  assert.deepEqual(changes(proposal,proposal),[])
  assert.equal(changes(proposal,{...proposal, acceptance:'- Two.\n  test: Look.\n- One.'}).length,1)
  const html = rounds([{round:1, note:'<b>Shorter</b>', made_at:'2026-12-28T10:00:00Z',
    reviewed:{updated:'2026-12-28T09:00:00Z', proposal:null, reason:'No longer held'},
    answer:{updated:'2026-12-28T10:00:00Z', proposal, reason:null}}],value => String(value).replaceAll('<','&lt;'))
  assert.match(html,/No longer held/)
  assert.match(html,/&lt;b>Shorter/)
  assert.match(html,/Name/)
})
