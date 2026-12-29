import {scopeShuttle, settled} from './shuttle.js'
import {terminal} from './ui.js'

export const kinds = ['answer', 'test', 'report', 'grooming']

// A receipt holds for one revision of a ticket, and for one question of a job.
export const decisionKey = (kind, ticket, question) =>
  [kind, ticket.id, ticket.revision, ...(question ? [question] : [])].join('|')

// Keep the receipts whose ticket still stands at their revision. Nothing here
// depends on a provider, and a ticket missing from a partial graph may return.
export function currentReceipts(keys, ws) {
  return [...keys].filter(key => {
    const [, id, revision] = key.split('|')
    const ticket = ws.records.get(id)
    return ticket ? ticket.revision === revision : !ws.data.complete
  })
}

// A report a person sent, or a finding an observer opened. A finding takes the
// same moves, but no groomer wrote it, so it has no note and no rounds.
export function reportOf(row) {
  if (row?.report) return {...row.report, finding:false}
  const finding = row?.observer
  return finding?.kind === 'finding' ? {...finding, finding:true, words:finding.reading} : null
}

// Shuttle stores a report on its ticket, so the graph still shows one while
// the catalog cannot be read.
function storedReport(ticket) {
  return ticket.report ? {state:ticket['report-state'], groomed_at:ticket['report-groomed-at'],
    decided:ticket['report-decided'] || null, finding:false, stored:true} : null
}

const running = run => run && (run.state !== 'over' || run.landing === 'reconciling')
const waiting = entry => entry && ['waiting','archiving'].includes(entry.state)

export const prompts = question => question.questions?.map(part => part.question) || [question.text]

export function catalogRow(data, id) {
  return data?.catalog.get(id.split('/')[0])?.find(row => row.id === id)
}

// One decision per ticket: a job's question first, then a test, a report and
// ordinary grooming.
export function decide(ws) {
  const data = ws.shuttle && scopeShuttle(settled(ws.shuttle), ws.selection)
  const asked = new Map(), busy = new Set(), answered = new Set()
  const queue = (data?.queue || []).filter(waiting)
  for (const entry of queue) {
    if (entry.kind !== 'cleanup') busy.add(entry.ticket)
    if (entry.kind === 'answer') answered.add(entry.ticket)
  }
  for (const run of data?.runs || []) {
    if (!running(run)) continue
    busy.add(run.ticket)
    if (run.question && !queue.some(entry => entry.run_id === run.run_id)) asked.set(run.ticket, run)
    else if (run.phase === 'parked' && run.question_id && !data.failed.has('questions')) answered.add(run.ticket)
  }
  const decisions = []
  for (const ticket of ws.tickets) {
    const job = asked.get(ticket.id)
    if (ticket.type === 'epic' || (!job && terminal(ticket))) continue
    const row = catalogRow(data, ticket.id)
    const report = reportOf(row) || storedReport(ticket)
    const active = busy.has(ticket.id) || running(row?.run) || (waiting(row?.entry) && row.entry.kind !== 'cleanup')
    const quiet = active || ticket.workflow_kind === 'generic'
    let kind, since = ticket.changed, question = ticket.question
    if (job) {
      kind = 'answer'
      since = job.question.asked_at || since
      question = prompts(job.question).join(' ')
    } else if (ticket.question?.trim() && !answered.has(ticket.id)) kind = 'answer'
    else if (ticket.status === 'testing') kind = 'test'
    else if (quiet) continue
    else if (report) {
      // A report never falls through to grooming, decided or not.
      if (report.state !== 'groomed' || report.decided || ticket.status !== 'backlog') continue
      kind = 'report'
      since = report.groomed_at || since
    } else if (ticket.hasCriteria && ['ready', 'backlog'].includes(ticket.status) && !ticket.claim?.live) kind = 'grooming'
    if (!kind) continue
    const key = decisionKey(kind, ticket, job?.question.question_id)
    if (kind === 'grooming' && ws.groomed.has(key)) continue
    if (ws.decided.has(job?.question.question_id || key)) continue
    decisions.push({...ticket, kind, key, since, question, job, report:kind === 'report' ? report : null, later:ws.later.has(key)})
  }
  return decisions
}

// Unresolved answers, priority, kind, then whichever has waited longest.
export function decisionOrder(a, b) {
  return (b.kind === 'answer') - (a.kind === 'answer') || (a.priority ?? 5) - (b.priority ?? 5) ||
    kinds.indexOf(a.kind) - kinds.indexOf(b.kind) || Date.parse(a.since) - Date.parse(b.since)
}

// What the Inbox could not read. Without these an empty list means nothing.
export function gaps(ws) {
  if (!ws?.shuttle || ws.shuttle.state === 'disabled') return []
  const data = settled(ws.shuttle)
  if (data.state === 'disconnected') return ['Job questions and reports are not included until you connect.']
  const lost = data.questions.filter(q => q.state === 'pending' && ws.selection.has(q.ticket.split('/')[0]) && !ws.records.has(q.ticket))
  return [...data.issues, ...lost.map(q => 'A job is waiting on an answer for ' + q.ticket + ', which could not be read.')]
}

export const reading = ws => ws?.shuttle?.state === 'loading' && !ws.shuttle.last
