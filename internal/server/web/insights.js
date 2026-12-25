import {sessionKey} from './loom.js'
import {costSummary, runCost} from './run-model.js'

const day = 86400000
export const periods = [['day','Last 24 hours'],['week','Last 7 days'],['month','Last 30 days']]

export function timeWindow(asOf,period,slot = '') {
  const days = {day:1,week:7,month:30}[period] || 1
  const count = days === 1 ? 24 : days
  const width = day * days / count
  const from = asOf - count * width
  const selected = slot !== '' && Number.isInteger(+slot) && +slot >= 0 && +slot < count
  return {from:selected ? from + slot * width : from, until:selected ? from + (+slot+1)*width : asOf, width,count}
}

// Loom includes a session with a last observation exactly at the lower bound.
// The upper bound is exclusive for both intervals and instantaneous events.
export const overlaps = (row, range) => row.last >= range.from && row.first < range.until

export function events(ws) {
  const rows = []
  function add(kind,key,project,ticket,label,title,at,end,extra = {}) {
    const first = Date.parse(at || end), last = Date.parse(end || at)
    if (!Number.isFinite(first) || !Number.isFinite(last)) return
    rows.push({id:kind+'/'+key, kind, project, ticket, label, title, first, last, reference:label,...extra})
  }
  for (const t of ws.tickets) {
    const addTicket = (action,stamp) => add('ticket',action+'/'+t.id,t.project,t.id,action,t.title,stamp)
    addTicket('Created',t.created)
    if (t.closed) addTicket(t.status === 'done' ? 'Completed' : 'Closed',t.closed)
    if (t.updated && t.updated !== t.created && t.updated !== t.closed) addTicket('Updated',t.updated)
  }
  for (const job of ws.jobs.all) {
    if (!job.run_id) continue
    add('job',job.id,job.project,job.ticket,'Job',job.title,job.created_at,job.ended_at || job.updated_at,{job})
  }
  const commits = new Set()
  for (const s of ws.loom.rows) {
    add('session',s.id,s.project,s.ticket,'Session',s.title,s.start,s.end,
      {session:s,agent:s.agent,projects:s.projects})
    for (const c of s.commits || []) {
      if (!c.hash || !c.committed_at || (c.ticket && !s.tickets.includes(c.ticket))) continue
      const project = c.ticket?.split('/')[0] || s.project
      const key = project + '/' + c.hash
      if (commits.has(key)) continue
      commits.add(key)
      add('commit',key,project,c.ticket,'Commit',c.subject || c.hash,c.committed_at,null,
        {session:s,agent:s.agent,commit:c})
    }
  }
  return rows
}

export function intervals(rows,asOf,period) {
  const {from,width,count} = timeWindow(asOf,period)
  return Array.from({length:count},(_,i) => {
    const bucket = {from:from+i*width,until:from+(i+1)*width,total:0,session:0,commit:0,ticket:0,job:0}
    for (const row of rows) {
      if (!overlaps(row,bucket)) continue
      bucket[row.kind]++
      bucket.total++
    }
    return bucket
  })
}

export function jobAttempts(ws) {
  return ws.jobs.all.filter(job => job.run_id).map(job => {
    const stages = job.full?.stages || []
    const agents = [...new Set(stages.map(s => s.backend).filter(Boolean))]
    const agent = agents.length > 1 ? 'Multiple agents' : agents[0] || 'Unattributed'
    const timed = stages.map(s => s.processing_ms).filter(Number.isFinite)
    return {...job, id:'job/'+job.id, job, agent, at:job.created_at, first:Date.parse(job.created_at),
      elapsed:timed.length ? timed.reduce((x,y) => x+y,0) : null, incompleteTime:timed.length < stages.length}
  })
}

// cost-report prices an invocation, which can cover several recorded runs.
// Neither a shared ticket nor a shared session makes two invocations one.
export function invocationAttempts(ws) {
  const seen = new Map()
  return (ws.loom.costs?.runs || []).flatMap(c => {
    const project = c.ticket?.split('/')[0]
    if (!c.ticket?.includes('/') || !ws.selection.has(project) || !sessionKey(c)) return []
    const ref = sessionKey(c)
    const key = [ref,c.ticket,c.invoked_at].join('/')
    const ordinal = (seen.get(key) || 0) + 1
    seen.set(key,ordinal)
    const parts = [c.cost_usd,c.subagent_cost_usd].filter(Number.isFinite)
    return [{id:'invocation/'+key+'/'+ordinal, project, agent:c.agent, ticket:c.ticket, invocation:c,
      title:ws.records.get(c.ticket)?.title || 'Ticket unavailable', reference:ref, at:c.invoked_at,
      first:c.invoked_at ? Date.parse(c.invoked_at) : null, elapsed:c.wall_clock_ms,
      usd:parts.length ? parts.reduce((x,y) => x+y,0) : null, missing:parts.length !== 2}]
  })
}

export function totals(rows) {
  const cost = costSummary(rows)
  const measured = rows.filter(r => r.elapsed != null)
  return {...cost,elapsed:measured.length ? measured.reduce((sum,row) => sum+row.elapsed,0) : null,
    untimed:rows.filter(r => r.elapsed == null || r.incompleteTime).length}
}

export function stageCost(stage) {
  return runCost({stages:[stage]})
}
