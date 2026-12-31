import {catalogRow, reportOf} from './decisions.js'
import {when} from './resource.js'
import {refused, served, settled, unavailable} from './shuttle.js'
import {count, escape, evidence, prose, rowLink, title} from './ui.js'

const fields = {title:'Title', description:'Description', acceptance:'Acceptance criteria'}
const noteLimit = 4096
// The ticket itself has moved on, so nothing here can be sent until it is read again.
const stale = ['revision_conflict','ticket_in_flight','move_not_admitted','not_a_report','ticket_not_found'].map(code => 'shuttle_' + code)
const moves = {keep:'Kept in backlog', rework:'Sent for rework', promote:'Marked ready', correct:'Corrected and marked ready', return:'Returned to review'}
const unapplied = 'Your corrections are not applied. Apply or discard them first.'
const drafts = new Map()
let read

export function clearReports() {
  drafts.clear()
  read = undefined
}

const text = value => (value || '').trim()
const sentence = reason => /[.!?]$/.test(reason) ? reason : reason + '.'
export const noteBytes = note => new TextEncoder().encode(note).length
export const wording = row => Object.fromEntries(Object.keys(fields).map(key => [key,row[key] || '']))
export const corrections = draft => Object.keys(fields).filter(key => text(draft.edit[key]) !== text(draft.base[key]))

export function reportDraft(key) {
  const draft = drafts.get(key)
  if (!draft) return ''
  return draft.request ? 'Not confirmed' : !corrections(draft).length && !text(draft.note) ? '' : draft.error ? 'Not sent' : 'Unsaved'
}

export const draftKey = (host, id) => host + '|' + id

// Why a ticket can't be marked ready from outside its report. The draft alone
// decides: a finding read as an ordinary ticket still holds its corrections.
export const readyIssue = id => heldReports().some(draft => draft.ticket === id && draft.corrected) ? unapplied : ''

// Feedback and corrections not delivered, for when no form is there to show
// them: the ticket is in flight, or its report was decided elsewhere.
export function heldReports() {
  return [...drafts].filter(([,draft]) => draft.edit && (corrections(draft).length || text(draft.note))).map(([key,draft]) => ({
    key, ticket:key.split('|')[1], label:'Report feedback', state:reportDraft(key), busy:draft.busy, error:draft.error,
    corrected:corrections(draft).length > 0,
    parts:[...(text(draft.note) ? [['Feedback for rework',draft.note]] : []),
      ...corrections(draft).map(name => ['Corrected ' + fields[name].toLowerCase(),text(draft.edit[name]) || 'Blank'])],
    discard:() => drafts.delete(key)
  }))
}

// Hold a draft against the proposal now on the ticket. Fields the person left
// alone follow the new wording. Their own stay, marked as written earlier.
export function openDraft(key, row) {
  const base = wording(row)
  const draft = drafts.get(key)
  if (!draft) {
    const created = {base, edit:{...base}, note:'', updated:row.updated}
    drafts.set(key,created)
    return created
  }
  if (draft.updated !== row.updated && !draft.busy) {
    const changed = corrections(draft)
    draft.edit = Object.fromEntries(Object.keys(fields).map(name => [name,changed.includes(name) ? draft.edit[name] : base[name]]))
    if (draft.request) {
      draft.error = 'The last request was not confirmed, and the ticket has changed since. Review it before deciding again.'
      delete draft.request
    }
    draft.earlier = Boolean(changed.length || text(draft.note))
    Object.assign(draft,{base, updated:row.updated})
  }
  return draft
}

// Why a move is unavailable, or an empty string. A move other than a
// correction acts on the reviewed wording alone and never carries an edit.
export function blocked(data, draft, report, action) {
  const changed = corrections(draft).length > 0, note = text(draft.note)
  if (!served(data,'report_moves') && action !== 'correct') return unavailable(data,'report_moves')
  if (action === 'correct') {
    if (!served(data,'ticket_correct')) return unavailable(data,'ticket_correct')
    if (!changed) return 'No corrections to apply.'
    const blank = corrections(draft).find(key => !text(draft.edit[key]))
    if (blank) return fields[blank] + ' can’t be blank.'
  } else if (changed) return unapplied
  if (action === 'rework') {
    if (note && report.finding) return 'A finding takes no feedback.'
    if (note && !served(data,'rework_notes')) return unavailable(data,'rework_notes')
    if (noteBytes(note) > noteLimit) return 'Feedback is over ' + noteLimit + ' bytes.'
  } else if (note) return 'Your feedback is not sent. Send it with Rework or discard it.'
  return ''
}

