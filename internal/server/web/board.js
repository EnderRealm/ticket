import {icon, mark} from './icons.js'
import {badge, count, escape, idButton, priority, recordTitle, statuses, title, toast} from './ui.js'

export function boardSelector(board, name = 'Kanban') {
  return `<div class="segments view-mode" role="group" aria-label="View">
    ${[[false,'list','List'],[true,'kanban',name]].map(([active,glyph,label]) =>
      `<button data-action="view" data-value="${active ? 'board' : 'list'}" title="${label}" aria-label="${label}"
        aria-pressed="${board === active}">${icon(glyph)}<span>${label}</span></button>`).join('')}
  </div>`
}

export function moveIssue(ticket, destination) {
  if (ticket.type === 'epic') return 'Status follows members'
  if (!ticket.revision) return 'Refresh before moving'
  if (ticket.status === 'testing' && ['ready','done'].includes(destination)) return 'Record a test result in Test'
  return ''
}

function card(ws, t, selected) {
  const reason = moveIssue(t)
  const menu = reason ? `<small>${reason}</small>` :
    `<label class="move-status" title="Move to another column">${icon('dots')}
      <select aria-label="Move ${escape(t.id)}">${statuses.map(s =>
        `<option value="${s}" ${s === t.status ? 'selected' : ''} ${moveIssue(t,s) ? 'disabled' : ''}>
          ${title(s)}${moveIssue(t,s) ? ' · ' + moveIssue(t,s) : ''}</option>`).join('')}</select></label>`
  return `<article class="panel board-card" data-id="${escape(t.id)}" draggable="${!reason}" ${selected === t.id ? 'aria-current="true"' : ''}>
    <div class="board-ref">${mark(t.project)}${idButton(t.id)}</div>
    ${recordTitle(ws, t)}
    <div class="board-meta">${priority(t)}${t.blocked ? badge('blocked') : icon(t.type,14)}${menu}</div>
  </article>`
}

export function renderBoard(dest, columns, selected, renderCard) {
  dest.innerHTML = `<div class="board" style="--columns:${columns.length}">${columns.map(({id,label,items}) =>
    `<section class="lane" data-lane="${id}"><h3>${label}${count(items.length)}</h3>
      <div class="lane-cards scroll">${items.length ? '' : '<p>No matching items</p>'}</div></section>`).join('')}</div>`
  const board = dest.querySelector('.board')
  for (const {id, items} of columns) {
    const target = board.querySelector('[data-lane="' + id + '"] .lane-cards')
    const batch = 40
    const index = Math.max(0, items.findIndex(item => item.id === selected))
    let first = Math.floor(index / batch) * batch, end = first + batch
    function draw() {
      if (!items.length) return
      target.innerHTML = (first ? '<button class="more" data-older>Show previous</button>' : '') +
        items.slice(first,end).map(renderCard).join('') + (end < items.length ?
          `<button class="more" data-next>Show more · ${items.length - end} left</button>` : '')
    }
    draw()
    if (index > first) {
      const card = target.querySelector('[aria-current]')
      if (card) target.scrollTop = Math.max(0, card.offsetTop - target.clientHeight / 2)
    }
    target.onclick = event => {
      const before = event.target.closest('[data-older]')
      if (!before && !event.target.closest('[data-next]')) return
      const y = target.scrollTop, height = target.scrollHeight
      if (before) first = Math.max(0, first - batch)
      else end += batch
      draw()
      target.scrollTop = y + (before ? target.scrollHeight - height : 0)
    }
  }
  return board
}

export function kanban(dest, ws, rows, selected, move) {
  const columns = statuses.map(id => ({id, label: badge(id), items: rows.filter(t => t.status === id)}))
  const board = renderBoard(dest, columns, selected, t => card(ws, t, selected))
  let dragging
  function clear() {
    board.querySelector('.over')?.classList.remove('over')
    board.querySelector('.dragging')?.classList.remove('dragging')
    dragging = undefined
  }
  function change(id, status) {
    const t = ws.records.get(id)
    if (!t || status === t.status) return
    const issue = moveIssue(t, status)
    if (issue) return toast(issue)
    move(t, status)
  }
  board.onchange = event => {
    const select = event.target.closest('.move-status select')
    if (!select) return
    const status = select.value
    select.value = select.closest('.lane').dataset.lane
    change(select.closest('.board-card').dataset.id, status)
  }
  board.ondragstart = event => {
    const source = event.target.closest('.board-card')
    if (!source || !source.draggable) return event.preventDefault()
    dragging = source.dataset.id
    event.dataTransfer.setData('text/plain', dragging)
    event.dataTransfer.effectAllowed = 'move'
    source.classList.add('dragging')
  }
  board.ondragover = event => {
    if (!dragging) return
    event.preventDefault()
    board.querySelector('.over')?.classList.remove('over')
    event.target.closest('.lane')?.classList.add('over')
  }
  board.ondragleave = event => {
    if (!board.contains(event.relatedTarget)) board.querySelector('.over')?.classList.remove('over')
  }
  board.ondragend = clear
  board.ondrop = event => {
    const status = event.target.closest('.lane')?.dataset.lane
    const id = dragging
    clear()
    if (!status || !id) return
    event.preventDefault()
    change(id, status)
  }
}
