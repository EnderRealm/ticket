import {icon} from './icons.js'
import {catalogProblem, collect, resourceTop, ticketReference, when} from './resource.js'
import {badge, count, empty, escape, projectName, prose, rowLink} from './ui.js'

const valid = /^[A-Za-z0-9_-]{1,64}$/
const options = values => [...new Set(values)].sort().map(value => [value,value])
const date = value => Number.isFinite(Date.parse(value)) ? Date.parse(value) : null
const state = row => row.latest?.outcome || 'No reading'

// Settings needs the assignment choices before Observers is opened. Share
// the index for this host and project selection, keeping readings on demand.
export function notebookIndex(ws, read) {
  const catalogs = ws.catalogs
  return catalogs.notebookIndex ??= loadIndex(ws.selection,read).catch(err => {
    delete catalogs.notebookIndex
    throw err
  })
}

async function loadIndex(selection, read) {
  const catalog = await read('observers')
  if (!Array.isArray(catalog.observers)) throw new Error('Invalid observer catalog.')
  const notebooks = []
  let failures = 0
  const entries = await collect(catalog.observers,async observer => {
    if (!valid.test(observer.domain) || !valid.test(observer.observer) || observer.id !== observer.domain + '/' + observer.observer) {
      failures++
      return []
    }
    const notebook = observer.id
    try {
      const index = await read('observers/' + notebook + '/entries')
      if (index.observer !== notebook || !Number.isInteger(index.revision) || !Array.isArray(index.entries)) {
        throw new Error('Notebook mismatch.')
      }
      const questions = index.entries.filter(e => e.kind === 'question')
      if (questions.some(e => !e.ticket)) notebooks.push(notebook)
      return questions.flatMap(e => {
        const slug = e.id?.split('/').at(-1)
        if (!slug || !valid.test(slug) || e.id !== notebook + '/' + slug) {
          failures++
          return []
        }
        if (e.ticket && (!selection.has(e.ticket.split('/')[0]) || e.ticket.split('/').length !== 2)) return []
        return [{reference:e.id, observer:notebook,
          ticket:e.ticket, title:e.question, latest:e.latest, state:e.state, reading:date(e.latest?.at),
          revision:index.revision, slug, link:e.ticket ? 'linked' : 'unlinked'}]
      })
    } catch (err) {
      if (err.kind === 'unauthenticated') throw err
      failures++
      return []
    }
  })
  return {entries,failures,notebooks:notebooks.sort()}
}

export async function loadObservers(ws, read) {
  const index = await notebookIndex(ws,read)
  let failures = index.failures
  const entries = index.entries.flatMap(entry => {
    const project = entry.ticket ? entry.ticket.split('/')[0] : ws.notebookProjects[entry.observer]
    if (!ws.selection.has(project)) return []
    return [{...entry,id:ws.shuttle.host + '/' + entry.reference,project}]
  })
  const items = await collect(entries,async row => {
    try {
      const data = await read('observers/' + row.observer + '/entries/' + row.slug)
      if (data.entry?.id !== row.reference || data.revision !== row.revision ||
          data.entry.ticket !== row.ticket || !Array.isArray(data.entry.observations)) {
        throw new Error('This notebook changed. Refresh to see the current readings.')
      }
      row.entry = data.entry
      row.asked = date(row.entry.asked)
    } catch (err) {
      if (err.kind === 'unauthenticated') throw err
      row.issue = err.message
      failures++
    }
    return row
  })
  const unassigned = index.notebooks.some(n => !ws.notebookProjects[n])
  const issue = [failures ? 'Partial notebooks. Some questions or readings could not be read.' : '',
    unassigned ? 'Assign notebooks in Settings to see questions without a ticket.' : ''].filter(Boolean).join(' ')
  return {items, issue}
}

export function notebookSettings(ws,{notebooks,failures}) {
  const issue = failures ? '<p class="warning">Some notebooks could not be read. Refresh Weaver to try again.</p>' : ''
  if (!notebooks.length) return issue || '<p>No questions need a notebook assignment.</p>'
  return `${issue}<p>Used only for questions without a linked ticket.</p>
    ${notebooks.map(n => `<label>${escape(n)}
      <select data-notebook="${escape(n)}">
        <option value="">Unassigned</option>
        ${ws.projects.map(p => `<option value="${escape(p)}" ${ws.notebookProjects[n] === p ? 'selected' : ''}>${escape(projectName(p))}</option>`).join('')}
        ${ws.notebookProjects[n] && !ws.projects.includes(ws.notebookProjects[n]) ? '<option value="-" selected>Outside selection</option>' : ''}
      </select></label>`).join('')}`
}

