import {directory, matchesStatus, membership} from './directory.js'
import {projectName, terminal} from './ui.js'

export function workspace(data, {asOf = Date.now(), layout: saved, selected, later: deferred, groomed = new Set(), scratch} = {}) {
  if (!data?.snapshot || !Array.isArray(data.namespaces) || !Array.isArray(data.tickets) ||
      typeof data.complete !== 'boolean') {
    throw new Error('This server did not return a Weaver dashboard.')
  }
  const layout = directory(data.namespaces, saved, selected)
  const selection = new Set(layout.selected)
  const active = new Set(data.namespaces.filter(p => !layout.archived.includes(p)))
  const groups = layout.groups.map(({name, projects}) => ({name, projects: projects.filter(p => active.has(p))}))
  const projects = groups.flatMap(group => group.projects).filter(p => selection.has(p))
  const records = new Map()
  for (const row of data.tickets) {
    const ticket = row.ticket
    const project = ticket.id.split('/')[0]
    records.set(ticket.id, {
      ...ticket, project, parent: row.parent, blocked: Boolean(row.blocked), frontier: Boolean(row.frontier),
      hasCriteria: Boolean(row.has_criteria), testCount: row.test_count || 0, checks: row.checks || [], revision: row.revision,
      changed: ticket.updated || ticket.created
    })
  }
  const members = membership(records, selection)
  for (const [id, group] of members) {
    const t = records.get(id)
    t.progress = group.items.length ? group.complete / group.items.length : -1
    t.stage = t.progress < 0 ? 'empty' : t.progress === 1 ? 'finished' : t.progress ? 'partial' : 'pending'
  }
  const tickets = Array.from(records.values()).filter(t => selection.has(t.project))
  const later = new Set(deferred)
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
    if (kind === 'grooming' && groomed.has(key)) continue
    decisions.push({...ticket, kind, key, later: later.has(key)})
  }
  const ws = {data, asOf, layout, records, members, selection, projects, groups, tickets, decisions, later, groomed}
  setPad(ws, scratch)
  return ws
}

// Saved order belongs to the full pad. Reordering adopts the displayed
// order only in slots occupied by visible entries, preserving hidden ones.
export function reorder(entries, visible, id, target) {
  const ids = visible.map(t => t.id)
  const from = ids.indexOf(id), to = ids.indexOf(target)
  if (from < 0 || to < 0 || from === to) return entries
  ids.splice(from, 1)
  ids.splice(to, 0, id)
  const byID = new Map(entries.map(entry => [entry.id, entry]))
  const subset = new Set(ids)
  let index = 0
  return entries.map(entry => subset.has(entry.id) ? byID.get(ids[index++]) : entry)
}

export function padEntries(input) {
  const unique = new Map()
  for (const item of Array.isArray(input) ? input : []) {
    if (typeof item?.id === 'string' && typeof item.comment === 'string' && Number.isFinite(Date.parse(item.edited))) {
      unique.set(item.id, {id: item.id, comment: item.comment, edited: item.edited})
    }
  }
  return [...unique.values()]
}

export function setPad(ws, entries) {
  ws.scratch = padEntries(entries)
  ws.saved = ws.scratch.flatMap((entry, position) => {
    const t = ws.records.get(entry.id)
    return t && ws.selection.has(t.project) ? [{...t, ...entry, position}] : []
  })
}

export const initialFilters = page => ({
  project: '', query: '', parent: '', stage: '', checks: '', type: '', priority: '', status: page === 'tickets' ? 'current' : '',
  kind: '', sort: page === 'scratch' ? 'position' : page === 'tickets' ? 'changed' : 'priority', direction: page === 'tickets' ? -1 : 1
})

export function matches(t, query) {
  if (!query) return true
  const text = [t.id, t.title, projectName(t.project), t.question, t.comment, ...(t.tags || []), ...(t.checks || []).map(c => c.criterion + ' ' + c.instruction)].join(' ').toLowerCase()
  return query.toLowerCase().trim().split(/\s+/).every(word => text.includes(word))
}

function compare(a, b, field) {
  if (field === 'position') return a.position - b.position
  if (field === 'edited') return Date.parse(a.edited) - Date.parse(b.edited)
  if (field === 'progress') return a.progress - b.progress
  if (field === 'testCount') return a.testCount - b.testCount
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
  const source = inbox ? ws.decisions : page === 'scratch' ? ws.saved : ws.tickets
  const rows = source.filter(t => {
    if (page === 'epics' && (t.type !== 'epic' || (filters.stage && filters.stage !== t.stage))) return false
    if (filters.parent && (filters.parent !== t.parent || t.type === 'epic')) return false
    if (page === 'test' && (t.status !== 'testing' || (filters.checks && String(t.testCount) !== filters.checks))) return false
    if (filters.project && filters.project !== t.project) return false
    if (filters.priority && Number(filters.priority) !== t.priority) return false
    if (filters.type && filters.type !== t.type) return false
    if (inbox) {
      if (filters.status && (filters.status === 'later') !== t.later) return false
    } else if (!matchesStatus(t, filters.status, ws.asOf)) return false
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
