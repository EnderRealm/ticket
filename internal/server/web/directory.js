import {terminal} from './ui.js'

const defaults = [
  {name: 'Weaver', projects: ['ticket', 'warp', 'loom', 'weft']},
  {name: 'Operations', projects: ['shuttle', 'ghostwheel', 'storage']},
  {name: 'Ungrouped', projects: ['_root', 'village2', 'snag']}
]

export const metricFilters = [
  ['frontier', 'On frontier'], ['blocked', 'Blocked'], ['opened', 'Opened in 7 days'],
  ['finished', 'Closed in 7 days'], ['unfinished', 'Unfinished']
]

// Keep temporarily missing namespaces in their slots. A partial read must
// not discard a group, selection or size on the next preference change.
export function directory(namespaces, saved, selected) {
  const valid = Array.isArray(saved?.groups) && saved.groups.length &&
    saved.groups.every(g => typeof g?.name === 'string' && Array.isArray(g.projects))
  const groups = structuredClone(valid ? saved.groups : defaults)
  const assigned = new Set()
  for (const group of groups) {
    group.projects = group.projects.filter(p => {
      if (typeof p !== 'string' || assigned.has(p)) return false
      assigned.add(p)
      return true
    })
  }
  for (const p of namespaces) {
    if (!assigned.has(p)) groups.at(-1).projects.push(p)
  }
  const selection = Array.isArray(saved?.selected) ? saved.selected : selected
  const archived = new Set(Array.isArray(saved?.archived) ? saved.archived : [])
  return {
    groups, archived: Array.from(archived),
    selected: (Array.isArray(selection) ? selection : defaults.flatMap(g => g.projects)).filter(p => !archived.has(p)),
    sizes: Object.fromEntries(Object.entries(saved?.sizes || {}).filter(([, size]) => ['large', 'compact'].includes(size)))
  }
}

export function move(layout, project, group, target = '', after = false) {
  const from = layout.groups.find(g => g.projects.includes(project))
  const to = layout.groups[group]
  if (!from || !to || target === project || (target && !to.projects.includes(target))) return
  from.projects.splice(from.projects.indexOf(project), 1)
  const index = target ? to.projects.indexOf(target) + Number(after) : to.projects.length
  to.projects.splice(index, 0, project)
}

export function pin(layout, project, selected) {
  layout.selected = layout.selected.filter(p => p !== project)
  if (selected && !layout.archived.includes(project)) layout.selected.push(project)
}

export function archive(layout, project, hide) {
  layout.archived = layout.archived.filter(p => p !== project)
  if (hide) {
    layout.archived.push(project)
    pin(layout, project, false)
  }
}

export function matchesStatus(t, status, asOf) {
  const thisWeek = field => {
    const at = Date.parse(field)
    return at > asOf - 7 * 86400000 && at <= asOf
  }
  switch (status) {
    case '': return true
    case 'current': return !terminal(t) || thisWeek(t.closed)
    case 'unfinished': return !terminal(t)
    case 'frontier': return t.frontier
    case 'blocked': return t.blocked
    case 'opened': return thisWeek(t.created)
    case 'finished': return t.status === 'done' && thisWeek(t.closed)
    default: return t.status === status
  }
}

// Only the server's qualified, resolved parent is membership. Keep hidden
// children outside every numerator, denominator and drill-down.
export function membership(records, selection) {
  const members = new Map()
  for (const t of records.values()) {
    if (t.type === 'epic') members.set(t.id, {items: [], complete: 0, hidden: false})
  }
  for (const t of records.values()) {
    const group = members.get(t.parent)
    if (!group || t.type === 'epic') continue
    if (!selection.has(t.project)) group.hidden = true
    else {
      group.items.push(t)
      if (terminal(t)) group.complete++
    }
  }
  return members
}

export function summaries(ws) {
  const projects = new Map(ws.data.namespaces.map(p => [p, []]))
  const members = ws.members || membership(ws.records, ws.selection)
  for (const t of ws.records.values()) projects.get(t.project)?.push(t)
  const out = new Map()
  for (const [p, items] of projects) {
    const total = status => items.filter(t => matchesStatus(t, status, ws.asOf)).length
    const frontier = items.filter(t => t.frontier).sort((a, b) => a.priority - b.priority || a.id.localeCompare(b.id))
    const epics = items.filter(t => t.type === 'epic' && !terminal(t)).sort((a, b) => b.changed.localeCompare(a.changed))
    const children = members.get(epics[0]?.id)
    const blocked = total('blocked')
    out.set(p, {
      project: p, status: frontier.length ? 'frontier' : blocked ? 'blocked' : 'nofront',
      backlog: total('backlog'), ready: total('ready'), testing: total('testing'),
      opened: total('opened'), finished: total('finished'), unfinished: total('unfinished'), blocked,
      frontier: frontier.length, next: frontier[0], epics: epics.length, epic: epics[0],
      members: children?.items.length || 0, complete: children?.complete || 0
    })
  }
  return out
}

export function percent(n, d) {
  return d ? (100 * n / d).toLocaleString('en-US', {maximumFractionDigits: 1}) + '%' : '—'
}
