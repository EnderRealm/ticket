import {connect, connected, readLocal, request, saveLocal, server} from './client.js'
import {icon, mark} from './icons.js'
import {filtered, initialFilters, matches, workspace} from './model.js'
import {projects, projectControls} from './projects.js'
import {settings} from './settings.js'
import {$, button, copy, count, empty, escape, idButton, modal, stamp, ticketLink, title} from './ui.js'
import * as views from './views.js'

const content = $('#page')
const dialog = $('dialog')
const narrow = matchMedia('(max-width: 1000px)')
const phone = matchMedia('(max-width: 720px)')
const pages = ['inbox', 'projects', 'tickets']
const filters = {inbox: initialFilters('inbox'), tickets: initialFilters('tickets')}
let ws, updated, error, loading = false, page = 'inbox', focusID = ''
let refreshing, reading
let visible = 100
let dock = readLocal('details', 'right')
let lastData

$('#toggle').innerHTML = icon('rail', 18)
$('#search').innerHTML = icon('search') + '<span>Search workspace</span><kbd>/</kbd>'
$('#refresh').innerHTML = icon('refresh', 18)
$('#settings').innerHTML = icon('settings', 20)

function updateRail(expanded) {
  const compact = narrow.matches
  document.body.classList.toggle('mini', !compact && !expanded)
  document.body.classList.toggle('expanded', compact && expanded)
  $('#shade').hidden = !(compact && expanded)
  $('#toggle').setAttribute('aria-expanded', expanded)
}

function route() {
  const [path, search = ''] = location.hash.slice(1).split('?')
  const [dest, ...parts] = path.split('/')
  page = pages.includes(dest) ? dest : 'inbox'
  try {
    focusID = page === 'tickets' ? decodeURIComponent(parts.join('/')) : ''
  } catch {
    focusID = ''
  }
  if (page === 'tickets' && search) {
    const params = new URLSearchParams(search)
    filters.tickets = {...initialFilters('tickets'), project: params.get('project') || '',
      status: params.get('status') ?? 'current', type: params.get('type') || ''}
  }
  if (ws && focusID && ws.records.has(focusID)) {
    if (dock === 'hidden') dock = 'right'
    const f = filters.tickets
    if (!filtered(ws, 'tickets', f).result.some(t => t.id === focusID)) {
      filters.tickets = {...initialFilters('tickets'), status: ''}
    }
  }
  visible = 100
  if (dialog.open) dialog.close()
  if (narrow.matches) updateRail(false)
  document.title = title(page) + ' · Weaver'
  render()
  if (ws && location.hash === '#projects/manage') {
    history.replaceState(null, '', '#projects')
    projectAction('project-manager')
  }
}

function header() {
  $('#search').disabled = !ws
  $('#refresh').disabled = loading || !connected()
  $('#refresh').classList.toggle('loading', loading)
  $('#stamp').innerHTML = ws ? `<b>tk ${escape(ws.data.version)}</b>
    <span title="${escape(updated.toLocaleString())}">${icon('clock', 14)}
      <span>Last updated</span> ${stamp(updated)}</span>` : ''
  $('#rail').innerHTML = views.rail(ws, page)
  $('#notice').innerHTML = [
    error && ws ? `<div class="warning">${icon('alert')}${escape(error.message)} Showing the last successful read.
      <button data-action="retry">Retry</button></div>` : '',
    ws && !ws.data.complete ? `<details class="warning"><summary>Partial data · Some tickets could not be read</summary>
      ${(ws.data.diagnostics || []).map(d => `<p>${escape(d)}</p>`).join('')}</details>` : ''
  ].join('')
}

