import {activity} from './activity.js'
import {boardSelector, kanban, moveIssue} from './board.js'
import {books} from './books.js'
import {connect, connected, readLocal, request, saveLocal, server, stored} from './client.js'
import {currentReceipts, decide, decisionKey, gaps, reading as shuttleReading} from './decisions.js'
import {editTicket} from './editor.js'
import {icon, mark} from './icons.js'
import {decisionHead, decisionPanel, draftOf, heldDrafts, strayDrafts} from './inbox.js'
import {knowledge, loadKnowledge, renderCitations} from './knowledge.js'
import {Loom} from './loom.js'
import {clearChecks, testControls} from './manual.js'
import {metrics} from './metrics.js'
import {filtered, initialFilters, matches, setPad, workspace} from './model.js'
import {observers} from './observers.js'
import {projects, projectControls} from './projects.js'
import {detail} from './reader.js'
import {clearReports, readyIssue, reportStatus} from './report.js'
import {resourceFilters, resourceList, resourceRows, resourceToolbar} from './resource.js'
import {clearRunActions} from './run-actions.js'
import {jobs} from './run-model.js'
import {jobEvidence, jobSummary, runs} from './runs.js'
import {scratchControls, scratchList} from './scratch.js'
import {sessions} from './sessions.js'
import {settings} from './settings.js'
import {scopeShuttle, served, settled, Shuttle} from './shuttle.js'
import {$, button, copy, count, empty, escape, idButton, modal, recordTitle, rowLink, stamp, ticketLink, title, toast, updatedAgo} from './ui.js'
import * as views from './views.js'

const loom = new Loom(request)
const shuttle = new Shuttle(request, stored('shuttleToken'), () => {
  attachProviders()
  header()
})
const content = $('#page')
const dialog = $('dialog')
const narrow = matchMedia('(max-width: 1000px)')
const phone = matchMedia('(max-width: 720px)')
const resources = {runs, books, observers, sessions, activity, metrics, knowledge}
const detailPages = ['inbox', 'tickets', 'test', 'epics', ...Object.keys(resources)]
const pages = ['projects', 'scratch', ...detailPages]
const filters = {}
let ws, updated, error, loading = false, page = 'inbox', focusID = ''
let refreshing, reading, loaded, readied
const decided = new Set()
const batch = 100
let start = 0, end = batch
let selectedID = '', listTop = 0, detailTop = 0
let connectionID
let dock = readLocal('details', 'right')
let lastData, loadingDetails
const defaults = key => resources[key] ? resourceFilters(resources[key]) : initialFilters(key)
const pageRows = () => resources[page] ? {result:resourceRows(ws,resources[page],filters[page],board)} :
  filtered(ws,page,filters[page])
let board = false, moving = false

$('#toggle').innerHTML = icon('rail', 18)
$('#search').innerHTML = icon('search') + '<span>Search workspace</span><kbd>/</kbd>'
$('#refresh').innerHTML = icon('refresh', 18)
$('#new-ticket').innerHTML = icon('plus') + '<span>New ticket</span>'
$('#settings').innerHTML = icon('settings', 20)

function updateRail(expanded) {
  const compact = narrow.matches
  document.body.classList.toggle('mini', !compact && !expanded)
  document.body.classList.toggle('expanded', compact && expanded)
  $('#shade').hidden = !(compact && expanded)
  $('#toggle').setAttribute('aria-expanded', expanded)
}

function viewState() {
  const list = $('.list')
  if (list?.clientHeight) listTop = list.scrollTop
  const panel = $('#detail')
  if (panel) detailTop = panel.scrollTop
  return {connectionID, page, filters: filters[page], selectedID, start, end,
    board, boardLeft: $('.board')?.scrollLeft,
    lanes: Array.from(document.querySelectorAll('.lane-cards'), lane => lane.scrollTop),
    listTop, detailTop, projectsTop: $('#projects')?.scrollTop}
}

function rememberView() {
  if (ws) history.replaceState(viewState(), '')
}

function restoreScroll(view) {
  if (!view) return
  if ($('.board') && view.board) {
    $('.board').scrollLeft = view.boardLeft || 0
    document.querySelectorAll('.lane-cards').forEach((lane,i) => { lane.scrollTop = view.lanes[i] || 0 })
  }
  if ($('#projects')) $('#projects').scrollTop = view.projectsTop || 0
  if ($('.list')) $('.list').scrollTop = view.listTop
  if ($('#detail') && selectedID === view.selectedID) {
    $('#detail').dataset.restore = view.detailTop
    $('#detail').scrollTop = view.detailTop
  }
}

