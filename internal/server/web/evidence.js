import {executionName, sessionKey, workerIDs} from './loom.js'
import {collect, when} from './resource.js'
import {icon} from './icons.js'
import {dollars} from './run-model.js'
import {count, escape, rowLink} from './ui.js'

export const duration = ms => ms == null ? 'Unknown duration' : ms < 1000 ? ms + ' ms' :
  ms < 60000 ? Math.floor(ms / 1000) + 's' : ms < 3600000 ? Math.floor(ms / 60000) + 'm' :
  Math.floor(ms / 3600000) + 'h ' + Math.floor(ms / 60000 % 60) + 'm'
export function sessionLink(ws,ref) {
  const row = ws.loom.byID.get(sessionKey(ref))
  return row ? `<a class="session-link" href="${rowLink('sessions',row.id)}">${escape(row.id)} ${icon('right',14)}</a>` :
    '<span>Session unavailable</span>'
}

function measures(m) {
  if (!m) return 'Usage unavailable'
  return [m.cost_usd == null ? 'Cost unavailable' : dollars(m.cost_usd),
    m.total_tokens == null ? 'Tokens unavailable' : m.total_tokens.toLocaleString() + ' tokens',
    m.tool_calls == null ? 'Tool use unavailable' : m.tool_calls.toLocaleString() + ' calls'].map(escape).join(' · ')
}

function execution(ws,e,run) {
  const row = ws.loom.byID.get(sessionKey(e.transcript))
  const confirmed = row?.runs.some(r => r.run_id === run && r.execution_id === e.execution_id)
  const known = e.placement !== 'unresolved' || confirmed
  return `<div class="evidence"><strong>${escape(executionName(e))}</strong> · ${escape(e.outcome || 'No outcome')}
    <p>${escape(e.execution_id)} · ${duration(e.duration_ms)} · ${when(e.started_at)}</p>
    <p>${e.counted ? measures(e.metrics) : 'Not counted separately'}</p>
    ${e.placement === 'unresolved' ? '<p>Placement unresolved</p>' : ''}
    ${known ? sessionLink(ws,e.transcript) : '<span>Session not confirmed</span>'}
  </div>`
}

export function review(ws,report) {
  const {run,lenses,executions,telemetry} = report
  const rounds = [...lenses].sort((a,b) => a.round-b.round || a.lens.localeCompare(b.lens))
  return `<div class="review-report"><p>${escape(run.run_id)} · ${escape(run.outcome || 'No outcome')}</p>
    <p>${duration(report.time?.wall_ms)} · ${measures(report.metrics?.total)}</p>
    <p>Telemetry · ${escape(telemetry?.state || 'unavailable')}</p>
    ${(telemetry?.gaps || []).map(g => `<p>${escape(g)}</p>`).join('')}
    ${run.transcript ? sessionLink(ws,run.transcript) : ''}
    ${rounds.map(group => group.attempts.map(a => {
      const e = a.execution_id && executions.find(e => e.execution_id === a.execution_id &&
        e.kind === 'lens' && e.lens === group.lens && e.round === group.round && e.attempt === a.attempt)
      const flags = ['contaminated','superseded','late','malformed'].filter(key => a[key])
      return `<div class="evidence">
        <strong>Round ${Number(group.round)} · ${escape(group.lens)} · Attempt ${Number(a.attempt)}</strong>
        <p>Verdict · ${escape(a.verdict || 'Not recorded')} · ${escape(a.status || a.outcome || 'Unknown')}</p>
        <p>${escape([a.attribution,a.context_state,...flags].filter(Boolean).join(' · '))}</p>
        ${e && e.placement !== 'unresolved' ? sessionLink(ws,e.transcript) : '<span>Session not confirmed</span>'}
      </div>`
    }).join('')).join('') || '<p>No recorded reviews.</p>'}
    <details><summary>Execution records ${count(executions.length)}</summary>
      ${executions.map(e => execution(ws,e,run.run_id)).join('')}</details>
  </div>`
}

export function stageSession(ws,run,stage) {
  if (ws.loom.state === 'disabled' || ws.loom.state === 'loading') return ''
  const id = run.segments.find(s => s.segment === stage.segment)?.worker_run_id
  const matches = id ? ws.loom.rows.filter(row => (!stage.session || row.session_id === stage.session) &&
    row.runs.some(e => e.run_id === id && (!e.ticket || e.ticket === run.ticket) && e.kind === 'stage' &&
      e.stage === stage.stage && e.stage_occurrence === stage.occurrence && e.attempt === stage.attempt)) : []
  return matches.length === 1 ? sessionLink(ws,matches[0]) : '<span>No confirmed session</span>'
}

export async function renderReviews(node,ws,row,{loom,signal}) {
  const ids = workerIDs(row)
  if (!ids.length) { node.textContent = 'No worker run recorded.'; return }
  if (ws.loom.state === 'loading') { node.textContent = 'Reading sessions…'; return }
  const related = ws.loom.rows.filter(s => s.runs.some(r => ids.includes(r.run_id) && (!r.ticket || r.ticket === row.ticket)))
  const links = related.map(s => sessionLink(ws,s)).join('')
  const parts = await collect(ids,async id => {
    try {
      const report = await loom.report(id,row.ticket,signal)
      return review(ws,report)
    } catch (error) {
      return `<p>${escape(id)} · ${escape(error.message)}</p>`
    }
  })
  if (!signal.aborted) node.innerHTML = parts.join('') + (links ?
    '<details><summary>Linked sessions ' + count(related.length) + '</summary>' + links + '</details>' : '')
}

export function bindReports(panel,ws,loom,signal,runs) {
  for (const control of panel.querySelectorAll('[data-report]')) {
    control.ontoggle = async () => {
      const slot = control.querySelector('div')
      if (!control.open || slot.textContent) return
      const run = runs[Number(control.dataset.report)]
      slot.textContent = 'Reading evidence…'
      try {
        const report = await loom.report(run.run_id,run.ticket,signal)
        if (!signal.aborted) slot.innerHTML = review(ws,report)
      } catch (err) {
        if (!signal.aborted) slot.textContent = err.message
      }
    }
  }
}
