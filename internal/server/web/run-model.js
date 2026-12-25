import {served} from './shuttle.js'

export const lanes = ['work','review','verify','land']
export function dollars(amount) {
  if (!Number.isFinite(amount)) return '—'
  if (amount > 0 && amount < 0.000001) return 'Under $0.000001'
  return amount.toLocaleString('en-US',{style:'currency',currency:'USD',
    maximumFractionDigits:amount > 0 && amount < 0.01 ? 6 : 2})
}
export const attention = new Set(['waiting','stalled','failed','blocked'])

export function runCost(full) {
  const metrics = full?.summary?.report?.metrics
  if (metrics?.state === 'available' && Number.isFinite(metrics.cost_usd)) {
    return {usd:metrics.cost_usd, missing:metrics.telemetry !== 'complete'}
  }
  const stages = full?.stages || []
  let known = false, missing = !stages.length, usd = 0
  for (const {spend} of stages) {
    if (spend?.priced > 0 && Number.isFinite(spend.usd)) {
      usd += spend.usd
      known = true
    } else missing = true
    if (spend?.unpriced > 0) missing = true
  }
  return {usd:known ? usd : null, missing}
}

export function costSummary(rows) {
  const known = rows.filter(r => r.usd != null)
  return {usd:known.length ? known.reduce((n,r) => n+r.usd,0) : null, missing:rows.filter(r => r.missing).length}
}

function state(run, waiting) {
  if (run.full?.liveness?.stalled) return 'stalled'
  if (waiting || run.phase === 'parked' || run.question) return 'waiting'
  if (run.stopped || run.outcome === 'stopped') return 'stopped'
  if (run.failed || run.outcome === 'failed') return 'failed'
  if (run.state === 'blocked' || run.action_required || run.landing === 'not_landed') return 'blocked'
  if (run.landing === 'landed') return 'landed'
  return run.state === 'over' ? 'finished' : 'running'
}

function lane(run) {
  if (run.phase === 'settling' || ['landed','not_landed'].includes(run.landing)) return 'land'
  const rows = run.full?.stages || []
  const stage = run.question?.stage || run.full?.halt?.stage ||
    rows.findLast(s => s.state === 'running')?.stage || rows.findLast(s => s.stage !== 'summary')?.stage
  if (stage === 'verify' || stage === 'test') return 'verify'
  if (['review','security','contract','quality'].includes(stage)) return 'review'
  if (stage === 'land') return 'land'
  return 'work'
}

export function jobs(ws) {
  const data = ws.shuttle
  const queued = data.queue.filter(e => ['waiting','archiving'].includes(e.state))
  const pending = new Map(queued.filter(e => e.run_id).map(e => [e.run_id,e]))
  const all = data.runs.map(r => {
    const entry = pending.get(r.run_id) || null
    const waiting = entry?.ticket === r.ticket ? entry : null
    return {...r, waiting, stateName:state(r,waiting), stage:lane(r), ...runCost(r.full)}
  })
  for (const entry of queued) {
    if (entry.run_id || !entry.entry_id) continue
    all.push({id:data.host + '/queue/' + entry.entry_id, host:data.host, ticket:entry.ticket, project:entry.project,
      origin:'queue', stateName:'waiting', stage:'work', waiting:entry, usd:null, missing:false,
      updated_at:entry.updated_at, created_at:entry.created_at})
  }
  const latest = new Map()
  for (const row of all) {
    row.title = ws.records.get(row.ticket)?.title || 'Ticket unavailable'
    row.reference = row.run_id || row.waiting.entry_id
    row.changed = Date.parse(row.updated_at) || 0
    row.created = Date.parse(row.created_at) || 0
    row.attention = attention.has(row.stateName)
    const current = latest.get(row.ticket)
    if (!current || current.created < row.created || (current.created === row.created && current.id < row.id)) latest.set(row.ticket,row)
  }
  return {all, latest:[...latest.values()], attention:all.filter(r => r.attention).length}
}

export function allowedActions(data, row) {
  const r = row.full
  if (!r || r.origin === 'archive' || r.disposition === 'archived' || !Number.isInteger(r.revision)) return []
  const actions = []
  if (served(data,'control') && r.phase !== 'ended' && !r.stopped) actions.push('stop')
  if (row.waiting) return actions
  if (served(data,'questions') && r.phase === 'parked' && r.question?.state === 'pending' &&
      r.question.run_id === r.run_id && r.question.ticket === r.ticket &&
      r.question.question_id === row.question_id && r.question.segment === row.segment) actions.push('answer')
  const interrupted = ['died','no_result','stuck','protocol','unknown','sandbox','preflight'].includes(r.failure)
  const retained = r.phase === 'ended' && r.settlement?.state === 'not_applicable' && !r.action_required &&
    (r.outcome === 'stopped' || (r.outcome === 'failed' && interrupted))
  const answered = r.phase === 'parked' && r.question?.answer && !r.question.answer.consumed_segment
  if (served(data,'control') && (retained || answered)) actions.push('resume')
  if (served(data,'cleanup') && r.action_required?.options?.includes('fresh') && r.head && r.worktree) actions.push('fresh')
  return actions
}