export function moveBody(draft, action) {
  if (action === 'correct') {
    const changed = corrections(draft)
    return {...Object.fromEntries(Object.keys(fields).map(key => [key,changed.includes(key) ? draft.edit[key] : null])), read_updated:draft.updated}
  }
  const note = action === 'rework' ? text(draft.note) : ''
  return {action, ...(note ? {note} : {}), read_updated:draft.updated}
}

function confirmed(row, id, action) {
  const report = row?.id === id && reportOf(row)
  if (!report) return false
  if (action === 'rework') return ['rework','grooming'].includes(report.state)
  if (action === 'return') return report.state === 'groomed'
  return report.decided?.move === (action === 'correct' ? 'promote' : action)
}

// One request at a time per draft. Its key and body stay until Shuttle gives a
// definite answer, so a retry after a lost response cannot act twice.
export async function sendMove(shuttle, host, id, draft, action) {
  const retried = Boolean(draft.request)
  const request = draft.request ??= {action, key:crypto.randomUUID(), body:moveBody(draft,action)}
  draft.busy = true
  draft.error = ''
  try {
    const path = 'tickets/' + id + (request.action === 'correct' ? '/correct' : '/report')
    const {ticket} = await shuttle.read(path, undefined, host, request)
    if (!confirmed(ticket,id,request.action)) throw new Error('Shuttle did not confirm this decision.')
    return true
  } catch (err) {
    draft.error = err.message
    if (refused(err,retried)) {
      delete draft.request
      draft.stale = stale.includes(err.kind)
    }
    return false
  } finally {
    draft.busy = false
  }
}

const lines = value => text(value).split(/\n(?=- )/).filter(Boolean)

// What one wording changed from another. Criteria compare by content, so an
// inserted one does not mark every later one as changed.
export function changes(before, after) {
  const result = ['title','description'].filter(key => text(before[key]) !== text(after[key]))
    .map(key => ({name:fields[key], before:before[key], after:after[key]}))
  const old = lines(before.acceptance), now = lines(after.acceptance)
  const removed = old.filter(line => !now.includes(line)), added = now.filter(line => !old.includes(line))
  if (removed.length || added.length) result.push({name:fields.acceptance, before:removed.join('\n'), after:added.join('\n')})
  else if (old.join('\n') !== now.join('\n')) result.push({name:fields.acceptance, before:before.acceptance, after:after.acceptance})
  return result
}

function difference(before, after, format) {
  const list = changes(before,after)
  return list.length ? list.map(({name,before,after}) => `<div class="change"><h4>${name}</h4>
    ${text(before) ? `<div class="prose before"><small>Before</small>${format(before)}</div>` : ''}
    ${text(after) ? `<div class="prose after"><small>After</small>${format(after)}</div>` : ''}</div>`).join('') : '<p>No change in wording.</p>'
}

function round(item, format) {
  const {reviewed, answer} = item
  const missing = side => `<p>Wording from ${when(side.updated)} is unavailable${side.reason ? ' · ' + format(side.reason) : ''}</p>`
  const both = reviewed.proposal && answer?.proposal
  return `<h4>Round ${Number(item.round)} · ${when(item.made_at)}</h4>
    <div class="prose feedback"><small>Feedback</small>${format(item.note)}</div>
    ${both ? difference(wording(reviewed.proposal),wording(answer.proposal),format) :
      `${reviewed.proposal ? proposal(reviewed.proposal,format,'Before') : missing(reviewed)}
       ${!answer ? '<p>No answer from the groomer yet.</p>' : answer.proposal ? proposal(answer.proposal,format,'After') : missing(answer)}`}`
}

