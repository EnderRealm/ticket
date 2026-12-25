import {bindTicketDrag} from './ticket-drag.js'
import {readLocal, saveLocal} from './client.js'
import {icon, mark} from './icons.js'
import {matches, padEntries, reorder} from './model.js'
import {$, badge, button, empty, escape, idButton, modal, prose, recordTitle, stamp, toast} from './ui.js'

export function scratchList(ws, rows) {
  if (!ws.saved.length) return empty('Scratch pad is empty', 'Drop a ticket on Scratch pad in the rail or use the bookmark in its details.')
  if (!rows.length) return empty('No matching entries', 'Change the project, search or filters.', '<button class="secondary" data-action="reset">Reset filters</button>')
  return `<div class="list panel scroll pad-list">
    ${rows.map(t => `<article class="record pad-line" data-id="${escape(t.id)}" draggable="true">
      <span class="pad-grip" title="Drag to reorder">${icon('grip')}</span>
      <div class="pad-item">
        <div class="pad-meta">${mark(t.project)}${idButton(t.id)}${badge(t.status)}
          <time datetime="${escape(t.edited)}">${stamp(t.edited)}</time></div>
        ${recordTitle(ws,t)}
        <p class="prose">${prose(t.comment, ws.records, t.project)}</p>
      </div>
      <div class="pad-actions">
        ${button('pad-up','Move up','up',t.id)}
        ${button('pad-down','Move down','down',t.id)}
        ${button('pad-edit','Edit comment','edit',t.id)}
        ${button('pad-remove','Remove from Scratch pad','close',t.id)}</div>
    </article>`).join('')}
  </div>`
}

function picker(ws) {
  const panel = modal('Add ticket', `<input id="pad-query" type="search" aria-label="Search selected tickets" placeholder="Title, project or ticket ID">
    <div class="search-results"></div>`)
  const input = panel.querySelector('input')
  input.oninput = () => {
    const results = ws.tickets.filter(t => matches(t,input.value)).slice(0,50)
    panel.querySelector('.search-results').innerHTML = results.map(t => `<div class="related">
      ${mark(t.project)}<button class="pad-match" data-action="pad-edit" data-value="${escape(t.id)}">${escape(t.title)}</button>
      ${idButton(t.id)}</div>`).join('') || '<p>No matching tickets.</p>'
  }
  input.oninput()
  input.focus()
}

export function scratchControls(getWorkspace, visible, moveTicket, update) {
  const read = () => padEntries(readLocal('scratch', []))
  function save(entries, manual = false) {
    if (!saveLocal('scratch', entries)) return false
    update(entries, manual)
    return true
  }

  function edit(t) {
    const entry = read().find(item => item.id === t.id)
    const panel = modal(entry ? 'Edit Scratch pad comment' : 'Add to Scratch pad', `<form id="pad-editor" class="input-form">
      <div>${idButton(t.id)}<h3>${prose(t.title, getWorkspace().records, t.project)}</h3></div>
      <label>Comment<textarea name="comment" rows="5" placeholder="What do you want to remember?">${escape(entry?.comment)}</textarea></label>
      <p>Saved in this browser only. This comment stays off the ticket.</p>
      <div class="actions"><button type="button" data-action="close">Cancel</button>
        <button type="submit" class="primary">Save</button></div>
    </form>`)
    const form = panel.querySelector('form')
    form.elements.comment.focus()
    form.onsubmit = event => {
      event.preventDefault()
      const entries = read()
      const index = entries.findIndex(item => item.id === t.id)
      if (entry?.edited !== entries[index]?.edited) {
        const message = document.createElement('p')
        message.setAttribute('role','alert')
        message.textContent = 'The saved entry changed in another tab. Copy your comment and reopen it to compare.'
        form.querySelector('[role=alert]')?.remove()
        form.querySelector('.actions').before(message)
        return
      }
      const item = {id:t.id, comment:form.elements.comment.value, edited:new Date().toISOString()}
      if (index < 0) entries.push(item)
      else entries[index] = item
      if (save(entries)) {
        panel.close()
        toast('Saved to Scratch pad')
      }
    }
  }

  function move(id, target) {
    const entries = read(), rows = visible()
    if (JSON.stringify(entries) !== JSON.stringify(getWorkspace().scratch)) {
      update(entries)
      return toast('Scratch pad changed in another tab. Check the new order before moving.')
    }
    const next = reorder(entries, rows, id, target)
    if (next !== entries && save(next, true)) {
      const row = $('.pad-line[data-id="' + CSS.escape(id) + '"]')
      row?.scrollIntoView({block:'nearest'})
    }
  }

  function remove(id) {
    const entries = read()
    const index = entries.findIndex(item => item.id === id)
    if (index < 0) return update(entries)
    const [item] = entries.splice(index, 1)
    if (!save(entries)) return
    toast('Removed from Scratch pad', () => {
      const current = read()
      if (current.some(t => t.id === id)) return
      current.splice(index, 0, item)
      save(current)
    })
  }

  function action(key, id) {
    const ws = getWorkspace()
    if (!ws) return
    if (key === 'pad-add') return picker(ws)
    const t = ws.records.get(id)
    if (!t || !ws.selection.has(t.project)) return toast('Select the project before saving this ticket.')
    if (key === 'pad-edit') return edit(t)
    if (key === 'pad-remove') return remove(t.id)
    const rows = visible()
    const index = rows.findIndex(item => item.id === id)
    const other = rows[index + (key === 'pad-up' ? -1 : 1)]
    if (!other) return toast(key === 'pad-up' ? 'Already first' : 'Already last')
    move(id, other.id)
    $('.pad-line[data-id="' + CSS.escape(id) + '"] [data-action="' + key + '"]')?.focus({preventScroll:true})
  }

  bindTicketDrag(id => action('pad-edit',id), move, moveTicket)
  return action
}