function route(view = history.state) {
  loaded = undefined
  const [path, search = ''] = location.hash.slice(1).split('?')
  const [dest, ...parts] = path.split('/')
  page = pages.includes(dest) ? dest : 'inbox'
  try {
    focusID = detailPages.includes(page) ? decodeURIComponent(parts.join('/')) : ''
  } catch {
    // A malformed reference must go through the missing-record path.
    focusID = parts.join('/')
  }
  if (!ws || view?.connectionID !== connectionID || view?.page !== page) view = null
  const params = new URLSearchParams(search)
  const spec = resources[page]
  board = Boolean(page === 'tickets' || spec?.board) && !focusID && (view?.board ?? (params.get('view') === (spec ? 'board' : 'kanban')))
  if (view?.filters) filters[page] = view.filters
  else if (spec && !params.has('source') && (search || focusID || filters[page].ticket)) {
    if (search || !focusID) filters[page] = resourceFilters(spec,params)
    else if (ws && !pageRows().result.some(row => row.id === focusID)) filters[page] = defaults(page)
  }
  else if (!spec && detailPages.includes(page) && page !== 'tickets' && search) {
    filters[page] = {...initialFilters(page), project: new URLSearchParams(search).get('project') || ''}
  }
  else if (page === 'tickets' && search) {
    filters.tickets = {...initialFilters('tickets'), project: params.get('project') || '',
      parent: params.get('parent') || '', status: params.get('status') ?? 'current', type: params.get('type') || ''}
  } else if (ws && page === 'tickets' && ((!focusID && filters.tickets.parent) ||
      (filters.tickets.project && !ws.projects.includes(filters.tickets.project)))) {
    filters.tickets = initialFilters('tickets')
  }
  if (!view && page === 'metrics') {
    if (focusID) filters.metrics.provider = focusID.startsWith('invocation/') ? 'loom' : ''
    else if (!search && !shuttle.connected && ws?.data.loom_available) filters.metrics.provider = 'loom'
  }
  if (!view && page === 'activity' && focusID && ws && !pageRows().result.some(r => r.id === focusID)) {
    filters.activity = {...defaults('activity'),period:'month'}
  }
  if (spec && focusID && !view && dock === 'hidden') dock = 'right'
  if (!spec && ws && focusID && ws.records.has(focusID)) {
    if (!view && dock === 'hidden') dock = 'right'
    // A decision can arrive with Shuttle's results or be gone. Neither is a
    // reason to drop the Inbox's filters.
    const hidden = page !== 'inbox' || (!view && ws.decisions.some(t => t.id === focusID))
    if (hidden && !filtered(ws, page, filters[page]).result.some(t => t.id === focusID)) {
      filters[page] = {...initialFilters(page), status: ''}
    }
  }
  start = view?.start || 0
  end = view?.end || batch
  selectedID = focusID || view?.selectedID || ''
  listTop = view?.listTop || 0
  detailTop = view?.detailTop || 0
  if (narrow.matches) updateRail(false)
  document.title = (spec?.label || title(page)) + ' · Weaver'
  render()
  restoreScroll(view)
  if (ws && location.hash === '#projects/manage') {
    history.replaceState(null, '', '#projects')
    if (!dialog.open) projectAction('project-manager')
  }
}

// Leaving the page closes its dialog. A refresh redraws the page through route
// alone, so what someone is typing in a dialog outlives it.
function navigate() {
  if (dialog.open) dialog.close()
  route()
}

function providerNotice() {
  const inbox = page === 'inbox'
  const issues = [ws?.shuttle?.refused, ...(inbox ? gaps(ws) : ws?.shuttle?.issues || [])].filter(Boolean)
  if (!issues.length) return ''
  const state = ws.shuttle.refused ? 'refused' : (inbox ? settled(ws.shuttle) : ws.shuttle).state
  const actions = '<button data-action="settings">Settings</button><button data-action="retry">Retry</button>'
  const lead = icon('alert') + 'Shuttle ' + escape(state) + ' · ' + escape(issues[0])
  return issues.length === 1 ? `<div class="warning">${lead}${actions}</div>` :
    `<details class="warning"><summary>${lead} · ${issues.length - 1} more</summary>
      ${issues.slice(1).map(issue => `<p>${escape(issue)}</p>`).join('')}${actions}</details>`
}

function heldNotice() {
  const ids = page === 'inbox' && ws ? new Set(strayDrafts(ws).map(draft => draft.ticket)) : new Set()
  ids.delete(focusID)
  return ids.size ? `<div class="warning">${icon('alert')}A draft of yours no longer matches a waiting decision. It is held on
    ${[...ids].map(id => `<a href="${ticketLink(id)}">${escape(id)}</a>`).join(', ')}</div>` : ''
}

function header() {
  $('#search').disabled = !ws
  $('#new-ticket').disabled = !ws?.projects.length
  $('#new-ticket').toggleAttribute('inert', loading)
  $('#refresh').disabled = loading || !connected()
  $('#refresh').classList.toggle('loading', loading)
  const release = ws?.data.release
  const live = release?.live_at
  $('#stamp').innerHTML = ws ? `<b title="tk ${escape(ws.data.version)}${live ? ', live since ' + escape(new Date(live).toLocaleString()) : ''}">${
    release ? escape(release.tag) + (live ? ' · ' + updatedAgo(live) : '') : 'Not a release'}</b>
    <span title="${escape(updated.toLocaleString())}">${icon('clock', 14)}
      <span>Tickets read</span> ${stamp(updated)}</span>` : ''
  $('#rail').innerHTML = views.rail(ws, page)
  $('#notice').innerHTML = [
    error && ws ? `<div class="warning">${icon('alert')}${escape(error.message)} Showing the last successful read.
      <button data-action="retry">Retry</button></div>` : '',
    providerNotice(), heldNotice(),
    ws && !ws.data.complete ? `<details class="warning"><summary>Partial data · Some tickets could not be read</summary>
      ${(ws.data.diagnostics || []).map(d => `<p>${escape(d)}</p>`).join('')}</details>` : ''
  ].join('')
}

async function refresh(force = false) {
  if (!connected() || (loading && !force)) return
  refreshing?.abort()
  const current = refreshing = new AbortController()
  loading = true
  error = null
  if (ws) header()
  else render()
  try {
    const data = await request('dashboard', undefined, current.signal)
    if (current !== refreshing) return
    ws = workspace(data, {
      layout: readLocal('directory', null), selected: readLocal('selected', null), later: readLocal('later', []),
      scratch: readLocal('scratch', []), groomed: new Set(readLocal('groomed', [])), decided
    })
    keepReceipts()
    updated = new Date()
    refreshShuttle()
  } catch (err) {
    if (err.name === 'AbortError' || current !== refreshing) return
    error = err
    if (err.kind === 'unauthenticated') resetConnection(err)
  } finally {
    if (current === refreshing) {
      loading = false
      if (ws && ws.data === lastData) header()
      else {
        route(lastData && ws ? viewState() : null)
        // An open search has results, and reads under way, from the last data.
        if (dialog.open && $('#workspace-search')) searchResults()
      }
    }
  }
}

