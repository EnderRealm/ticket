import {request} from './client.js'
import {count, escape, prose, stamp, title} from './ui.js'

const drafts = new Map()
export const clearChecks = () => drafts.clear()

function evidence(record) {
  const links = (record.attachments || []).filter(item => /^https:\/\//i.test(item.link)).map(item =>
    `<a href="${escape(item.link)}" target="_blank" rel="noopener noreferrer">${escape(title(item.role))} image ↗</a>`)
  const commit = record.outputs?.commit
  if (commit) links.push(`<code>${escape(commit)}</code>`)
  return links.length ? `<div class="evidence">${links.join('')}</div>` : ''
}

export function testControls(element, ws, t, record, onResult) {
  const status = t.status
  const testing = status === 'testing'
  const last = record.last_test
  const retest = last && (last.result === 'passed' ? status === 'done' : status === 'ready') &&
    (last.commit || '') === (record.outputs?.commit || '')
  if (!record.precondition || t.type === 'epic' || (!testing && !retest)) return
  const format = value => prose(value || '', ws.records, t.project)
  const key = t.id + '|' + record.precondition
  const checks = t.checks
  const state = drafts.get(key) || {answers:checks.map(() => ''), note:''}
  const keep = () => drafts.set(key, state)
  const help = testing && !checks.length ? '<p class="warning">This ticket has no manual steps. Review its criteria before recording a result.</p>' : ''
  element.innerHTML = `<section class="test-decision">
    <h3>${testing ? 'Manual test ' + count(checks.length) : 'Last test · ' + escape(last.result)}</h3>
    ${evidence(record)}
    ${help}
    <form class="input-form" id="manual">
    ${testing ? checks.map((check, i) => `<fieldset>
        <legend>${i+1}. ${format(check.criterion)}</legend>
        ${check.instruction ? `<div class="prose">${format(check.instruction)}</div>` : ''}
        <div class="outcomes">${['Pass','Fail'].map(label => `<label>
          <input type="radio" name="step-${i}" value="${label}" ${state.answers[i] === label ? 'checked' : ''}>${label}</label>`).join('')}</div>
      </fieldset>`).join('') : `<p>${stamp(last.at)} · ${format(last.by)}</p>${last.note ? `<div class="prose">${format(last.note)}</div>` : ''}`}
      ${testing && checks.length ? `<label>Test note<textarea rows="2" name="note" placeholder="Required for a failure">${escape(state.note)}</textarea></label>` : ''}
      <div class="warning" role="alert" hidden></div><div class="record-test"></div>
    </form>
  </section>`
  if (help) return
  const form = element.querySelector('form')
  const result = form.querySelector('.record-test')
  const warning = form.querySelector('.warning')
  const failed = () => state.answers.flatMap((answer, i) => answer === 'Fail' ? [i+1] : [])
  function update() {
    const failing = failed().length > 0
    const complete = state.answers.every(a => a === 'Pass')
    const invalid = testing && !(complete || (failing && state.note.trim()))
    const blocked = state.busy || state.conflict || state.done
    for (const input of form.querySelectorAll('input, textarea')) input.disabled = !!blocked || !!state.request
    warning.hidden = !state.error
    warning.textContent = state.error || ''
    if (state.conflict || state.expired) {
      result.innerHTML = '<button type="button" class="secondary" data-action="retry">Refresh ticket</button>'
      return
    }
    const label = state.done ? 'Recorded' : state.busy ? 'Recording…' : state.request ? 'Retry delivery' :
      !testing ? 'Return to testing' : failing ? 'Record failure' : 'Record pass'
    result.innerHTML = `<button class="${failing ? 'secondary negative' : 'primary'}" type="submit"
      ${blocked || (invalid && !state.request) ? 'disabled' : ''}>${label}</button>
      <small>${!testing ? 'Undoes the last result.' : failing ? 'Failed steps ' + failed().join(', ') + ' · Note required' :
        state.answers.filter(Boolean).length + ' of ' + checks.length + ' checked'}</small>`
  }
  form.oninput = event => {
    if (event.target.name === 'note') state.note = event.target.value
    else state.answers[Number(event.target.name.slice(5))] = event.target.value
    state.error = ''
    keep()
    update()
  }
  form.onsubmit = async event => {
    event.preventDefault()
    if (state.busy || state.done || state.conflict || result.querySelector('button').disabled) return
    const checks = failed()
    const transition = !testing ? 'retest' : checks.length ? 'fail' : 'pass'
    state.request ??= {
      id:t.id, precondition:record.precondition, action_id:'weaver-' + crypto.randomUUID(),
      transition, ...(checks.length ? {checks} : {}),
      note:state.note.trim() || (!testing ? 'Returned for another manual test.' : 'All manual checks passed.')
    }
    state.busy = true
    state.error = ''
    keep()
    update()
    try {
      const result = await request('ticket_apply_action', state.request)
      if (result.ticket?.id !== t.id || result.receipt?.id !== state.request.action_id) throw new Error('Unrecognized action receipt.')
      state.done = true
    } catch (err) {
      if (err.name === 'AbortError') return
      state.expired = err.kind === 'unauthenticated'
      state.conflict = ['precondition_conflict','action_conflict','refused','transition_not_permitted','not_found','bad_request'].includes(err.kind)
      if (state.conflict || state.expired) state.error = err.message
      else state.error = err.message + ' Retry sends the same decision.'
    } finally {
      state.busy = false
      update()
      if (form.isConnected) result.scrollIntoView({block:'nearest'})
    }
    if (!state.done) return
    drafts.delete(key)
    await onResult(t.id, transition)
  }
  update()
}