function proposal(row, format, label) {
  return `<div class="change">${label ? `<small>${label}</small>` : ''}<strong>${format(row.title || '')}</strong>
    ${row.description ? `<div class="prose">${format(row.description)}</div>` : ''}
    ${row.acceptance ? `<div class="prose criteria">${format(row.acceptance)}</div>` : '<p>No acceptance criteria.</p>'}</div>`
}

export function rounds(list, format) {
  return list.length ? `<details class="rounds" ${list.at(-1).answer ? 'open' : ''}><summary>Rework rounds ${count(list.length)}</summary>
    ${[...list].reverse().map(item => round(item,format)).join('')}</details>` : ''
}

function source(report, format) {
  const from = report.fields
  const caption = from ? [from.app + ' ' + from.build, from.screen, from.device, from.os, from.appearance].filter(Boolean).join(' · ') : 'Opened by an observer'
  return `<section><h3>${report.finding ? 'Observer reading' : 'Reported'}</h3><div class="prose words">${format(report.words)}</div>
    ${report.facts ? `<ul>${report.facts.map(fact => `<li>${format(fact)}</li>`).join('')}</ul>` : ''}
    <p>${format(caption)}</p><p>${report.finding ? 'Opened' : 'Sent'} ${when(report.sent_at || report.at)}</p></section>`
}

// Reads belong to the graph they were made for. A redraw reuses them and a
// refresh starts over.
function readReport(ws, id, shuttle, data) {
  const ticket = ws.records.get(id), {host} = data
  if (read?.ticket !== ticket || read.host !== host) {
    const load = async () => {
      const {ticket:row} = await shuttle.read('tickets/' + id, undefined, host)
      if (row?.id !== id || !Number.isFinite(Date.parse(row.updated))) throw new Error('Shuttle returned another ticket.')
      const draft = drafts.get(draftKey(host,id))
      if (draft) draft.stale = false
      const result = {row}
      const report = reportOf(row)
      if (report && !report.finding && served(data,'rework_notes')) {
        try {
          const reply = await shuttle.read('tickets/' + id + '/rework-rounds', undefined, host)
          if (reply.ticket !== id || !Array.isArray(reply.rounds) ||
              !reply.rounds.every(item => typeof item?.note === 'string' && item.reviewed)) throw new Error('Invalid rework rounds.')
          result.rounds = reply.rounds
        } catch (err) { result.roundsIssue = err.message }
      }
      return result
    }
    const current = read = {ticket, host, result:load()}
    current.result.then(loaded => { current.loaded = loaded }, () => { if (read === current) read = undefined })
  }
  return read
}

