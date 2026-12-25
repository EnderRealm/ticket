import {icon, mark} from './icons.js'
import {metricFilters} from './directory.js'
import {typeLabel} from './reader.js'
import {projectRail} from './projects.js'
import {age, badge, button, control, count, empty, escape, idButton, priority, projectName, prose, rowLink, stamp, statuses, title} from './ui.js'

export function rail(ws, page) {
  const tabs = [
    ['inbox', 'inbox', 'Inbox', ws?.decisions.length],
    ['projects', 'grid', 'Projects'],
    ['activity', 'chart', 'Activity'],
    ['scratch', 'bookmark', 'Scratch pad', ws?.saved.length],
    ['Planning'],
    ['tickets', 'ticket', 'Tickets'],
    ['epics', 'epic', 'Epics'],
    ['books', 'folio', 'Books'],
    ['Execution'],
    ['runs', 'run', 'Runs', ws?.jobs.attention],
    ['sessions', 'terminal', 'Sessions'],
    ['Quality'],
    ['test', 'lab', 'Test', ws?.tickets.filter(t => t.status === 'testing').length],
    ['observers', 'pulse', 'Observers'],
    ['knowledge', 'bulb', 'Knowledge'],
    ['Operations'],
    ['metrics', 'bars', 'Metrics']
  ]
  const nav = tabs.map(([key, glyph, label, size]) => !glyph ? `<span class="rail-section">${key}</span>` :
    `<a href="#${key}" title="${label}" ${key === page ? 'aria-current="page"' : ''}>
      ${icon(glyph, 18)}<span>${label}</span>${size ? count(size) : ''}</a>`).join('')
  return `<nav aria-label="Main navigation">${nav}</nav>${projectRail(ws)}`
}

const kinds = {answer: ['Answer', 'reply'], test: ['Test', 'lab'], grooming: ['Grooming', 'list']}
const sortLabels = {
  priority: 'Priority', title: 'Title', id: 'ID', project: 'Project', changed: 'Updated',
  position: 'Manual order', edited: 'Comment edited', progress: 'Progress', age: 'Waiting', testCount: 'Checks', kind: 'Decision', status: 'Status', type: 'Type'
}

export function toolbar(ws, page, f) {
  const inbox = page === 'inbox'
  const testing = page === 'test'
  const epics = page === 'epics'
  const stages = [['','All progress'], ['empty','No selected members'], ['pending','None finished'],
    ['partial','Partly finished'], ['finished','All finished']]
  const states = inbox ? [['', 'All pending'], ['now', 'Up next'], ['later', 'Later']] :
    [['current', 'Active + recent'], ['', 'All statuses'], ...statuses.map(s => [s, title(s)]), ...metricFilters]
  const sorts = page === 'scratch' ? ['position','edited','title','project','status','priority','id'] :
    epics ? ['priority','progress','status','project','title','id','changed'] :
    testing ? ['priority','title','project','id','testCount','type','changed'] : inbox ? ['priority', 'project', 'kind', 'age', 'title'] : ['changed', 'priority', 'status', 'project', 'title', 'id', 'type']
  const types = [['', 'All types'], ['feature', 'Features'], ['bug', 'Bugs']]
  if (!inbox) types.push(['epic', 'Epics'])
  const priorities = [['', 'All priorities'], ...[0, 1, 2, 3, 4].map(i => [String(i), 'P' + i])]
  const stepCounts = testing && [...new Set(ws.tickets.filter(t => t.status === 'testing').map(t => t.testCount))]
    .sort((a,b) => a-b).map(n => [String(n), n + (n === 1 ? ' check' : ' checks')])
  return toolbarFrame(ws, title(page).toLowerCase(), f, `
      ${testing ? control('checks', 'Check count', [['','All checks'], ...stepCounts], f.checks, 'lab') : control('status', inbox ? 'Queue' : 'Status', states, f.status, inbox ? 'inbox' : 'all')}
      ${epics ? control('stage', 'Progress', stages, f.stage, 'epic') : control('type', 'Ticket type', types, f.type, 'feature')}
      ${control('priority', 'Priority', priorities, f.priority, 'priority')}`, sorts.map(key => [key, sortLabels[key]]))
}

export function toolbarFrame(ws, label, f, filters, options, universal = false) {
  const projectOptions = [['', 'All selected'], ...(universal ? [['universal','Universal']] : []), ...ws.projects.map(p => [p, projectName(p)])]
  return `<div class="toolbar">
    ${control('project', 'Project', projectOptions, f.project, 'folder')}
    <label class="query">${icon('search')}<input id="query" type="search" autocomplete="off"
      placeholder="Search ${label}" aria-label="Search ${label}" value="${escape(f.query)}"></label>
    <button type="button" class="square filter-toggle" data-action="filters" aria-expanded="false" aria-label="Filters and sorting">${icon('filter')}</button>
    <div class="filters">
      ${filters}
      <div class="sort">
        ${control('sort', 'Sort by', options, f.sort, 'sort')}
        ${button('direction', f.direction > 0 ? 'Sort descending' : 'Sort ascending', f.direction > 0 ? 'up' : 'down')}
      </div>
      ${button('reset', 'Reset filters', 'refresh')}
    </div></div>`
}

