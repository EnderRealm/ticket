import {connect, request} from './client.js'
import {button, escape, idButton, modal, projectName, ticketLink, title} from './ui.js'

const fields = {
  title: 'Title', priority: 'Priority', tags: 'Tags', parent: 'Parent epic',
  deps: 'Dependencies', description: 'Description', design: 'Design', acceptance: 'Acceptance criteria'
}

function values(ticket) {
  const project = ticket.id.split('/')[0]
  return {
    title: ticket.title, priority: String(ticket.priority), tags: (ticket.tags || []).join(', '),
    parent: ticket.parent ? qualify(project, ticket.parent) : '',
    deps: ticket.deps.map(id => qualify(project, id)).sort().join(', '),
    description: ticket.description || '', design: ticket.design || '', acceptance: ticket.acceptance_criteria || ''
  }
}

function qualify(project, id) {
  return id.includes('/') ? id : project + '/' + id
}

export function draftChange(record, draft) {
  const base = record && values(record)
  const args = base ? {id: record.id, precondition: record.precondition} : {project: draft.project, type: draft.type}
  if (base && !args.precondition) throw new Error('Reload the ticket to get its current revision.')
  if (!draft.title.trim()) throw new Error('Enter a title.')
  for (const key of Object.keys(fields)) {
    const value = draft[key].trim()
    if (base ? value === base[key].trim() : !value) continue
    if (key === 'deps') args.deps = value ? value.split(', ') : []
    else if (key === 'priority') args.priority = Number(value)
    else if (value || key === 'parent') args[key] = value
    else (args.clear_fields ??= []).push(key)
  }
  return args
}

// Only fields both editors changed differently need a choice.
export function reconcile(old, draft, latest) {
  const before = values(old), current = values(latest)
  const merged = {...draft}
  const conflicts = []
  for (const key of Object.keys(fields)) {
    if (before[key] === draft[key]) merged[key] = current[key]
    else if (before[key] !== current[key] && draft[key] !== current[key]) conflicts.push(key)
  }
  return {merged, conflicts, current}
}

const options = (pairs, chosen) => pairs.map(([key, label]) =>
  `<option value="${escape(key)}" ${key === chosen ? 'selected' : ''}>${escape(label)}</option>`).join('')

