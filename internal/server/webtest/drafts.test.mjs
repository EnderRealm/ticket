import assert from 'node:assert/strict'
import test, {beforeEach} from 'node:test'

globalThis.location = {origin:'http://localhost'}
const {clearChecks, testControls, testDraft} = await import('../web/manual.js')
const {answerDraft, clearRunActions, commandForm, heldAnswers} = await import('../web/run-actions.js')
const {heldDrafts, strayDrafts} = await import('../web/inbox.js')
const {clearReports, draftKey, openDraft, returnDraft, sendMove} = await import('../web/report.js')
const {detail} = await import('../web/reader.js')
const {moveIssue} = await import('../web/board.js')
const {Shuttle} = await import('../web/shuttle.js')
const {decide} = await import('../web/decisions.js')
const {workspace} = await import('../web/model.js')

beforeEach(() => {
  clearChecks()
  clearReports()
  clearRunActions()
})

const failure = (status, kind) => Object.assign(new Error('Refused'),{status, kind})
// The parts of a form these modules touch.
function mount(fields = []) {
  let parts = {}
  const part = name => parts[name] ??= {scrollIntoView() {}, querySelector:() => ({disabled:false}), querySelectorAll:() => fields}
  const form = {fields, querySelector:part, querySelectorAll:() => fields}
  // Rendering replaces every element.
  return {form, part, node:{querySelector:() => form, set innerHTML(html) { parts = {} }}}
}

// Node's FormData does not read a form.
function formData(t) {
  const {FormData} = globalThis
  t.after(() => { globalThis.FormData = FormData })
  globalThis.FormData = function(form) {
    const data = new FormData()
    for (const field of form.fields) if (field.checked !== false) data.append(field.name,field.value)
    return data
  }
}

test('a refused test result reads as not sent and a lost one as not confirmed', async t => {
  const ticket = {id:'ticket/a', revision:'r1', status:'testing', project:'ticket', type:'feature',
    checks:[{criterion:'Works', instruction:'Look.'}]}
  const labels = []
  const {fetch} = globalThis
  t.after(() => { globalThis.fetch = fetch })
  const show = () => {
    const {form, node} = mount()
    testControls(node,{records:new Map()},ticket,{precondition:'r1'},() => {},() => {},() => labels.push(testDraft(ticket)))
    return form
  }
  const form = show()
  form.oninput({target:{name:'step-0', value:'Pass'}})
  assert.equal(labels.at(-1),'Unsaved')
  globalThis.fetch = async () => { throw new Error('offline') }
  await form.onsubmit({preventDefault() {}})
  assert.equal(labels.at(-1),'Not confirmed')
  globalThis.fetch = async () => Response.json({error:'The ticket changed', kind:'precondition_conflict'},{status:409})
  await form.onsubmit({preventDefault() {}})
  assert.equal(labels.at(-1),'Not sent')
})

test('an answer draft survives a new form, a refusal and a lost response, for its own question only', async t => {
  formData(t)
  const question = {question_id:'q-1', text:'Which one?'}
  const job = (host, question_id) => ({id:host + '/r-1', host, question_id, ticket:'ticket/a', project:'ticket',
    full:{run_id:'r-1', ticket:'ticket/a', revision:3, question:{...question, question_id}}})
  const row = job('h-1','q-1')
  const sent = [], replies = []
  const shuttle = {data:{host:'h-1'}, async read(path, signal, host, {key, body}) {
    sent.push({path, key, body})
    const reply = replies.shift()
    if (reply instanceof Error) throw reply
    return reply
  }}
  let message
  const show = row => {
    const view = mount([{name:'answer', type:'textarea', value:''}])
    commandForm(view.node,{records:new Map()},row,'answer',{shuttle, done:text => { message = text }})
    return view.form
  }
  let form = show(row)
  form.fields[0].value = 'The second'
  form.oninput()
  form = show(row)
  assert.equal(form.fields[0].value,'The second')
  assert.equal(answerDraft(row),'Unsaved')
  for (const other of [job('h-2','q-1'),job('h-1','q-2')]) {
    assert.equal(show(other).fields[0].value,'')
    assert.equal(answerDraft(other),'')
  }
  replies.push(failure(409,'shuttle_question_not_pending'), new Error('Could not reach the server'),
    {entry:{ticket:'ticket/a', run_id:'r-1', state:'waiting'}, question})
  await form.onsubmit({preventDefault() {}})
  assert.equal(answerDraft(row),'Not sent')
  form = show(row)
  assert.equal(form.fields[0].value,'The second')
  await form.onsubmit({preventDefault() {}})
  assert.equal(answerDraft(row),'Not confirmed')
  form = show(row)
  await form.onsubmit({preventDefault() {}})
  assert.equal(answerDraft(row),'')
  assert.match(message,/accepted/)
  assert.deepEqual(sent.map(item => item.body.answer),['The second','The second','The second'])
  assert.notEqual(sent[0].key,sent[1].key)
  assert.equal(sent[1].key,sent[2].key)
})

