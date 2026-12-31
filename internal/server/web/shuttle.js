import {escape, stamp} from './ui.js'

const version = 'weft-service/v2'
const invalid = message => Object.assign(new Error(message), {kind:'shuttle_incompatible'})
const id = value => typeof value === 'string' && /^[a-zA-Z0-9-]{1,64}$/.test(value)
const qualified = value => typeof value === 'string' && /^[^/\s]+\/[^/\s]+$/.test(value)
const validTicket = row => qualified(row?.ticket) && row.ticket.startsWith(row.project + '/')
const project = /^[a-z0-9][a-z0-9-]*$/
const states = ['grooming','groomed','rework']
const validReport = report => states.includes(report.state) && (report.state === 'grooming' || Number.isFinite(Date.parse(report.groomed_at)))
const validRow = (row, name) => row?.project === name && qualified(row.id) && row.id.startsWith(name + '/') &&
  Number.isFinite(Date.parse(row.updated)) && (!row.report || (typeof row.report.words === 'string' && validReport(row.report))) &&
  (row.observer?.kind !== 'finding' || (Array.isArray(row.observer.facts) && validReport(row.observer)))

// Run IDs are host-local. A resumed segment is still the same job. Never
// match a question from an earlier segment or another ticket by title.
export function scopeShuttle(data, selection) {
  const visible = row => selection.has(row.project)
  const questions = new Map(data.questions.map(q => [q.question_id,q]))
  const runs = data.runs.filter(visible).map(r => {
    const q = questions.get(r.question_id)
    const question = q && q.run_id === r.run_id && q.ticket === r.ticket &&
      q.segment === r.segment && q.state === 'pending' ? q : null
    return {...r, id:data.host + '/' + r.run_id, host:data.host, question}
  })
  return {...data, runs, queue:data.queue.filter(visible), questions:runs.flatMap(run => run.question ? [run.question] : [])}
}

function empty(origin, state) {
  return {origin, state, capabilities:new Map(), issues:[], failed:new Set(), runs:[], questions:[], queue:[], catalog:new Map()}
}

// A refresh starts from nothing. Until it settles, the previous read of the
// same connection still says which decisions are waiting.
export const settled = data => data.state === 'loading' && data.last ? data.last : data

// Whether Shuttle or the adapter answered that nothing was written. After any
// other failure the outcome is unknown and only the same request may be sent.
// A missing or refused token says that of this attempt alone, not of an
// uncertain one it retries.
export const refused = (err, retried) => err.kind === 'shuttle_token' ? !retried :
  err.kind === 'unauthenticated' || err.status === 501 || (err.status >= 400 && err.status < 500)

export class Shuttle {
  #token = ''
  // Entered here and not yet accepted, as for the Ticket token.
  #entered = false
  #saved
  #onRefused
  #controller
  #connection = new AbortController()
  #details = new Map()
  data = empty('', 'disabled')

  // saved keeps the token with the origin it was entered for.
  constructor(request, saved = {read() {}, write() {}, drop() {}}, onRefused = () => {}) {
    this.request = request
    this.#saved = saved
    this.#onRefused = onRefused
  }

  configure(origin = '', token = '') {
    this.#controller?.abort()
    this.#connection.abort()
    this.#connection = new AbortController()
    this.#details.clear()
    this.#token = token.trim()
    this.#entered = this.connected
    if (origin && !this.connected) this.#restore(origin)
    this.data = empty(origin, origin ? 'disconnected' : 'disabled')
  }

