import {duration, review, sessionLink} from './evidence.js'
import {icon} from './icons.js'
import {executionName, relatedJob, sessionKey} from './loom.js'
import {resourceTop, ticketReference, when} from './resource.js'
import {badge, count, empty, escape, projectName, prose, rowLink, title} from './ui.js'

const number = n => Number.isFinite(n) ? n.toLocaleString() : '—'
const tone = {completed:'done',failed:'blocked',stopped:'closed',running:'open',current:'done',behind:'testing'}
const status = value => badge(tone[value], title(value))
const options = (rows,key) => [...new Set(rows.map(r => r[key]))].sort().map(x => [x,title(x)])

export function loomProblem(ws) {
  const data = ws.loom
  if (data.state === 'disabled') return empty('Loom is not configured','This view needs a Ticket server with Loom reports enabled.')
  if (data.state === 'offline') return empty('Loom unavailable',data.issue,'<button class="secondary" data-action="retry">Retry</button>')
  if (['idle','loading'].includes(data.state)) return empty('Reading Loom…','Loading sessions for the selected projects.')
  return ''
}

export const sessions = {
  key:'sessions', label:'Sessions',
  fields:['agent','state','delivery','ticket'],
  sorts:[['changed','Last event'],['title','Session'],['agent','Agent'],['state','Run outcome'],
    ['tool_calls','Tool calls'],['delivery','Delivery'],['duration_ms','Duration']],
  columns:[['title','Session'],['state','Outcome'],['tool_calls','Tools'],['delivery','Delivery'],['changed','Last event']],
  controls:ws => [
    ['agent','All agents',options(ws.loom.rows,'agent'),'person'],
    ['state','All outcomes',options(ws.loom.rows,'state'),'all'],
    ['delivery','All delivery',options(ws.loom.rows,'delivery'),'box']
  ],
  items:ws => ws.loom.rows, problem:loomProblem, issue:ws => ws.loom.issue,
  matches:(r,f) => (!f.agent || f.agent === r.agent) && (!f.state || f.state === r.state) &&
    (!f.delivery || f.delivery === r.delivery) && (!f.ticket || r.tickets.includes(f.ticket)),
  search:r => [r.agent,r.model,r.state,r.delivery,...r.projects,...r.tickets,
    ...r.runs.flatMap(run => [run.run_id,run.stage,run.lens,run.execution_id])],
  ref:r => `<small>${escape(r.agent)} · ${escape(r.session_id)}</small>`,
  cells:r => `${status(r.state)}<span>${number(r.tool_calls)}</span>${status(r.delivery)}${when(r.seen)}`,
  detail:renderSession
}

function delivery(r) {
  const d = r.transcript_delivery || {}, received = d.received || {}, staged = d.staged || {}
  const bytes = n => n == null ? '' : ' · ' + number(n) + ' bytes'
  return `<section><h3>Transcript delivery</h3>
    <p>Summary ${status(r.delivery)} ${when(d.summarized_at)}</p>
    <p>Received · ${escape(received.state || 'unknown')}${bytes(received.bytes)}</p>
    <p>Staged · ${escape(staged.state || 'unknown')}${bytes(staged.bytes)}</p>
    ${staged.pending_bytes == null ? '' : `<p>Pending on this host${bytes(staged.pending_bytes)}</p>`}
  </section>`
}

function associations(ws,r) {
  return `<section><h3>Run evidence ${count(r.runs.length)}</h3>
    ${r.ambiguous ? '<p>Ambiguous execution links were omitted.</p>' : ''}
    ${!r.runs.length ? '<p>No confirmed run association.</p>' : ''}
    ${r.runs.map((run,index) => {
      const job = relatedJob(ws,run)
      return `<div class="evidence">
        <strong>${escape(executionName(run))}</strong> ${status(run.outcome || 'unknown')}
        <p>${escape(run.run_id)}${run.execution_id ? ' · ' + escape(run.execution_id) : ''}</p>
        <p>${escape(run.transcript_basis || run.origin)}${run.unresolved ? ' · placement unknown' : ''}</p>
        ${job ? `<a href="${rowLink('runs',job.id)}">Open job ${escape(job.reference)} ${icon('right',14)}</a>` :
          '<small>No matching Shuttle job available</small>'}
        <details data-report="${index}"><summary>Inspect Loom report</summary><div></div></details></div>`
    }).join('')}</section>`
}

async function renderSession(panel,ws,r,{mobile,loom,signal}) {
  const format = value => prose(value || '',ws.records,r.project)
  const commits = (r.commits || []).filter(c => !c.ticket || r.tickets.includes(c.ticket))
  panel.innerHTML = resourceTop(sessions,r,mobile) + `<div class="reader-grid"><div>
    <h2>${format(r.title)}</h2>
    <div class="metadata">${escape(r.agent)} · ${escape(r.model || 'Unknown model')} · ${escape(r.projects.map(projectName).join(', '))}</div>
    <p>First event ${when(r.start)} · Last event ${when(r.end)}</p>
    <div class="metadata">${duration(r.duration_ms)} · ${number(r.turns)} turns · ${number(r.tool_calls)} calls · ${number(r.errors)} error signals</div>
    ${r.parent ? `<p>Parent · ${sessionLink(ws,r.parent)}</p>` : ''}
    ${r.tickets.map(t => ticketReference(ws,t)).join('')}
    ${associations(ws,r)}
    <section><h3>Tool use</h3><div class="tool-usage" role="status">Reading tool counts…</div></section>
    ${commits.length ? `<section><h3>Commits ${count(commits.length)}</h3>${commits.map(c =>
      `<div class="evidence">${format(c.subject)}<p>${escape(c.hash)} · ${when(c.committed_at)}</p></div>`).join('')}</section>` : ''}
    </div><aside>${delivery(r)}
    <section><h3>Tokens</h3>${r.tokens ? `<p>Input · ${number(r.tokens.input)}</p><p>Output · ${number(r.tokens.output)}</p>
      <p>Cache reads · ${number(r.tokens.cache_read)}</p>` : '<p>Usage unavailable</p>'}</section></aside></div>`
  for (const control of panel.querySelectorAll('[data-report]')) {
    control.ontoggle = async () => {
      const slot = control.querySelector('div')
      if (!control.open || slot.textContent) return
      const run = r.runs[Number(control.dataset.report)]
      slot.textContent = 'Reading evidence…'
      try {
        const report = await loom.report(run.run_id,run.ticket,signal)
        if (!signal.aborted) slot.innerHTML = review(ws,report)
      } catch (err) {
        if (!signal.aborted) slot.textContent = err.message
      }
    }
  }
  const target = panel.querySelector('.tool-usage')
  try {
    const report = await loom.session(r,signal)
    if (signal.aborted) return
    target.innerHTML = report.tool_usage.map(t => `<div class="evidence"><strong>${escape(t.kind)}</strong>
      <p>${number(t.calls)} calls · ${number(t.errors)} errors · ${duration(t.total_ms)} (${number(t.timed_calls)} timed)</p></div>`).join('') ||
      (r.tool_calls === 0 ? 'No tool calls.' : 'Tool breakdown unavailable.')
  } catch (error) {
    if (!signal.aborted) target.textContent = error.message
  }
}
