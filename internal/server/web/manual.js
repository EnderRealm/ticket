import {request} from './client.js'
import {count, escape, evidence, prose, stamp} from './ui.js'

const drafts = new Map()
export const clearChecks = () => drafts.clear()
export const testKey = t => t.id + '|' + t.revision
const written = state => state.answers.some(Boolean) || Boolean(state.note.trim())
const progress = state => !state ? '' : state.conflict || state.expired ? 'Not sent' :
  state.request ? 'Not confirmed' : written(state) ? 'Unsaved' : ''
export const testDraft = t => progress(drafts.get(testKey(t)))

// Results not delivered. A draft belongs to the revision it was written on, so
// a changed ticket has no form for it and its checks start over.
export function heldTests() {
  return [...drafts].filter(([,state]) => written(state)).map(([key,state]) => ({
    key, ticket:state.ticket, label:'Test result', state:progress(state), busy:state.busy, error:state.error,
    parts:[...(state.note.trim() ? [['Test note',state.note]] : []),
      ...state.checks.map((check,i) => [`${i+1}. ${check.criterion}`,state.answers[i]]).filter(([,answer]) => answer)],
    discard:() => drafts.delete(key)
  }))
}

export function testControls(element, ws, t, record, onResult, redraw, onDraft = () => {}) {
  const status = t.status
  const testing = status === 'testing'
  const last = record.last_test
  const retest = last && (last.result === 'passed' ? status === 'done' : status === 'ready') &&
    (last.commit || '') === (record.outputs?.commit || '')
  if (!record.precondition || t.type === 'epic' || (!testing && !retest)) return
  const format = value => prose(value || '', ws.records, t.project)
  const key = t.id + '|' + record.precondition
  const checks = t.checks
  const state = drafts.get(key) || {ticket:t.id, checks, answers:checks.map(() => ''), note:''}
  const keep = () => { drafts.set(key, state); onDraft() }
  // A refusal holds for the read it was made on. An unconfirmed request stays
  // until its outcome is known.
  if (state.record !== record && (state.conflict || state.expired)) {
    if (state.conflict) delete state.request
    state.conflict = state.expired = false
    state.error = ''
    onDraft()
  }
  state.record = record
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
      drafts.delete(key)
    } catch (err) {
      if (err.name === 'AbortError') return
      state.expired = err.kind === 'unauthenticated'
      state.conflict = ['precondition_conflict','action_conflict','refused','transition_not_permitted','not_found','bad_request'].includes(err.kind)
      if (state.conflict || state.expired) state.error = err.message
      else state.error = err.message + ' Retry sends the same decision.'
    } finally {
      state.busy = false
      update()
      onDraft()
      if (form.isConnected) result.scrollIntoView({block:'nearest'})
    }
    if (!state.done) {
      // Provider results can redraw this form while its request is out.
      if (!form.isConnected) redraw()
      return
    }
    await onResult(t.id, transition)
  }
  update()
}