test('a test result that fails after a redraw is shown on the form that replaced it', async t => {
  const ticket = {id:'ticket/b', revision:'r1', status:'testing', project:'ticket', type:'feature',
    checks:[{criterion:'Works', instruction:'Look.'}]}
  const {fetch} = globalThis
  t.after(() => { globalThis.fetch = fetch })
  const record = {precondition:'r1'}
  let view, redraws = 0
  const show = () => {
    if (view) view.form.isConnected = false
    view = mount()
    view.form.isConnected = true
    testControls(view.node,{records:new Map()},ticket,record,() => {},() => { redraws++; show() })
    return view.form
  }
  const button = () => view.part('.record-test').innerHTML
  for (const [answer, label, message] of [
    [() => { throw new Error('offline') }, /Retry delivery/, /Retry sends the same decision/],
    [() => Response.json({error:'The ticket changed', kind:'precondition_conflict'},{status:409}), /Refresh ticket/, /The ticket changed/]
  ]) {
    let settle
    globalThis.fetch = () => new Promise((resolve, reject) => { settle = () => { try { resolve(answer()) } catch (err) { reject(err) } } })
    const form = show()
    form.oninput({target:{name:'step-0', value:'Pass'}})
    const sending = form.onsubmit({preventDefault() {}})
    show()
    assert.match(button(),/Recording/)
    const before = redraws
    settle()
    await sending
    assert.equal(redraws,before + 1)
    assert.match(button(),label)
    assert.match(view.part('.warning').textContent,message)
  }
})

const id = 'ticket/check-1001'
const proposal = {title:'Name', description:'Words', acceptance:'- One.'}
const report = (fields = {}) => ({words:'Broken', state:'groomed', groomed_at:'2026-12-28T10:00:00Z', decided:null, ...fields})
const row = (fields = {}) => ({id, project:'ticket', updated:'2026-12-28T10:00:00.000Z', status:'backlog', report:report(), observer:null, run:null, entry:null, ...fields})
function load(status, catalog, provider = {}) {
  const ws = workspace({snapshot:'s', complete:true, namespaces:['ticket'],
    tickets:[{revision:'r1', has_criteria:true, ticket:{id, title:'Name', status, type:'bug', priority:1, deps:[], links:[], created:'2026-12-28T10:00:00Z'}}]})
  ws.shuttle = {state:'ready', host:'h-1', capabilities:new Map(), issues:[], failed:new Set(), runs:[], questions:[], queue:[],
    catalog:new Map([['ticket',[catalog]]]), ...provider}
  ws.decisions = decide(ws)
  return ws
}
function held(ws) {
  const node = {}
  let redraws = 0
  heldDrafts(node,ws,id,() => redraws++)
  return {html:node.innerHTML, redraws:() => redraws,
    discard:() => node.onclick({target:{closest:() => ({dataset:{discard:'0'}})}})}
}

