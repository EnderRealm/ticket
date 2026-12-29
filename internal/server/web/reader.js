import {icon} from './icons.js'
import {readyIssue} from './report.js'
import {badge, button, count, escape, idButton, priority, prose, recordTitle, rowLink, stamp, terminal, title} from './ui.js'

export function typeLabel(type) {
  return `<span class="ticket-type">${icon(type, 14)}${escape(title(type))}</span>`
}

export function relationships(ws, t) {
  const qualify = (owner, ref) => ref.includes('/') ? ref : owner.project + '/' + ref
  const qualifyAll = refs => refs.map(ref => qualify(t, ref))
  const members = [], requiredBy = []
  for (const other of ws.records.values()) {
    if (other.parent === t.id) members.push(other.id)
    if (other.deps.some(ref => qualify(other, ref) === t.id)) requiredBy.push(other.id)
  }
  const dependencies = qualifyAll(t.deps)
  const blockers = new Set(dependencies.filter(id => {
    const dependency = ws.records.get(id)
    return !dependency || !(terminal(dependency) || dependency.status === 'testing')
  }))
  return [
    ['Parent epic', t.parent ? [t.parent] : []],
    ['Members', members],
    ['Blocking dependencies', dependencies.filter(id => blockers.has(id))],
    ['Satisfied dependencies', dependencies.filter(id => !blockers.has(id))],
    ['Required by', requiredBy],
    ['Linked tickets', qualifyAll(t.links)]
  ].filter(([, refs]) => refs.length).map(([label, ids]) => {
    const records = ids.map(id => ws.records.get(id)).filter(Boolean)
    const visible = records.filter(record => ws.selection.has(record.project))
    return {label, visible, hidden: records.length > visible.length, missing: records.length < ids.length}
  })
}

function epicProgress(ws, t) {
  const group = ws.members?.get(t.id)
  if (!group) return ''
  const total = group.items.length
  return `<section class="epic-progress">
    <h3>Selected members ${count(total)}</h3>
    ${total ? `<progress value="${group.complete}" max="${total}" aria-label="Selected members finished"></progress>
      <p>${group.complete} finished · ${total - group.complete} remaining</p>
      <a href="#tickets?parent=${encodeURIComponent(t.id)}&amp;status=">View members in Tickets ${icon('right',14)}</a>` :
      '<p>No members in selected projects.</p>'}
    ${group.hidden ? '<p>Other projects have members. Status covers the whole epic.</p>' : ''}
    ${ws.data.complete ? '' : '<p>Partial data. Progress includes only resolved members.</p>'}
  </section>`
}

function related(ws, t) {
  return relationships(ws, t).map(({label, visible, hidden, missing}) =>
    `<section><h3>${label} ${count(visible.length)}</h3>
      ${visible.map(item => `<div class="related">
        ${recordTitle(ws, item)}${idButton(item.id)}${badge(item.status)}</div>`).join('')}
      ${hidden ? '<p>Some related tickets are outside your selection.</p>' : ''}
      ${missing ? '<p>A referenced ticket is unavailable.</p>' : ''}
    </section>`
  ).join('')
}

function timeline(record, format) {
  const entries = [{at: record.created, label: 'Created'}]
  for (const note of record.notes || []) {
    entries.push({at: note.timestamp, label: 'Note', body: note.text})
  }
  for (const action of record.actions || []) {
    entries.push({at: action.at, label: [action.source, action.kind, action.outcome].filter(Boolean).join(' · '),
      body: action.commit})
  }
  for (const [name, event] of [['Test', record.last_test], ['Mark', record.last_mark]]) {
    if (event) entries.push({at: event.at, label: [name, event.result, event.by].filter(Boolean).join(' · '), body: event.note})
  }
  if (record.closed) entries.push({at: record.closed, label: title(record.status)})
  entries.sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
  return `<section><h3>History ${count(entries.length)}</h3>
    <ol class="history">${entries.map(entry => `<li><span>${format(entry.label)}</span>
      <time>${stamp(entry.at)}</time>${entry.body ? `<div class="prose">${format(entry.body)}</div>` : ''}</li>`).join('')}</ol>
  </section>`
}