export async function reportPanel(node, ws, t, {shuttle, signal, drafted, done, redraw, shown}) {
  const data = settled(ws.shuttle)
  const format = value => prose(value || '',ws.records,t.project)
  const retry = '<button type="button" data-action="retry">Refresh</button>'
  if (data.state === 'loading') {
    node.innerHTML = '<p role="status">Reading Shuttle…</p>'
    return
  }
  if (!data.host || !served(data,'catalog')) {
    const reason = data.state === 'disabled' ? 'Shuttle is not configured on this server.' : !data.host ? 'Shuttle is ' + data.state + '.' : unavailable(data,'catalog')
    node.innerHTML = `<div class="warning">This report can’t be reviewed here. ${escape(reason)}
      <button type="button" data-action="settings">Settings</button></div>`
    return
  }
  const reading = readReport(ws,t.id,shuttle,data)
  // A redraw of a report already read stays synchronous, so the field in use
  // can take the focus back.
  let {loaded} = reading
  if (!loaded) try {
    node.innerHTML = '<p role="status">Reading the report…</p>'
    loaded = await reading.result
  } catch (err) {
    if (signal.aborted) return
    if (err.kind === 'unauthenticated') throw err
    node.innerHTML = `<div class="warning">The report could not be read. ${escape(err.message)} ${retry}</div>`
    return
  }
  if (signal.aborted) return
  const {row} = loaded, report = reportOf(row), key = draftKey(data.host,t.id)
  if (report?.state !== 'groomed' || report.decided || row.status !== 'backlog') {
    node.innerHTML = `<div class="warning">This report is no longer waiting for review. ${retry}</div>`
    return
  }
  const draft = openDraft(key,row)
  const correct = served(data,'ticket_correct'), notes = served(data,'rework_notes') && !report.finding
  const behind = Date.parse(row.updated) !== Date.parse(t.updated || t.created)
  node.innerHTML = `<div class="report-review">
    ${behind ? `<div class="warning">Shuttle and Ticket hold different revisions of this ticket. ${retry}</div>` : ''}
    <div class="report-compare">${source(report,format)}
      <section><h3>Proposed</h3>${proposal(row,format)}</section></div>
    ${evidence(row)}
    ${loaded.roundsIssue ? `<div class="warning">Rework rounds could not be read. ${escape(loaded.roundsIssue)}</div>` : rounds(loaded.rounds || [],format)}
    <form class="input-form report-form">
      ${correct || corrections(draft).length ? `<details class="corrections" ${draft.open || corrections(draft).length ? 'open' : ''}><summary>Correct the wording</summary>
        <fieldset><label>Title<input name="title" autocomplete="off"></label>
          <label>Description<textarea name="description" rows="5"></textarea></label>
          <label>Acceptance criteria<textarea name="acceptance" rows="5"></textarea></label></fieldset></details>` : ''}
      ${correct ? '' : `<p>Wording can’t be corrected here. ${escape(sentence(unavailable(data,'ticket_correct')))} Edit the ticket and review its new revision.</p>`}
      ${notes || draft.note ? `<fieldset><label>Feedback for rework · optional<textarea name="note" rows="3"></textarea></label><small class="bytes"></small></fieldset>` : ''}
      ${notes ? '' : `<p>${report.finding ? 'A finding goes to rework without feedback. No groomer wrote it.' : escape(sentence(unavailable(data,'rework_notes'))) + ' Rework takes it to a session.'}</p>`}
      <div class="draft-state" role="status"></div>
      <div class="warning" role="alert" hidden></div>
      <div class="actions"></div>
    </form></div>`
  const form = node.querySelector('form')
  const control = name => form.elements.namedItem(name)
  for (const name of Object.keys(fields)) if (control(name)) control(name).value = draft.edit[name]
  if (control('note')) control('note').value = draft.note
  const alert = form.querySelector('[role=alert]'), actions = form.querySelector('.actions')
  function update() {
    const changed = corrections(draft), note = text(draft.note), locked = draft.busy || Boolean(draft.request)
    for (const input of form.querySelectorAll('input,textarea')) input.disabled = locked
    if (form.querySelector('.bytes')) form.querySelector('.bytes').textContent = noteBytes(note).toLocaleString() + ' of ' + noteLimit.toLocaleString() + ' bytes'
    form.querySelector('.draft-state').innerHTML = [
      changed.length ? `<b>Corrections not applied</b> · ${changed.map(name => fields[name]).join(', ')}` : '',
      note ? '<b>Feedback not sent</b>' : '',
      draft.earlier && (changed.length || note) ? 'Written against an earlier revision. Compare it with the current proposal.' : '',
      changed.length || note ? (draft.error && !draft.request ? 'Kept in this tab.' : 'Saved only in this tab.') : ''
    ].filter(Boolean).map(line => `<p>${line}</p>`).join('')
    alert.hidden = !draft.error
    alert.textContent = draft.error || ''
    if (draft.busy) actions.innerHTML = '<button type="button" class="primary" disabled>Sending…</button>'
    else if (draft.request) actions.innerHTML = '<button type="button" class="primary" data-move="retry">Retry request</button>'
    else if (draft.stale) actions.innerHTML = '<button type="button" class="secondary" data-action="retry">Refresh to the current revision</button>'
    else {
      const offered = [['keep','Keep in backlog'],['rework',note ? 'Send feedback' : 'Rework'],
        changed.length && correct ? ['correct','Apply corrections and promote'] : ['promote','Promote']]
      const reasons = offered.map(([action]) => blocked(data,draft,report,action))
      actions.innerHTML = `${changed.length || note ? '<button type="button" data-move="discard">Discard draft</button>' : ''}
        ${offered.map(([action,label],i) => `<button type="button" class="${i === 2 ? 'primary' : 'secondary'}" data-move="${action}" ${reasons[i] ? 'disabled' : ''}>${label}</button>`).join('')}
        ${[...new Set(reasons.filter(Boolean))].map(reason => `<small>${escape(reason)}</small>`).join('')}`
    }
  }
  const wordingFields = form.querySelector('.corrections')
  if (wordingFields) wordingFields.ontoggle = () => { draft.open = wordingFields.open }
  form.oninput = event => {
    if (event.target.name === 'note') draft.note = event.target.value
    else draft.edit[event.target.name] = event.target.value
    draft.error = ''
    update()
    drafted()
  }
  form.onsubmit = event => event.preventDefault()
  actions.onclick = async event => {
    const action = event.target.closest('[data-move]')?.dataset.move
    if (!action || draft.busy) return
    if (action === 'discard') {
      drafts.delete(key)
      drafted()
      return redraw()
    }
    const sending = sendMove(shuttle,data.host,t.id,draft,action)
    update()
    const move = draft.request.action
    if (await sending) {
      drafts.delete(key)
      return done(moves[move])
    }
    drafted()
    if (form.isConnected) {
      update()
      alert.textContent += draft.request ? ' Retry sends the same decision.' : ''
      actions.scrollIntoView({block:'nearest'})
    } else redraw()
  }
  update()
  shown()
}

