import {archive, move, percent, pin, summaries} from './directory.js'
import {icon, mark} from './icons.js'
import {jobSummary} from './runs.js'
import {bindDrag} from './project-drag.js'
import {$, button, count, empty, escape, modal, priority, projectName, recordTitle, rowLink, toast} from './ui.js'

const sizes = [['auto', 'Auto'], ['compact', 'Compact'], ['large', 'Large']]
const metrics = [['backlog', 'Backlog'], ['ready', 'Ready'], ['testing', 'Needs testing']]
const states = {frontier: 'Ready', blocked: 'Blocked', nofront: 'No frontier'}
const folded = {grid: new Set(), rail: new Set()}
const groupLabel = (group, i, last, n) => `<span class="group-label">
  ${icon('down', 14)}${icon(i === last ? 'grid' : 'folder', 16)}
  <span>${escape(group.name)}</span>${count(n)}</span>`

function grip(p) {
  return `<button data-action="project-options" data-value="${escape(p)}" class="grip"
    aria-label="Move or resize ${escape(projectName(p))}" title="Drag, move or resize">${icon('handle')}</button>`
}

function groupFrame(ws, i, view, items, contents) {
  const group = ws.groups[i]
  const last = ws.groups.length - 1
  const rail = view === 'rail'
  const menu = i === last ? '' : button('project-group', 'Edit ' + group.name, 'dots', String(i))
  return `<section class="${view}-group" data-group="${i}">
    <div class="group-head"><button data-action="project-fold" aria-expanded="${!folded[view].has(group.name)}"
      data-value="${view}">${groupLabel(group, i, last, items.length)}</button>${menu}</div>
    <div class="${rail ? 'rail-items' : 'project-grid'}" ${folded[view].has(group.name) ? 'hidden' : ''}>
      ${contents || '<div class="drop-empty">Drop projects here</div>'}
    </div></section>`
}

export function projectRail(ws) {
  if (!ws) return ''
  return `<section class="rail-projects"><div class="rail-caption"><strong>Projects</strong>
    ${button('project-manage', 'Manage projects', 'manage')}${button('project-find', 'Find a selected project', 'search')}</div>
    <input id="find-project" type="search" autocomplete="off" aria-label="Find a selected project" placeholder="Find a project" hidden>
    <div class="rail-groups">${ws.groups.map((group, i) => {
      const items = group.projects.filter(p => ws.selection.has(p))
      const contents = items.map(p => `<div data-project="${escape(p)}" class="rail-project">
        ${grip(p)}<a href="#tickets?project=${encodeURIComponent(p)}" draggable="false">${mark(p)}${escape(projectName(p))}</a></div>`).join('')
      return groupFrame(ws, i, 'rail', items, contents)
    }).join('')}</div>
    <button data-action="project-new" class="new-group">${icon('newGroup')}New group</button></section>`
}

function drill(p, status = '') {
  return '#tickets?project=' + encodeURIComponent(p) + '&amp;status=' + status
}

function highlights(g, ws) {
  const epic = g.epic
  const progress = g.members ? percent(g.complete, g.members) : '0%'
  const fallback = g.blocked ? ['blocked', 'View blocked tickets'] : g.testing ?
    ['testing', 'Review tickets awaiting tests'] : g.backlog ? ['backlog', 'Review backlog'] : ['', 'View tickets']
  return `<div class="highlights">
    <section><a href="${epic ? rowLink('epics', epic.id) : '#epics?project=' + encodeURIComponent(g.project)}">
      ${icon('epic')}Active epics ${count(g.epics)} ${icon('right', 14)}</a>
      ${epic ? `<div class="highlight-title">${recordTitle(ws, epic, 'epics')}</div>
        <div class="progress"><span class="track"><i style="width:${progress}"></i></span>${g.complete} of ${g.members} selected children finished</div>`
        : '<p>No active epics</p>'}</section>
    <section><a href="${drill(g.project, g.next ? 'frontier' : fallback[0])}">
      ${icon(g.next ? 'ready' : 'nofront')}${g.next ? 'Frontier ' + count(g.frontier) + priority(g.next) : 'No frontier'} ${icon('right', 14)}</a>
      <div class="highlight-title next">${g.next ?
        recordTitle(ws, g.next) :
        `<a href="${drill(g.project, fallback[0])}">${fallback[1]}</a>`}</div></section>
  </div>`
}