async function refresh() {
  if (!connected() || loading) return
  const current = refreshing = new AbortController()
  loading = true
  error = null
  if (ws) header()
  else render()
  try {
    const data = await request('dashboard', undefined, current.signal)
    if (current !== refreshing) return
    ws = workspace(data)
    updated = new Date()
  } catch (err) {
    if (err.name === 'AbortError' || current !== refreshing) return
    error = err
    if (err.kind === 'unauthenticated') {
      connect('')
      ws = undefined
      reading?.abort()
      if (dialog.open) dialog.close()
    }
  } finally {
    if (current === refreshing) {
      loading = false
      if (ws && ws.data === lastData) header()
      else {
        const position = $('.list')?.scrollTop || 0
        const detailPosition = $('#detail')?.scrollTop || 0
        route()
        if ($('.list')) $('.list').scrollTop = position
        if ($('#detail')) $('#detail').scrollTop = detailPosition
      }
    }
  }
}

function resetConnection() {
  $('#toast').hidden = true
  refreshing?.abort()
  reading?.abort()
  refreshing = ws = lastData = error = undefined
  loading = false
  filters.inbox = initialFilters('inbox')
  filters.tickets = initialFilters('tickets')
  if (connected()) refresh()
  else render()
}

function disconnected() {
  if (loading) return empty('Loading Weaver…', 'Reading the current ticket graph.')
  if (connected()) return empty('Ticket unavailable', error.message,
    `<div class="actions"><button class="secondary" data-action="settings">Settings</button>
      <button class="primary" data-action="retry">${icon('refresh')}Retry</button></div>`)
  return `<form id="connect" class="panel">
    <h1>${error ? 'Check your token' : 'Connect to Ticket'}</h1>
    <p>${escape(server)}</p>
    ${error ? `<p class="warning" role="alert">${escape(error.message)}</p>` : ''}
    <label for="access-token">Token</label>
    <input id="access-token" type="password" autocomplete="off" required placeholder="Paste your Ticket token">
    <p>The token stays in this tab until you reload or disconnect.</p>
    <div class="actions"><button type="button" data-action="settings">${icon('settings')}Settings</button>
      <button class="primary" type="submit">Connect ${icon('right', 14)}</button></div>
  </form>`
}

function render() {
  header()
  reading?.abort()
  lastData = ws?.data
  if (!ws) {
    content.innerHTML = disconnected()
    return
  }
  if (page === 'projects') {
    content.innerHTML = projects(ws)
    return
  }
  const f = filters[page]
  if (f.project && !ws.projects.includes(f.project)) {
    content.innerHTML = outsideSelection(f.project)
    return
  }
  const layout = page !== 'tickets' ? '' : `<div class="segments" role="group" aria-label="Details layout">
    ${[['right', 'panelRight', 'Details on right'], ['bottom', 'bottom', 'Details below'], ['hidden', 'none', 'Hide details']]
      .map(([key, glyph, label]) => `<button data-action="dock" data-value="${key}" aria-pressed="${dock === key}"
       aria-label="${label}" title="${label}">${icon(glyph)}</button>`).join('')}</div>`
  content.innerHTML = `<div class="page-title"><h1>${title(page)} <span id="total"></span></h1>${layout}</div>
    ${views.toolbar(ws, page, f)}<div id="results"></div>`
  results()
}

