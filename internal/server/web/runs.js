import {renderBoard} from './board.js'
import {renderReviews, stageSession} from './evidence.js'
import {icon, mark} from './icons.js'
import {resourceTop, shuttleProblem, ticketReference, when} from './resource.js'
import {confirmRun, runActions} from './run-actions.js'
import {costSummary, dollars, lanes} from './run-model.js'
import {served} from './shuttle.js'
import {badge, count, empty, escape, idButton, prose, rowLink, title} from './ui.js'

const colors = {running:'open', blocked:'blocked', waiting:'testing', failed:'blocked', stalled:'blocked',
  stopped:'closed', landed:'done', finished:'done'}
const status = job => badge(colors[job.stateName],title(job.stateName))
const options = items => items.map(i => [i,title(i)])
const price = row => row.usd == null ? 'Unpriced' : dollars(row.usd) + (row.missing ? ' + unknown' : '')

export const runs = {
  key:'runs', label:'Runs',
  fields:['state','stage','origin','ticket'],
  sorts:[['changed','Updated'],['created','Started'],['stateName','State'],['stage','Stage'],['title','Ticket'],['project','Project'],['usd','Cost']],
  columns:[['title','Job'],['stateName','State'],['stage','Stage'],['usd','Cost'],['changed','Updated']],
  controls:() => [
    ['state','All states',[['attention','Needs attention'], ...options(Object.keys(colors))],'all'],
    ['stage','All stages',options(lanes),'pipeline'],
    ['origin','All sources',options(['hosted','archive','queue']),'box']
  ],
  matches:(r,f) => (!f.state || (f.state === 'attention' ? r.attention : f.state === r.stateName)) &&
    (!f.stage || f.stage === r.stage) && (!f.origin || f.origin === r.origin) && (!f.ticket || r.ticket === f.ticket),
  search:r => [r.stage,r.stateName,r.question?.text,r.full?.summary?.report?.summary,r.full?.branch],
  items:(ws,board) => board ? ws.jobs.latest : ws.jobs.all,
  problem:ws => shuttleProblem(ws,'history') || (!ws.jobs.all.length && ws.shuttle.historyIssue ?
    empty('History unavailable', ws.shuttle.historyIssue, '<button class="secondary" data-action="retry">Retry</button>') : ''),
  ref:r => `<small>${escape(r.reference)}</small>`,
  cells:r => `${status(r)}<span>${title(r.stage)}</span><span>${r.run_id ? price(r) : '—'}</span>${when(r.updated_at)}`,
  board(dest,ws,rows,selected) {
    const columns = lanes.map(id => ({id,label:title(id),items:rows.filter(r => r.stage === id)}))
    renderBoard(dest,columns,selected,r =>
      `<article class="panel board-card" data-ticket="${escape(r.ticket)}" ${selected === r.id ? 'aria-current="true"' : ''}>
        <div class="board-ref">${mark(r.project)}${idButton(r.ticket)}</div>
        <span class="record-title"><a href="${rowLink('runs',r.id)}" aria-label="Open ${escape(r.title)}"></a>${prose(r.title,ws.records,r.project)}</span>
        <div class="metadata">${status(r)}${r.run_id ? price(r) : 'Queued'}</div>
        ${r.detailError ? '<small>Stage details unavailable</small>' : ''}
        ${when(r.updated_at)}
      </article>`)
  },
  detail:renderJob
}

export function jobSummary(rows) {
  const actual = rows.filter(r => r.run_id)
  const {usd,missing} = costSummary(actual)
  const cost = usd == null ? 'Cost unavailable' : dollars(usd)
  return `<span>${actual.length} ${actual.length === 1 ? 'run' : 'runs'}</span>
    <span>${cost}${missing ? ' · ' + missing + ' incomplete' : ''}</span>`
}

function question(q, format) {
  if (!q) return ''
  const answer = q.answer
  const content = q.questions ? q.questions.map((part,i) => {
    const choice = answer?.answers?.[i]
    const result = choice && [...(choice.selected || []),choice.other,choice.notes].filter(Boolean).join(' · ')
    return `<p class="prose">${format(part.question)}</p>${result ? `<p>${format(result)}</p>` : ''}`
  }).join('') : `<p class="prose">${format(q.text)}</p>${answer ? `<p>${format(answer.text)}</p>` : ''}`
  return `<section><h3>${answer ? 'Question and answer' : 'Question'}</h3>${content}
    <div class="metadata">${when(q.asked_at)}${escape(q.state)} · attempt ${Number(q.attempt)}</div></section>`
}

function stageEvidence(stage, format) {
  const v = stage.verification
  if (!v) return ''
  return `<p>Verification · ${escape(v.outcome)}</p>
    <p>${format(v.detail)} ${escape(v.dir)} ${escape(v.acceptance_id)}</p>
    ${(v.criteria || []).map(c => `<div>${format(c.text)} · ${escape(
      c.status === 'pass' && v.outcome !== 'recorded' ? 'unconfirmed' : c.status)}</div>`).join('')}`
}