function velocity(g, closed) {
  const key = closed ? 'finished' : 'opened'
  const base = closed ? g.backlog : g.finished
  const length = 100 * g[key] / Math.max(1, g.finished, g.opened)
  const label = closed ? 'Closed' : 'Opened'
  const vs = closed ? 'backlog' : 'closed'
  return `<div class="velocity">
    <a href="${drill(g.project, key)}"><span>${label}</span><b>${g[key]}</b>
      <span class="track ${key}"><i style="width:${length}%"></i></span></a>
    <button data-action="project-velocity" data-value="${escape(g.project)}" title="${label} / ${vs} · ${g[key]} ÷ ${base}">
      vs ${vs}<b>${percent(g[key], base)}</b></button>
  </div>`
}

function card(ws, g) {
  const p = g.project
  const key = escape(p)
  const chosen = ws.selection.has(p)
  const size = ws.layout.sizes[p] || 'auto'
  const state = states[g.status]
  const stateLink = g.status === 'nofront' ? 'unfinished' : g.status
  const name = escape(projectName(p))
  const jobs = ws.jobs?.all.filter(row => row.project === p) || []
  return `<article class="panel project-card" aria-label="${name}" data-project="${key}" data-size="${size}">
    <div class="card-head">${grip(p)}
      <h2><a href="${drill(p)}" title="${name}" draggable="false">${mark(p)}<span>${name}</span></a></h2>
      <a href="${drill(p, stateLink)}" class="availability ${g.status}">
        ${icon(g.status === 'frontier' ? 'ready' : g.status, 14)}${state}</a>
      <button class="pin" data-action="project-pin" data-value="${key}" aria-pressed="${chosen}"
        title="${chosen ? 'Unpin' : 'Pin'} ${name}" aria-label="${chosen ? 'Unpin' : 'Pin'} ${name}">${icon('pin', 18)}</button>
    </div>
    <div class="totals">${metrics.map(([key, label]) => `<a href="${drill(p, key)}">
      <b class="${g[key] ? '' : 'zero'}">${g[key]}</b><span>${label}</span></a>`).join('')}</div>
    ${highlights(g, ws)}
    ${jobs.length ? `<a class="job-summary" href="#runs?project=${encodeURIComponent(p)}">${jobSummary(jobs)}
      ${jobs.some(r => r.attention) ? '<span>' + jobs.filter(r => r.attention).length + ' need attention</span>' : ''}</a>` : ''}
    <div class="stub"><button class="size-toggle" data-action="project-toggle" data-value="${key}"
      aria-label="Toggle card size for ${name}" title="Toggle card size">${icon('down')}${icon('down')}</button>
      <div class="velocity-head"><strong>Velocity</strong>
        <button data-action="project-velocity" data-value="${key}">Last 7 days ${icon('info', 12)}</button>
      </div>${velocity(g, true)}${velocity(g, false)}</div>
  </article>`
}

export function projects(ws) {
  const info = summaries(ws)
  const n = ws.groups.reduce((sum, g) => sum + g.projects.length, 0)
  return `<div class="page-title project-actions"><h1>Projects ${count(n)}</h1>
    <button class="secondary" data-action="project-new" aria-label="New group">${icon('newGroup')}<span>New group</span></button>
    <button class="secondary" data-action="project-manage" aria-label="Manage projects">${icon('manage')}<span>Manage projects</span>${count(ws.projects.length)}</button>
    </div>
    <div class="scroll" id="projects">${n ? ws.groups.map((group, index) =>
      groupFrame(ws, index, 'grid', group.projects, group.projects.map(p => card(ws, info.get(p))).join(''))
    ).join('') : empty('No visible projects', 'Choose a project to restore in Manage projects.',
      '<button class="secondary" data-action="project-manage">Manage projects</button>')}</div>`
}

function velocityDialog(ws, project) {
  const g = summaries(ws).get(project)
  modal('Velocity · ' + projectName(project), `<div class="explain">
    <p>The last seven days end at the most recent dashboard refresh.</p>
    <p><a href="${drill(project, 'finished')}">${g.finished} closed</a> counts tickets completed as Done.
      Tickets closed without completion are excluded.</p>
    <p><a href="${drill(project, 'opened')}">${g.opened} opened</a> counts newly created tickets.</p>
    <p>Closed vs backlog · ${g.finished} ÷ ${g.backlog} = ${percent(g.finished, g.backlog)}<br>
       Opened vs closed · ${g.opened} ÷ ${g.finished} = ${percent(g.opened, g.finished)}</p>
    <p>A dash means there was nothing to divide by.</p></div>`)
}

