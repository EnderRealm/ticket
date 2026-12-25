import {allowedActions} from './run-model.js'
import {escape, idButton, modal, prose, toast} from './ui.js'

const pending = new Map()
const labels = {answer:'Send answer', stop:'Stop job', resume:'Resume job', fresh:'Retry with fresh work'}

export function clearRunActions() {
  pending.clear()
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
    <label>Notes<input name="notes-${i}" maxlength="1000"></label></fieldset>`).join('')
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

export function confirmRun(ws, row, action, {shuttle, refresh}) {
  if (!allowedActions(ws.shuttle,row).includes(action)) return
  const run = row.full
  const label = labels[action]
  const format = text => prose(text,ws.records,row.project)
  const key = [row.id,run.revision,action,row.question_id].join('|')
  const retry = pending.get(key)
  const content = action === 'answer' ? answerFields(run.question,format) :
    action === 'fresh' ? `<p>Archive the retained worktree at this exact head and queue fresh work. The original job stays in history.</p>
      <code>${escape(run.worktree)}<br>${escape(run.head)}</code>` :
    action === 'stop' ? '<p>Stop this job, including any answer or resume waiting for it. A landing step already in progress can finish.</p>' :
      '<p>Queue a resume from this job’s retained work. Shuttle will check whether it can still resume.</p>'
  const dialog = modal(label, `<form class="input-form" id="run-command">
    <div>${idButton(row.ticket)}<p>${escape(row.host)} · ${escape(run.run_id)}</p></div>
    <fieldset>${content}</fieldset>
    <div role="alert" class="warning" hidden></div>
    <div class="actions"><button type="button" data-action="close">Cancel</button>
      <button type="submit" class="primary">${label}</button></div></form>`)
  const form = dialog.querySelector('form')
  const fields = form.querySelector('fieldset')
  const error = form.querySelector('[role=alert]')
  const submit = form.querySelector('[type=submit]')
  const show = text => { error.hidden = false; error.textContent = text }
  if (retry) {
    for (const field of fields.querySelectorAll('input,textarea')) {
      if (['radio','checkbox'].includes(field.type)) field.checked = retry.draft.getAll(field.name).includes(field.value)
      else field.value = retry.draft.get(field.name) || ''
    }
    fields.disabled = true
    show('The previous request was not confirmed. Retry the same request to check its outcome.')
    submit.textContent = 'Retry request'
  }
  form.onsubmit = async event => {
    event.preventDefault()
    if (dialog.dataset.saving) return
    if (shuttle.data.host !== row.host) return show('The connected host changed. Refresh Runs.')
    if (!pending.has(key)) {
      const draft = new FormData(form)
      try {
        pending.set(key,{draft, key:crypto.randomUUID(), body:commandBody(row,action,draft)})
      } catch (err) {
        return show(err.message)
      }
    }
    dialog.dataset.saving = 'true'
    fields.disabled = submit.disabled = true
    try {
      const response = await shuttle.read('runs/'+run.run_id+'/'+action, undefined, row.host, pending.get(key))
      const result = action === 'stop' ? response.run : response.entry
      if (result?.ticket !== run.ticket ||
          (action === 'fresh' ? result.supersedes !== run.run_id : result.run_id !== run.run_id) ||
          (action === 'answer' && response.question?.question_id !== run.question.question_id)) {
        throw new Error('Shuttle did not confirm this job operation.')
      }
      pending.delete(key)
      dialog.close()
      toast(action === 'stop' ? 'Stop requested' : 'Shuttle accepted the request · ' + result.state)
      await refresh(true)
    } catch (err) {
      const refused = err.kind && !['unavailable','unreadable','shuttle_incompatible'].includes(err.kind)
      if (refused) pending.delete(key)
      fields.disabled = !refused
      submit.disabled = Boolean(refused && err.kind !== 'shuttle_malformed')
      if (!refused) submit.textContent = 'Retry request'
      show(err.message + (refused ? ' Check the current job before continuing.' : ' Retry to check the same request.'))
    } finally {
      delete dialog.dataset.saving
    }
  }
}
