import {duration, sessionLink} from './evidence.js'
import {icon} from './icons.js'
import {events, intervals, overlaps, periods, timeWindow} from './insights.js'
import {resourceRows, resourceTop, ticketReference, when} from './resource.js'
import {badge, count, escape, priority, projectName, prose, rowLink, stamp, title} from './ui.js'

const kinds = ['session','commit','ticket','job']
const agents = ws => [...new Set(ws.loom.rows.map(s => s.agent))].sort()
const date = ms => new Date(ms).toISOString()
const period = f => f.period || 'day'

export const activity = {
  key:'activity',label:'Activity',fields:['period','kind','agent','interval'],
  sorts:[['last','Last event'],['first','Start'],['title','Record'],['label','Event'],['project','Project'],['agent','Agent']],
  columns:[['title','Record'],['label','Event'],['last','When'],['agent','Agent'],['project','Project']],
  controls:ws => [
    ['period','Last 24 hours',periods.slice(1),'clock'],
    ['kind','All events',kinds.map(k => [k,title(k)]),'pulse'],
    ['agent','All agents',agents(ws).map(a => [a,a]),'person']
  ],
  items:(ws,board,f) => {
    const range = timeWindow(ws.asOf,period(f),f.interval)
    return events(ws).filter(e => overlaps(e,range))
  },
  matches:(r,f) => (!f.kind || r.kind === f.kind) && (!f.agent || r.agent === f.agent),
  search:r => [r.label,r.agent,r.job?.reference,r.commit?.hash,r.session?.id,...(r.session?.tickets || [])],
  problem:() => '',
  summary:timeline,
  cells:r => `<span>${escape(r.label)}</span>${when(date(r.last))}<small>${escape(r.agent || '—')}</small><small>${escape(projectName(r.project))}</small>`,
  detail:renderEvent
}

function timeline(ws,rows,f) {
  const all = f.interval ? resourceRows(ws,activity,{...f,interval:''}) : rows
  const bins = intervals(all,ws.asOf,period(f))
  const peak = Math.max(1,...bins.map(b => b.total))
  const issue = ['loading','idle'].includes(ws.loom.state) ? 'Reading Loom…' :
    ws.loom.state === 'disabled' ? 'Loom unconfigured' : ws.loom.issue
  const missing = [issue,ws.shuttle.state === 'ready' ? '' : 'Shuttle ' + ws.shuttle.state].filter(Boolean)
  const range = timeWindow(ws.asOf,period(f),f.interval)
  const ticks = period(f) === 'day' ? [24,18,12,6] : period(f) === 'week' ? [7,5,3,1] : [30,20,10]
  const unit = period(f) === 'day' ? 'h' : 'd'
  return `<section class="panel timeline" aria-label="Activity by interval">
    <div class="insight-line">
      <label class="interval-picker"><strong>${stamp(range.from)} – ${stamp(range.until)}</strong>${icon('down',14)}
        <select id="interval-picker" aria-label="Choose activity interval">
          <option value="">Full range</option>
          ${bins.map((b,i) => `<option value="${i}" ${String(i) === f.interval ? 'selected' : ''}>
            ${stamp(b.from)} – ${stamp(b.until)} · ${b.total}</option>`).join('')}
        </select></label>
      ${f.interval ? '<button data-action="interval" data-value="">Show full range</button>' : ''}
      ${missing.length ? `<span>${escape(missing.join(' · '))}</span>` : ''}
    </div>
    <div class="activity-bars">${bins.map((b,i) => {
      const label = stamp(b.from) + ' – ' + stamp(b.until) + ' · ' + b.total + ' records'
      return `<button data-action="interval" data-value="${i}" aria-pressed="${String(i) === f.interval}"
        title="${label}" aria-label="${label}" ${!b.total ? 'disabled' : ''}>
        ${kinds.filter(kind => b[kind]).map(kind => `<span class="plot-${kind}" style="height:${100*b[kind]/peak}%"></span>`).join('')}
      </button>`
    }).join('')}</div>
    <div class="time-axis" aria-hidden="true">${ticks.map(n =>
      `<span style="left:${100*(1-n/ticks[0])}%">−${n}${unit}</span>`).join('')}<span>Now</span></div>
    <div class="insight-line legend">${kinds.map(kind =>
      `<span><i class="plot-${kind}"></i>${title(kind)} ${count(rows.filter(r => r.kind === kind).length)}</span>`).join('')}</div>
  </section>`
}

