import {icon} from './icons.js'

export const $ = selector => document.querySelector(selector)
export const escape = value => String(value ?? '').replace(/[&<>"']/g,
  ch => ({'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[ch]))
export const title = value => value === 'scratch' ? 'Scratch pad' : value[0].toUpperCase() + value.slice(1)
export const projectName = project => project === '_root' ? 'Root' : project === 'universal' ? 'Universal' : project
export const statuses = ['testing', 'open', 'ready', 'backlog', 'done', 'closed']
export const terminal = t => ['done', 'closed'].includes(t.status)
export const routeID = id => id.split('/').map(encodeURIComponent).join('/')
export const rowLink = (page, id) => '#' + page + (id ? '/' + routeID(id) : '')
export const ticketLink = id => rowLink('tickets', id)
export const count = n => `<span class="count">${n.toLocaleString()}</span>`
export const priority = t => `<span class="priority p${Number(t.priority)}">P${Number(t.priority)}</span>`
export const stamp = date => new Date(date).toLocaleString(undefined, {
  month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit'
})

export function age(date) {
  const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(date)) / 60000))
  if (!Number.isFinite(minutes)) return '—'
  if (minutes < 60) return minutes + 'm'
  if (minutes < 1440) return Math.floor(minutes / 60) + 'h'
  return Math.floor(minutes / 1440) + 'd'
}

// A release's time is the server's clock, so one slightly ahead of this one is now.
export function updatedAgo(date, now = Date.now()) {
  const hours = Math.floor((now - Date.parse(date)) / 3600000)
  if (hours < 1) return 'updated just now'
  const [n, unit] = hours < 24 ? [hours, 'hour'] : [Math.floor(hours / 24), 'day']
  return `updated ${n} ${unit}${n === 1 ? '' : 's'} ago`
}

export function badge(status, label = title(status)) {
  const kind = [...statuses, 'blocked', 'frontier'].includes(status) ? status : 'nofront'
  return `<span class="badge" style="--tone:var(--status-${kind},var(--ink-muted))">${icon(kind, 14)}${escape(label)}</span>`
}

export function button(action, label, glyph, value = '') {
  return `<button type="button" class="square" data-action="${action}" data-value="${escape(value)}"
    title="${escape(label)}" aria-label="${escape(label)}">${icon(glyph)}</button>`
}

export function idButton(id, label = id) {
  return `<button type="button" class="ticket-id" draggable="true" data-action="copy" data-value="${escape(id)}"
    aria-label="Copy ${escape(id)}" title="Copy ${escape(id)}">${escape(label)}</button>`
}

// Split plain text before escaping it. Ticket bodies and notes are data, never HTML.
export function prose(text, records, project) {
  const pattern = /(?<![\w./-])(?:[\w.-]+\/)?[\w.-]+-[a-z0-9]{4}(?![\w/-])/gi
  let result = '', last = 0
  for (const match of String(text).matchAll(pattern)) {
    const ref = match[0]
    const id = ref.includes('/') ? ref : project + '/' + ref
    if (!records.has(id)) continue
    result += escape(text.slice(last, match.index)) + idButton(id, ref)
    last = match.index + ref.length
  }
  return result + escape(text.slice(last))
}

export function recordTitle(ws, ticket, page = 'tickets') {
  return `<span class="record-title" draggable="true" data-ticket="${escape(ticket.id)}"><a href="${rowLink(page, ticket.id)}" aria-label="Open ${escape(ticket.title)}"></a>${prose(ticket.title, ws.records, ticket.project)}</span>`
}

export function control(key, label, options, current, glyph) {
  const chosen = options.find(([value]) => value === current) || options[0]
  return `<label class="control">${icon(glyph, 15)}<span>${escape(chosen[1])}</span>${icon('down', 14)}
    <select name="${key}" aria-label="${label}">${options.map(([value, text]) =>
      `<option value="${escape(value)}" ${value === chosen[0] ? 'selected' : ''}>${escape(text)}</option>`
    ).join('')}</select></label>`
}

export function empty(heading, explanation, actions = '') {
  return `<div class="empty"><h2>${escape(heading)}</h2><p>${escape(explanation)}</p>${actions}</div>`
}

export function evidence(record) {
  const links = (record.attachments || []).filter(item => /^https:\/\//i.test(item.link)).map(item =>
    `<a href="${escape(item.link)}" target="_blank" rel="noopener noreferrer">${escape(title(item.role))} image ↗</a>`)
  const commit = record.outputs?.commit
  if (commit) links.push(`<code>${escape(commit)}</code>`)
  return links.length ? `<div class="evidence">${links.join('')}</div>` : ''
}

export function modal(heading, html) {
  const dialog = $('dialog')
  dialog.innerHTML = `<div class="dialog-head"><h2 id="dialog-title">${escape(heading)}</h2>
    ${button('close', 'Close', 'close')}</div>${html}`
  if (!dialog.open) dialog.showModal()
  return dialog
}

let toastTimer
export function toast(message, undo) {
  const node = $('#toast')
  node.textContent = message
  if (undo) {
    const action = document.createElement('button')
    action.textContent = 'Undo'
    action.onclick = () => {
      node.hidden = true
      undo()
    }
    node.append(action)
  }
  node.hidden = false
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { node.hidden = true }, undo ? 5500 : 3500)
}

export async function copy(value) {
  try {
    await navigator.clipboard.writeText(value)
    toast('Copied ' + value)
  } catch {
    modal('Copy to clipboard', `<input aria-label="Text to copy" readonly value="${escape(value)}">`)
    $('dialog input').select()
  }
}
