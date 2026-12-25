// Both surfaces use the same insertion rule. Delay changing the layout
// until drop so the pointer never chases a card that just reflowed.
export function bindDrag(drop) {
  let drag, pending, frame, suppressClick = false

  function start(element, x, y) {
    const bounds = element.getBoundingClientRect()
    const card = element.classList.contains('project-card')
    const ghost = element.cloneNode(true)
    ghost.classList.add('project-ghost')
    ghost.inert = true
    ghost.style.width = bounds.width + 'px'
    document.body.append(ghost)
    element.classList.add('moving')
    document.body.classList.add('organizing')
    drag = {
      element, ghost, card, x, y, dx: x - bounds.left, dy: y - bounds.top,
      source: element.closest('[data-group]').dataset.group, project: element.dataset.project
    }
    aim(x, y)
  }

  function clearTarget() {
    drag.target?.classList.remove('before', 'after')
    drag.group?.classList.remove('receiving')
    drag.target = drag.group = null
  }

  function aim(x, y) {
    drag.x = x
    drag.y = y
    const hit = document.elementFromPoint(x, y)
    const group = hit?.closest('[data-group]')
    clearTarget()
    const target = hit?.closest('[data-project]')
    if (group && target?.dataset.project !== drag.project) {
      drag.group = group
      if (target) {
        const rect = target.getBoundingClientRect()
        const vertical = target.classList.contains('rail-project') || rect.width > group.clientWidth / 2
        const offset = vertical ? y - rect.top - rect.height / 2 : x - rect.left - rect.width / 2
        const follows = drag.element.compareDocumentPosition(target) & Node.DOCUMENT_POSITION_FOLLOWING
        drag.after = Math.abs(offset) < 4 ? Boolean(follows) : offset > 0
        drag.target = target
        target.classList.add(drag.after ? 'after' : 'before')
      } else group.classList.add('receiving')
    }
    const small = drag.card && group?.dataset.group !== drag.source
    drag.ghost.classList.toggle('small', small)
    const left = x - (small ? 30 : drag.dx)
    const top = y - (small ? 18 : drag.dy)
    drag.ghost.style.transform = `translate(${left}px, ${top}px)`
    drag.scroll = hit?.closest('#projects, #rail')
    if (!frame) frame = requestAnimationFrame(scroll)
  }

  function scroll() {
    frame = null
    if (!drag?.scroll) return
    const {top, bottom} = drag.scroll.getBoundingClientRect()
    const step = drag.y < top + 34 ? -10 : drag.y > bottom - 34 ? 10 : 0
    const before = drag.scroll.scrollTop
    drag.scroll.scrollTop += step
    if (before !== drag.scroll.scrollTop) aim(drag.x, drag.y)
  }

  function end(commit) {
    pending = null
    if (!drag) return
    const {project, group, target, after, ghost, element} = drag
    clearTarget()
    ghost.remove()
    element.classList.remove('moving')
    document.body.classList.remove('organizing')
    drag = null
    if (commit && group) drop(project, Number(group.dataset.group), target?.dataset.project, after)
  }

  // Native drags can skip the final dragover on a fast crossing, leaving
  // dragend with no drop. Capture the pointer and hit-test the release itself.
  document.addEventListener('dragstart', event => {
    if (event.target.closest('[data-project]') && !event.target.closest('[data-ticket], .ticket-id')) event.preventDefault()
  })
  document.addEventListener('pointerdown', event => {
    if (!event.isPrimary || event.button !== 0 || event.target.closest('[data-ticket], .ticket-id')) return
    const element = event.target.closest('[data-project]')
    if (!element || (event.pointerType !== 'mouse' && !event.target.closest('.grip'))) return
    pending = {element, id: event.pointerId, x: event.clientX, y: event.clientY}
  })
  document.addEventListener('pointermove', event => {
    if (event.pointerId !== pending?.id) return
    const {element, x, y} = pending
    if (!drag && Math.hypot(event.clientX - x, event.clientY - y) >= 6) {
      element.setPointerCapture(event.pointerId)
      start(element, x, y)
    }
    if (drag) aim(event.clientX, event.clientY)
  })
  document.addEventListener('pointerup', event => {
    if (event.pointerId !== pending?.id) return
    if (drag) {
      aim(event.clientX, event.clientY)
      suppressClick = true
      setTimeout(() => { suppressClick = false }, 0)
    }
    end(true)
  })
  document.addEventListener('click', event => {
    if (!suppressClick) return
    suppressClick = false
    event.stopImmediatePropagation()
    event.preventDefault()
  }, true)
  document.addEventListener('pointercancel', event => {
    if (event.pointerId === pending?.id) end(false)
  })
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape') end(false)
  })
  window.addEventListener('blur', () => end(false))
}
