import {icon, mark} from './icons.js'
import {served, unavailable} from './shuttle.js'
import {button, control, empty, escape, idButton, projectName, prose, rowLink, stamp, ticketLink} from './ui.js'
import {heading, toolbarFrame} from './views.js'

export function resourceFilters(spec, params = new URLSearchParams()) {
  const read = key => params.get(key) || ''
  const extra = Object.fromEntries(spec.fields.map(field => [field, read(field)]))
  return {project:read('project'), query:read('query'), ...extra,
    sort:spec.sorts[0][0], direction:spec.direction || -1}
}

export function resourceToolbar(ws, spec, f) {
  const filters = spec.controls(ws, f).map(([key,label,items,glyph]) =>
    control(key,label,[['',label], ...items],f[key],glyph)).join('')
  return toolbarFrame(ws, spec.label.toLowerCase(), f, filters, spec.sorts, spec.universal)
}

export function resourceRows(ws, spec, f, board) {
  const terms = f.query.trim().toLowerCase().split(/\s+/)
  const rows = spec.items(ws,board,f).filter(row => {
    if (f.project && row.project !== f.project && !row.projects?.includes(f.project)) return false
    if (!spec.matches(row,f)) return false
    const search = [row.id, projectName(row.project), row.title, row.ticket,
      ...spec.search(row)].join(' ').toLowerCase()
    return terms.every(term => search.includes(term))
  })
  rows.sort((a,b) => {
    const x = a[f.sort], y = b[f.sort]
    if ((x == null) !== (y == null)) return x == null ? 1 : -1
    const result = typeof x === 'number' && typeof y === 'number' ? x-y : String(x).localeCompare(String(y))
    return result * f.direction || a.id.localeCompare(b.id)
  })
  return rows
}

export function resourceList(ws, spec, rows, f, selected) {
  return `<div class="panel scroll list ticket-list resource-list">
    <div class="columns resource-line">${spec.columns.map(([key,label]) => heading(f,key,label)).join('')}</div>
    ${rows.map(row => `<div class="record resource-line" data-id="${escape(row.id)}" ${row.id === selected ? 'aria-current="true"' : ''}>
      <a class="row-hit" href="${rowLink(spec.key,row.id)}" aria-label="Open ${escape(row.title)}"></a>
      <div class="subject">${mark(row.project)}<div>
        <div class="row-title">${prose(row.title,ws.records,row.project)}</div>
        <div class="ref">${row.ticket ? idButton(row.ticket) : escape(projectName(row.project))}${spec.ref?.(row) || ''}</div>
      </div></div>
      ${spec.cells(row)}
    </div>`).join('')}
  </div>`
}

export function resourceTop(spec, item, mobile) {
  return `<div class="reader-top">
    ${mobile ? button('dismiss','Back to list','left') : ''}
    <span class="resource-id">${escape(item.reference || item.id)}</span>
    ${button('resource-url','Copy link','link',rowLink(spec.key,item.id))}
    ${mobile ? '' : button('dismiss','Hide details','close')}
  </div>`
}

export function ticketReference(ws, id) {
  if (!id || !ws.selection.has(id.split('/')[0])) return '<p>Ticket outside the selected projects.</p>'
  return `<div class="related ticket-reference">${idButton(id)}
    ${ws.records.has(id) ? `<a href="${ticketLink(id)}">Open ticket ${icon('right',14)}</a>` : '<span>Ticket unavailable</span>'}
    ${ws.records.has(id) ? button('pad-edit','Add to Scratch pad','bookmark',id) : ''}</div>`
}

export const when = date => date ? `<time datetime="${escape(date)}">${stamp(date)}</time>` : '<span>—</span>'

export function shuttleProblem(ws, capability) {
  const data = ws.shuttle
  if (data.state === 'loading') return empty('Reading Shuttle…','Checking this host’s capabilities.')
  if (data.state === 'disabled') return empty('Shuttle is not configured','The Ticket server needs a Shuttle origin to load this view.')
  if (!data.host) return empty('Shuttle ' + data.state, data.issues[0] || 'Connect with your Shuttle token in Settings.',
    '<button class="secondary" data-action="settings">Settings</button>')
  if (!served(data,capability)) return empty('Unavailable on this host', unavailable(data,capability))
  return ''
}

export async function collect(rows, get) {
  const results = []
  let cursor = 0
  const worker = async () => {
    while (cursor < rows.length) {
      const i = cursor++
      results[i] = await get(rows[i])
    }
  }
  await Promise.all(Array.from({length:Math.min(4,rows.length)}, worker))
  return results.flat()
}

export function catalogProblem(ws, spec) {
  const issue = shuttleProblem(ws,spec.capability)
  if (issue) return issue
  const catalog = ws.catalogs[spec.key]
  if (!catalog || catalog.loading) return empty('Reading ' + spec.label.toLowerCase() + '…','Loading selected projects from Shuttle.')
  if (catalog.error) return empty(spec.label + ' unavailable',catalog.error,
    '<button class="secondary" data-action="retry">Retry</button>')
  return ''
}
