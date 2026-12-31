import {allowedActions} from './run-model.js'
import {refused} from './shuttle.js'
import {escape, idButton, modal, prose, toast} from './ui.js'

const pending = new Map()
const drafts = new Map()
const labels = {answer:'Send answer', stop:'Stop job', resume:'Resume job', fresh:'Retry with fresh work'}

export function clearRunActions() {
  pending.clear()
  drafts.clear()
}

export const questionKey = row => row.id + '|' + row.question_id

// What the person has typed for this job's question and not sent.
export function answerDraft(row) {
  const key = questionKey(row)
  return pending.has(key) ? 'Not confirmed' : drafts.get(key)?.error ? 'Not sent' : drafts.has(key) ? 'Unsaved' : ''
}

function answerParts(q, form) {
  if (!q.questions) return [[q.text,form.get('answer')]]
  return q.questions.map((part,i) => [part.question,[
    ...form.getAll('option-'+i).map(index => part.options[Number(index)].label), form.get('other-'+i).trim(),
    form.get('notes-'+i).trim() && 'Instructions: ' + form.get('notes-'+i).trim()
  ].filter(Boolean).join('\n')]).filter(([,answer]) => answer)
}

// Answers not delivered, for when the question was answered elsewhere or its
// job ended, and no form is there to show them.
export function heldAnswers() {
  return [...drafts].map(([key,{form,error,ticket,question}]) => ({
    key, ticket, label:'Answer', busy:pending.get(key)?.busy, error,
    state:pending.has(key) ? 'Not confirmed' : error ? 'Not sent' : 'Unsaved', parts:answerParts(question,form),
    discard() {
      drafts.delete(key)
      pending.delete(key)
    }
  }))
}

export function runActions(data, row) {
  return allowedActions(data,row).map(key =>
    `<button class="secondary" data-run-action="${key}">${labels[key]}</button>`).join('')
}

function answerFields(q, format) {
  if (!q.questions) return `<label>${format(q.text)}<textarea name="answer" rows="4" required></textarea></label>`
  return q.questions.map((part,i) => `<fieldset>
    <legend>${format(part.question)}</legend>
    ${part.options.map((opt,j) => `<label class="choice"><input name="option-${i}" value="${j}" type="${part.multiSelect ? 'checkbox' : 'radio'}">
        <span>${format(opt.label)}<small>${format(opt.description || '')}</small></span></label>`).join('')}
    <label>Other<input name="other-${i}" maxlength="1000"></label>
    <label>Instructions · optional<input name="notes-${i}" maxlength="1000"></label></fieldset>`).join('')
}

export function commandBody(row, action, form) {
  const run = row.full
  if (action === 'fresh') return {revision:run.revision, authorized_worktree:run.worktree, authorized_head:run.head}
  if (action !== 'answer') return {revision:run.revision}
  const q = run.question
  const question_id = q.question_id
  if (!q.questions) {
    const answer = form.get('answer').trim()
    if (!answer) throw new Error('Enter an answer.')
    return {question_id, answer}
  }
  const answers = q.questions.map((part,i) => {
    const selected = form.getAll('option-'+i).map(index => part.options[Number(index)].label)
    const other = form.get('other-'+i).trim() || null
    if (!selected.length && !other) throw new Error('Each question needs an option or another answer.')
    return {header:part.header, selected, other, notes:form.get('notes-'+i).trim() || null}
  })
  return {question_id, answers}
}

export function confirmRun(ws, row, action, services) {
  if (!allowedActions(ws.shuttle,row).includes(action)) return
  const dialog = modal(labels[action], '<div></div>')
  commandForm(dialog.lastElementChild, ws, row, action, {...services, dialog})
}