function stages(run, format, output) {
  return `<section><h3>Execution ${count(run.stages.length)}</h3>
    ${run.segments.map(s => `<p>Segment ${Number(s.segment)} · ${escape(s.kind)} · ${escape(s.terminal || 'Active')}</p>
      ${s.answer?.text ? `<p class="prose">${format(s.answer.text)}</p>` : ''}`).join('')}
    <ol class="history">${run.stages.map((s,i) => `<li>
      <strong>${escape(s.stage)} · ${escape(s.state)}</strong>${when(s.at)}
      <div class="prose">${escape(s.backend)} · Segment ${Number(s.segment)} · Round ${Number(s.occurrence)} · Attempt ${Number(s.attempt)}</div>
      <span>${s.turns == null ? 'Turns unavailable' : Number(s.turns) + ' turns'} · ${s.spend?.priced ? dollars(s.spend.usd) : 'Unpriced'}
        ${s.processing_ms == null ? '' : ' · ' + Math.round(s.processing_ms / 1000) + 's'}</span>
      ${s.detail ? `<p class="prose">${format(s.detail)}</p>` : ''}
      ${stageEvidence(s,format)}<span data-session="${i}"></span>
      ${output ? `<button data-output="${i}" class="secondary">${icon('terminal')}Output</button><div class="run-output" hidden></div>` : ''}
    </li>`).join('')}</ol>
    ${!output ? '<p>Output is unavailable on this host.</p>' : ''}</section>`
}

async function showOutput(control, row, services, format) {
  const node = control.nextElementSibling
  if (!node.hidden) { node.hidden = true; return }
  node.hidden = false
  node.textContent = 'Reading output…'
  control.disabled = true
  const stage = row.full.stages[Number(control.dataset.output)]
  const fields = ['segment','stage','occurrence','attempt']
  const query = new URLSearchParams(fields.map(key => [key,stage[key]]))
  try {
    const {output} = await services.shuttle.read('runs/' + row.run_id + '/output?' + query,services.signal,row.host)
    if (output?.run_id !== row.run_id || !fields.every(key => output.attempt?.[key] === stage[key])) {
      throw new Error('Output belongs to another attempt.')
    }
    const body = output.chunks.map(chunk => chunk.text).join('')
    node.innerHTML = (output.truncated ? '<p>Earlier output is no longer retained.</p>' : '') +
      `<div class="prose">${format(body || 'No retained output.')}</div>`
  } catch (error) {
    node.textContent = error.message
  } finally { control.disabled = false }
}

export function jobEvidence(panel,ws,row,services) {
  const reviews = panel?.querySelector('.reviews')
  if (!reviews || !row?.full) return
  renderReviews(reviews,ws,row,services)
  for (const slot of panel.querySelectorAll('[data-session]')) {
    slot.innerHTML = stageSession(ws,row.full,row.full.stages[Number(slot.dataset.session)])
  }
}

function renderJob(panel, ws, row, services) {
  const run = row.full, waiting = row.waiting
  const format = text => prose(text || '',ws.records,row.project)
  const links = ws.jobs.all.filter(t => t.ticket === row.ticket && t.id !== row.id)
  const report = run?.summary?.report
  const decision = ws.decisions.find(d => d.id === row.ticket && d.kind === 'answer' && (!d.job || d.job.id === row.id))
  const q = run?.question
  const related = q && q.ticket === row.ticket && q.run_id === row.run_id ? q : row.question
  panel.innerHTML = resourceTop(runs,row,services.mobile) + `<div class="reader-grid"><div>
    <h2>${format(row.title)}</h2>
    <div class="metadata">${status(row)}${title(row.stage)} · ${escape(row.origin)} · ${row.run_id ? price(row) : 'Queued'} ${when(row.updated_at)}</div>
    ${ticketReference(ws,row.ticket)}
    ${decision ? `<a href="${rowLink('inbox',row.ticket)}">Open Inbox decision ${icon('right',14)}</a>` : ''}
    ${waiting ? `<section><h3>Queue position ${Number(waiting.position)}</h3><p>${format(waiting.waiting?.detail || waiting.state)}</p></section>` : ''}
    ${row.detailError ? `<div class="warning">${escape(row.detailError)} <button data-action="retry">Retry</button></div>` : ''}
    ${row.run_id && !row.detailError && !run ? '<p>Reading execution details…</p>' : ''}
    ${question(related,format)}
    <div class="decision-actions">${runActions(ws.shuttle,row)}</div>
    ${run ? `<section><h3>Summary</h3>
      <div class="prose">${format(report?.summary || run.summary?.reason || run.failure || run.halt?.reason || 'No summary available.')}</div>
      ${[...(report?.heads_up || []),...(report?.test_by_hand || [])].map(text => `<p>${format(text)}</p>`).join('')}
      ${run.action_required ? `<div class="warning">${format(run.action_required.detail || run.action_required.reason)}</div>` : ''}
      <p>${escape(run.branch)} · ${escape(run.settlement?.state || 'No landing state')}</p>
      ${run.settlement?.detail ? `<p>${format(run.settlement.detail)}</p>` : ''}
    </section>
    ${ws.loom.state !== 'disabled' ? '<section><h3>Review rounds</h3><div class="reviews">Reading evidence…</div></section>' : ''}
    ${stages(run,format,served(ws.shuttle,'output'))}` : ''}
    </div><aside>
      <section><h3>Job history ${count(links.length+1)}</h3>
      <p>${when(row.created_at)} · current selection</p>
      ${links.map(r => `<div class="related"><a href="${rowLink('runs',r.id)}">${escape(r.reference)}</a>${status(r)}${when(r.created_at)}</div>`).join('')}</section>
    </aside></div>`
  jobEvidence(panel,ws,row,services)
  for (const button of panel.querySelectorAll('[data-run-action]')) {
    button.onclick = () => confirmRun(ws,row,button.dataset.runAction,services)
  }
  for (const button of panel.querySelectorAll('[data-output]')) {
    button.onclick = () => showOutput(button,row,services,format)
  }
}