function readings(observations, format) {
  if (!observations.length) return '<p>No readings recorded.</p>'
  return `<ol class="history">${observations.map(o => `<li><strong>${escape(o.outcome)}</strong>${when(o.at)}
    <div class="prose">${escape(o.author?.ref)}${o.corrected ? ' · Corrected' : ''}${o.corrects ? ' · Corrects reading ' + Number(o.corrects) : ''}</div>
    ${(o.facts || []).map(f => `<div class="prose">${format(f)}</div>`).join('')}
    ${(o.unread || []).map(f => `<p>Unavailable · ${format(f)}</p>`).join('')}
    ${o.interpretation ? `<div class="prose">${format(o.interpretation)}</div>` : ''}</li>`).join('')}</ol>`
}

function detail(panel,ws,row,{mobile}) {
  const entry = row.entry
  const format = value => prose(value || '',ws.records,row.project)
  const source = new URLSearchParams(location.hash.split('?')[1]).get('source') === '1'
  const observations = entry?.observations || (row.latest ? [row.latest] : [])
  const actions = (entry?.actions || []).filter(a => !a.ticket || ws.selection.has(a.ticket.split('/')[0]))
  panel.innerHTML = resourceTop(observers,row,mobile) + `<div class="reader-grid"><div>
    <h2>${format(row.title)}</h2>
    <div class="metadata">${badge('nofront',row.state)}${escape(row.observer)} · Revision ${row.revision}</div>
    ${row.ticket ? ticketReference(ws,row.ticket) : `<p>${escape(projectName(row.project))} · No linked ticket</p>`}
    ${row.issue ? `<div class="warning">${escape(row.issue)} <button data-action="retry">Refresh</button></div>` : ''}
    ${entry ? `<section><h3>Notebook</h3><p>${escape(entry.author?.ref)} · Asked ${when(entry.asked)}</p>
      <a href="${rowLink('observers',row.id)}${source ? '' : '?source=1'}">${source ? 'Back to question' : 'View source entry'} ${icon('right',14)}</a>
      ${source ? `<p>${escape(entry.subject?.kind)} · ${escape(entry.subject?.instance)} · ${escape(entry.speed)}</p>
        <h3>Actions ${count(actions.length)}</h3>${actions.map(a => `<div>${escape(a.kind)} · ${escape(a.status)} ${when(a.at)}
        ${a.ticket ? ticketReference(ws,a.ticket) : ''}</div>`).join('')}` : ''}
      </section>
      <section><h3>What to look for</h3><p class="prose">${format(entry.reading)}</p></section>
      ${entry.changes ? `<section><h3>What this changes</h3><p class="prose">${format(entry.changes)}</p></section>` : ''}` : ''}
    </div><aside><section><h3>Readings ${count(observations.length)}</h3>
      ${readings(observations,format)}</section></aside></div>`
}

export const observers = {
  key:'observers', label:'Observers', capability:'notebook', fields:['observer','outcome','link'],
  sorts:[['reading','Last reading'],['asked','Asked'],['title','Question'],['observer','Observer'],['project','Project'],['state','Status']],
  columns:[['title','Question'],['state','Status'],['observer','Observer'],['reading','Last reading'],['asked','Asked']],
  controls:ws => {
    const rows = observers.items(ws)
    return [['observer','All observers',options(rows.map(r => r.observer)),'person'],
      ['outcome','All readings',options(rows.map(state)),'pulse'],
      ['link','All links',[['linked','Linked'],['unlinked','No ticket']],'link']]
  },
  load:loadObservers,
  problem:ws => {
    const problem = catalogProblem(ws,observers)
    const catalog = ws.catalogs.observers
    return problem || (!catalog.items.length && catalog.issue ? empty('No visible questions',catalog.issue,
      '<button class="secondary" data-action="settings">Settings</button>') : '')
  },
  items:ws => ws.catalogs.observers?.items || [],
  matches:(r,f) => (!f.observer || f.observer === r.observer) && (!f.outcome || f.outcome === state(r)) && (!f.link || f.link === r.link),
  search:r => [r.observer,state(r),r.entry?.reading,...(r.latest?.facts || [])],
  cells:r => `${badge('nofront',r.state)}<span>${escape(r.observer)}</span>${when(r.latest?.at)}${when(r.entry?.asked)}`,
  detail
}