// A refusal holds for the catalog row it was made against. A later read of the
// same revision may admit the move, as when a job has finished. An unconfirmed
// request stays until its outcome is known.
export function returnDraft(key, row) {
  let draft = drafts.get(key)
  if (draft?.updated !== row.updated && !draft?.busy) {
    // Keep the outcome of a request that ended after this read was shown.
    drafts.set(key,draft = {updated:row.updated, row, error:draft?.row === row ? draft.error : ''})
  }
  if (draft.row !== row && !draft.request) Object.assign(draft,{stale:false, error:''})
  draft.row = row
  return draft
}

// Where a report outside the Inbox stands. One in rework comes back to review
// from here.
export function reportStatus(node, ws, t, {shuttle, done, redraw}) {
  const data = settled(ws.shuttle)
  const row = catalogRow(data,t.id), report = reportOf(row)
  if (!report) return
  const state = report.decided ? title({keep:'kept',promote:'promoted',close:'closed'}[report.decided.move] || 'decided') + ' ' + when(report.decided.at) :
    report.state === 'grooming' ? 'Being groomed' : report.state === 'rework' ? 'In rework' + (report.rework_at ? ' since ' + when(report.rework_at) : '') :
    `Groomed ${when(report.groomed_at)}`
  const waiting = ws.decisions.some(item => item.id === t.id && item.kind === 'report')
  node.innerHTML = `<section><h3>${report.finding ? 'Observer finding' : 'Report'}</h3><p>${state}</p>
    ${waiting ? `<a href="${rowLink('inbox',t.id)}">Review in Inbox</a>` : ''}
    ${report.state === 'rework' ? '<div class="decision-actions"></div>' : ''}<div class="warning" role="alert" hidden></div></section>`
  const actions = node.querySelector('.decision-actions')
  if (!actions) return
  const reason = !served(data,'report_moves') ? unavailable(data,'report_moves') : row.status !== 'backlog' ? 'The ticket has left the backlog.' : ''
  const key = draftKey(data.host,t.id) + '|return'
  const draft = returnDraft(key,row)
  const alert = node.querySelector('[role=alert]')
  const update = () => {
    actions.innerHTML = draft.stale ? '<button type="button" class="secondary" data-action="retry">Refresh</button>' :
      `<button type="button" class="secondary" data-return ${reason || draft.busy ? 'disabled' : ''}>${
        draft.busy ? 'Sending…' : draft.request ? 'Retry request' : 'Return to review'}</button>${reason ? `<small>${escape(reason)}</small>` : ''}`
    alert.hidden = !draft.error
    alert.textContent = draft.error || ''
  }
  actions.onclick = async event => {
    if (!event.target.closest('[data-return]') || draft.busy) return
    const sending = sendMove(shuttle,data.host,t.id,draft,'return')
    update()
    if (await sending) {
      drafts.delete(key)
      return done(moves.return)
    }
    if (node.isConnected) update()
    else redraw()
  }
  update()
}