export function heading(f, key, label = sortLabels[key]) {
  const direction = f.direction === 1 ? 'asc' : 'desc'
  const arrow = f.sort === key ? icon(direction, 14) : ''
  const order = f.sort === key ? (f.direction === 1 ? ', ascending' : ', descending') : ''
  return `<button class="col-${key}" data-action="sort" data-value="${key}"
    aria-label="Sort by ${label}${order}">${label}${arrow}</button>`
}

function subject(ws, ticket, text) {
  return `<div class="subject">${mark(ticket.project)}<div>
    <div class="row-title">${prose(text, ws.records, ticket.project)}</div>
    <div class="ref">${idButton(ticket.id)}</div></div></div>`
}

function opener(ticket, page = 'tickets') {
  return `<a class="row-hit" href="${rowLink(page, ticket.id)}" aria-label="Open ${escape(ticket.title)}"></a>`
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
      return `<div class="record inbox-line" draggable="true" data-id="${escape(t.id)}">
        ${opener(t)}${subject(ws, t, t.kind === 'answer' ? t.question : t.title)}
        <div class="decision ${t.kind}"><span>${icon(glyph, 14)}${kind}</span><small>${detail}</small></div>
        ${priority(t)}<time title="${stamp(t.changed)}">${age(t.changed)}</time>
        ${button('later', t.later ? 'Return to priority order' : 'Move to end of inbox', t.later ? 'undo' : 'postpone', t.key)}
        ${icon('right', 14)}</div>`
    }).join('')}
  </div>`
}

export function memberScope(ws, filters) {
  if (!filters.parent) return ''
  return `<div class="member-scope">Members of <a href="${rowLink('epics', filters.parent)}">${escape(ws.records.get(filters.parent).title)}</a>
    ${idButton(filters.parent)}${button('clear-parent', 'Clear epic filter', 'close')}</div>`
}

function progress(group) {
  const total = group.items.length
  const value = total ? Math.round(group.complete / total * 100) : 0
  return `<span class="member-progress" title="${group.complete} of ${total} selected members finished">
    <span class="track"><i style="width:${value}%"></i></span>${group.complete}/${total}</span>`
}

export function tickets(ws, rows, filters, selected, page) {
  const epics = page === 'epics'
  const testing = page === 'test'
  return `<div class="panel scroll list ticket-list${filters.project ? ' single' : ''}${epics ? ' epic-list' : ''}">
    <div class="columns ticket-line">
      ${heading(filters, 'id')}${heading(filters, 'title', epics ? 'Epic' : 'Ticket')}${heading(filters, testing ? 'testCount' : 'status')}
      ${heading(filters, 'priority')}${heading(filters, epics ? 'progress' : 'type')}${heading(filters, 'changed')}
    </div>
    ${rows.map(t => `<div class="record ticket-line" draggable="true" data-id="${escape(t.id)}" ${t.id === selected ? 'aria-current="true"' : ''}>
      ${opener(t, page)}<span class="col-id">${idButton(t.id)}</span>${subject(ws, t, t.title)}
      ${testing ? `<span class="test">${t.testCount ? t.testCount + (t.testCount === 1 ? ' check' : ' checks') : 'No steps'}</span>` : badge(t.status)}${priority(t)}${epics ? progress(ws.members.get(t.id)) : typeLabel(t.type)}
      <time title="${stamp(t.changed)}">${new Date(t.changed).toLocaleDateString(undefined, {month:'short', day:'numeric'})}</time>
    </div>`).join('')}
  </div>`
}

export function noMatches(ws, page) {
  if (!ws.projects.length) return empty('Choose projects', 'Select the projects to include here.',
    '<a href="#projects" class="primary">View projects</a>')
  if (!ws.data.complete) return empty('No matches in this partial view', 'Some tickets could not be read. Refresh to try again.')
  if (page === 'inbox' && !ws.decisions.length) return empty('Inbox clear', 'No ticket decisions are waiting in your selected projects.')
  if (page === 'test' && !ws.tickets.some(t => t.status === 'testing')) return empty('Testing queue clear', 'No selected tickets are waiting for tests.')
  if (page === 'epics' && !ws.tickets.some(t => t.type === 'epic')) return empty('No epics', 'No selected projects have epics.')
  if (page === 'tickets' && !ws.tickets.length) return empty('No tickets', 'There are no tickets in your selected projects.')
  return empty('No matching ' + (page === 'inbox' ? 'decisions' : page === 'test' ? 'tests' : page === 'epics' ? 'epics' : 'tickets'), 'Change the project, search or filters.',
    '<button class="secondary" data-action="reset">Reset filters</button>')
}