function eventLabel(e) {
  switch (e.type) {
    case 'tool_call': return e.tool_call?.name || e.tool_call?.kind || 'Tool call'
    case 'error': return e.error?.source || 'Error'
    case 'turn': return e.turn?.model || 'Turn'
    case 'commit': return e.commit?.subject || 'Commit'
    case 'subagent': return e.subagent?.agent_type || 'Subagent'
    default: return e.type
  }
}

async function renderEvent(panel,ws,r,{mobile,loom,signal,filters}) {
  const format = value => prose(value,ws.records,r.project)
  const session = r.kind === 'session'
  const ticket = ws.records.get(r.ticket)
  panel.innerHTML = resourceTop(activity,r,mobile) + `<div class="reader-grid"><div>
    <h2>${format(r.title)}</h2>
    <div class="metadata">${escape(r.label)} · ${when(date(r.first))}
      ${r.first !== r.last ? ' – ' + when(date(r.last)) : ''} ${escape(r.agent)}</div>
    ${ticket ? `<div class="metadata">${badge(ticket.status)}${priority(ticket)}${escape(projectName(ticket.project))}</div>` : ''}
    ${r.kind === 'ticket' && ticket ? `<section><h3>Ticket history</h3>
      <p>Created ${when(ticket.created)}</p>
      ${ticket.updated ? `<p>Last updated ${when(ticket.updated)}</p>` : ''}
      ${ticket.closed ? `<p>Finished ${when(ticket.closed)}</p>` : ''}
    </section>` : ''}
    ${r.commit ? `<p>${escape(r.commit.hash)} · ${escape(r.commit.branch || 'Unknown branch')}</p>` : ''}
    ${(session ? r.session.tickets : r.ticket ? [r.ticket] : []).map(id => ticketReference(ws,id)).join('')}
    ${r.session ? sessionLink(ws,r.session) : ''}
    ${r.job ? `<p><a href="${rowLink('runs',r.job.id)}">Open job ${escape(r.job.reference)} ${icon('right',14)}</a> · ${escape(r.job.stateName)}</p>` : ''}
    ${session ? '<section><h3>Events in interval</h3><div class="interval-events" role="status">Reading events…</div></section>' : ''}
    </div></div>`
  if (!session) return
  const target = panel.querySelector('.interval-events')
  try {
    const range = timeWindow(ws.asOf,period(filters),filters.interval)
    const report = await loom.session(r.session,signal,{since:date(range.from),until:date(range.until)})
    if (signal.aborted) return
    const rows = report.events.filter(e => {
      const first = Date.parse(e.at)
      return overlaps({first,last:first + (e.duration_ms || 0)},range)
    })
    target.innerHTML = rows.length ? '' : 'No timed events in this part of the session.'
    const more = document.createElement('button')
    more.className = 'secondary'
    more.textContent = 'Show more events'
    let offset = 0
    more.onclick = () => {
      more.remove()
      target.insertAdjacentHTML('beforeend',rows.slice(offset,offset+60).map(e =>
        `<div class="evidence"><strong>${format(eventLabel(e))}</strong>
          <p>${escape(e.type)} · ${when(e.at)} · ${duration(e.duration_ms)}</p></div>`).join(''))
      offset += 60
      if (offset < rows.length) target.append(more)
    }
    more.onclick()
  } catch (err) {
    if (!signal.aborted) target.textContent = err.message
  }
}
