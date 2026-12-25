import {icon, mark} from './icons.js'
import {age, badge, button, control, count, empty, escape, idButton, priority, projectName, prose, stamp, statuses, ticketLink, title} from './ui.js'

export function rail(ws, page) {
  const tabs = [
    ['inbox', 'inbox', 'Inbox', ws?.decisions.length],
    ['projects', 'grid', 'Projects'],
    ['tickets', 'ticket', 'Tickets']
  ]
  const nav = tabs.map(([key, glyph, label, size]) =>
    `<a href="#${key}" title="${label}" ${key === page ? 'aria-current="page"' : ''}>
      ${icon(glyph, 18)}<span>${label}</span>${size ? count(size) : ''}</a>`).join('')
  const groups = ws?.groups.map(group => {
    const projects = group.projects.filter(p => ws.selection.has(p))
    if (!projects.length) return ''
    return `<details open class="rail-group"><summary>${icon('folder', 14)}${escape(group.name)} ${count(projects.length)}</summary>
      ${projects.map(project => `<a href="#tickets?project=${encodeURIComponent(project)}">${mark(project)}${escape(projectName(project))}</a>`).join('')}
    </details>`
  }).join('') || ''
  return `<nav aria-label="Main navigation">${nav}</nav>
    <section class="rail-projects"><div><strong>Projects</strong>${button('manage', 'Manage projects', 'manage')}</div>
      ${groups || '<a href="#projects">Choose projects</a>'}</section>`
}

export function selection(ws, query = '') {
  return ws.data.namespaces.filter(p => projectName(p).toLowerCase().includes(query.toLowerCase()))
    .map(p => `<label class="project-option">${mark(p)}${escape(projectName(p))}
      <input type="checkbox" name="selected" value="${escape(p)}" ${ws.selection.has(p) ? 'checked' : ''}></label>`)
    .join('') || '<p>No matching projects.</p>'
}

export function projects(ws) {
  return `<div class="page-title"><h1>Projects ${count(ws.data.namespaces.length)}</h1></div>
    <div class="panel scroll chooser"><h2>Selected projects</h2>
    <p>Choose the projects that appear in your workspace.</p>${selection(ws)}</div>`
}

const kinds = {answer: ['Answer', 'reply'], test: ['Test', 'lab'], grooming: ['Grooming', 'list']}
const sortLabels = {
  priority: 'Priority', title: 'Title', id: 'ID', project: 'Project', changed: 'Updated',
  age: 'Waiting', kind: 'Decision', status: 'Status', type: 'Type'
}

export function toolbar(ws, page, f) {
  const inbox = page === 'inbox'
  const projectOptions = [['', 'All selected'], ...ws.projects.map(p => [p, projectName(p)])]
  const states = inbox ? [['', 'All pending'], ['now', 'Up next'], ['later', 'Later']] :
    [['current', 'Active + recent'], ['', 'All statuses'], ...statuses.map(s => [s, title(s)])]
  const sorts = inbox ? ['priority', 'project', 'kind', 'age', 'title'] : ['changed', 'priority', 'status', 'project', 'title', 'id', 'type']
  const types = [['', 'All types'], ['feature', 'Features'], ['bug', 'Bugs']]
  if (!inbox) types.push(['epic', 'Epics'])
  const priorities = [['', 'All priorities'], ...[0, 1, 2, 3, 4].map(i => [String(i), 'P' + i])]
  return `<div class="toolbar">
    ${control('project', 'Project', projectOptions, f.project, 'folder')}
    <label class="query">${icon('search')}<input id="query" type="search" autocomplete="off"
      placeholder="Search ${page}" aria-label="Search ${page}" value="${escape(f.query)}"></label>
    <button type="button" class="square filter-toggle" data-action="filters" aria-expanded="false" aria-label="Filters and sorting">${icon('filter')}</button>
    <div class="filters">
      ${control('status', inbox ? 'Queue' : 'Status', states, f.status, inbox ? 'inbox' : 'all')}
      ${control('type', 'Ticket type', types, f.type, 'feature')}
      ${control('priority', 'Priority', priorities, f.priority, 'priority')}
      <div class="sort">
        ${control('sort', 'Sort by', sorts.map(key => [key, sortLabels[key]]), f.sort, 'sort')}
        ${button('direction', f.direction > 0 ? 'Sort descending' : 'Sort ascending', f.direction > 0 ? 'up' : 'down')}
      </div>
      ${button('reset', 'Reset filters', 'refresh')}
    </div></div>`
}

function heading(f, key, label = sortLabels[key]) {
  const direction = f.direction === 1 ? 'asc' : 'desc'
  const arrow = f.sort === key ? icon(direction, 14) : ''
  return `<button class="col-${key}" data-action="sort" data-value="${key}">${label}${arrow}</button>`
}

function subject(ws, ticket, text) {
  return `<div class="subject">${mark(ticket.project)}<div>
    <div class="row-title">${prose(text, ws.records, ticket.project)}</div>
    <div class="ref">${idButton(ticket.id)}</div></div></div>`
}

function opener(ticket) {
  return `<a class="row-hit" href="${ticketLink(ticket.id)}" aria-label="Open ${escape(ticket.title)}"></a>`
}