test('refused report feedback stays on the ticket when it goes in flight or is decided elsewhere', async () => {
  const run = {run_id:'r-1', ticket:id, project:'ticket', state:'active', phase:'running', segment:1, question_id:null}
  for (const [kind, ws] of [
    ['shuttle_ticket_in_flight', () => load('backlog',row(),{runs:[run]})],
    ['shuttle_revision_conflict', () => load('backlog',row({updated:'2026-12-28T11:00:00.000Z', report:report({decided:{move:'keep', at:'2026-12-28T11:00:00Z'}})}))],
    ['shuttle_revision_conflict', () => load('ready',row({updated:'2026-12-28T11:00:00.000Z', status:'ready', report:report({decided:{move:'promote', at:'2026-12-28T11:00:00Z'}})}))],
    // Without a host there is no form for it either.
    ['shuttle_ticket_in_flight', () => load('backlog',row(),{state:'unavailable', host:undefined, catalog:new Map()})]
  ]) {
    clearReports()
    const draft = openDraft(draftKey('h-1',id),{...row(), ...proposal})
    assert.deepEqual(strayDrafts(load('backlog',row())),[])
    assert.equal(held(load('backlog',row())).html,'')
    draft.note = 'Say <b>what</b> happens on a tie.'
    draft.edit.title = 'Better name'
    const waiting = load('backlog',row())
    assert.deepEqual(strayDrafts(waiting),[])
    const shuttle = {read:async () => { throw Object.assign(new Error('Refused: ' + kind),{status:409, kind}) }}
    await sendMove(shuttle,'h-1',id,draft,'rework')
    const after = ws()
    assert.deepEqual(after.decisions.filter(item => item.kind === 'report' && kind.endsWith('conflict')),[])
    assert.deepEqual(strayDrafts(after).map(item => [item.ticket,item.state]),[[id,'Not sent']])
    const view = held(after)
    assert.match(view.html,/Report feedback · Not sent/)
    assert.match(view.html,new RegExp('Refused: ' + kind))
    assert.match(view.html,/Say &lt;b&gt;what&lt;\/b&gt; happens on a tie\./)
    assert.match(view.html,/Corrected title[\s\S]*Better name/)
    view.discard()
    assert.equal(view.redraws(),1)
    assert.deepEqual(strayDrafts(after),[])
    assert.equal(held(after).html,'')
  }
})

test('an answer stays on the ticket when its question is answered elsewhere, and a second form shows its outcome', async t => {
  formData(t)
  const question = {question_id:'q-1', run_id:'r-1', ticket:id, segment:1, state:'pending', asked_at:'2026-12-28T10:00:00Z', questions:[
    {header:'Label', question:'Which label?', options:[{label:'Project'},{label:'Title'}]}, {header:'Where', question:'Where else?', options:[{label:'Pane'}]}]}
  const run = {run_id:'r-1', ticket:id, project:'ticket', state:'blocked', phase:'parked', segment:1, question_id:'q-1'}
  const asked = load('open',row({status:'open', report:null}),{runs:[run], questions:[question]})
  const job = {...asked.decisions[0].job, full:{...run, revision:3, question}}
  let settle
  const shuttle = {data:{host:'h-1'}, read:() => new Promise((resolve, reject) => { settle = {resolve, reject} })}
  const fields = () => [{name:'option-0', type:'radio', value:'1'},{name:'option-1', type:'radio', value:'0'},
    ...['other-0','notes-0','other-1','notes-1'].map(name => ({name, type:'text', value:''}))]
  let closed = 0
  const show = dialog => {
    const view = mount(fields())
    view.form.isConnected = true
    if (dialog) dialog.contains = form => form === view.form
    commandForm(view.node,{records:new Map()},job,'answer',{shuttle, done() {}, redraw() {}, dialog})
    return view
  }
  const first = show()
  first.form.fields.find(field => field.name === 'notes-0').value = 'Keep it short'
  first.form.oninput()
  assert.deepEqual(strayDrafts(asked),[])
  let sending = first.form.onsubmit({preventDefault() {}})
  first.form.isConnected = false
  const dialog = {dataset:{}, close() { closed++ }}
  const second = show(dialog)
  assert.equal(second.part('[type=submit]').textContent,'Sending…')
  settle.reject(failure(409,'shuttle_question_not_pending'))
  await sending
  assert.notEqual(second.part('[type=submit]').disabled,true)
  assert.notEqual(second.part('[type=submit]').textContent,'Sending…')
  assert.match(second.part('[role=alert]').textContent,/Refused/)
  // The job went on without this answer.
  const gone = load('open',row({status:'open', report:null}),{runs:[{...run, state:'active', phase:'running', question_id:null}]})
  assert.deepEqual(gone.decisions,[])
  assert.deepEqual(strayDrafts(gone).map(item => [item.ticket,item.state]),[[id,'Not sent']])
  const html = held(gone).html
  assert.match(html,/Answer · Not sent[\s\S]*Which label\?[\s\S]*Title[\s\S]*Instructions: Keep it short[\s\S]*Where else\?[\s\S]*Pane/)
  held(gone).discard()
  assert.deepEqual(heldAnswers(),[])

  const third = show()
  third.form.oninput()
  sending = third.form.onsubmit({preventDefault() {}})
  third.form.isConnected = false
  show(dialog)
  settle.resolve({entry:{ticket:id, run_id:'r-1', state:'waiting'}, question})
  await sending
  assert.equal(closed,1)
})