function keepReceipts() {
  for (const name of ['later', 'groomed']) {
    const kept = currentReceipts(ws[name], ws)
    if (kept.length === ws[name].size) continue
    ws[name] = new Set(kept)
    saveLocal(name, kept)
  }
  // Marking a ticket ready reviews the revision that made it ready.
  const ticket = readied && ws.records.get(readied.id)
  if (ticket?.status === 'ready' && ticket.updated === readied.updated) {
    ws.groomed.add(decisionKey('grooming', ticket))
    saveLocal('groomed', [...ws.groomed])
  }
  readied = undefined
}

const catalogs = new WeakMap()

async function ensureCatalog(spec) {
  const data = shuttle.data
  if (!spec?.load || !['ready','partial'].includes(data.state) ||
      !served(data,spec.capability) || ws.catalogs[spec.key]) return
  const target = ws.catalogs
  const pending = target[spec.key] = {loading:true, items:[]}
  let result
  try {
    const read = path => shuttle.read(path,undefined,data.host)
    result = await spec.load(ws,read)
  } catch (err) {
    if (data !== shuttle.data) return
    if (err.kind === 'unauthenticated') return resetConnection(err)
    result = {error:err.message, items:[]}
  }
  // Saving a notebook assignment invalidates a read even on the same host.
  if (target[spec.key] !== pending) return
  target[spec.key] = result
  if (data === shuttle.data && target === ws?.catalogs && page === spec.key) redrawProviders()
}

function attachProviders() {
  const scope = JSON.stringify(ws.projects.slice().sort())
  const existing = catalogs.get(shuttle.data)
  if (existing?.scope !== scope) catalogs.set(shuttle.data, {scope})
  ws.catalogs = catalogs.get(shuttle.data)
  ws.shuttle = scopeShuttle(shuttle.data, ws.selection)
  ws.notebookProjects = ws.shuttle.host ? readLocal('notebookProjects.' + ws.shuttle.host, {}) : {}
  ws.loom = loom.select(ws.data,ws.projects)
  ws.jobs = jobs(ws)
  ws.decisions = decide(ws)
}

// Drafts live outside the page, so a redraw only has to give back the place
// and the field in use.
function redraw() {
  const view = viewState()
  const field = document.activeElement
  const choice = ['radio', 'checkbox'].includes(field?.type)
  const selector = field === $('#query') ? '#query' : field?.name && field.closest('#detail') ?
    `#detail [name="${CSS.escape(field.name)}"]${choice ? `[value="${CSS.escape(field.value)}"]` : ''}` : ''
  const range = selector && !choice ? [field.selectionStart, field.selectionEnd] : null
  render()
  restoreScroll(view)
  const next = selector && $(selector)
  if (!next) return
  next.focus({preventScroll:true})
  if (range) next.setSelectionRange(...range)
}

function redrawProviders(provider) {
  const resourceChanged = resources[page] && !(provider === shuttle && page === 'knowledge')
  if (resourceChanged || ['projects', 'inbox'].includes(page) || (page === 'tickets' && loaded)) {
    redraw()
  } else {
    ensureJobs()
    header()
  }
}

async function ensureKnowledge() {
  const data = ws.loom
  if (data.state === 'disabled' || data.knowledge) return
  data.knowledge = {loading:true,rows:[]}
  try {
    data.knowledge = await loadKnowledge(ws,loom.controller.signal)
  } catch (err) {
    if (data !== ws?.loom) return
    if (err.kind === 'unauthenticated') return resetConnection(err)
    data.knowledge = {error:err.message,rows:[]}
  }
  if (data !== ws?.loom) return
  if (page === 'knowledge') redrawProviders()
  if ($('#workspace-search')) knowledgeResults()
}

async function knowledgeChanged(result,{ref,openTicket} = {}) {
  if (result?.local) {
    const rows = pageRows().result
    const next = result.skip && rows.find(r => r.state === 'candidate' && !r.skip)
    if (next) {
      focusID = selectedID = next.id
      history.replaceState(null,'',rowLink('knowledge',next.id))
    } else if (focusID && !rows.some(r => r.id === focusID)) {
      focusID = selectedID = ''
      history.replaceState(null,'','#knowledge')
    }
    redrawProviders()
    return
  }
  const connection = connectionID
  const data = ws.loom
  if (result?.ticket) await refresh(true)
  if (!ws || connection !== connectionID || page !== 'knowledge') return
  if (ws.loom === data) delete ws.loom.knowledge
  ws.loom.review = result
  if (result?.state === 'ok') toast('Saved in Loom')
  if (result?.action === 'copy_to_universal') ws.loom.editCopy = result.item?.ref
  filters.knowledge = defaults('knowledge')
  history.replaceState(null,'',rowLink('knowledge',result?.item?.ref || ref))
  if (openTicket) location.hash = ticketLink(result.ticket.id)
  else route(null)
}

async function ensureCosts() {
  const data = ws.loom
  if (data.state === 'disabled' || data.costs || !data.projects.length) return
  data.costs = {loading:true}
  try {
    const result = await request('loom/cost-report',{projects:data.projects},loom.controller.signal)
    if (!Array.isArray(result.runs)) throw new Error('Missing Loom cost report.')
    data.costs = result
  } catch (err) {
    if (data !== ws?.loom) return
    if (err.kind === 'unauthenticated') return resetConnection(err)
    data.costs = {error:err.message}
  }
  if (data === ws?.loom && page === 'metrics' && filters.metrics.provider === 'loom') redrawProviders()
}