function acceptance(text, format) {
  if (!text) return ''
  const items = text.trim().split(/\n(?=- )/)
  const body = items.every(line => line.startsWith('- ')) ?
    `<ol>${items.map(line => `<li class="prose">${format(line.slice(2))}</li>`).join('')}</ol>` :
    `<div class="prose">${format(text)}</div>`
  return `<section data-section="Acceptance"><h3>Acceptance criteria</h3>${body}</section>`
}

export function detail(ws, t, record, mobile = false, head = '') {
  const format = text => prose(text, ws.records, t.project)
  const section = (heading, value) => value ? `<section data-section="${heading}"><h3>${heading}</h3>
    <div class="prose">${format(value.trim())}</div></section>` : ''
  const controls = `<div class="reader-top">
    ${mobile ? button('dismiss', 'Back to list', 'left') : ''}${idButton(t.id)}
    ${record && t.revision && record.precondition === t.revision ? button('edit-ticket', 'Edit ticket', 'edit', t.id) : ''}
    ${button('pad-edit', ws.saved?.some(item => item.id === t.id) ? 'Edit Scratch pad comment' : 'Add to Scratch pad', 'bookmark', t.id)}
    ${button('url', 'Copy ticket link', 'link', t.id)}${mobile ? '' : button('dismiss', 'Hide details', 'close')}</div>`
  const info = `${head}<h2>${format(t.title)}</h2>
    <div class="metadata">${badge(t.status)}${t.blocked ? badge('blocked') : t.frontier ? badge('frontier','On frontier') : ''}
      ${typeLabel(t.type)}${priority(t)}<time>Updated ${stamp(t.changed)}</time></div>`
  if (!record) return controls + info + '<p role="status">Loading ticket…</p>'
  if ((t.revision && record.precondition !== t.revision) || t.status !== record.status || t.title !== record.title) {
    return controls + `<div class="warning">This ticket changed after the list loaded.
      <button data-action="retry">Refresh</button></div>`
  }
  const pending = ws.decisions?.find(item => item.id === t.id && item.kind === 'grooming')
  const issue = readyIssue(t.id)
  const grooming = !pending ? '' : `<div class="decision-actions">
    <button class="secondary" data-action="groom" data-value="${escape(pending.key)}">${t.status === 'ready' ? 'Acknowledge' : 'Keep in backlog'}</button>
    ${t.status === 'backlog' ? `<button class="primary" data-action="ready" data-value="${escape(t.id)}" ${issue ? 'disabled' : ''}>Mark ready</button>${issue ? `<small>${issue}</small>` : ''}` : ''}
  </div>`
  const links = related(ws, t)
  return controls + `<div class="reader-grid"><div>
    ${info}${t.type === 'epic' && t.book_artifact ? `<a href="${rowLink('books',t.id)}">Open book ${icon('right',14)}</a>` : ''}
    ${ws.jobs?.all.some(r => r.ticket === t.id) ?
      `<a href="#runs?ticket=${encodeURIComponent(t.id)}">Run history ${icon('right',14)}</a>` : ''}
    ${ws.loom && ws.loom.state !== 'disabled' ? `<a href="#sessions?ticket=${encodeURIComponent(t.id)}">Sessions ${icon('right',14)}</a>` : ''}
    ${epicProgress(ws, t)}<div class="manual-slot"></div><div class="report-slot"></div><div class="held-slot"></div>${grooming}
    ${section('Question', record.question)}
    ${section('Waiting on', record.waiting_on)}
    ${record.description ? `<section class="prose" data-section="Description">${format(record.description.trim())}</section>` : ''}
    ${section('Design', record.design)}
    ${section('Steps', record.how?.join('\n'))}
    ${section('Commands', record.commands?.join('\n'))}
    ${acceptance(record.acceptance_criteria, format)}
    ${section('Test results', record.test_results)}
    ${section('Relationship issue', record.relationship_issue)}
    ${timeline(record, format)}
  </div>${links ? `<aside aria-label="Related tickets">${links}</aside>` : ''}</div>`
}
