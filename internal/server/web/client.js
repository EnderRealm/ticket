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
let token = ''
let connection = new AbortController()

export function connect(credential) {
  connection.abort()
  connection = new AbortController()
  token = credential.trim()
}

export function connected() {
  return token !== ''
}

export async function request(operation, body, signal, extraHeaders = {}) {
  const headers = {...extraHeaders, Authorization: 'Bearer ' + token}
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
  return data
}

export function readLocal(name, fallback) {
  return readPreference(server + '.' + name, fallback)
}

export function saveLocal(name, value) {
  return remember(server + '.' + name, value)
}