function results() {
  reading?.abort()
  const f = filters[page]
  const rows = filtered(ws, page, f)
  const all = rows.result
  const inbox = page === 'inbox'
  const dest = $('#results')
  $('#total').innerHTML = count(all.length)
  if (focusID && !inbox) {
    const wanted = ws.records.get(focusID)
    if (!wanted) {
      dest.innerHTML = empty('Ticket unavailable', ws.data.complete ? 'This ticket is missing or has moved.' : 'The current graph is incomplete.',
        '<a class="secondary" href="#tickets">Back to tickets</a>')
      return
    }
    if (!ws.selection.has(wanted.project)) {
      dest.innerHTML = outsideSelection(wanted.project)
      return
    }
  }
  const tabs = inbox ? views.inboxTabs(rows, f) : ''
  if (!all.length) {
    dest.innerHTML = tabs + views.noMatches(ws, page)
    return
  }
  const index = inbox ? 0 : Math.max(0, all.findIndex(t => t.id === focusID))
  visible = Math.max(visible, index + 1)
  const selected = all[index]
  const details = !inbox && (phone.matches ? Boolean(focusID) : dock !== 'hidden')
  const list = all.slice(0, visible)
  dest.innerHTML = tabs + `<div class="workspace ${details ? dock : 'hidden'}">
    ${inbox ? views.inbox(ws, list, f) : views.tickets(ws, list, f, selected.id)}
    ${details ? '<article id="detail" class="panel scroll"></article>' : ''}
  </div>`
  const table = $('.list')
  if (visible < all.length) table.insertAdjacentHTML('beforeend',
    `<button class="more" data-action="more">Show ${Math.min(100, all.length - visible)} more · ${all.length - visible} remaining</button>`)
  if (!inbox && focusID) {
    const row = table.querySelector('[aria-current]')
    if (row) table.scrollTop = Math.max(0, row.offsetTop - table.clientHeight / 2)
  }
  if (details) readTicket(selected)
}

async function readTicket(ticket) {
  const current = reading = new AbortController()
  const panel = $('#detail')
  panel.innerHTML = views.detail(ws, ticket)
  try {
    const record = await request('ticket_show', {id: ticket.id, notes_limit: 0}, current.signal)
    if (current.signal.aborted) return
    if (record.id !== ticket.id) throw new Error('This ticket no longer exists under the selected ID.')
    panel.innerHTML = views.detail(ws, ticket, record)
    panel.scrollTop = Number(panel.dataset.restore) || 0
  } catch (err) {
    if (current.signal.aborted) return
    panel.innerHTML = empty('Cannot load ticket', err.message,
      `<button class="secondary" data-action="retry">Refresh</button>${button('dismiss', 'Close details', 'close')}`)
  }
}

function search() {
  if (!ws || dialog.open) return
  modal('Search workspace', `<input id="workspace-search" type="search" aria-label="Search workspace" placeholder="Ticket title, project or ID" autocomplete="off">
    <div class="search-results"></div>`)
  const input = $('#workspace-search')
  input.oninput = () => {
    const found = ws.tickets.filter(t => matches(t, input.value)).sort((a, b) => b.changed.localeCompare(a.changed)).slice(0, 40)
    $('.search-results').innerHTML = found.map(t => `<div class="related">${mark(t.project)}
      <a href="${ticketLink(t.id)}">${escape(t.title)}</a>${idButton(t.id)}</div>`).join('') || '<p>No matching tickets.</p>'
  }
  input.oninput()
  input.focus()
}

function changeFilter(key, value) {
  const f = filters[page]
  if (key === 'reset') filters[page] = initialFilters(page)
  else f[key] = value
  visible = 100
  if (page === 'tickets') {
    focusID = ''
    history.replaceState(null, '', '#tickets')
  }
  if (key === 'query') {
    results()
  } else {
    const expanded = $('.toolbar')?.classList.contains('open')
    render()
    if (expanded) toggleFilters()
  }
}

function toggleFilters() {
  const open = $('.toolbar').classList.toggle('open')
  $('.filter-toggle').setAttribute('aria-expanded', open)
}

function layout(value) {
  const list = $('.list')?.scrollTop
  const detail = $('#detail')?.scrollTop
  dock = value
  saveLocal('details', dock)
  render()
  if ($('.list')) $('.list').scrollTop = list || 0
  if ($('#detail') && detail) $('#detail').dataset.restore = detail
}

function outsideSelection(project) {
  if (!ws.data.namespaces.includes(project)) {
    return empty('Project unavailable', 'The server did not return this project.', '<a href="#projects">View projects</a>')
  }
  if (ws.layout.archived.includes(project)) {
    return empty('Archived project', 'Restore the project before opening it.', '<a href="#projects/manage">Manage projects</a>')
  }
  return empty('Project outside your selection', 'Select this project to open the requested record.',
    `<button class="primary" data-action="project-select" data-value="${escape(project)}">Select and open</button>`)
}