export function inboxTabs(rows, filters) {
  return `<div class="tabs">${[['', ['All']], ...Object.entries(kinds)].map(([key, [label]]) =>
    `<button data-action="kind" data-value="${key}" aria-pressed="${filters.kind === key}">
      ${key ? label + (key === 'grooming' ? '' : 's') : label} ${count(key ? rows.amount(key) : rows.total)}</button>`
  ).join('')}</div>`
}

export function inbox(ws, rows, filters) {
  return `<div class="panel scroll list inbox-list">
    <div class="columns inbox-line">
      ${heading(filters, 'title', 'Work')}${heading(filters, 'kind')}${heading(filters, 'priority')}
      ${heading(filters, 'age')}<span>Later</span><span></span>
    </div>
    ${rows.map(t => {
      const [kind, glyph] = kinds[t.kind]
      const detail = t.kind === 'test' ? t.testCount + (t.testCount === 1 ? ' check' : ' checks') :
        t.kind === 'answer' ? 'Needs input' : title(t.status)
      return `<div class="record inbox-line" data-id="${escape(t.id)}">
        ${opener(t)}${subject(ws, t, t.kind === 'answer' ? t.question : t.title)}
        <div class="decision ${t.kind}"><span>${icon(glyph, 14)}${kind}</span><small>${detail}</small></div>
        ${priority(t)}<time title="${stamp(t.changed)}">${age(t.changed)}</time>
        ${button('later', t.later ? 'Return to priority order' : 'Move to end of inbox', t.later ? 'undo' : 'postpone', t.key)}
        ${icon('right', 14)}</div>`
    }).join('')}
  </div>`
}

export function tickets(ws, rows, filters, selected) {
  return `<div class="panel scroll list ticket-list">
    <div class="columns ticket-line">
      ${heading(filters, 'title', 'Ticket')}${heading(filters, 'id')}${heading(filters, 'status')}
      ${heading(filters, 'priority')}${heading(filters, 'changed')}
    </div>
    ${rows.map(t => `<div class="record ticket-line" data-id="${escape(t.id)}" ${t.id === selected ? 'aria-current="true"' : ''}>
      ${opener(t)}${subject(ws, t, t.title)}<span class="col-id">${idButton(t.id)}</span>
      ${badge(t.status)}${priority(t)}<time title="${stamp(t.changed)}">${age(t.changed)}</time>
    </div>`).join('')}
  </div>`
}

export function detail(ws, t, record) {
  const section = (heading, value) => value ? `<section><h3>${heading}</h3>
    <div class="prose">${prose(value.trim(), ws.records, t.project)}</div></section>` : ''
  const info = `<div class="reader-top">${idButton(t.id)}
      ${button('url', 'Copy ticket link', 'link', t.id)}${button('dismiss', 'Close details', 'close')}</div>
    <h2>${prose(t.title, ws.records, t.project)}</h2>
    <div class="metadata">${badge(t.status)}${t.blocked ? badge('blocked') : t.frontier ? badge('frontier','On frontier') : ''}
      ${priority(t)} · ${escape(title(t.type))} · ${stamp(t.changed)}</div>`
  if (!record) return info + '<p role="status">Loading ticket…</p>'
  const links = (heading, ids) => {
    const visible = ids.map(id => ws.records.get(id)).filter(x => x && ws.selection.has(x.project))
    if (!visible.length) return ''
    return `<section><h3>${heading}</h3>${visible.map(item =>
      `<div class="related"><a href="${ticketLink(item.id)}">${escape(item.title)}</a>${idButton(item.id)}</div>`).join('')}</section>`
  }
  const qualify = ref => ref.includes('/') ? ref : t.project + '/' + ref
  return info + section('Question', record.question) + section('Waiting on', record.waiting_on) +
    section('Description', record.description) + section('Design', record.design) +
    section('Acceptance criteria', record.acceptance_criteria) + section('Test results', record.test_results) +
    links('Parent epic', t.parent ? [t.parent] : []) +
    links('Members', t.type === 'epic' ? ws.tickets.filter(x => x.parent === t.id).map(x => x.id) : []) +
    links('Dependencies', record.deps.map(qualify)) + links('Linked tickets', record.links.map(qualify)) +
    (record.notes || []).map(n => section(stamp(n.timestamp), n.text)).join('')
}

export function noMatches(ws, page) {
  if (!ws.projects.length) return empty('Choose projects', 'Select the projects to include here.',
    '<a href="#projects" class="primary">View projects</a>')
  if (!ws.data.complete) return empty('No matches in this partial view', 'Some tickets could not be read. Refresh to try again.')
  if (page === 'inbox' && !ws.decisions.length) return empty('Inbox clear', 'No ticket decisions are waiting in your selected projects.')
  if (page === 'tickets' && !ws.tickets.length) return empty('No tickets', 'There are no tickets in your selected projects.')
  return empty('No matching ' + (page === 'tickets' ? 'tickets' : 'decisions'), 'Change the project, search or filters.',
    '<button class="secondary" data-action="reset">Reset filters</button>')
}
