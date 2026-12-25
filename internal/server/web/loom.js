// Loom owns attribution. A bare ticket, an overlapping time or an execution
// inferred under multiple runs is never enough to join two records.
export const sessionKey = ref => ref?.agent && ref.session_id ? ref.agent + '/' + ref.session_id : ''
export const certain = run => !(run.unresolved && run.transcript_basis === 'transcript')
const selected = (id, selection) => id?.includes('/') && selection.has(id.split('/')[0])

export function sessionRow(s, selection) {
  const id = sessionKey(s)
  const tickets = (s.tickets || []).map(t => t.id).filter(t => selected(t,selection))
  const projects = [...new Set([s.project,...tickets.map(t => t.split('/')[0])].filter(p => selection.has(p)))]
  if (!id || !projects.length) return
  const runs = (s.runs || []).filter(r => (!r.ticket?.includes('/') || selected(r.ticket,selection)) && certain(r))
  const outcomes = new Set(runs.map(r => r.outcome || 'unknown'))
  const state = !runs.length ? 'unlinked' : outcomes.size > 1 ? 'mixed' : [...outcomes][0]
  const delivery = s.transcript_delivery || {}
  const current = delivery.summary_current
  const seen = s.end || s.start
  return {...s, id, tickets, ticket:tickets[0], projects, project:projects[0], runs, state, seen,
    reference:id, changed:seen ? Date.parse(seen) : null, title:s.title || s.model || s.session_id,
    ambiguous:(s.runs || []).some(r => !certain(r)),
    delivery:current === true ? 'current' : current === false ? 'behind' : delivery.received?.state || 'unknown'}
}

export function workerIDs(row) {
  const segments = row.full?.segments || []
  return [...new Set(segments.map(s => s.worker_run_id).filter(Boolean))]
}

export function relatedJob(ws,run) {
  if (!certain(run)) return
  const found = ws.jobs.all.filter(j => (!run.ticket?.includes('/') || j.ticket === run.ticket) &&
    workerIDs(j).includes(run.run_id))
  return found.length === 1 ? found[0] : undefined
}

export function executionName(e) {
  const slot = e.lens ? e.lens + ' · Round ' + (e.round ?? '—') :
    e.stage ? e.stage + ' · Round ' + (e.stage_occurrence ?? '—') : e.kind || 'Run'
  return slot + (e.attempt != null ? ' · Attempt ' + e.attempt : '')
}

export async function readPages(read, resource, args, receive) {
  const visited = new Set()
  let cursor
  do {
    const page = await read(resource, {...args, cursor})
    if (page.state === 'unavailable') throw new Error('Loom unavailable · ' + (page.reason?.code || 'unknown cause'))
    if (page.state === 'not_found') throw new Error('Loom has no summary for this session.')
    if (!['ok','empty'].includes(page.state)) throw new Error('Unexpected Loom report.')
    if (receive(page) === false) break
    cursor = page.next_cursor
    if (cursor && visited.has(cursor)) throw new Error('Loom repeated a page.')
    visited.add(cursor)
  } while (cursor)
}

// Keep one in-memory selection until refresh, disconnect or a change of scope.
// Listing every checkout can take seconds. A layout change must not refetch it.
export class Loom {
  constructor(request) {
    this.request = request
  }

  select(graph, projects) {
    const scope = JSON.stringify([...projects].sort())
    if (this.graph !== graph || this.scope !== scope) {
      this.controller?.abort()
      this.controller = new AbortController()
      this.graph = graph
      this.scope = scope
      this.data = {state:!graph?.loom_available ? 'disabled' : projects.length ? 'idle' : 'ready',
        projects, rows:[], byID:new Map(), reports:new Map()}
    }
    return this.data
  }

  async load() {
    const data = this.data
    const selection = new Set(data.projects)
    const signal = this.controller.signal
    data.state = 'loading'
    try {
      const read = (name,args) => this.request('loom/'+name,args,signal)
      await readPages(read,'sessions',{projects:data.projects},page => {
        if (!Array.isArray(page.sessions)) throw new Error('Loom did not return a session list.')
        data.coverage = page.coverage
        for (const raw of page.sessions) {
          const row = sessionRow(raw,selection)
          if (row) data.byID.set(row.id,row)
        }
      })
      if (data.coverage?.checkouts_failed) data.issue = 'Partial data · Loom could not resolve ' +
        data.coverage.checkouts_failed + ' checkouts.'
      data.state = 'ready'
    } catch (error) {
      if (signal.aborted || error.kind === 'unauthenticated') throw error
      data.state = data.byID.size ? 'partial' : 'offline'
      data.issue = (data.byID.size ? 'Partial data · ' : '') + error.message
    }
    data.rows = [...data.byID.values()]
  }

  async session(row,signal,range) {
    let report
    const read = (name,args) => this.request('loom/'+name,args,signal)
    await readPages(read,'session-report',{agent:row.agent,session:row.session_id,...range},page => {
      if (sessionKey(page.session) !== row.id || !Array.isArray(page.events)) {
        throw new Error('Loom did not return the requested session.')
      }
      if (!report) report = {...page,events:[]}
      report.events.push(...page.events)
      // The first page already carries tool totals for the whole session.
      return Boolean(range)
    })
    return report
  }

  async report(run,ticket,signal) {
    const {reports} = this.data
    const report = reports.get(run) || await this.request('loom/run-report',{run},signal)
    if (report.run?.run_id !== run || (report.run.ticket && report.run.ticket !== ticket) ||
        !Array.isArray(report.executions) || !Array.isArray(report.lenses)) {
      throw new Error('Loom did not return the requested run.')
    }
    reports.set(run,report)
    return report
  }
}