async function ensureLoom() {
  const data = ws.loom
  if (data.state !== 'idle') return
  try {
    await loom.load()
  } catch (err) {
    if (data === ws?.loom && err.kind === 'unauthenticated') resetConnection(err)
    return
  }
  if (ws?.loom !== data) return
  if (['sessions','activity','metrics'].includes(page)) redrawProviders()
  if (page === 'knowledge') renderCitations($('#detail'),ws,data.knowledge?.byID?.get(selectedID))
  if (page === 'runs' && reading) {
    jobEvidence($('#detail'),ws,ws.jobs.all.find(r => r.id === selectedID),{loom,signal:reading.signal})
  }
  if ($('#workspace-search')) sessionResults()
}

async function ensureJobs() {
  const data = shuttle.data
  const activeOnly = !['runs','projects','sessions','metrics'].includes(page)
  if (!['ready','partial'].includes(data.state) || loadingDetails === data ||
      !ws.shuttle.runs.some(row => !row.full && !row.detailError && (!activeOnly || row.state !== 'over'))) return
  loadingDetails = data
  try {
    await shuttle.details(ws.selection,activeOnly)
  } catch (err) {
    if (data === shuttle.data && err.kind === 'unauthenticated') resetConnection(err)
    return
  } finally {
    if (loadingDetails === data) loadingDetails = undefined
  }
  if (!ws || shuttle.data !== data) return
  attachProviders()
  redrawProviders(shuttle)
}

async function refreshShuttle() {
  if (!ws) return
  const graph = ws.data
  const pending = shuttle.refresh(graph.shuttle_origin, ws.projects)
  const attempted = shuttle.data
  attachProviders()
  try {
    await pending
  } catch (err) {
    if (ws?.data === graph && err.kind === 'unauthenticated') resetConnection(err)
    return
  }
  if (ws?.data !== graph || (attempted !== shuttle.data && shuttle.data.state === 'loading')) return
  attachProviders()
  redrawProviders(shuttle)
  ensureReports()
}

// A project selected after a refresh began has not had its reports read.
async function ensureReports() {
  const data = shuttle.data
  if (!['ready','partial'].includes(data.state)) return
  try {
    if (!await shuttle.tickets(ws.projects)) return
  } catch (err) {
    // The provider has listed any other failure among its issues.
    if (err.kind === 'unauthenticated') {
      if (data === shuttle.data) resetConnection(err)
      return
    }
  }
  if (!ws || data !== shuttle.data) return
  attachProviders()
  redrawProviders(shuttle)
}

function clearDrafts() {
  clearRunActions()
  clearReports()
}

function openSettings() {
  settings(resetConnection, shuttle, (origin, token) => {
    clearDrafts()
    shuttle.configure(origin, token)
    refreshShuttle()
  }, ws, (host,mapping) => {
    // The mapping belongs to the host it was made for. A host Shuttle has yet to
    // name again picks it up when it does.
    if (!saveLocal('notebookProjects.' + host, mapping) || host !== ws?.shuttle.host) return
    ws.notebookProjects = mapping
    delete ws.catalogs.observers
    redrawProviders(shuttle)
  })
}

function resetConnection(reason) {
  loom.select(null,[])
  shuttle.configure()
  clearDrafts()
  decided.clear()
  if (reason) {
    connect('')
    if (dialog.open) dialog.close()
  }
  $('#toast').hidden = true
  refreshing?.abort()
  reading?.abort()
  refreshing = ws = lastData = loaded = undefined
  error = reason
  connectionID = performance.timeOrigin + performance.now()
  loading = false
  clearChecks()
  for (const key of ['scratch', ...detailPages]) filters[key] = defaults(key)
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
    <p>The token is saved in this browser for this server. Disconnect in Settings removes it.</p>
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
  ensureJobs()
  if (['runs','sessions','activity','metrics','knowledge'].includes(page)) ensureLoom()
  if (page === 'knowledge') ensureKnowledge()
  if (page === 'metrics' && filters.metrics.provider === 'loom') ensureCosts()
  ensureCatalog(resources[page])
  if (page === 'projects') {
    content.innerHTML = projects(ws)
    return
  }
  const f = filters[page]
  if (f.project && !ws.projects.includes(f.project) && !(page === 'knowledge' && f.project === 'universal')) {
    content.innerHTML = outsideSelection(f.project)
    return
  }
  if (f.parent) {
    const parent = ws.records.get(f.parent)
    if (parent?.type !== 'epic') {
      content.innerHTML = empty('Epic unavailable', 'Membership could not be resolved.', '<a href="#tickets">Back to tickets</a>')
      return
    }
    if (!ws.selection.has(parent.project)) {
      content.innerHTML = outsideSelection(parent.project)
      return
    }
  }
  const spec = resources[page]
  const mode = spec?.board ? boardSelector(board,'Board') : page === 'tickets' ? boardSelector(board) : page === 'scratch' ?
    `<button class="secondary" data-action="pad-add">${icon('plus')}Add ticket</button>` : ''
  const layout = board || !detailPages.includes(page) ? '' : `<div class="segments" role="group" aria-label="Details layout">
    ${[['right', 'panelRight', 'Details on right'], ['bottom', 'bottom', 'Details below'], ['hidden', 'none', 'Hide details']]
      .map(([key, glyph, label]) => `<button data-action="dock" data-value="${key}" aria-pressed="${dock === key}"
       aria-label="${label}" title="${label}">${icon(glyph)}</button>`).join('')}</div>`
  content.innerHTML = `<div class="page-title"><h1>${spec?.label || title(page)} <span id="total"></span></h1><div class="page-controls">${mode}${layout}</div></div>
    ${spec ? resourceToolbar(ws,spec,f) : views.toolbar(ws, page, f)}${views.memberScope(ws, f)}<div id="results"></div>`
  results()
}

