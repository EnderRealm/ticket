import {bindReports, duration, sessionLink} from './evidence.js'
import {icon} from './icons.js'
import {invocationAttempts, jobAttempts, periods, stageCost, timeWindow, totals} from './insights.js'
import {sessionKey, workerIDs} from './loom.js'
import {resourceTop, shuttleProblem, ticketReference, when} from './resource.js'
import {dollars} from './run-model.js'
import {count, empty, escape, projectName, prose, rowLink} from './ui.js'

const price = row => row.usd == null ? 'Unknown cost' : dollars(row.usd) + (row.missing ? ' + unknown' : '')
const history = (ws,f) => f.provider === 'loom' ? invocationAttempts(ws) : jobAttempts(ws)

export const metrics = {
  key:'metrics',label:'Metrics',fields:['provider','period','agent'],
  sorts:[['first','Started'],['usd','Cost'],['elapsed','Time'],['agent','Agent'],['project','Project'],['title','Attempt']],
  columns:[['title','Attempt'],['usd','Cost'],['elapsed','Time'],['agent','Agent'],['first','Started']],
  controls:(ws,f) => [
    ['provider','Job history',[['loom','Loom /work']],'box'],
    ['period','All time',periods,'clock'],
    ['agent','All agents',[...new Set(history(ws,f).map(r => r.agent))].sort().map(a => [a,a]),'person']
  ],
  items:(ws,board,f) => {
    const range = timeWindow(ws.asOf,f.period)
    return history(ws,f).filter(r => !f.period || (r.first != null && r.first >= range.from && r.first < range.until))
  },
  matches:(r,f) => !f.agent || r.agent === f.agent,
  search:r => [r.agent,r.job?.stateName,r.job?.stage,r.invocation?.session_id,r.invocation?.models],
  problem:(ws,f) => {
    if (f.provider !== 'loom') return shuttleProblem(ws,'history')
    if (ws.loom.state === 'disabled') return empty('Loom is not configured','Choose Job history to inspect Shuttle runs.')
    if (ws.loom.costs?.error) return empty('Costs unavailable',ws.loom.costs.error,'<button class="secondary" data-action="retry">Retry</button>')
    return ws.loom.costs?.runs || !ws.projects.length ? '' : empty('Reading costs…','Loading Loom invocations in selected projects.')
  },
  summary:breakdown,
  ref:r => `<small>${escape(r.reference)}</small>`,
  cells:r => `<span>${price(r)}</span><small>${duration(r.elapsed)}${r.incompleteTime ? ' +' : ''}</small>
    <small>${escape(r.agent)}</small>${when(r.at)}`,
  detail:renderAttempt
}

function breakdown(ws,rows,f) {
  const sum = totals(rows)
  const key = !f.agent ? 'agent' : !f.project ? 'project' : ''
  const groups = new Map()
  for (const row of rows) {
    if (!key) break
    if (!groups.has(row[key])) groups.set(row[key],[])
    groups.get(row[key]).push(row)
  }
  const byCost = [...groups].map(([value,items]) => ({value,n:items.length,...totals(items)}))
    .sort((a,b) => (b.usd ?? -1) - (a.usd ?? -1))
  const scope = f.provider === 'loom' ? 'Loom /work · qualified tickets only · time to commit' :
    'Shuttle jobs · stage processing time'
  return `<section class="panel metrics" aria-label="Matching attempts">
    <div class="insight-line"><strong>${sum.usd == null ? 'Cost unavailable' : dollars(sum.usd) + ' priced'}</strong>
      <span>${sum.missing} with incomplete cost</span>
      <span>${duration(sum.elapsed)} · ${sum.untimed} with incomplete time</span><span>${scope}</span>
    </div>
    ${key ? `<div class="cost-groups"><span>By ${key}</span>${byCost.map(group =>
      `<button data-action="breakdown" data-value="${escape(group.value)}" class="secondary">
        ${escape(key === 'project' ? projectName(group.value) : group.value)} ${count(group.n)}<b>${price(group)}</b>
      </button>`).join('')}</div>` : ''}
  </section>`
}

