import {readLocal, request, saveLocal} from './client.js'
import {sessionLink} from './evidence.js'
import {icon} from './icons.js'
import {actions, catalog, checkedItem, compareOptions, inScope, skipKey, sourceSession, states, universal} from './knowledge-model.js'
import {confirmDecision, labels} from './knowledge-review.js'
import {resourceTop, ticketReference, when} from './resource.js'
import {badge, count, empty, escape, projectName, prose, rowLink, title, toast} from './ui.js'

const content = body => body.replace(/^---\r?\n[\s\S]*?\r?\n---(?:\r?\n|$)/,'').trim() || body
const options = values => values.map(x => [x,title(x)])
const status = r => r.skip ? badge('closed','Skipped') : r.status === 'deprecated' ? badge('closed','Deprecated') :
  badge(({candidate:'testing',validated:'done',rejected:'closed',filed:'ready'})[r.state],title(r.state))
const skipped = () => new Set(readLocal('knowledgeSkipped',[]))
const read = (row,signal) => request('loom/knowledge/show',{ref:row.ref},signal).then(doc => checkedItem(row,doc))

export async function loadKnowledge(ws,signal) {
  const doc = await request('loom/knowledge/list',{projects:ws.projects},signal)
  return catalog(ws,doc,skipped())
}

export const knowledge = {
  key:'knowledge',label:'Knowledge',fields:['state','kind','evidence'], direction:1, universal:true,
  sorts:[['rank','Review order'],['title','Title'],['kind','Type'],['state','State'],['project','Scope'],['changed','Modified'],['records','Evidence']],
  columns:[['title','Item'],['state','State'],['kind','Type'],['records','Evidence'],['changed','Modified']],
  controls:() => [
    ['state','All states',[['pending','Needs review'],['skipped','Skipped'],...options(states)],'all'],
    ['kind','All types',options(['truth','decision','ticket']),'bulb'],
    ['evidence','All evidence',[['conflict','Conflicts'],['sources','Source sessions'],['tickets','Linked tickets'],['deprecated','Deprecated']],'layers']
  ],
  items:ws => ws.loom.knowledge?.rows || [],
  matches:(r,f) => (!f.state || (f.state === 'pending' ? r.state === 'candidate' && !r.skip :
    f.state === 'skipped' ? r.skip : f.state === r.state)) && (!f.kind || f.kind === r.kind) &&
    (!f.evidence || ({conflict:r.related.length,sources:r.sources.some(s => s.session),tickets:r.tickets.length || r.ticket,
      deprecated:r.status === 'deprecated'})[f.evidence]),
  search:r => [r.name,r.status,r.kind,r.scope,...r.tickets,...r.sources.flatMap(s => [s.session,s.note]),
    ...(r.evidence || []).flatMap(e => [e.path,e.note,e.commit])],
  ref:r => `<small>${escape(r.name)}${r.related.length ? ' · Conflicts' : ''}</small>`,
  cells:r => `${status(r)}<small>${escape(title(r.kind))}</small><span>${r.records}</span>${when(r.modified_at)}`,
  problem(ws) {
    if (ws.loom.state === 'disabled') return empty('Loom is not configured','This view needs a Ticket server with Loom knowledge review enabled.')
    const data = ws.loom.knowledge
    if (!data || data.loading) return empty('Reading knowledge…','Loading selected projects and Universal.')
    return data.error ? empty('Knowledge unavailable',data.error,'<button class="secondary" data-action="retry">Retry</button>') : ''
  },
  summary:receipt,
  detail:renderItem
}

function receipt(ws) {
  const issue = ws.loom.knowledge?.issue
  const result = ws.loom.review
  const record = result?.record
  const partial = result?.state === 'partial'
  const note = partial ? 'Ticket written. Reload the duplicate check to finish the archive.' :
    record?.committed === false ? 'Decision saved. Loom could not commit its record. Do not repeat it.' :
      record?.pushed === false ? 'Decision saved locally. Loom could not push the commit. Do not repeat it.' : ''
  return (issue ? `<div class="warning">${escape(issue)}</div>` : '') +
    (note ? `<div class="warning">${note}</div>` : '') +
    (result?.ticket ? `<div class="job-summary">${escape((result.ticket.outcome || 'Filed').replaceAll('_',' '))} ${ticketReference(ws,result.ticket.id)}</div>` : '')
}

// Session reports can finish after someone has already chosen a comparison.
export function renderCitations(panel,ws,item) {
  if (!panel || !item) return
  for (const node of panel.querySelectorAll('[data-citation]')) {
    const source = item.sources[node.dataset.citation]
    const row = sourceSession(ws,source)
    const state = ws.loom.state === 'loading' ? 'Reading sessions…' :
      ws.loom.state === 'offline' ? 'Sessions unavailable' : 'No unique session in this selection'
    node.innerHTML = row ? sessionLink(ws,row) : `<p>${escape(source.session)} · ${state}</p>`
  }
}

