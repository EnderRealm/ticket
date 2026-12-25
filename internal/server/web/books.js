import {icon} from './icons.js'
import {catalogProblem, collect, resourceTop, ticketReference} from './resource.js'
import {badge, count, escape, idButton, prose, recordTitle, rowLink, statuses, title} from './ui.js'

const scope = id => id.split('/')[0]
const stages = [['empty','No members'],['pending','None finished'],['partial','In progress'],['finished','Finished'],['unknown','Unavailable']]
const sources = [['folio','Folio'],['shuttle','Shuttle']]
const progress = row => row.progress == null ? '—' : row.complete + '/' + row.total

export async function loadBooks(ws,read) {
  const catalog = await read('books')
  if (!Array.isArray(catalog.books)) throw new Error('Invalid book catalog.')
  const seen = new Set()
  const selected = catalog.books.filter(item => {
    if (!/^[\w-]+\/[\w-]+$/.test(item?.epic) || seen.has(item.epic)) throw new Error('Invalid or repeated book ID.')
    seen.add(item.epic)
    return ws.selection.has(scope(item.epic))
  })
  const items = await collect(selected,async item => {
    const epic = ws.records.get(item.epic)
    const row = {id:item.epic, project:scope(item.epic), ticket:item.epic,
      title:item.name || epic?.title || 'Untitled book', revision:item.revision,
      source:epic?.book_artifact ? 'folio' : 'shuttle', status:epic?.status || 'unavailable',
      progress:null, stage:'unknown', reference:'Book · revision ' + item.revision}
    try {
      const response = await read('books/' + item.epic)
      const book = response.book
      if (book?.epic !== item.epic || !Number.isInteger(item.revision) || book.revision !== item.revision ||
          response.as_of < catalog.as_of) throw new Error('The book changed after the catalog loaded. Refresh Books.')
      if (!Array.isArray(book.phases) || !Array.isArray(book.steps) || !book.phases.length) {
        throw new Error('The host has no document for this book.')
      }
      const steps = new Map(book.steps.map(step => [step.id,step]))
      if (steps.size !== book.steps.length || book.phases.some(p => !Array.isArray(p.steps))) {
        throw new Error('The document has ambiguous steps.')
      }
      row.book = book
      row.steps = steps
      const group = ws.members.get(item.epic)
      if (!group || !ws.data.complete) row.issue = 'Epic progress unavailable. The membership data is incomplete.'
      else {
        row.total = group.items.length
        row.complete = group.complete
        row.progress = epic.progress
        row.stage = epic.stage
        row.hidden = group.hidden
      }
    } catch (err) {
      if (err.kind === 'unauthenticated') throw err
      row.issue = err.message
    }
    return row
  })
  const unavailable = items.filter(row => row.issue).length
  return {items, issue:unavailable ? 'Incomplete books · ' + unavailable + '. Open a book to see why.' : ''}
}

function step(ws,row,key) {
  const placed = row.steps.get(key)
  if (!placed || !placed.ticket) return '<li>Step unavailable</li>'
  const t = ws.records.get(placed.ticket)
  if (!ws.selection.has(scope(placed.ticket))) return '<li>Step outside your selection</li>'
  if (!t) return '<li>Linked ticket unavailable</li>'
  return `<li>
    ${recordTitle(ws,t)}
    <div class="metadata">${idButton(t.id)}${badge(t.status)}
    ${t.parent !== row.ticket ? '<span>Outside epic · excluded from progress</span>' : ''}
    ${placed.kind ? escape(placed.kind) : ''}</div></li>`
}

function detail(panel,ws,row,{mobile}) {
  const epic = ws.records.get(row.id)
  const format = text => prose(text || '',ws.records,row.project)
  const book = row.book
  const note = book?.observed_note
  const author = typeof note === 'string' ? note : note?.text
  const source = row.source === 'folio' ?
    'Folio · ' + escape(epic.book_artifact) + (epic.book_revision ? ' · ' + escape(epic.book_revision) : '') :
    'Shuttle · ' + escape(ws.shuttle.name)
  panel.innerHTML = resourceTop(books,row,mobile) + `<div class="reader-grid"><div>
    <h2>${format(row.title)}</h2>
    <div class="metadata">${badge(row.status)} ${source}</div>
    ${ticketReference(ws,row.ticket)}
    ${row.issue ? `<p class="warning">${escape(row.issue)} <button data-action="retry">Refresh</button></p>` : ''}
    ${row.progress == null ? '' : `<section class="epic-progress">
      <h3>Selected epic members · ${progress(row)} finished</h3>
      ${row.total ? `<progress max="${row.total}" value="${row.complete}"></progress>` : ''}
      ${row.hidden ? '<p>Some members are outside your selection.</p>' : ''}
      <a href="${rowLink('epics',row.id)}">View epic ${icon('right',14)}</a>
    </section>`}
    ${book ? `<p class="prose">${format(book.blurb)}</p>
      ${book.phases.map((phase,i) => `<section class="book-phase"><h3>${i+1}. ${format(phase.name)}</h3>
        <p>${format(phase.goal)}</p><ol>${phase.steps.map(id => step(ws,row,id)).join('')}</ol></section>`).join('')}` : ''}
  </div>${book ? `<aside>
    ${author ? `<section><h3>Author’s note</h3><p class="prose">${format(author)}</p></section>` : ''}
    <section><h3>Exit criteria ${count(book.exit_criteria?.length || 0)}</h3>
      ${book.exit_criteria?.length ? `<ol>${book.exit_criteria.map(c => `<li>${format(c.criterion)}
        <p>${escape(c.outcome)} ${format(c.read)}</p></li>`).join('')}</ol>` : '<p>No exit criteria supplied.</p>'}
    </section>
    ${book.reading?.text ? `<section><h3>Observer reading</h3><p class="prose">${format(book.reading.text)}</p></section>` : ''}
    ${unplaced(ws, row)}
  </aside>` : ''}</div>`
}

function unplaced(ws,row) {
  const records = (row.book.not_placed || []).map(t => ws.records.get(t.id))
    .filter(t => t?.parent === row.ticket && ws.selection.has(t.project))
  return records.length ? `<section><h3>Not placed ${count(records.length)}</h3>
    ${records.map(t => ticketReference(ws,t.id)).join('')}</section>` : ''
}

export const books = {
  key:'books', capability:'books', label:'Books', fields:['source','stage','status'], direction:1,
  sorts:[['title','Book'],['project','Project'],['status','Status'],['progress','Progress'],['revision','Revision'],['source','Source']],
  columns:[['title','Book'],['status','Status'],['progress','Progress'],['source','Source'],['revision','Revision']],
  controls:() => [['source','All sources',sources,'folio'],['stage','All progress',stages,'epic'],
    ['status','All statuses',statuses.map(s => [s,title(s)]),'all']],
  load:loadBooks,
  problem:ws => catalogProblem(ws,books),
  items:ws => ws.catalogs.books?.items || [],
  matches:(r,f) => books.fields.every(key => !f[key] || r[key] === f[key]),
  search:r => [r.book?.blurb,...(r.book?.phases || []).map(p => p.name)],
  cells:r => `${badge(r.status)}<span>${progress(r)}</span><span>${title(r.source)}</span><small>${escape(r.revision)}</small>`,
  detail
}