  #restore(origin) {
    const saved = this.#saved.read()
    if (saved?.origin === origin) this.#token = saved.token
    else if (saved) this.#saved.drop()
  }

  get remembered() { return Boolean(this.#saved.read()) }

  forget() { this.#saved.drop() }

  // Any read or action can be the one that learns the token no longer works.
  // What was read before stays on screen until the next refresh.
  #refuse(token, message) {
    if (this.#saved.read()?.token === token) this.#saved.drop()
    if (token !== this.#token) return
    this.#token = ''
    this.#entered = false
    this.data.refused = message
    this.#onRefused()
  }

  get connected() { return Boolean(this.#token) }

  // A refresh replaces reads. A write outlives it, so only the end of the
  // connection cuts one short.
  async read(path, signal, host = this.data.host, operation) {
    signal ??= operation ? this.#connection.signal : this.#controller?.signal
    if (!this.connected) throw Object.assign(new Error('Enter a Shuttle token in Settings.'), {kind:'shuttle_token'})
    const token = this.#token, connection = this.#connection, {origin} = this.data
    const headers = {'X-Weaver-Shuttle-Origin':origin, 'X-Weaver-Shuttle-Token':token}
    if (host) headers['X-Weaver-Shuttle-Host'] = host
    if (operation) headers['Idempotency-Key'] = operation.key
    const body = operation && {contract_version:version, ...operation.body}
    let result
    try {
      result = await this.request('shuttle/' + path, body, signal, headers)
    } catch (err) {
      if (err.kind === 'shuttle_token') this.#refuse(token,err.message)
      throw err
    }
    if (result?.contract_version !== version || !id(result.host_id) ||
        !Number.isSafeInteger(result.as_of) || result.as_of < 0) throw invalid('Expected a Shuttle v2 response.')
    if (this.#entered && connection === this.#connection) {
      this.#entered = false
      this.#saved.write({origin,token})
    }
    if (host && result.host_id !== host) throw Object.assign(new Error('Shuttle changed host. Refresh to reconnect.'), {kind:'shuttle_changed'})
    return result
  }

  // The history index has no stage, stall or price. Read selected jobs
  // with bounded concurrency. Retained terminal runs can reuse their exact
  // host / run / update revision across refreshes.
  async details(selection, activeOnly) {
    const data = this.data
    const pending = data.runs.filter(r => selection.has(r.project) && !r.full && !r.detailError &&
      (!activeOnly || r.state !== 'over'))
    if (!pending.length) return
    const {signal} = this.#controller
    const worker = async () => {
      while (pending.length && !signal.aborted) {
        const row = pending.shift()
        const key = [data.host,row.run_id,row.ticket,row.updated_at].join('|')
        try {
          let full = this.#details.get(key)
          if (!full) {
            const {run} = await this.read('runs/' + row.run_id, signal, data.host)
            if (signal.aborted) return
            if (!run || run.run_id !== row.run_id || run.ticket !== row.ticket ||
                run.project !== row.project || run.updated_at !== row.updated_at ||
                !Array.isArray(run.stages) || !Array.isArray(run.segments)) {
              throw new Error('Job changed or the response did not match. Refresh Runs.')
            }
            full = run
            if (run.state === 'over' && run.updated_at) this.#details.set(key,full)
          }
          row.full = full
        } catch (err) {
          if (err.kind === 'unauthenticated') throw err
          if (signal.aborted) return
          row.detailError = err.message
        }
      }
    }
    await Promise.all(Array.from({length:Math.min(5,pending.length)},worker))
  }

  // Each project is a read of its own, so one that fails leaves the others.
  // Root and names outside the contract's grammar are never served. Returns
  // whether there was anything left to read.
  async tickets(projects) {
    const {data} = this
    const names = served(data,'catalog') ? projects.filter(name => project.test(name) && !data.catalog.has(name)) : []
    const {signal} = this.#controller
    await Promise.all(names.map(async name => {
      data.catalog.set(name,[])
      try {
        const {tickets} = await this.read('tickets?project=' + name, signal, data.host)
        if (!Array.isArray(tickets) || !tickets.every(row => validRow(row,name))) throw invalid('Invalid ticket data.')
        data.catalog.set(name,tickets)
      } catch (err) {
        // A refresh ended this read, and may be showing this data meanwhile.
        if (signal.aborted) return data.catalog.delete(name)
        data.issues.push('reports in ' + name + ' · ' + err.message)
        if (data.state === 'ready') data.state = 'partial'
        if (['shuttle_changed','shuttle_token','unauthenticated'].includes(err.kind)) throw err
      }
    }))
    return names.length > 0
  }

  async refresh(origin, projects = []) {
    if (!origin || origin !== this.data.origin) this.configure(origin)
    if (!this.connected) {
      const {refused} = this.data
      if (refused) this.data = {...empty(origin,'refused'), issues:[refused]}
      return
    }
    this.#controller?.abort()
    const {signal} = this.#controller = new AbortController()
    // Only a completed read is carried forward, never one cut short here.
    const last = this.data.state === 'loading' ? this.data.last : this.data
    const data = this.data = {...empty(origin,'loading'), last:last?.host ? last : undefined}
    try {
      const discovery = await this.read('service',signal)
      if (signal.aborted) return
      const service = discovery.service
      if (!service?.service_versions?.includes(version) || !Array.isArray(service.capabilities) || !service.host_name) {
        throw invalid('Shuttle does not advertise a compatible v2 service.')
      }
      data.host = discovery.host_id
      data.name = service.host_name
      data.build = service.host_build
      data.asOf = discovery.as_of
      for (const capability of service.capabilities) {
        if (!capability?.id || !['served','not_served'].includes(capability.state)) throw invalid('Invalid capability response.')
        data.capabilities.set(capability.id, capability)
      }
      const load = async (capability, fn) => {
        if (!served(data,capability)) {
          data.issues.push(unavailable(data,capability))
          data.failed.add(capability)
          return
        }
        try {
          await fn()
        } catch (err) {
          if (['shuttle_changed','shuttle_token','unauthenticated'].includes(err.kind)) throw err
          data.issues.push(capability + ' · ' + err.message)
          data.failed.add(capability)
          if (capability === 'history') data.historyIssue = err.message
        }
      }
      const read = async path => {
        const page = await this.read(path, signal, data.host)
        if (page.as_of < discovery.as_of) throw new Error('Response predates service discovery.')
        data.asOf = Math.max(data.asOf,page.as_of)
        return page
      }
      await Promise.all([
        load('history', async () => {
          const seen = new Set()
          let before
          do {
            const page = await read('runs' + (before ? '?before=' + before : ''))
            if (!Array.isArray(page.runs) || !page.page) throw invalid('Invalid run history.')
            for (const run of page.runs) {
              if (!validTicket(run) || !id(run.run_id) || seen.has(run.run_id)) throw invalid('Invalid or repeated run.')
              seen.add(run.run_id)
              data.runs.push(run)
            }
            const cursor = page.page.next_before
            if (cursor !== null && (!id(cursor) || cursor !== page.runs.at(-1)?.run_id)) throw invalid('Invalid history cursor.')
            before = cursor
          } while (before && !signal.aborted)
        }),
        load('questions', async () => {
          const {questions} = await read('questions')
          if (!Array.isArray(questions) || !questions.every(q => qualified(q?.ticket) && id(q.run_id) &&
              id(q.question_id) && Number.isInteger(q.segment) && Number.isInteger(q.attempt))) throw invalid('Invalid question data.')
          data.questions = questions
        }),
        load('queue', async () => {
          const {queue} = await read('queue')
          if (!Array.isArray(queue?.entries) || !queue.entries.every(validTicket)) throw invalid('Invalid queue data.')
          data.queue = queue.entries
        }),
        ...(projects.some(name => project.test(name)) ? [load('catalog', () => this.tickets(projects))] : [])
      ])
      if (signal.aborted) return
      data.state = data.issues.length ? 'partial' : 'ready'
      data.updated = new Date()
      data.last = undefined
    } catch (err) {
      if (signal.aborted) return
      this.#controller.abort()
      if (err.kind === 'unauthenticated') throw err
      const state = err.kind === 'shuttle_incompatible' ? 'incompatible' : err.kind === 'shuttle_token' ? 'refused' : 'unavailable'
      this.data = {...empty(origin,state), issues:[err.message]}
    }
  }
}

export const served = (data,key) => data.capabilities.get(key)?.state === 'served'
export const unavailable = (data,key) => data.capabilities.get(key)?.reason || key + ' is unavailable on this host.'

export function shuttleSettings(shuttle) {
  const data = shuttle.data
  if (!data.origin) return ''
  const capabilities = [...data.capabilities.values()].map(c =>
    `<li>${escape(c.id)} · ${c.state === 'served' ? 'Available' : escape(c.reason || 'Unavailable')}</li>`).join('')
  return `<fieldset id="shuttle-connection"><legend>Shuttle · ${escape(data.refused ? 'refused' : data.state)}</legend>
    <p>${escape(data.origin)}</p>
    ${data.host ? `<p>${escape(data.name)} · ${escape(data.host)} · ${escape(data.build)}</p>` : ''}
    ${data.updated ? `<p>Read ${stamp(data.updated)} · sequence ${data.asOf}</p>` : ''}
    ${data.issues.map(issue => `<p>${escape(issue)}</p>`).join('')}
    ${capabilities ? `<details><summary>Capabilities</summary><ul>${capabilities}</ul></details>` : ''}
    <label>Shuttle token<input type="password" id="shuttle-token" autocomplete="off" spellcheck="false"
      placeholder="${shuttle.connected ? 'Leave blank to keep the Shuttle token' : 'Separate from your Ticket token'}"></label>
    <p>Saved in this browser for this Shuttle address. Disconnect Shuttle removes it, and so does Disconnect.</p>
    ${shuttle.connected ? '<button type="button" id="forget-shuttle">Disconnect Shuttle</button>' : ''}
  </fieldset>`
}
