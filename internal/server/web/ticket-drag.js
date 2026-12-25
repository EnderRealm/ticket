// Native drag can skip drop on a narrow rail during a fast crossing.
// Capture the pointer and hit-test the release, as for project grouping.
export function bindTicketDrag(add, reorder, move) {
  let source, hover, ghost, frame, suppressClick
  const ref = '.ticket-id, [data-ticket], .board-card[data-id], .record[data-id][draggable=true]'
  document.addEventListener('dragstart', event => {
    if (event.target.closest(ref)) event.preventDefault()
  })
  document.addEventListener('pointerdown', event => {
    if (!event.isPrimary || event.button !== 0 || event.target.closest('dialog, select, input, textarea')) return
    if (event.pointerType !== 'mouse' && !event.target.closest('.pad-grip')) return
    const el = event.target.closest(ref)
    if (!el || event.target.closest('button:not(.ticket-id)')) return
    const id = el.dataset.value || el.dataset.ticket || el.dataset.id
    source = {el, id, pointer:event.pointerId, x:event.clientX, y:event.clientY,
      board:el.closest('.board-card')?.dataset.id === id, pad:el.closest('.pad-line')?.dataset.id === id}
  })
  function aim(x,y) {
    source.x = x
    source.y = y
    const hit = document.elementFromPoint(x,y)
    ghost.style.transform = 'translate(' + (x + 10) + 'px,' + (y + 10) + 'px)'
    hover?.classList.remove('pad-over')
    hover = hit?.closest('#rail a[href="#scratch"]') ||
      (source.pad ? hit?.closest('.pad-line') : source.board ? hit?.closest('.lane') : null)
    hover?.classList.add('pad-over')
    source.scroll = hit?.closest('.pad-list, #rail, .board')
  }
  function scroll() {
    frame = requestAnimationFrame(scroll)
    const list = source?.scroll
    if (!list) return
    const {left,right,top,bottom} = list.getBoundingClientRect()
    const {x,y} = source
    const dx = x < left + 24 ? -10 : x > right - 24 ? 10 : 0
    const dy = y < top + 24 ? -10 : y > bottom - 24 ? 10 : 0
    if (!dx && !dy) return
    list.scrollBy(dx,dy)
    aim(x,y)
  }
  document.addEventListener('pointermove', event => {
    if (event.pointerId !== source?.pointer) return
    const {el, id, x, y} = source
    if (!ghost) {
      if (Math.hypot(event.clientX-x, event.clientY-y) < 6) return
      el.setPointerCapture(event.pointerId)
      document.body.classList.add('organizing')
      el.classList.add('dragging')
      ghost = document.createElement('div')
      ghost.className = 'panel ticket-ghost'
      ghost.textContent = id
      document.body.append(ghost)
      frame = requestAnimationFrame(scroll)
    }
    aim(event.clientX,event.clientY)
  })
  function end(event) {
    const item = source
    source = null
    if (!ghost) return
    cancelAnimationFrame(frame)
    ghost.remove()
    ghost = null
    item.el.classList.remove('dragging')
    document.body.classList.remove('organizing')
    const target = hover
    hover?.classList.remove('pad-over')
    hover = null
    suppressClick = true
    setTimeout(() => { suppressClick = false }, 0)
    if (!event || !target || !item.el.isConnected) return
    if (target.dataset.id) reorder(item.id,target.dataset.id)
    else if (target.dataset.lane) move(item.id,target.dataset.lane)
    else add(item.id)
  }
  document.addEventListener('pointerup', event => {
    if (event.pointerId !== source?.pointer) return
    if (ghost) aim(event.clientX,event.clientY)
    end(event)
  })
  document.addEventListener('click', event => {
    if (!suppressClick) return
    suppressClick = false
    event.preventDefault()
    event.stopImmediatePropagation()
  }, true)
  document.addEventListener('pointercancel', event => { if (event.pointerId === source?.pointer) end() })
  document.addEventListener('keydown', event => { if (event.key === 'Escape') end() })
  window.addEventListener('blur', () => end())
}