function manage(read, change, setArchived) {
  let archived = false
  const dialog = modal('Manage projects', `<div class="segments manager-tabs">
    <button data-tab="active">Projects</button><button data-tab="archived">Archived</button></div>
    <input type="search" id="manage-find" aria-label="Find projects" placeholder="Find a project" autocomplete="off">
    <div class="manager-items"></div><div class="actions"><button data-action="close" class="primary">Done</button></div>`)
  function render() {
    const ws = read()
    const query = $('#manage-find').value.trim().toLowerCase()
    const names = ws.data.namespaces.filter(p => ws.layout.archived.includes(p) === archived &&
      projectName(p).toLowerCase().includes(query))
    for (const tab of dialog.querySelectorAll('[data-tab]')) {
      tab.setAttribute('aria-pressed', (tab.dataset.tab === 'archived') === archived)
      tab.onclick = () => {
        archived = tab.dataset.tab === 'archived'
        $('#manage-find').value = ''
        render()
      }
    }
    $('.manager-items').innerHTML = names.map(p => `<div class="project-option" data-name="${escape(p)}">
      <label>${archived ? '' : `<input type="checkbox" ${ws.selection.has(p) ? 'checked' : ''}>`}
        ${mark(p)}${escape(projectName(p))}</label>
      ${button('archive-toggle', (archived ? 'Restore ' : 'Archive ') + projectName(p), archived ? 'undo' : 'archive', p)}</div>`
    ).join('') || `<p>${archived && !query ? 'No archived projects.' : 'No matching projects.'}</p>`
  }
  render()
  $('#manage-find').oninput = render
  $('.manager-items').onchange = event => {
    const p = event.target.closest('[data-name]').dataset.name
    change(layout => pin(layout, p, event.target.checked))
  }
  $('.manager-items').onclick = event => {
    const control = event.target.closest('[data-action=archive-toggle]')
    if (!control) return
    const p = control.dataset.value
    setArchived(p, !archived)
    render()
  }
  $('#manage-find').focus()
}

function groupDialog(ws, change, index) {
  const group = ws.groups[index]
  const d = modal(group ? 'Edit group' : 'New group', `<form id="group-form">
    <label>Group name<input name="name" required autocomplete="off" value="${escape(group?.name || '')}"></label>
    <div class="actions">${group ? '<button type="button" class="remove-group">Remove group</button>' : ''}
      <button type="button" data-action="close">Cancel</button>
      <button class="primary" type="submit">${group ? 'Save name' : 'Create group'}</button></div></form>`)
  const input = $('#group-form input')
  input.oninput = () => input.setCustomValidity('')
  $('#group-form').onsubmit = event => {
    event.preventDefault()
    const name = input.value.trim()
    const duplicate = ws.groups.some((g, i) => i !== index && g.name.toLowerCase() === name.toLowerCase())
    if (!name || duplicate) {
      input.setCustomValidity(duplicate ? 'This group name is already in use.' : 'Enter a group name.')
      input.reportValidity()
      return
    }
    d.close()
    change(layout => {
      if (group) layout.groups[index].name = name
      else layout.groups.splice(-1, 0, {name, projects: []})
    }, group ? 'Renamed group' : 'Created ' + name)
  }
  if (group) $('.remove-group').onclick = () => {
    d.close()
    change(layout => {
      const [removed] = layout.groups.splice(index, 1)
      layout.groups.at(-1).projects.push(...removed.projects)
    }, 'Moved projects to Ungrouped')
  }
  input.select()
}