function invocationDetail(ws,r) {
  const c = r.invocation
  return `<section><h3>Invocation</h3>
    <p>Worker · ${price({usd:c.cost_usd})}</p><p>Subagents · ${price({usd:c.subagent_cost_usd})}</p>
    <p>${duration(c.wall_clock_ms)} to commit · ${c.committed ? 'Committed' : 'No commit recorded'}</p>
    <p>${escape(c.turns)} turns · ${escape(c.tool_calls)} tool calls · ${escape(c.errors)} errors</p>
    <p>${escape(c.models?.join(', ') || 'Models unavailable')}</p>
    ${(c.pricing_warnings || []).map(w => `<p>${escape(w)}</p>`).join('')}
    ${sessionLink(ws,c)}
    </section>`
}

function jobDetail(ws,r) {
  const job = r.job
  const stages = job.full?.stages || []
  const metrics = job.full?.summary?.report?.metrics
  const summary = metrics?.state === 'available' && Number.isFinite(metrics.cost_usd)
  return `<p><a href="${rowLink('runs',job.id)}">Open job ${escape(job.reference)} ${icon('right',14)}</a></p>
    <section><h3>Stage attempts ${count(stages.length)}</h3>
      <p>${summary ? 'The job total comes from its summary. Stage prices are shown separately.' :
        'The job total includes available stage prices.'}</p>
      ${stages.map(s => `<div class="evidence">
        <strong>${escape(s.stage)} · Round ${Number(s.occurrence)} · Attempt ${Number(s.attempt)}</strong>
        <p>Segment ${Number(s.segment)} · ${escape(s.backend || 'Unattributed')} · ${escape(s.state)}</p>
        <p>${price(stageCost(s))} · ${duration(s.processing_ms)}</p></div>`).join('') ||
        `<p>${escape(job.detailError || 'Stage data unavailable.')}</p>`}
    </section>`
}

// The invocation report carries whole seconds. A tie cannot identify one
// invocation. A declared run starts inside its invocation, a transcript
// run at its start. This links evidence without adding its price again.
export function invocationRuns(ws,r) {
  const key = sessionKey(r.invocation)
  const session = ws.loom.byID.get(key)
  if (!session || r.first == null) return []
  const times = ws.loom.costs.runs.filter(c => sessionKey(c) === key).map(c => Date.parse(c.invoked_at))
  if (times.filter(t => t === r.first).length !== 1) return []
  const next = times.filter(t => t > r.first).sort((a,b) => a-b)[0] ?? Infinity
  const linked = session.runs.filter(e => {
    const start = Date.parse(e.started_at)
    if (e.ticket !== r.ticket || !Number.isFinite(start)) return false
    return e.origin === 'transcript' ? Math.floor(start/1000)*1000 === r.first :
      e.origin === 'record' && start >= r.first && start < next
  })
  return [...new Set(linked.map(e => e.run_id).filter(Boolean))]
}

function renderAttempt(panel,ws,r,{mobile,loom,signal}) {
  const ids = r.job ? workerIDs(r.job) : invocationRuns(ws,r)
  panel.innerHTML = resourceTop(metrics,r,mobile) + `<div class="reader-grid"><div>
    <h2>${prose(r.title,ws.records,r.project)}</h2>
    <div class="metadata">${escape(r.agent)} · ${when(r.at)} · ${price(r)}</div>
    ${ticketReference(ws,r.ticket)}
    ${r.job ? jobDetail(ws,r) : invocationDetail(ws,r)}
    ${ws.loom.state === 'disabled' || !ids.length ? '' : `<section><h3>Loom evidence</h3>
      ${ids.map((id,i) => `<details data-report="${i}"><summary>${escape(id)}</summary><div></div></details>`).join('')}
    </section>`}
    </div></div>`
  bindReports(panel,ws,loom,signal,ids.map(run_id => ({run_id,ticket:r.ticket})))
}