function results() {
  reading?.abort()
  const f = filters[page]
  const spec = resources[page]
  const rows = pageRows()
  const all = rows.result
  const inbox = page === 'inbox'
  const dest = $('#results')
  $('#total').innerHTML = count(all.length)
  if (spec) {
    const problem = spec.problem(ws,f)
    if (problem) {
      $('#total').innerHTML = ''
      dest.innerHTML = problem
      return
    }
    if (focusID && !all.some(row => row.id === focusID)) {
      dest.innerHTML = empty('Record unavailable','It may have moved or be outside the selected projects.',
        '<a href="#' + page + '">Back to ' + spec.label + '</a>')
      return
    }
    if (!all.length && !board) {
      dest.innerHTML = (spec.summary?.(ws,all,f) || '') + empty('No matching ' + spec.label.toLowerCase(), 'Check the project, search and filters.',
        '<button class="secondary" data-action="reset">Reset filters</button>')
      return
    }
  }
  if (page === 'scratch') {
    dest.innerHTML = scratchList(ws, all)
    return
  }
  if (!spec && focusID) {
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
    if (inbox && !all.some(t => t.id === focusID)) {
      const filtered = ws.decisions.some(t => t.id === focusID)
      const held = strayDrafts(ws).some(draft => draft.ticket === focusID)
      dest.innerHTML = filtered ? empty('Outside your filters', 'This decision is waiting, but the current filters leave it out.',
        '<button class="secondary" data-action="reset">Reset filters</button>') :
        empty(shuttleReading(ws) ? 'Reading Shuttle…' : 'No decision waiting', held ? 'Your draft is held on the ticket.' :
          gaps(ws).length ? 'Shuttle was not read in full, so one may still be waiting.' :
          shuttleReading(ws) ? 'Job questions and reports are still loading.' : 'This ticket has left your Inbox.',
        '<a class="secondary" href="#inbox">Back to Inbox</a> <a href="' + ticketLink(wanted.id) + '">Open ticket</a>')
      return
    }
    if (page === 'epics' && wanted.type !== 'epic') {
      dest.innerHTML = empty('Not an epic', 'Open this record in Tickets.',
        '<a href="' + ticketLink(wanted.id) + '">Open ticket</a>')
      return
    }
    if (page === 'test' && wanted.status !== 'testing') {
      dest.innerHTML = empty('Test no longer pending', 'This ticket has left the testing queue.',
        '<a class="secondary" href="#test">Back to Test</a> <a href="' + ticketLink(wanted.id) + '">Open ticket</a>')
      return
    }
  }
  const issue = spec?.issue?.(ws) || ws.catalogs[page]?.issue
  const tabs = spec?.summary ? spec.summary(ws,all,f) : issue ? `<div class="warning">${escape(issue)}</div>` : inbox ? views.inboxTabs(ws,rows,f) : page === 'runs' && !board ?
    `<div class="job-summary">${jobSummary(all)}<span>${all.filter(row => row.attention).length} need attention</span>
      ${!f.ticket && !f.stage && !f.origin && !f.state && !f.query ? `<a href="#metrics?project=${encodeURIComponent(f.project)}">Metrics ${icon('right',14)}</a>` : ''}</div>` : ''
  if (board) {
    if (spec) {
      spec.board(dest,ws,all,selectedID)
      return
    }
    if (!all.some(t => t.id === selectedID)) selectedID = all[0]?.id || ''
    kanban(dest, ws, all, selectedID, moveTicket)
    return
  }
  if (!all.length) {
    dest.innerHTML = tabs + views.noMatches(ws, page)
    return
  }
  const index = Math.max(0, all.findIndex(t => t.id === selectedID))
  if (index < start || index >= end) {
    start = Math.floor(index / batch) * batch
    end = start + batch
  }
  const selected = all[index]
  if (selectedID !== selected.id) detailTop = 0
  selectedID = selected.id
  const details = phone.matches ? Boolean(focusID) : dock !== 'hidden'
  const list = all.slice(start, end)
  dest.innerHTML = tabs + `<div class="workspace ${details ? dock : 'hidden'}">
    ${spec ? resourceList(ws,spec,list,f,selected.id) : inbox ? views.inbox(ws, list, f, selected.id, t => draftOf(ws, t)) : views.tickets(ws, list, f, selected.id, page)}
    ${details ? '<article id="detail" class="panel scroll"></article>' : ''}
  </div>`
  const table = $('.list')
  if (start) table.querySelector('.columns').insertAdjacentHTML('afterend',
    `<button class="more" data-action="previous">Show ${Math.min(batch, start)} previous · ${start} earlier</button>`)
  if (end < all.length) table.insertAdjacentHTML('beforeend',
    `<button class="more" data-action="more">Show ${Math.min(batch, all.length - end)} more · ${all.length - end} remaining</button>`)
  if (index) {
    const row = table.querySelector('[aria-current]')
    table.scrollTop = Math.max(0, row.offsetTop - table.clientHeight / 2)
  }
  if (details) readDetails(selected)
}

function readDetails(item) {
  if (page === 'inbox') return readTicket(ws.records.get(item.id), item)
  if (!resources[page]) return readTicket(item)
  reading?.abort()
  reading = new AbortController()
  const panel = $('#detail')
  resources[page].detail(panel,ws,item,{shuttle, loom, refresh, knowledgeChanged, filters:filters[page], mobile:phone.matches, signal:reading.signal})
  panel.scrollTop = detailTop
}