function options(ws, change, setArchived, p) {
  const current = ws.groups.findIndex(group => group.projects.includes(p))
  const peers = ws.groups[current].projects
  const index = peers.indexOf(p)
  const d = modal(projectName(p), `<div class="card-options">
    <h3>Card size</h3><div class="segments">${sizes.map(([value, label]) =>
      `<button data-size="${value}" aria-pressed="${value === (ws.layout.sizes[p] || 'auto')}">${label}</button>`
    ).join('')}</div>
    <div class="position">
      <button class="secondary" data-move="-1" ${index === 0 ? 'disabled' : ''}>${icon('up')}Move earlier</button>
      <button class="secondary" data-move="1" ${index === peers.length - 1 ? 'disabled' : ''}>${icon('down')}Move later</button>
    </div>
    <h3>Move to group</h3>
    ${ws.groups.map((g, i) => `<button data-destination="${i}" ${i === current ? 'disabled' : ''}>${icon('folder')}${escape(g.name)}${i === current ? icon('check') : ''}</button>`).join('')}
    <button class="archive-project">${icon('archive')}Archive project</button></div>`)
  $('.card-options').onclick = event => {
    const control = event.target.closest('button')
    if (!control || control.disabled) return
    d.close()
    const {size, destination, move: direction} = control.dataset
    if (size) change(layout => setSize(layout, p, size))
    else if (direction) change(layout => move(layout, p, current, peers[index + Number(direction)], direction === '1'), 'Reordered ' + projectName(p))
    else if (destination) change(layout => move(layout, p, Number(destination)), 'Moved ' + projectName(p))
    else setArchived(p, true)
  }
}

function setSize(layout, project, size) {
  if (size === 'auto') delete layout.sizes[project]
  else layout.sizes[project] = size
}

function findProjects() {
  const input = $('#find-project')
  input.hidden = !input.hidden
  input.oninput = () => {
    const q = input.value.trim().toLowerCase()
    for (const group of document.querySelectorAll('.rail-group')) {
      const name = group.querySelector('.group-label').textContent.toLowerCase()
      for (const item of group.querySelectorAll('[data-project]')) {
        item.hidden = !name.includes(q) && !projectName(item.dataset.project).toLowerCase().includes(q)
      }
      group.hidden = Boolean(q && !group.querySelector('[data-project]:not([hidden])'))
      group.querySelector('.rail-items').hidden = !q && group.querySelector('button').getAttribute('aria-expanded') === 'false'
    }
  }
  if (input.hidden) {
    input.value = ''
    input.oninput()
  } else input.focus()
}

export function projectControls(read, save) {
  function change(edit, message, restore) {
    const before = read().layout
    const next = structuredClone(before)
    edit(next)
    save(next)
    if (!message) return
    // Undo just the group operation, keeping subsequent pins and sizes.
    toast(message, () => {
      if (!read()) return
      const current = structuredClone(read().layout)
      if (restore) restore(current)
      else current.groups = before.groups
      save(current)
    })
  }
  function setArchived(p, hide) {
    const selected = read().selection.has(p)
    change(layout => archive(layout, p, hide), (hide ? 'Archived ' : 'Restored ') + projectName(p), layout => {
      archive(layout, p, !hide)
      pin(layout, p, selected)
    })
  }
  bindDrag((project, group, target, after) => {
    change(layout => move(layout, project, group, target, after), 'Moved ' + projectName(project))
  })
  return (action, value, control) => {
    const ws = read()
    if (!ws) return
    switch (action) {
      case 'project-manage':
        if (location.hash !== '#projects') location.hash = '#projects/manage'
        else manage(read, change, setArchived)
        break
      case 'project-manager': manage(read, change, setArchived); break
      case 'project-find': findProjects(); break
      case 'project-new': groupDialog(ws, change); break
      case 'project-group': groupDialog(ws, change, Number(value)); break
      case 'project-fold': {
        const group = control.closest('[data-group]')
        const name = ws.groups[Number(group.dataset.group)].name
        const collapsed = control.getAttribute('aria-expanded') === 'true'
        if (collapsed) folded[value].add(name)
        else folded[value].delete(name)
        control.setAttribute('aria-expanded', !collapsed)
        group.lastElementChild.hidden = collapsed
        break
      }
      case 'project-pin': change(layout => pin(layout, value, !ws.selection.has(value))); break
      case 'project-select': change(layout => pin(layout, value, true)); break
      case 'project-options': options(ws, change, setArchived, value); break
      case 'project-velocity': velocityDialog(ws, value); break
      case 'project-toggle': {
        const expanded = control.closest('article').querySelector('.highlights').offsetHeight > 0
        change(layout => setSize(layout, value, expanded ? 'compact' : 'large'))
        break
      }
    }
  }
}