const checks = [{criterion:'New work is <b>on top</b>', instruction:'Look.'},{criterion:'Order survives', instruction:'Reload.'}]
function testing(status, revision) {
  const ws = load(status,row({status, report:null}))
  Object.assign(ws.records.get(id),{revision, checks})
  ws.decisions = decide(ws)
  return ws
}
function testForm(ws, record) {
  const view = mount()
  view.form.isConnected = true
  testControls(view.node,ws,ws.records.get(id),record,() => {},() => {})
  return view
}
async function failThe(view, respond) {
  view.form.oninput({target:{name:'step-0', value:'Pass'}})
  view.form.oninput({target:{name:'step-1', value:'Fail'}})
  view.form.oninput({target:{name:'note', value:'Order is <i>lost</i>'}})
  globalThis.fetch = respond
  await view.form.onsubmit({preventDefault() {}})
}

test('a test result refused by a changed ticket stays readable and marks nothing on the new revision', async t => {
  const {fetch} = globalThis
  t.after(() => { globalThis.fetch = fetch })
  for (const status of ['testing','done']) {
    const before = testing('testing','r1')
    const view = testForm(before,{precondition:'r1'})
    await failThe(view,async () => Response.json({error:'The ticket changed', kind:'precondition_conflict'},{status:409}))
    // While its own form is there, the draft is not listed again.
    assert.deepEqual(strayDrafts(before),[])
    const after = testing(status,'r2')
    assert.deepEqual(after.decisions.map(item => item.kind),status === 'testing' ? ['test'] : [])
    assert.deepEqual(strayDrafts(after).map(item => [item.ticket,item.state]),[[id,'Not sent']])
    if (status === 'testing') {
      let html
      const {form} = mount()
      testControls({querySelector:() => form, set innerHTML(value) { html = value }},after,after.records.get(id),{precondition:'r2'},() => {},() => {})
      assert.doesNotMatch(html,/checked|lost/)
      assert.equal(testDraft(after.records.get(id)),'')
    }
    const node = {}
    heldDrafts(node,after,id,() => {},after.decisions[0])
    assert.match(node.innerHTML,/Test result · Not sent[\s\S]*The ticket changed/)
    assert.match(node.innerHTML,/Order is &lt;i&gt;lost&lt;\/i&gt;/)
    assert.match(node.innerHTML,/1\. New work is &lt;b&gt;on top[\s\S]*Pass[\s\S]*2\. Order survives[\s\S]*Fail/)
    held(after).discard()
    assert.deepEqual(strayDrafts(after),[])
  }
})

