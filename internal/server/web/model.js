import {readLocal, saveLocal} from './client.js'
import {projectName, terminal} from './ui.js'

const defaults = [
  ['Weaver', ['ticket', 'warp', 'loom', 'weft']],
  ['Operations', ['shuttle', 'ghostwheel', 'storage']],
  ['Ungrouped', ['_root', 'village2', 'snag']]
]

export function workspace(data) {
  if (!data?.snapshot || !Array.isArray(data.namespaces) || !Array.isArray(data.tickets) ||
      typeof data.complete !== 'boolean') {
    throw new Error('This server did not return a Weaver dashboard.')
  }
  const names = new Set(data.namespaces)
  const groups = defaults.map(([name, projects]) => ({
    name, projects: projects.filter(project => names.has(project))
  }))
  const available = groups.flatMap(group => group.projects)
  const chosen = readLocal('selected', available)
  const selection = new Set(Array.isArray(chosen) ? chosen : available)
  const projects = data.namespaces.filter(p => selection.has(p))
  const records = new Map()
  for (const row of data.tickets) {
    const ticket = row.ticket
    const project = ticket.id.split('/')[0]
    records.set(ticket.id, {
      ...ticket, project, parent: row.parent, blocked: Boolean(row.blocked), frontier: Boolean(row.frontier),
      hasCriteria: Boolean(row.has_criteria), testCount: row.test_count || 0, revision: row.revision,
      changed: ticket.updated || ticket.created
    })
  }
  const tickets = Array.from(records.values()).filter(t => selection.has(t.project))
  const later = new Set(readLocal('later', []))
  const decisions = []
  for (const ticket of tickets) {
    if (terminal(ticket) || ticket.type === 'epic') continue
    let kind
    if (ticket.question?.trim()) kind = 'answer'
    else if (ticket.status === 'testing') kind = 'test'
    else if (ticket.hasCriteria && ['ready', 'backlog'].includes(ticket.status) &&
             ticket.workflow_kind !== 'generic' && !ticket.claim?.live) kind = 'grooming'
    if (!kind) continue
    const key = [kind, ticket.id, ticket.revision].join('|')
    decisions.push({...ticket, kind, key, later: later.has(key)})
  }
  for (const p of projects) {
    if (!available.includes(p)) groups.at(-1).projects.push(p)
  }
  return {data, records, selection, projects, groups, tickets, decisions, later}
}

export function choose(ws, project, selected) {
  if (!ws.data.namespaces.includes(project)) return
  if (selected) ws.selection.add(project)
  else ws.selection.delete(project)
  saveLocal('selected', Array.from(ws.selection))
}

export const initialFilters = page => ({
  project: '', query: '', type: '', priority: '', status: page === 'tickets' ? 'current' : '',
  kind: '', sort: page === 'tickets' ? 'changed' : 'priority', direction: page === 'tickets' ? -1 : 1
})

export function matches(t, query) {
  const text = [t.id, t.title, projectName(t.project), t.question, ...(t.tags || [])].join(' ').toLowerCase()
  return query.toLowerCase().trim().split(/\s+/).every(word => text.includes(word))
}

function compare(a, b, field) {
  if (field === 'priority') return a.priority - b.priority
  if (field === 'kind') {
    const kinds = ['answer', 'test', 'report', 'grooming']
    return kinds.indexOf(a.kind) - kinds.indexOf(b.kind)
  }
  if (field === 'age') return Date.parse(b.changed) - Date.parse(a.changed)
  if (field === 'changed') return Date.parse(a.changed) - Date.parse(b.changed)
  return String(a[field]).localeCompare(String(b[field]))
}

export function filtered(ws, page, filters) {
  const inbox = page === 'inbox'
  const source = inbox ? ws.decisions : ws.tickets
  const rows = source.filter(t => {
    if (filters.project && filters.project !== t.project) return false
    if (filters.priority && Number(filters.priority) !== t.priority) return false
    if (filters.type && filters.type !== t.type) return false
    if (inbox) {
      if (filters.status && (filters.status === 'later') !== t.later) return false
    } else if (filters.status === 'current') {
      if (terminal(t) && !(Date.parse(t.closed) > Date.now() - 7 * 86400000)) return false
    } else if (filters.status && t.status !== filters.status) return false
    return matches(t, filters.query)
  })
  const total = rows.length
  const result = rows.filter(t => !filters.kind || t.kind === filters.kind)
  result.sort((a, b) => {
    if (inbox && a.later !== b.later) return a.later ? 1 : -1
    if (inbox && filters.sort === 'priority' && (a.kind === 'answer') !== (b.kind === 'answer')) {
      return a.kind === 'answer' ? -1 : 1
    }
    const order = compare(a, b, filters.sort) * filters.direction
    return order || (inbox && (compare(a, b, 'kind') || compare(a, b, 'changed'))) || a.id.localeCompare(b.id)
  })
  return {total, result, amount: kind => rows.filter(t => t.kind === kind).length}
}