function decisionServices(item, signal) {
  return {shuttle, refresh, signal, redraw, tested:recordedTest,
    drafted() {
      const label = $('.record[data-id="' + CSS.escape(item.id) + '"] .draft-label')
      if (label) label.textContent = draftOf(ws, item)
    },
    async done(message) {
      if (item.key) decided.add(item.job?.question_id || item.key)
      advance(item.id)
      await refresh(true)
      toast(error ? message + '. Refresh to see the latest state.' : message)
    }}
}

async function readTicket(ticket, decision) {
  reading?.abort()
  const panel = $('#detail')
  panel.dataset.restore = detailTop
  const show = record => {
    panel.innerHTML = detail(ws, ticket, record, phone.matches, decision && decisionHead(ws, decision))
    const slot = panel.querySelector('.manual-slot')
    const restore = () => { panel.scrollTop = Number(panel.dataset.restore) || 0 }
    // A form on screen, or about to be, shows its own draft. Outside the
    // Inbox that is the test form.
    const held = signal => {
      if (!signal.aborted) heldDrafts(panel.querySelector('.held-slot'), ws, ticket.id, redraw,
        slot.querySelector('form, :scope > [role=status]') ? decision || {...ticket, kind:'test'} : undefined)
    }
    if (slot && decision) {
      const services = decisionServices(decision, reading.signal)
      // The report panel shows the wording Shuttle would act on. The question
      // of a job is in its form.
      const hide = names => names.forEach(name => panel.querySelector('[data-section="' + name + '"]')?.setAttribute('hidden', ''))
      if (decision.job) hide(['Question'])
      services.shown = () => { hide(['Description', 'Acceptance']); restore() }
      const opening = decisionPanel(slot, ws, decision, record, services)
      if (!opening) held(services.signal)
      else opening.catch(err => {
        if (err.kind === 'unauthenticated') return resetConnection(err)
        if (!services.signal.aborted) slot.innerHTML = `<div class="warning">This decision could not be shown. ${escape(err.message)}
          <button type="button" data-action="retry">Refresh</button></div>`
      }).then(() => held(services.signal))
    } else if (slot) {
      testControls(slot, ws, ticket, record, recordedTest, redraw)
      reportStatus(panel.querySelector('.report-slot'), ws, ticket, decisionServices(ticket, reading.signal))
      held(reading.signal)
    }
    restore()
  }
  const current = reading = new AbortController()
  // Presentation changes reuse only the current graph's selected object.
  if (loaded?.ticket === ticket) return show(loaded.record)
  loaded = undefined
  show()
  try {
    const record = await request('ticket_show', {id: ticket.id, notes_limit: 0}, current.signal)
    if (current.signal.aborted) return
    if (record.id !== ticket.id) throw new Error('This ticket no longer exists under the selected ID.')
    loaded = {ticket, record}
    show(record)
  } catch (err) {
    if (current.signal.aborted) return
    if (err.kind === 'unauthenticated') return resetConnection(err)
    panel.innerHTML = empty('Cannot load ticket', err.message,
      `<button class="secondary" data-action="retry">Refresh</button>${button('dismiss', 'Close details', 'close')}`)
  }
}

function select(id) {
  selectedID = id
  focusID = focusID ? id : ''
  history.replaceState(null, '', rowLink(page, focusID))
  detailTop = 0
  if ($('#detail')) $('#detail').scrollTop = 0
}

// A decision about to leave its place in the list hands the selection on.
function advance(id) {
  if (!['inbox', 'test'].includes(page) || id !== selectedID) return
  const list = pageRows().result
  const index = list.findIndex(t => t.id === id)
  select((list[index + 1] || list[index - 1])?.id || '')
}

async function recordedTest(id, transition) {
  advance(id)
  await refresh()
  const label = {pass: 'Test passed', fail: 'Failure recorded', retest: 'Returned to testing'}[transition]
  toast(error ? label + '. Refresh to see the latest state.' : label)
}

async function savedTicket(result) {
  const warnings = Object.entries(result).filter(([key, value]) => key.endsWith('_warning') && value).map(([,v]) => v)
  const hash = ticketLink(result.id)
  if (location.hash !== hash) {
    rememberView()
    history.pushState(null, '', hash)
  }
  if (dock === 'hidden') dock = 'right'
  await refresh()
  if (page !== 'tickets' || focusID !== result.id) route(null)
  toast(warnings[0] || (error ? 'Saved. Refresh to see the latest ticket.' : 'Ticket saved'))
}

function reviewDecision(value) {
  const item = ws.decisions.find(t => t.key === value && t.kind === 'grooming')
  if (!item) return
  const toggle = () => {
    const undo = ws.groomed.delete(value)
    if (!undo) {
      advance(item.id)
      ws.groomed.add(value)
    }
    saveLocal('groomed', [...ws.groomed])
    ws.decisions = decide(ws)
    if (undo && page === 'inbox') select(item.id)
    redraw()
  }
  toggle()
  toast(item.status === 'backlog' ? 'Kept in backlog' : 'Revision acknowledged', toggle)
}

async function moveTicket(id, status) {
  const ticket = ws?.records.get(id)
  if (!ticket || ticket.status === status) return
  const issue = moveIssue(ticket, status)
  if (issue) return toast(issue)
  if (moving || loading) return toast('Wait for the current update to finish.')
  const connection = connectionID
  moving = true
  try {
    await request('ticket_edit', {id: ticket.id, precondition: ticket.revision, status})
    if (connection !== connectionID) return
    await refresh(true)
    if (connection === connectionID) toast(error ? 'Moved. Refresh to see current positions.' : 'Moved to ' + title(status))
  } catch (err) {
    if (connection !== connectionID) return
    if (err.kind === 'unauthenticated') return resetConnection(err)
    await refresh(true)
    if (connection === connectionID) {
      toast(err.kind === 'precondition_conflict' && !error ?
        'Another edit changed this ticket. The board now shows its current status.' : err.message)
    }
  } finally {
    moving = false
  }
}

