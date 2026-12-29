import {icon} from './icons.js'
import {heldTests, testControls, testDraft, testKey} from './manual.js'
import {draftKey, heldReports, reportDraft, reportPanel} from './report.js'
import {answerDraft, commandForm, heldAnswers, questionKey} from './run-actions.js'
import {allowedActions} from './run-model.js'
import {served, settled, unavailable} from './shuttle.js'
import {age, button, escape, prose, rowLink, stamp, ticketLink} from './ui.js'
import {kindLabels} from './views.js'

// What the person has entered for a decision and not delivered.
export function draftOf(ws, item) {
  if (item.kind === 'test') return testDraft(item)
  if (item.job) return answerDraft(item.job)
  return item.kind === 'report' && ws.shuttle ? reportDraft(draftKey(settled(ws.shuttle).host,item.id)) : ''
}

const heldDraftList = () => [...heldReports(),...heldAnswers(),...heldTests()]
const heldKey = (ws, item) => item?.kind === 'test' ? testKey(item) : item?.job ? questionKey(item.job) :
  item?.kind === 'report' && ws.shuttle ? draftKey(settled(ws.shuttle).host,item.id) : ''

// Drafts whose decision has left the Inbox or moved to another revision, so no
// row leads to them.
export function strayDrafts(ws) {
  const waiting = new Set(ws.decisions.map(item => heldKey(ws,item)))
  return heldDraftList().filter(draft => !waiting.has(draft.key) && ws.selection.has(draft.ticket.split('/')[0]))
}

// What the person wrote for this ticket and never delivered. The decision
// whose own form is on screen is left out.
export function heldDrafts(node, ws, id, redraw, open) {
  const held = heldDraftList().filter(draft => draft.ticket === id && draft.key !== heldKey(ws,open))
  const stray = new Set(strayDrafts(ws).map(draft => draft.key))
  const format = value => prose(value,ws.records,id.split('/')[0])
  node.innerHTML = held.map((draft,i) => `<section class="held-draft"><h3>${draft.label} · ${draft.busy ? 'Sending…' : draft.state}</h3>
    ${draft.error ? `<div class="warning">${escape(draft.error)}</div>` : ''}
    <p>${draft.state === 'Not confirmed' ? 'This request was not confirmed. Check the ticket to see whether it was applied.' :
      stray.has(draft.key) ? 'This no longer matches a waiting decision and was not applied.' : 'What you wrote has not been applied.'} Kept in this tab.</p>
    ${draft.parts.map(([name,value]) => `<h4>${format(name)}</h4><div class="prose">${format(value)}</div>`).join('')}
    <div class="decision-actions"><button type="button" class="secondary" data-discard="${i}" ${draft.busy ? 'disabled' : ''}>Discard</button></div></section>`).join('')
  node.onclick = event => {
    const index = event.target.closest('[data-discard]')?.dataset.discard
    if (index === undefined) return
    held[index].discard()
    redraw()
  }
}

export function decisionHead(ws, item) {
  const [label, glyph] = kindLabels[item.kind]
  const job = item.job?.id || ws.jobs?.latest.find(row => row.ticket === item.id && row.run_id)?.id
  return `<div class="decision-head"><div class="decision ${item.kind}"><span>${icon(glyph,14)}${label}</span></div>
    <time title="${stamp(item.since)}">Waiting ${age(item.since)}</time>
    ${job ? `<a href="${rowLink('runs',job)}">Open job ${icon('right',14)}</a>` : ''}
    <a href="${ticketLink(item.id)}">Open ticket ${icon('right',14)}</a>
    ${button('later',item.later ? 'Return to priority order' : 'Move to end of inbox',item.later ? 'undo' : 'postpone',item.key)}</div>`
}

function answerPanel(slot, ws, item, services) {
  const {job} = item
  const retry = '<button type="button" data-action="retry">Refresh</button>'
  const data = ws.shuttle && settled(ws.shuttle)
  if (!job && data?.state === 'loading') slot.innerHTML = '<p role="status">Reading Shuttle…</p>'
  else if (!job) {
    const reason = !data || data.state === 'disabled' ? 'Shuttle is not configured on this server.' : !data.host ? 'Shuttle is ' + data.state + '.' :
      !served(data,'questions') ? unavailable(data,'questions') : data.failed.has('questions') || data.failed.has('history') ?
        'The job could not be read.' : 'No Shuttle job is waiting on this question. Answer it where the agent asked.'
    slot.innerHTML = `<div class="warning">This question can’t be answered here. ${escape(reason)}</div>`
  } else if (job.detailError) slot.innerHTML = `<div class="warning">${escape(job.detailError)} ${retry}</div>`
  else if (!job.full) slot.innerHTML = '<p role="status">Reading the job…</p>'
  else if (!allowedActions(data,job).includes('answer')) slot.innerHTML = `<div class="warning">This question is no longer waiting. ${retry}</div>`
  else {
    const summary = job.full.summary?.report?.summary
    slot.innerHTML = `${summary ? `<section><h3>Why the job paused</h3><div class="prose">${prose(summary,ws.records,item.project)}</div></section>` : ''}
      <section class="test-decision"></section>`
    commandForm(slot.lastElementChild,ws,job,'answer',services)
  }
}

export function decisionPanel(slot, ws, item, record, services) {
  if (item.kind === 'test') testControls(slot,ws,ws.records.get(item.id),record,services.tested,services.redraw,services.drafted)
  else if (item.kind === 'answer') answerPanel(slot,ws,item,services)
  else if (item.kind === 'report') return reportPanel(slot,ws,ws.records.get(item.id),services)
}