test('a test result refused at the same revision can be sent after a refresh, and a lost one keeps its action', async t => {
  const {fetch} = globalThis
  t.after(() => { globalThis.fetch = fetch })
  const sent = []
  const reply = respond => async (url, {body}) => { sent.push(JSON.parse(body)); return respond(JSON.parse(body)) }
  const refuse = () => Response.json({error:'Refused for now', kind:'refused'},{status:409})
  const ws = testing('testing','r1'), record = {precondition:'r1'}
  await failThe(testForm(ws,record),reply(refuse))
  // The same read keeps the refusal in view. A newer one drops it.
  let view = testForm(ws,record)
  assert.match(view.part('.record-test').innerHTML,/Refresh ticket/)
  assert.match(view.part('.warning').textContent,/Refused for now/)
  view = testForm(ws,{precondition:'r1'})
  assert.match(view.part('.record-test').innerHTML,/Record failure/)
  assert.equal(view.part('.warning').textContent,'')
  assert.equal(testDraft(ws.records.get(id)),'Unsaved')
  globalThis.fetch = reply(() => { throw new Error('offline') })
  await view.form.onsubmit({preventDefault() {}})
  view = testForm(ws,{precondition:'r1'})
  assert.match(view.part('.record-test').innerHTML,/Retry delivery/)
  assert.equal(testDraft(ws.records.get(id)),'Not confirmed')
  globalThis.fetch = reply(body => Response.json({ticket:{id}, receipt:{id:body.action_id}}))
  await view.form.onsubmit({preventDefault() {}})
  assert.equal(testDraft(ws.records.get(id)),'')
  assert.notEqual(sent[0].action_id,sent[1].action_id)
  assert.deepEqual(sent[1],sent[2])
  assert.equal(sent[2].note,'Order is <i>lost</i>')
})

test('a finding with unapplied corrections cannot be marked ready while its catalog is unread', () => {
  const finding = row({report:null, observer:{kind:'finding', facts:[], reading:'Misses', state:'groomed', groomed_at:'2026-12-28T10:00:00Z', decided:null}})
  const draft = openDraft(draftKey('h-1',id),{...finding, ...proposal})
  const failed = () => load('backlog',finding,{state:'partial', catalog:new Map([['ticket',[]]]), issues:['reports in ticket · Unavailable']})
  const show = ws => detail(ws,ws.records.get(id),{precondition:'r1', status:'backlog', title:'Name'})
  const ready = /data-action="ready"[^>]*?(disabled)?>Mark ready/
  assert.equal(load('backlog',finding).decisions[0].kind,'report')
  let ws = failed()
  assert.equal(ws.decisions[0].kind,'grooming')
  assert.equal(show(ws).match(ready)[1],undefined)
  assert.equal(moveIssue(ws.records.get(id),'ready'),'')
  // Feedback alone corrects nothing.
  draft.note = 'Look again'
  assert.equal(show(ws).match(ready)[1],undefined)
  draft.edit.title = 'Better name'
  ws = failed()
  assert.equal(show(ws).match(ready)[1],'disabled')
  assert.match(show(ws),/corrections are not applied/)
  assert.match(moveIssue(ws.records.get(id),'ready'),/corrections are not applied/)
  assert.equal(moveIssue(ws.records.get(id),'closed'),'')
  held(ws).discard()
  assert.equal(show(ws).match(ready)[1],undefined)
  assert.equal(moveIssue(ws.records.get(id),'ready'),'')
})

test('a refresh leaves a write running, and the end of the connection does not', async () => {
  const sent = []
  const envelope = {contract_version:'weft-service/v2', host_id:'h-1', as_of:1}
  const shuttle = new Shuttle((path, body, signal) => {
    if (!body) return path.endsWith('/service') ? {...envelope, service:{host_name:'h', service_versions:['weft-service/v2'], capabilities:[]}} :
      new Promise((_, reject) => signal.addEventListener('abort',() => reject(signal.reason)))
    return new Promise((resolve, reject) => {
      sent.push({signal, resolve:ticket => resolve({...envelope, ticket})})
      signal.addEventListener('abort',() => reject(signal.reason))
    })
  })
  const origin = 'http://studio.test', key = draftKey('h-1',id)
  shuttle.configure(origin,'token')
  await shuttle.refresh(origin)
  const draft = openDraft(key,{...row(), ...proposal})
  draft.note = 'Say what happens'
  const move = sendMove(shuttle,'h-1',id,draft,'rework')
  const read = shuttle.read('runs')
  await shuttle.refresh(origin)
  await assert.rejects(read,{name:'AbortError'})
  assert.equal(sent[0].signal.aborted,false)
  // The page can show a newer revision before the reply. The draft in use is
  // still the one the reply settles.
  assert.equal(openDraft(key,{...row({updated:'2026-12-28T11:00:00.000Z'}), ...proposal}),draft)
  assert(draft.busy && draft.request)
  sent[0].resolve(row({report:report({state:'grooming'})}))
  assert.equal(await move,true)
  assert.equal(draft.busy,false)

  for (const end of [() => shuttle.configure(origin,'token'), () => shuttle.refresh('http://other.test')]) {
    shuttle.configure(origin,'token')
    await shuttle.refresh(origin)
    const other = {base:{}, edit:{}, note:'', updated:row().updated}
    const cut = sendMove(shuttle,'h-1',id,other,'keep')
    end()
    assert.equal(sent.at(-1).signal.aborted,true)
    assert.equal(await cut,false)
    assert(other.request)
  }
})