function sources(ws,r,format) {
  const evidence = (r.evidence || []).map(e => `<div class="evidence">
    <strong>${escape(e.path)}${e.line ? ' · ' + escape(e.line) : ''}</strong>
    ${e.commit ? `<p>${escape(e.commit)}</p>` : ''}${e.note ? `<p>${format(e.note)}</p>` : ''}</div>`).join('')
  const links = r.sources.map((s,i) => `<div class="evidence">
      <strong>${escape([s.role,s.project,s.date].filter(Boolean).join(' · '))}</strong>
      ${s.note ? `<p>${format(s.note)}</p>` : ''}
      ${s.session ? `<div data-citation="${i}"></div>` : ''}</div>`).join('')
  const tickets = [...new Set([...r.tickets,r.filed_as].filter(id => inScope(ws,id)))]
  return `<section><h3>Evidence and sources ${count(r.records)}</h3>
    ${evidence + links || '<p>No evidence recorded.</p>'}
    ${tickets.map(id => ticketReference(ws,id)).join('')}</section>`
}

function conflicts(ws,r,format) {
  const items = r.related.map(ref => ws.loom.knowledge.byID.get(ref))
  const warnings = r.contradicts_warnings || []
  if (!items.length && !warnings.length) return ''
  return `<section><h3>Conflicts ${count(items.length)}</h3>
    ${items.map(item => `<p><a href="${rowLink('knowledge',item.ref)}">${escape(item.title)} ${icon('right',14)}</a></p>`).join('')}
    ${warnings.map(w => `<p class="warning">${format(w)}</p>`).join('')}</section>`
}

function comparison(node,ws,r,signal) {
  const choices = compareOptions(ws,r)
  if (!choices.length) { node.textContent = 'No validated items available in this scope.'; return }
  node.innerHTML = `<label>Compare with validated knowledge<select>
    ${choices.map((c,i) => `<option value="${i}">${r.related.includes(c.ref) ? 'Conflict · ' : ''}
      ${escape(projectName(c.scope))} · ${escape(c.title)}</option>`).join('')}
    </select></label><div role="status"></div>`
  const select = node.querySelector('select')
  const target = node.querySelector('[role=status]')
  select.onchange = async () => {
    const row = choices[Number(select.value)]
    target.textContent = 'Reading comparison…'
    try {
      const other = await read(row,signal)
      if (signal.aborted || row !== choices[Number(select.value)]) return
      target.innerHTML = `<p><a href="${rowLink('knowledge',row.id)}">Open item ${icon('right',14)}</a></p>
        <div class="prose">${prose(content(other.body),ws.records,other.scope)}</div>`
    } catch (err) {
      if (!signal.aborted && row === choices[Number(select.value)]) target.textContent = err.message
    }
  }
  select.onchange()
}

async function renderItem(panel,ws,row,{mobile,signal,knowledgeChanged}) {
  const top = resourceTop(knowledge,row,mobile)
  panel.innerHTML = top + '<p role="status">Reading item…</p>'
  try {
    const r = await read(row,signal)
    if (signal.aborted) return
    const format = value => prose(value || '',ws.records,r.scope)
    panel.innerHTML = top + `<div class="reader-grid"><div>
      <h2>${format(r.title)}</h2>
      <div class="metadata">${status(r)}${escape(projectName(r.scope))} · ${escape(r.type)} · ${when(r.modified_at)}</div>
      <div class="decision-actions">${actions(r).map((a,i) =>
        `<button class="${i ? 'secondary' : 'primary'}" data-decision="${a}">${labels[a]}</button>`).join('')}</div>
      <section class="prose">${format(content(r.body))}</section>
      ${conflicts(ws,r,format)}
      ${r.state === 'candidate' ? '<section class="comparison"></section>' : ''}
      <section><details class="raw-record"><summary>Source document</summary><div class="prose">${format(r.body)}</div></details></section>
      </div><aside>${sources(ws,r,format)}</aside></div>`
    renderCitations(panel,ws,r)
    const compare = panel.querySelector('.comparison')
    if (compare) comparison(compare,ws,r,signal)
    for (const button of panel.querySelectorAll('[data-decision]')) {
      button.onclick = () => {
        const action = button.dataset.decision
        if (action === 'skip' || action === 'unskip') {
          const set = skipped()
          if (action === 'skip') set.add(skipKey(r))
          else set.delete(skipKey(r))
          if (saveLocal('knowledgeSkipped',[...set])) {
            row.skip = action === 'skip'
            row.rank = row.skip ? 4 : 0
            knowledgeChanged({local:true,skip:row.skip})
            toast(row.skip ? 'Skipped in this browser' : 'Returned to review')
          }
          return
        }
        confirmDecision(ws,r,action,knowledgeChanged)
      }
    }
    if (ws.loom.editCopy === r.ref) {
      delete ws.loom.editCopy
      confirmDecision(ws,r,'edit',knowledgeChanged)
    }
  } catch (err) {
    if (!signal.aborted) panel.innerHTML = top + empty('Cannot load item',err.message,'<button data-action="retry">Refresh</button>')
  }
}