export function editTicket(ws, record, project, saved) {
  const initial = record ? values(record) : {}
  const selected = id => ws.selection.has(id.split('/')[0])
  const epics = ws.tickets.filter(t => t.type === 'epic' && t.id !== record?.id)
    .map(t => [t.id, t.id + ' · ' + t.title])
  const dialog = modal(record ? 'Edit ticket' : 'New ticket', `<form id="editor" class="input-form">
    <div class="editor-body">
    ${!ws.data.complete ? '<p class="warning">Partial data. Some relationships may be unavailable.</p>' : ''}
    ${record ? `<div class="editor-id">${idButton(record.id)} · ${escape(title(record.type))}</div>` : ''}
    <fieldset class="editor-fields">
      <label class="full">Title<input name="title" required autocomplete="off" autofocus value="${escape(initial.title)}"></label>
      ${record ? '' : `<label>Project<select name="project" required>
        ${options(ws.projects.map(p => [p, projectName(p)]), project)}</select></label>
        <label>Type<select name="type">${options(['feature','bug','epic'].map(k => [k, title(k)]))}</select></label>`}
      <label>Priority<select name="priority">${options([0,1,2,3,4].map(n => [String(n), 'P' + n]), initial.priority || '2')}</select></label>
      <label class="full">Description<textarea name="description" rows="4">${escape(initial.description)}</textarea></label>
      <label class="full">Acceptance criteria<textarea name="acceptance" rows="3" placeholder="- One criterion per bullet">${escape(initial.acceptance)}</textarea></label>
      <label class="full">Design<textarea name="design" rows="2">${escape(initial.design)}</textarea></label>
      <label class="full">Tags<input name="tags" value="${escape(initial.tags)}" placeholder="Comma-separated tags"></label>
      <label class="full">Parent epic<select name="parent"></select></label>
      <div class="full"><label for="dependency">Dependencies</label>
        <div class="dep-pick"><input id="dependency" autocomplete="off" list="candidates" placeholder="Find a ticket by title or ID">
          <datalist id="candidates"></datalist><button type="button" class="secondary" data-pick>Add</button></div>
        <div class="dep-list"></div></div>
    </fieldset>
    <div id="reconcile"></div><div class="form-error warning" role="alert" hidden></div>
    </div>
    <div class="actions"><button type="button" data-action="close">Cancel</button>
      <button type="submit" class="primary">${record ? 'Save changes' : 'Create ticket'}</button></div>
  </form>`)
  const form = dialog.querySelector('form')
  const control = key => form.elements.namedItem(key)
  const submit = form.querySelector('[type=submit]')
  const warning = form.querySelector('.form-error')
  const dependency = form.querySelector('#dependency')
  const changes = form.querySelector('#reconcile')
  const deps = new Set()
  const message = text => {
    warning.textContent = text
    warning.hidden = !text
    if (text) warning.scrollIntoView({block:'nearest'})
  }
  function renderDeps() {
    form.querySelector('.dep-list').innerHTML = [...deps].filter(selected).map(id =>
      `<div>${idButton(id)}${button('unpick', 'Remove dependency ' + id, 'close', id)}</div>`).join('') +
      ([...deps].some(id => !selected(id)) ? '<small>Dependencies outside your selection will be preserved.</small>' : '')
  }
  function loadRelationships(parent, refs) {
    const choices = [['', 'No parent'], ...epics]
    if (parent && !epics.some(([id]) => id === parent)) choices.push([parent, 'Current parent unavailable'])
    control('parent').innerHTML = options(choices, parent)
    deps.clear()
    if (refs) refs.split(', ').forEach(ref => deps.add(ref))
    renderDeps()
  }
  loadRelationships(initial.parent, initial.deps)
  function typeChanged() {
    const epic = (record?.type || control('type').value) === 'epic'
    control('parent').parentNode.hidden = epic
    if (epic) control('parent').value = ''
  }
  typeChanged()
  if (!record) control('type').onchange = typeChanged
  dependency.oninput = () => {
    const q = dependency.value.trim().toLowerCase()
    form.querySelector('#candidates').innerHTML = ws.tickets
      .filter(t => t.id !== record?.id && !deps.has(t.id) && (t.id + ' ' + t.title).toLowerCase().includes(q))
      .slice(0, 80).map(t => `<option value="${escape(t.id)}">${escape(t.title)}</option>`).join('')
  }
  dependency.onfocus = dependency.oninput
  function pick() {
    const id = qualify(record ? record.id.split('/')[0] : control('project').value, dependency.value.trim())
    if (!selected(id) || !ws.records.has(id) || id === record?.id) {
      message('Choose a different ticket by its exact ID from the selected projects.')
      return false
    }
    deps.add(id)
    dependency.value = ''
    message('')
    renderDeps()
    return true
  }
  form.querySelector('[data-pick]').onclick = pick
  dependency.onkeydown = event => {
    if (event.key === 'Enter') { event.preventDefault(); pick() }
  }
  form.querySelector('.dep-list').onclick = event => {
    const remove = event.target.closest('[data-action=unpick]')
    if (remove) { deps.delete(remove.dataset.value); renderDeps() }
  }
  function resolveConflict(draft, latest) {
    const {merged, conflicts, current} = reconcile(record, draft, latest)
    const display = (key, text) => {
      if (key === 'deps' || key === 'parent') text = text.split(', ').filter(selected).join(', ')
      return escape(text || 'Empty')
    }
    changes.innerHTML = `<h3>Another editor changed this ticket</h3>
      <p>${conflicts.length ? 'Choose which value to keep for each conflict.' : 'Your edits and the latest changes affect different fields.'}</p>
      ${conflicts.map(key => `<fieldset><legend>${fields[key]}</legend>
        <label><input type="radio" name="choice-${key}" value="own">Your draft</label><div class="prose">${display(key,draft[key])}</div>
        <label><input type="radio" name="choice-${key}" value="current">Latest</label><div class="prose">${display(key,current[key])}</div>
      </fieldset>`).join('')}
      <button type="button" class="secondary">Review merged draft</button>`
    changes.querySelector('button').onclick = () => {
      for (const key of conflicts) {
        const choice = control('choice-' + key).value
        if (!choice) return message('Choose a value for ' + fields[key] + '.')
        merged[key] = choice === 'current' ? current[key] : draft[key]
      }
      record = latest
      for (const key of Object.keys(fields)) {
        if (!['deps','parent'].includes(key)) control(key).value = merged[key]
      }
      loadRelationships(merged.parent, merged.deps)
      typeChanged()
      changes.replaceChildren()
      submit.disabled = form.querySelector('.editor-fields').disabled = false
      message('Review your combined changes, then save.')
      control('title').focus()
    }
    changes.scrollIntoView({block:'nearest'})
  }
  form.onsubmit = async event => {
    event.preventDefault()
    if (submit.disabled || (dependency.value.trim() && !pick())) return
    const draft = Object.fromEntries(new FormData(form))
    draft.deps = [...deps].sort().join(', ')
    draft.tags = draft.tags.split(',').map(t => t.trim()).filter(Boolean).join(', ')
    const token = form.querySelector('[type=password]')
    if (token?.value) { connect(token.value); token.parentElement.remove() }
    message('')
    const busy = form.querySelector('.editor-fields')
    submit.disabled = busy.disabled = true
    dialog.dataset.saving = 'true'
    let result
    try {
      const args = draftChange(record, draft)
      if (record && Object.keys(args).length === 2) { dialog.close(); return }
      result = await request(record ? 'ticket_edit' : 'ticket_create', args)
    } catch (err) {
      if (!form.isConnected) return
      if (record && err.kind === 'precondition_conflict') {
        try {
          const latest = await request('ticket_show', {id: record.id, notes_limit: 0})
          if (latest.id !== record.id) throw new Error('Ticket ID changed. Refresh before editing.')
          resolveConflict(draft, latest)
          return
        } catch (readError) { err = readError }
      }
      message(err.message)
      if (err.kind === 'unauthenticated' && !form.querySelector('[type=password]')) {
        warning.insertAdjacentHTML('afterend', `<div><input type="password" autocomplete="off" aria-label="Reconnection token" placeholder="New Ticket token">
          <p>The token is saved in this browser for this server. Disconnect in Settings removes it.</p></div>`)
      }
      if (!record && !err.kind && draft.title.trim()) {
        warning.textContent += ' Delivery is uncertain. Check for an existing ticket before submitting again.'
        try {
          const latest = await request('dashboard')
          for (const {ticket} of latest.tickets) {
            if (ticket.title === draft.title.trim() && ticket.id.split('/')[0] === draft.project) {
              warning.insertAdjacentHTML('beforeend', ` <a href="${ticketLink(ticket.id)}">Review possible match</a>`)
            }
          }
        } catch { /* The draft stays open while the service is offline. */ }
      }
      return
    } finally {
      delete dialog.dataset.saving
      if (!changes.childElementCount) submit.disabled = busy.disabled = false
    }
    dialog.close()
    saved(result)
  }
  control('title').focus()
}
