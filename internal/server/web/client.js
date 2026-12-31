import {toast} from './ui.js'

export function readPreference(key, fallback) {
  try {
    return JSON.parse(localStorage.getItem('weaver.' + key)) ?? fallback
  } catch {
    return fallback
  }
}

export function remember(key, value) {
  try {
    localStorage.setItem('weaver.' + key, JSON.stringify(value))
    return true
  } catch {
    toast('Preferences could not be saved in this browser.')
    return false
  }
}

export function origin(address) {
  const url = new URL(address)
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password ||
      url.pathname !== '/' || url.search || url.hash) {
    throw new Error('Enter the server origin, including http:// or https://, without a path.')
  }
  return url.origin
}

export const server = location.origin
const saved = stored('token')
let token = saved.read() || ''
// Entered here and not yet accepted. A token is saved once, when it first
// works, so a tab still using it cannot restore what another tab removed.
let entered = false
let connection = new AbortController()

export function connect(credential) {
  connection.abort()
  connection = new AbortController()
  token = credential.trim()
  entered = connected()
}

export function disconnect() {
  connect('')
  saved.drop()
}

export function connected() {
  return token !== ''
}

export function remembered() {
  return Boolean(saved.read())
}

export async function request(operation, body, signal, extraHeaders = {}) {
  const sent = token
  const headers = {...extraHeaders, Authorization: 'Bearer ' + sent}
  if (body) headers['Content-Type'] = 'application/json'
  const timeout = operation === 'loom/knowledge/review' ? 125000 : 30000
  const signals = [connection.signal, AbortSignal.timeout(timeout)]
  if (signal) signals.push(signal)
  let response
  try {
    response = await fetch(server + '/api/' + operation, {
      method: body ? 'POST' : 'GET', headers, credentials: 'omit', redirect: 'error',
      cache: 'no-store', body: body ? JSON.stringify(body) : undefined,
      signal: AbortSignal.any(signals)
    })
  } catch (error) {
    if (error.name === 'AbortError') throw error
    throw new Error('Could not reach ' + server + '. Check the address and connection.')
  }
  if (response.status === 401) {
    if (sent === token) entered = false
    // Another tab may have saved a newer one.
    if (saved.read() === sent) saved.drop()
  }
  if (response.status === 401 || response.status === 403) {
    throw Object.assign(new Error('The server refused this token. Check it in Settings.'), {kind: 'unauthenticated'})
  }
  let data
  try {
    data = await response.json()
  } catch {
    throw new Error('The server did not return a Ticket response.')
  }
  if (!response.ok) {
    throw Object.assign(new Error(data.error || 'Ticket request failed (' + response.status + ').'), {kind: data.kind, status: response.status})
  }
  if (entered && sent === token) {
    entered = false
    saved.write(sent)
  }
  return data
}

export function readLocal(name, fallback) {
  return readPreference(server + '.' + name, fallback)
}

export function saveLocal(name, value) {
  return remember(server + '.' + name, value)
}

// A value this browser keeps for this server until it is dropped.
export function stored(name) {
  return {
    read: () => readLocal(name, null),
    write: value => saveLocal(name, value),
    drop() {
      try {
        localStorage.removeItem('weaver.' + server + '.' + name)
      } catch { /* A browser that refuses storage saved nothing. */ }
    }
  }
}