const projectAction = projectControls(() => ws, layout => {
  const scroll = ['#projects', '#rail', '.list', '#detail'].map(selector => [selector, $(selector)?.scrollTop])
  saveLocal('directory', layout)
  ws = workspace(ws.data, ws.asOf, layout)
  for (const f of Object.values(filters)) {
    if (f.project && !ws.projects.includes(f.project)) f.project = ''
  }
  render()
  for (const [selector, top] of scroll) {
    if (top && $(selector)) $(selector).scrollTop = top
  }
})

function go(hash) {
  if (location.hash === hash) route()
  else location.hash = hash
}

function handle(action, value, control) {
  if (action.startsWith('project-')) return projectAction(action, value, control)
  const f = filters[page]
  switch (action) {
    case 'settings': settings(resetConnection); break
    case 'close': dialog.close(); break
    case 'retry': refresh(); break
    case 'copy': copy(value); break
    case 'url': copy(new URL(ticketLink(value), location.href).href); break
    case 'reset': changeFilter('reset'); break
    case 'filters': toggleFilters(); break
    case 'kind': changeFilter('kind', value); break
    case 'direction': changeFilter('direction', -f.direction); break
    case 'sort':
      f.direction = f.sort === value ? -f.direction : 1
      changeFilter('sort', value)
      break
    case 'later': {
      if (ws.later.has(value)) ws.later.delete(value)
      else ws.later.add(value)
      saveLocal('later', Array.from(ws.later))
      ws = workspace(ws.data, ws.asOf, ws.layout)
      results()
      break
    }
    case 'more': {
      const position = $('.list').scrollTop
      visible += 100
      results()
      $('.list').scrollTop = position
      break
    }
    case 'dock': layout(value); break
    case 'dismiss':
      if (phone.matches) go('#tickets')
      else layout('hidden')
      break
  }
}

document.addEventListener('click', event => {
  const element = event.target.closest('[data-action]')
  if (element) {
    handle(element.dataset.action, element.dataset.value, element)
    return
  }
  const link = event.target.closest('a[href^="#"]')
  if (!link || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  if (link.hash.startsWith('#tickets/') && dock === 'hidden') dock = 'right'
  if (link.hash === location.hash) {
    event.preventDefault()
    route()
  }
})

content.addEventListener('submit', event => {
  if (event.target.id !== 'connect') return
  event.preventDefault()
  const credential = $('#access-token').value.trim()
  if (credential) {
    connect(credential)
    resetConnection()
  }
})
document.addEventListener('change', event => {
  const field = event.target
  if (field.matches('.toolbar select')) changeFilter(field.name, field.value)
})
document.addEventListener('input', event => {
  if (event.target.id === 'query') changeFilter('query', event.target.value)
})
document.addEventListener('keydown', event => {
  if (dialog.open || event.target.matches('input, select, textarea') || event.metaKey || event.ctrlKey || event.altKey) return
  if (event.key === '/') {
    event.preventDefault()
    search()
  } else if (event.key === 'Escape' && narrow.matches && document.body.classList.contains('expanded')) {
    updateRail(false)
    $('#toggle').focus()
  }
})

$('#toggle').onclick = () => updateRail($('#toggle').getAttribute('aria-expanded') !== 'true')
$('#shade').onclick = () => updateRail(false)
$('#settings').onclick = () => settings(resetConnection)
$('#refresh').onclick = refresh
$('#search').onclick = search
dialog.onclick = event => {
  if (event.target !== dialog) return
  const rect = dialog.getBoundingClientRect()
  if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) dialog.close()
}
window.addEventListener('hashchange', route)
narrow.addEventListener('change', () => updateRail(!narrow.matches))
phone.addEventListener('change', render)
updateRail(!narrow.matches)
route()