async function markReady(id, control) {
  const t = ws.records.get(id)
  if (!t?.revision || t.status !== 'backlog') return
  const issue = readyIssue(id)
  if (issue) return toast(issue)
  control.disabled = true
  try {
    readied = await request('ticket_edit', {id, precondition: t.revision, status: 'ready'})
    if (page === 'inbox') {
      advance(id)
      await refresh(true)
      toast(error ? 'Marked ready. Refresh to see the latest state.' : 'Marked ready')
    } else await savedTicket(readied)
  } catch (err) {
    if (err.kind === 'unauthenticated') return resetConnection(err)
    if (err.kind === 'precondition_conflict') await refresh()
    toast(err.message)
  } finally {
    control.disabled = false
  }
}

function knowledgeResults() {
  const query = $('#workspace-search').value
  const rows = resourceRows(ws,knowledge,{...defaults('knowledge'),query}).slice(0,20)
  const data = ws.loom.knowledge
  const state = data?.loading ? 'Reading knowledge…' : data?.issue || data?.error
  $('#knowledge-results').innerHTML = (rows.length ? '<h3>Knowledge</h3>' : '') +
    rows.map(r => `<div class="related">${mark(r.project)}
      <a href="${rowLink('knowledge',r.id)}">${escape(r.title)} · ${escape(r.name)}</a></div>`).join('') +
    (state ? '<p>' + escape(state) + '</p>' : '')
}

function sessionResults() {
  const query = $('#workspace-search').value
  const rows = resourceRows(ws,sessions,{...defaults('sessions'),query}).slice(0,20)
  const state = ws.loom.state === 'loading' ? 'Reading Loom sessions…' : ws.loom.issue || ''
  $('#session-results').innerHTML = (rows.length ? '<h3>Sessions</h3>' : '') +
    rows.map(r => `<div class="related">${mark(r.project)}
      <a href="${rowLink('sessions',r.id)}">${escape(r.title)} · ${escape(r.id)}</a></div>`).join('') +
    (state ? '<p>' + escape(state) + '</p>' : '')
}

function searchResults() {
  ensureLoom()
  ensureKnowledge()
  const query = $('#workspace-search').value
  const found = ws.tickets.filter(t => matches(t, query)).sort((a, b) => b.changed.localeCompare(a.changed)).slice(0, 40)
  const tickets = found.map(t => `<div class="related">${mark(t.project)}
    ${recordTitle(ws, t)}${idButton(t.id)}</div>`).join('')
  $('#ticket-results').innerHTML = tickets ? '<h3>Tickets</h3>' + tickets : ''
  sessionResults()
  knowledgeResults()
}

function search() {
  if (!ws || dialog.open) return
  modal('Search workspace', `<input id="workspace-search" type="search" aria-label="Search workspace" placeholder="Ticket, session, knowledge, project or ID" autocomplete="off">
    <div class="search-results"><div id="ticket-results"></div><div id="session-results"></div><div id="knowledge-results"></div><p class="search-empty" role="status">No matching records.</p></div>`)
  const input = $('#workspace-search')
  input.oninput = () => {
    searchResults()
    $('.search-results').scrollTop = 0
  }
  input.oninput()
  input.focus()
}

