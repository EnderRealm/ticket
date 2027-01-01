import {icon} from './icons.js'
import {connect, connected, disconnect, origin, readPreference, remember, remembered, server} from './client.js'
import {notebookIndex, notebookSettings} from './observers.js'
import {served, shuttleSettings} from './shuttle.js'
import {$, button, escape, modal} from './ui.js'

const root = document.documentElement
const savedTheme = () => readPreference('theme', 'light') === 'dark' ? 'dark' : 'light'
root.dataset.theme = savedTheme()

export function settings(onChange, shuttle, onShuttle, ws, setNotebooks) {
  const address = connected() ? server : readPreference('server', server)
  const removable = connected() || remembered() || shuttle.remembered
  const provider = shuttle.data
  const notebooks = ws && ['ready','partial'].includes(provider.state) && served(provider,'notebook')
  const dialog = modal('Settings', `<form id="preferences">
    <div class="editor-body">
      <fieldset><legend>Appearance</legend>
        <div class="segments">${['light', 'dark'].map(mode =>
          `<button type="button" data-mode="${mode}">${icon(mode === 'dark' ? 'moon' : 'sun')}${mode === 'dark' ? 'Dark' : 'Light'}</button>`
        ).join('')}</div>
      </fieldset>
      <label>Server URL<input name="server" type="url" required autocomplete="off" value="${escape(address)}"></label>
      <div id="credential"><label for="token">Token</label>
        <div class="secret"><input id="token" type="password" autocomplete="off" autocapitalize="none" spellcheck="false"
          placeholder="${connected() ? 'Leave blank to keep your current token' : 'Paste your Ticket token'}">
          ${button('reveal', 'Show token', 'eye')}</div>
        <p>The token is saved in this browser for this server. Disconnect removes it and any Shuttle token.</p>
      </div>
      ${connected() ? shuttleSettings(shuttle) : ''}
      ${notebooks ? `<fieldset id="notebook-projects"><legend>Notebook projects</legend>
        <div role="status">Reading notebooks…</div></fieldset>` : ''}
      <p id="new-server" hidden>Weaver will open at this address. Enter its token there.</p>
    </div>
    <div class="actions">${removable ? '<button type="button" id="disconnect">Disconnect</button>' : ''}
      <button type="button" data-action="close">Cancel</button>
      <button class="primary" type="submit">Save settings</button></div>
  </form>`)
  const form = $('#preferences')
  if (notebooks) {
    const target = form.querySelector('#notebook-projects div')
    const active = () => dialog.open && form.isConnected
    // A refresh of Shuttle ends this read, which can settle either way.
    const replaced = () => {
      if (provider === shuttle.data) return false
      target.textContent = 'Shuttle was refreshed. Reopen Settings to assign notebooks.'
      return true
    }
    notebookIndex(ws,path => shuttle.read(path,undefined,provider.host)).then(index => {
      if (active() && !replaced()) target.innerHTML = notebookSettings(ws,index)
    }).catch(error => {
      if (!active() || replaced()) return
      if (error.kind === 'unauthenticated') return onChange(error)
      target.textContent = 'Notebook assignments unavailable. ' + error.message
    })
  }
  const url = form.elements.server
  const token = $('#token')
  const shuttleToken = $('#shuttle-token')
  const originAtOpen = shuttle.data.origin
  if ($('#forget-shuttle')) $('#forget-shuttle').onclick = () => {
    shuttle.forget()
    dialog.close()
    onShuttle(originAtOpen, '')
  }
  const reveal = form.querySelector('[data-action="reveal"]')
  const save = form.querySelector('[type="submit"]')
  function theme(value) {
    root.dataset.theme = value
    for (const button of form.querySelectorAll('[data-mode]')) {
      button.setAttribute('aria-pressed', button.dataset.mode === value)
      button.onclick = () => theme(button.dataset.mode)
    }
  }
  function addressChanged() {
    url.setCustomValidity('')
    token.value = ''
    let away = true
    try { away = origin(url.value) !== server } catch {}
    $('#credential').hidden = away
    if ($('#notebook-projects')) $('#notebook-projects').hidden = away
    if (shuttleToken) {
      shuttleToken.value = ''
      $('#shuttle-connection').hidden = away
    }
    $('#new-server').hidden = !away
    save.textContent = away ? 'Save and open' : 'Save settings'
  }
  theme(savedTheme())
  addressChanged()
  url.oninput = addressChanged
  reveal.onclick = () => {
    const show = token.type === 'password'
    token.type = show ? 'text' : 'password'
    reveal.innerHTML = icon(show ? 'eyeOff' : 'eye')
    reveal.title = show ? 'Hide token' : 'Show token'
    reveal.setAttribute('aria-label', reveal.title)
  }
  dialog.addEventListener('close', () => {
    token.value = ''
    if (shuttleToken) shuttleToken.value = ''
    root.dataset.theme = savedTheme()
  }, {once: true})
  if (removable) $('#disconnect').onclick = () => {
    disconnect()
    shuttle.forget()
    dialog.close()
    onChange()
  }
  form.onsubmit = event => {
    event.preventDefault()
    let next
    try {
      next = origin(url.value)
    } catch (error) {
      url.setCustomValidity(error.message)
      url.reportValidity()
      return
    }
    remember('theme', root.dataset.theme)
    remember('server', next)
    if (next !== server) {
      connect('')
      dialog.close()
      onChange()
      location.assign(next + '/#inbox')
      return
    }
    const mapping = {...ws?.notebookProjects}
    for (const select of form.querySelectorAll('[data-notebook]')) {
      if (select.value === '-') continue
      if (select.value) mapping[select.dataset.notebook] = select.value
      else delete mapping[select.dataset.notebook]
    }
    if (ws && JSON.stringify(mapping) !== JSON.stringify(ws.notebookProjects)) {
      setNotebooks(ws.shuttle.host,mapping)
    }
    if (token.value.trim()) {
      connect(token.value)
      onChange()
    }
    if (shuttleToken?.value.trim()) onShuttle(originAtOpen, shuttleToken.value)
    dialog.close()
  }
  if (!connected() && !$('#credential').hidden) token.focus()
}