export function commandForm(node, ws, row, action, services) {
  const {shuttle, refresh, dialog, drafted, done} = services
  const run = row.full
  const label = labels[action]
  const format = text => prose(text,ws.records,row.project)
  const answering = action === 'answer'
  // An answer names its question, so its request outlives a refresh. The
  // others act on the revision they were shown.
  const key = answering ? questionKey(row) : [row.id,run.revision,action].join('|')
  const content = answering ? answerFields(run.question,format) :
    action === 'fresh' ? `<p>Archive the retained worktree at this exact head and queue fresh work. The original job stays in history.</p>
      <code>${escape(run.worktree)}<br>${escape(run.head)}</code>` :
    action === 'stop' ? '<p>Stop this job, including any answer or resume waiting for it. A landing step already in progress can finish.</p>' :
      '<p>Queue a resume from this job’s retained work. Shuttle will check whether it can still resume.</p>'
  node.innerHTML = `<form class="input-form" id="run-command">
    ${dialog ? `<div>${idButton(row.ticket)}<p>${escape(row.host)} · ${escape(run.run_id)}</p></div>` : ''}
    <fieldset>${content}</fieldset>
    <div role="alert" class="warning" hidden></div>
    <div class="actions">${dialog ? '<button type="button" data-action="close">Cancel</button>' :
      '<small class="draft-state" role="status"></small><button type="button" class="secondary" data-action="retry" hidden>Refresh</button>'}
      <button type="submit" class="primary">${label}</button></div></form>`
  const form = node.querySelector('form')
  const fields = form.querySelector('fieldset')
  const error = form.querySelector('[role=alert]')
  const submit = form.querySelector('[type=submit]')
  const reload = form.querySelector('[data-action=retry]')
  const show = text => { error.hidden = false; error.textContent = text }
  const mark = () => {
    if (dialog || !answering) return
    form.querySelector('.draft-state').textContent = {Unsaved:'Unsaved in this tab', 'Not sent':'Not sent. Your answer is kept in this tab.'}[answerDraft(row)] || ''
    drafted?.()
  }
  const retry = pending.get(key)
  const saved = retry?.draft || drafts.get(key)?.form
  if (saved) {
    for (const field of fields.querySelectorAll('input,textarea')) {
      if (['radio','checkbox'].includes(field.type)) field.checked = saved.getAll(field.name).includes(field.value)
      else field.value = saved.get(field.name) || ''
    }
  }
  if (retry) {
    fields.disabled = true
    submit.disabled = retry.busy
    submit.textContent = retry.busy ? 'Sending…' : 'Retry request'
    // Another form sent this request. This one shows the outcome, since a
    // redraw of the page does not reach a dialog.
    if (retry.busy) retry.settled = failed => {
      if (!form.isConnected) return
      if (failed) commandForm(node,ws,row,action,services)
      else if (dialog) dialog.close()
    }
    if (!retry.busy) show('The previous request was not confirmed. Retry the same request to check its outcome.')
  } else if (drafts.get(key)?.error) show(drafts.get(key).error)
  mark()
  form.oninput = () => {
    if (!answering) return
    const draft = new FormData(form)
    if ([...draft.values()].some(value => value.trim())) drafts.set(key,{form:draft, ticket:run.ticket, question:run.question})
    else drafts.delete(key)
    submit.disabled = false
    error.hidden = true
    mark()
  }
  form.onsubmit = async event => {
    event.preventDefault()
    if (pending.get(key)?.busy) return
    if (shuttle.data.host && shuttle.data.host !== row.host) return show('The connected host changed. Refresh to see its jobs.')
    const retried = pending.has(key)
    if (!retried) {
      const draft = new FormData(form)
      try {
        pending.set(key,{draft, key:crypto.randomUUID(), body:commandBody(row,action,draft)})
      } catch (err) {
        return show(err.message)
      }
    }
    const request = pending.get(key)
    request.busy = true
    if (dialog) dialog.dataset.saving = 'true'
    fields.disabled = submit.disabled = true
    let result
    try {
      const response = await shuttle.read('runs/'+run.run_id+'/'+action, undefined, row.host, request)
      result = action === 'stop' ? response.run : response.entry
      if (result?.ticket !== run.ticket ||
          (action === 'fresh' ? result.supersedes !== run.run_id : result.run_id !== run.run_id) ||
          (answering && response.question?.question_id !== run.question.question_id)) {
        throw new Error('Shuttle did not confirm this job operation.')
      }
      pending.delete(key)
      drafts.delete(key)
    } catch (err) {
      const stale = refused(err,retried)
      if (stale) {
        pending.delete(key)
        if (drafts.has(key)) drafts.get(key).error = err.message
      }
      fields.disabled = !stale
      submit.disabled = stale && err.kind !== 'shuttle_malformed'
      if (reload) reload.hidden = !submit.disabled
      if (!stale) submit.textContent = 'Retry request'
      show(err.message + (stale ? ' Check the current job before continuing.' : ' Retry to check the same request.'))
      request.busy = false
      mark()
      if (!form.isConnected) {
        services.redraw?.()
        request.settled?.(true)
      }
      return
    } finally {
      if (dialog) delete dialog.dataset.saving
    }
    if (dialog?.contains(form)) dialog.close()
    request.settled?.(false)
    const message = action === 'stop' ? 'Stop requested' : 'Shuttle accepted the request · ' + result.state
    if (done) return done(message)
    toast(message)
    await refresh(true)
  }
}
