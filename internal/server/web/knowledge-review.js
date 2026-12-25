import {readLocal, request, saveLocal} from './client.js'
import {checkFiling, filingTarget, inScope, reviewRequest} from './knowledge-model.js'
import {escape, idButton, modal, prose, rowLink} from './ui.js'

export const labels = {
  validate:'Validate', reject:'Reject', restore:'Restore', edit:'Edit',
  copy_to_universal:'Copy to universal', file:'File proposal', skip:'Skip', unskip:'Return to review'
}

const consequences = {
  validate:'Move this candidate into validated knowledge.',
  reject:'Move this candidate to Rejected. You can restore it later.',
  restore:'Return this rejected item to the review queue.',
  edit:'Save the entire document, including its frontmatter.',
  copy_to_universal:'Copy this truth to Universal. The original stays in place. Edit the copy next to generalize it.',
  file:'Review possible duplicates before choosing where to file the proposal.'
}

const filingKey = item => 'knowledgeFiling.' + item.ref

function filingOptions(ws,item,check) {
  const matches = check.matches.filter(m => inScope(ws,m.id))
  const previous = readLocal(filingKey(item),null)
  if (previous && previous !== check.filed_as) {
    throw new Error('A previous archive did not finish. Loom must confirm the original ticket before another filing.')
  }
  const results = matches.map(m => `<div class="duplicate">
    ${idButton(m.id)}<span>${prose(m.title,ws.records,item.scope)}</span><small>${escape(m.status)}</small>
    <button class="secondary" type="button" data-use-ticket="${escape(m.id)}">Use</button>
  </div>`).join('')
  const warning = check.incomplete ? `<div class="warning">Incomplete duplicate check · ${escape(check.incomplete)}</div>` : ''
  if (check.filed_as) {
    return warning + `<p>This proposal is already on ${inScope(ws,check.filed_as) ? idButton(check.filed_as) : 'a ticket outside the selected projects'}.
      Finish archiving the proposal. The ticket keeps the text from the original filing.</p>`
  }
  return `<h3>Possible duplicates</h3>${warning}${results || '<p>No matching tickets returned.</p>'}
    <label class="choice"><input type="radio" name="choice" value="note" required>Add evidence to an existing ticket</label>
    <label>Ticket ID<input name="ticket" list="knowledge-targets" placeholder="project/ticket-id" autocomplete="off"></label>
    <datalist id="knowledge-targets">${ws.tickets.map(t =>
      `<option value="${escape(t.id)}">${escape(t.title)}</option>`).join('')}</datalist>
    <label class="choice"><input type="radio" name="choice" value="create" required>Create a backlog ticket in ${escape(item.scope)}</label>`
}

function validateReply(result,sent) {
  if (result.action !== sent.action || result.ref !== sent.ref ||
      (sent.action === 'file' && result.state === 'ok' && !result.ticket?.id)) {
    throw new Error('Loom did not confirm this decision. Check the current item before trying again.')
  }
}

export function confirmDecision(ws,item,action,changed) {
  const filing = action === 'file'
  const edit = action === 'edit'
  const dialog = modal(labels[action],`<form class="input-form" id="knowledge-review">
    <strong>${prose(item.title,ws.records,item.scope)}</strong>
    <small>${escape(item.ref)}</small><p>${consequences[action]}</p>
    <fieldset>${edit ? `<label>Document<textarea name="body" required rows="14">${escape(item.body)}</textarea></label>` :
      filing ? 'Checking for duplicates…' : ''}</fieldset>
    <div class="warning" role="alert" hidden></div>
    <div class="actions">
      <button type="button" data-action="close">Cancel</button>
      <button type="button" class="secondary" data-reload hidden>Reload item</button>
      <button type="submit" class="primary" ${filing ? 'disabled' : ''}>${edit ? 'Save changes' : labels[action]}</button>
    </div></form>`)
  const form = dialog.querySelector('form')
  const fields = form.querySelector('fieldset')
  const submit = form.querySelector('[type=submit]')
  const reload = form.querySelector('[data-reload]')
  const alert = form.querySelector('[role=alert]')
  const active = () => dialog.open && form.isConnected
  let check
  const reloadItem = () => {
    dialog.close()
    changed(undefined,{ref:item.ref})
  }
  reload.onclick = reloadItem
  const show = (message,stale = true) => {
    alert.hidden = false
    alert.textContent = message
    if (stale) {
      reload.hidden = false
      submit.disabled = true
    }
    alert.scrollIntoView({block:'nearest'})
  }
  const populate = duplicates => {
    if (!duplicates?.check || !Array.isArray(duplicates.matches)) throw new Error('Loom could not confirm duplicates.')
    fields.innerHTML = filingOptions(ws,item,duplicates)
    check = duplicates
    submit.disabled = fields.disabled = false
    submit.textContent = check.filed_as ? 'Finish archive' : 'Confirm filing'
    for (const button of fields.querySelectorAll('[data-use-ticket]')) {
      button.onclick = () => {
        fields.querySelector('input[name=ticket]').value = button.dataset.useTicket
        fields.querySelector('[value=note]').checked = true
      }
    }
    const target = fields.querySelector('[name=ticket]')
    if (target) target.oninput = () => { fields.querySelector('[value=note]').checked = true }
  }
  if (filing) {
    request('loom/knowledge/duplicates',{ref:item.ref}).then(doc => {
      if (active()) populate(checkFiling(item,doc))
    }).catch(error => {
      if (!active()) return
      fields.textContent = ''
      show(error.message)
    })
  }

  form.onsubmit = async event => {
    event.preventDefault()
    if (dialog.dataset.saving || submit.disabled) return
    let sent
    try {
      sent = reviewRequest(item,action,new FormData(form),check)
      if (sent.ticket && !check.filed_as && !filingTarget(ws,check,sent.ticket)) {
        throw new Error('Choose a ticket from the selected projects.')
      }
    } catch (err) { show(err.message,false); return }
    dialog.dataset.saving = 'true'
    fields.disabled = submit.disabled = reload.disabled = true
    try {
      const result = await request('loom/knowledge/review',sent)
      if (!active()) return
      validateReply(result,sent)
      if (result.state === 'ok') {
        if (filing) saveLocal(filingKey(item),null)
        dialog.close()
        changed(result)
        return
      }
      const reason = result.reason
      if (reason?.code === 'duplicates_changed' && result.item?.revision === item.revision) {
        populate(result.duplicates)
        show('The matches changed. Review the new list and choose again.',false)
        return
      }
      if (filing && result.state === 'partial' && result.ticket?.id) {
        saveLocal(filingKey(item),result.ticket.id)
        show('The ticket was written. The proposal still needs archiving. Reload it and recheck the filing.')
        if (inScope(ws,result.ticket.id)) {
          alert.insertAdjacentHTML('beforeend',`<div class="related">${idButton(result.ticket.id)}
            <a href="${rowLink('tickets',result.ticket.id)}">Open ticket</a></div>`)
          alert.querySelector('a').onclick = event => {
            event.preventDefault()
            event.stopPropagation()
            dialog.close()
            changed(result,{openTicket:true})
          }
        }
        reload.onclick = () => { dialog.close(); changed(result) }
        return
      }
      const partial = result.state === 'partial' ? 'Part of this decision landed. ' : ''
      show(partial + (reason?.detail || reason?.code || 'Decision not confirmed.') + ' Reload before deciding again.')
    } catch (error) {
      if (active()) show(error.message + (filing ? ' Recheck for a previous filing before submitting again.' : ''))
    } finally {
      delete dialog.dataset.saving
      reload.disabled = false
      if (edit) fields.disabled = false
    }
  }
}