function changeFilter(key, value) {
  const f = filters[page]
  if (page === 'activity' && key === 'period') f.interval = ''
  if (page === 'metrics' && key === 'provider') f.agent = ''
  if (key === 'reset') {
    filters[page] = defaults(page)
    if (page === 'metrics') filters.metrics.provider = f.provider
  }
  else f[key] = value
  start = 0
  end = batch
  if (detailPages.includes(page)) {
    const keep = key !== 'reset' && selectedID && pageRows().result.some(t => t.id === selectedID)
    if (!keep) {
      selectedID = focusID = ''
      listTop = detailTop = 0
    }
    history.replaceState(null, '', board ? boardPath() : rowLink(page, focusID))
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

function boardPath() {
  return page === 'tickets' ? '#tickets?view=kanban' : '#' + page + '?view=board'
}

function switchView(value) {
  board = value === 'board'
  focusID = ''
  history.replaceState(null, '', board ? boardPath() : rowLink(page))
  render()
  if (board) $('.board-card[aria-current]')?.scrollIntoView({block: 'nearest', inline: 'nearest'})
  rememberView()
}

function layout(value) {
  const view = viewState()
  dock = value
  saveLocal('details', dock)
  render()
  restoreScroll(view)
}

function selectRow(id, arrow = false) {
  const view = viewState()
  if (!arrow) {
    history.replaceState(view, '')
    history.pushState(null, '', rowLink(page, id))
    if (dock === 'hidden') dock = 'right'
  }
  focusID = selectedID = id
  detailTop = view.selectedID === id ? view.detailTop : 0
  const row = $('.ticket-list .record[data-id="' + CSS.escape(id) + '"]')
  if (row && ($('#detail') || arrow)) {
    $('.ticket-list [aria-current]')?.removeAttribute('aria-current')
    row.setAttribute('aria-current', 'true')
    if ($('#detail')) readDetails(resources[page] || page === 'inbox' ? pageRows().result.find(item => item.id === id) : ws.records.get(id))
  } else {
    render()
    $('.list').scrollTop = view.listTop
  }
  if (arrow) {
    const link = $('.ticket-list [aria-current] .row-hit')
    link.focus({preventScroll: true})
    link.scrollIntoView({block: 'nearest'})
  }
  history.replaceState(viewState(), '', rowLink(page, id))
}

function moveSelection(delta) {
  const rows = pageRows().result
  const index = rows.findIndex(t => t.id === selectedID)
  if (index >= 0 && rows[index + delta]) selectRow(rows[index + delta].id, true)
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
  const view = viewState()
  const railTop = $('#rail').scrollTop
  saveLocal('directory', layout)
  ws = workspace(ws.data, {...ws, layout})
  attachProviders()
  ensureReports()
  for (const f of Object.values(filters)) {
    if (f.project && !ws.projects.includes(f.project) && f.project !== 'universal') f.project = ''
  }
  render()
  restoreScroll(view)
  $('#rail').scrollTop = railTop
})

function closeReader() {
  if (!phone.matches) {
    layout('hidden')
    return
  }
  focusID = ''
  history.replaceState(null, '', rowLink(page))
  results()
  const list = $('.list')
  if (list) {
    list.scrollTop = listTop
    list.querySelector('[aria-current] .row-hit')?.scrollIntoView({block: 'nearest'})
  }
}

const padAction = scratchControls(() => ws, () => filtered(ws, 'scratch', filters.scratch).result, moveTicket, (entries, manual) => {
  setPad(ws, entries)
  if (manual) Object.assign(filters.scratch, {sort:'position', direction:1})
  if (page === 'scratch') {
    const view = viewState()
    render()
    restoreScroll(view)
  } else {
    header()
    const bookmark = $('#detail [data-action="pad-edit"]')
    if (bookmark && ws.saved.some(item => item.id === bookmark.dataset.value)) {
      bookmark.title = 'Edit Scratch pad comment'
      bookmark.setAttribute('aria-label', bookmark.title)
    }
  }
})

function handle(action, value, control) {
  if (action.startsWith('pad-')) return padAction(action, value)
  if (action.startsWith('project-')) return projectAction(action, value, control)
  const f = filters[page]
  switch (action) {
    case 'edit-ticket':
      if (loaded?.record.id === value) editTicket(ws, loaded.record, '', savedTicket)
      break
    case 'groom': reviewDecision(value); break
    case 'ready': markReady(value, control); break
    case 'settings': openSettings(); break
    case 'close': if (!dialog.dataset.saving) dialog.close(); break
    case 'retry': refresh(); break
    case 'copy': copy(value); break
    case 'resource-url': copy(new URL(value, location.href).href); break
    case 'url': copy(new URL(rowLink(page === 'epics' ? page : 'tickets', value), location.href).href); break
    case 'clear-parent': changeFilter('parent', ''); break
    case 'reset': changeFilter('reset'); break
    case 'filters': toggleFilters(); break
    case 'interval': changeFilter('interval',f.interval === value ? '' : value); break
    case 'breakdown': changeFilter(f.agent ? 'project' : 'agent',value); break
    case 'kind': changeFilter('kind', value); break
    case 'direction': changeFilter('direction', -f.direction); break
    case 'sort':
      f.direction = f.sort === value ? -f.direction : 1
      changeFilter('sort', value)
      break
    case 'later': {
      if (!ws.later.delete(value)) {
        advance(ws.decisions.find(t => t.key === value)?.id)
        ws.later.add(value)
      }
      saveLocal('later', Array.from(ws.later))
      ws.decisions = decide(ws)
      redraw()
      break
    }
    case 'previous':
    case 'more': {
      const view = viewState()
      const height = $('.list').scrollHeight
      if (action === 'previous') start = Math.max(0, start - batch)
      else end += batch
      results()
      if (action === 'previous') view.listTop += $('.list').scrollHeight - height
      restoreScroll(view)
      break
    }
    case 'view': switchView(value); break
    case 'dock': layout(value); break
    case 'dismiss': closeReader(); break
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
  if (link.matches('.ticket-list .row-hit') && (link.hash !== location.hash || dock === 'hidden')) {
    event.preventDefault()
    selectRow(link.closest('.record').dataset.id)
    return
  }
  rememberView()
  if (link.hash === location.hash) {
    event.preventDefault()
    navigate()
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
  if (field.id === 'interval-picker') changeFilter('interval',field.value)
})
document.addEventListener('input', event => {
  if (event.target.id === 'query') changeFilter('query', event.target.value)
})
document.addEventListener('keydown', event => {
  if (dialog.open || event.target.matches('input, select, textarea') || event.metaKey || event.ctrlKey || event.altKey) return
  if (detailPages.includes(page) && !phone.matches && $('.ticket-list') &&
      (event.target === document.body || event.target.closest('.ticket-list .record')) &&
      (event.key === 'ArrowDown' || event.key === 'ArrowUp')) {
    event.preventDefault()
    moveSelection(event.key === 'ArrowDown' ? 1 : -1)
  } else if (event.key === '/') {
    event.preventDefault()
    search()
  } else if (event.key === 'Escape' && narrow.matches && document.body.classList.contains('expanded')) {
    updateRail(false)
    $('#toggle').focus()
  }
})

$('#toggle').onclick = () => updateRail($('#toggle').getAttribute('aria-expanded') !== 'true')
$('#shade').onclick = () => updateRail(false)
$('#new-ticket').onclick = () => editTicket(ws, null, filters[page]?.project || ws.projects[0], savedTicket)
$('#settings').onclick = openSettings
$('#refresh').onclick = () => refresh()
$('#search').onclick = search
dialog.oncancel = event => { if (dialog.dataset.saving) event.preventDefault() }
dialog.onclick = event => {
  if (dialog.dataset.saving || event.target !== dialog) return
  const rect = dialog.getBoundingClientRect()
  if (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom) dialog.close()
}
window.addEventListener('hashchange', navigate)
narrow.addEventListener('change', () => updateRail(!narrow.matches))
phone.addEventListener('change', render)
updateRail(!narrow.matches)
resetConnection()
route()
