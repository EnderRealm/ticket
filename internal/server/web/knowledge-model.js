export const universal = 'universal'
export const skipKey = item => JSON.stringify([item.ref,item.revision])
export const inScope = (ws,id) => id?.includes('/') && ws.selection.has(id.split('/')[0])
export const states = ['candidate','validated','rejected','filed']

export function catalog(ws,doc,skipped) {
  if (!['ok','empty'].includes(doc.state) || !Array.isArray(doc.items)) {
    throw new Error(doc.reason?.detail || 'Loom did not return a knowledge list.')
  }
  const byID = new Map()
  for (const item of doc.items) {
    if (item.scope !== universal && !ws.selection.has(item.scope)) continue
    if (!item.ref || !item.revision || !states.includes(item.state)) throw new Error('Incomplete Loom item identity.')
    const skip = item.state === 'candidate' && skipped.has(skipKey(item))
    const ticket = inScope(ws,item.filed_as) ? item.filed_as : item.tickets?.find(id => inScope(ws,id))
    const row = {...item,id:item.ref,name:item.id,title:item.title || item.id,project:item.scope,
      reference:item.ref,changed:Date.parse(item.modified_at),kind:item.type, ticket, skip,
      rank:skip ? 4 : states.indexOf(item.state)}
    byID.set(row.id,row)
  }
  const rows = [...byID.values()]
  for (const r of rows) {
    const edges = [...(r.conflicts || []),...(r.contradicted_by || [])]
    r.related = [...new Set(edges.flatMap(edge => edge.refs || []).filter(ref => byID.has(ref)))]
    r.tickets = (r.tickets || []).filter(id => inScope(ws,id))
    r.sources = (r.sources || []).filter(s => !s.project || s.project === universal || ws.selection.has(s.project))
    r.records = r.sources.length + (r.evidence || []).length
  }
  const issue = doc.complete === false ? 'Partial knowledge · Loom skipped unreadable files. Conflicts and filing links may be missing.' : ''
  return {rows,byID,issue}
}

export function sourceSession(ws,source) {
  if (!source.session || source.session === 'n/a') return
  const exact = ws.loom.rows.filter(row => row.session_id === source.session &&
    (!source.project || source.project === universal || row.projects.includes(source.project)))
  return exact.length === 1 ? exact[0] : undefined
}

export function actions(item) {
  if (item.state === 'rejected') return ['restore']
  if (item.state === 'validated') {
    return item.type === 'truth' && item.scope !== universal ? ['edit','copy_to_universal'] : ['edit']
  }
  if (item.state !== 'candidate' || item.status !== 'candidate') return []
  return [item.type === 'ticket' ? 'file' : 'validate',item.skip ? 'unskip' : 'skip','edit','reject']
}

export function compareOptions(ws,item) {
  return ws.loom.knowledge.rows.filter(row => row.id !== item.ref && row.state === 'validated' &&
    (row.scope === item.scope || row.scope === universal || item.related.includes(row.id)))
    .sort((a,b) => Number(item.related.includes(b.id)) - Number(item.related.includes(a.id)) ||
      Number(b.name === item.name) - Number(a.name === item.name) || a.title.localeCompare(b.title))
}

export function checkedItem(row,doc) {
  if (doc.state !== 'ok') throw new Error(doc.reason?.detail || 'This item is unavailable.')
  const item = doc.item
  if (item?.ref !== row.ref || item.scope !== row.scope || item.revision !== row.revision ||
      item.state !== row.state || typeof item.body !== 'string') {
    throw new Error('This item changed since the list was loaded. Refresh to review the latest version.')
  }
  return {...row,body:item.body}
}

export function checkFiling(item,doc) {
  if (doc.state !== 'ok') throw new Error(doc.reason?.detail || 'Duplicate search unavailable.')
  if (doc.ref !== item.ref || doc.revision !== item.revision || !doc.duplicates?.check ||
      !Array.isArray(doc.duplicates.matches)) throw new Error('The proposal changed. Reload it before filing.')
  return doc.duplicates
}

// A refreshed duplicate check can include a new ticket that postdates the dashboard.
export function filingTarget(ws,check,id) {
  return inScope(ws,id) && (ws.records.has(id) || check.matches.some(m => m.id === id))
}

export function reviewRequest(item,action,fields,duplicates) {
  if (!actions(item).includes(action) || ['skip','unskip'].includes(action)) throw new Error('This action is unavailable.')
  const request = {action,ref:item.ref,revision:item.revision}
  if (action === 'edit') {
    const body = fields.get('body')
    if (!body?.trim() || body === item.body) throw new Error('Change the document before saving.')
    request.body = body
  }
  if (action === 'file') {
    if (!duplicates?.check) throw new Error('Check for duplicates before filing.')
    request.check = duplicates.check
    const choice = fields.get('choice')
    if (duplicates.filed_as) request.ticket = duplicates.filed_as
    else if (choice === 'create') request.create = true
    else if (choice === 'note') request.ticket = fields.get('ticket')?.trim()
    if (!request.create && !request.ticket?.includes('/')) throw new Error('Choose an existing ticket or create a backlog ticket.')
  }
  return request
}