test('a return being sent when its ticket changes stays the only one', async () => {
  const key = draftKey('h-1',id) + '|return'
  let reject
  const shuttle = {read:() => new Promise((_, fail) => { reject = fail })}
  const draft = returnDraft(key,row())
  const sending = sendMove(shuttle,'h-1',id,draft,'return')
  const newer = row({updated:'2026-12-28T11:00:00.000Z'})
  assert.equal(returnDraft(key,newer),draft)
  reject(failure(409,'shuttle_revision_conflict'))
  await sending
  // The next one acts on the newer revision and still shows what happened.
  const next = returnDraft(key,newer)
  assert.equal(next.updated,newer.updated)
  assert(!next.stale && !next.request)
  assert.equal(next.error,'Refused')
  assert.equal(returnDraft(key,{...newer}).error,'')
})

test('with the token refused, a new request reads as not sent and an earlier uncertain one is kept', async t => {
  formData(t)
  let answer = () => { throw failure(502,'shuttle_token') }
  const keys = []
  const shuttle = new Shuttle(async (path, body, signal, headers) => {
    if (body) keys.push(headers['Idempotency-Key'])
    return answer()
  })
  const connect = () => shuttle.configure('http://studio.test','token')
  const refuse = async () => {
    answer = () => { throw failure(502,'shuttle_token') }
    await assert.rejects(shuttle.read('runs'),{kind:'shuttle_token'})
    assert.equal(shuttle.connected,false)
  }
  const lose = () => { answer = () => { throw new Error('Could not reach the server') } }
  const question = {question_id:'q-1', text:'Which one?'}
  const job = {id:'h-1/r-1', host:'h-1', question_id:'q-1', ticket:'ticket/a', project:'ticket',
    full:{run_id:'r-1', ticket:'ticket/a', revision:3, question}}
  const {form, node} = mount([{name:'answer', type:'textarea', value:'The second'}])
  commandForm(node,{records:new Map()},job,'answer',{shuttle})
  form.oninput()
  const submit = () => form.onsubmit({preventDefault() {}})
  const draft = openDraft(draftKey('h-1',id),{...row(), ...proposal})
  const move = () => sendMove(shuttle,'h-1',id,draft,'keep')

  connect()
  await refuse()
  await submit()
  assert.equal(await move(),false)
  assert.equal(answerDraft(job),'Not sent')
  assert.equal(draft.request,undefined)
  assert.match(draft.error,/Enter a Shuttle token/)
  assert.deepEqual(keys,[])

  // These left the page, so they may have been written.
  connect()
  lose()
  await submit()
  await move()
  const [answered, moved] = keys
  await refuse()
  await submit()
  await move()
  assert.equal(answerDraft(job),'Not confirmed')
  assert.equal(draft.request?.key,moved)
  // Nor does Shuttle refusing the retry say anything of the first attempt.
  connect()
  await submit()
  connect()
  await move()
  assert.equal(answerDraft(job),'Not confirmed')
  assert.deepEqual(keys,[answered,moved,answered,moved])
  assert.equal(draft.request?.key,moved)
})
