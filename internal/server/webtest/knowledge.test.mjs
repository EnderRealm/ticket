import test from 'node:test'
import assert from 'node:assert/strict'
import {
  actions, catalog, checkedItem, checkFiling, compareOptions, filingTarget, reviewRequest, skipKey, sourceSession
} from '../web/knowledge-model.js'

const candidate = {ref:'_candidates/truths/loom/new.md',id:'stage',scope:'loom',type:'truth',
  state:'candidate',status:'candidate',revision:'before'}
const truth = {...candidate,ref:'truths/loom/stage.md',state:'validated',status:'validated'}
const other = {...truth,scope:'universal',ref:'truths/universal/key.md',id:'key'}
const hidden = {...truth,scope:'other',ref:'truths/other/stage.md'}
const proposal = {...candidate,ref:'_candidates/tickets/loom/lost.md',type:'ticket'}
const ws = {selection:new Set(['loom','ticket']),records:new Map([['ticket/a-1234',{}]])}

test('review identity is the exact path and revision, including local skips and conflict targets', () => {
  const item = {...candidate,conflicts:[{id:'stage',refs:[hidden.ref,truth.ref]}],
    sources:[{project:'other',session:'hidden'},{project:'ticket',session:'source'}],
    tickets:['other/a-1234','ticket/a-1234']}
  const doc = {state:'ok',complete:false,items:[other,item,hidden,truth,{...item,ref:'another.md'}]}
  const knowledge = catalog(ws,doc,new Set([skipKey(item)]))
  assert.match(knowledge.issue,/Partial/)
  assert.equal(knowledge.rows.length,4)
  const row = knowledge.byID.get(candidate.ref)
  assert.equal(row.skip,true)
  assert.equal(knowledge.byID.get('another.md').skip,false)
  assert.deepEqual(row.related,[truth.ref])
  assert.deepEqual(row.tickets,['ticket/a-1234'])
  assert.equal(row.records,1)
  assert.deepEqual(compareOptions({loom:{knowledge}},row).map(r => r.ref),[truth.ref,other.ref])
  assert.equal(checkedItem(row,{state:'ok',item:{...item,body:'source'}}).body,'source')
  for (const change of [{revision:'after'},{ref:'another.md'},{scope:'other'},{state:'filed'}]) {
    assert.throws(() => checkedItem(row,{state:'ok',item:{...item,body:'old',...change}}),/changed/)
  }
  assert.notEqual(skipKey({...candidate,revision:'after'}),skipKey(item))
  assert.throws(() => catalog(ws,{state:'unavailable'},new Set()),/list/)
})

test('session citations require an unambiguous exact match', () => {
  const row = {session_id:'same',agent:'first',projects:['ticket']}
  const rows = [row,{...row,agent:'second',projects:['loom']}]
  const workspace = {loom:{rows}}
  assert.equal(sourceSession(workspace,{session:'same'}),undefined)
  assert.equal(sourceSession(workspace,{session:'sam',project:'ticket'}),undefined)
  assert.equal(sourceSession(workspace,{session:'same',project:'ticket'}),row)
})

test('only supported decisions reach Loom and edits keep the reviewed revision', () => {
  assert.deepEqual(actions(truth),['edit','copy_to_universal'])
  assert.deepEqual(actions(other),['edit'])
  assert.deepEqual(actions({...truth,type:'decision'}),['edit'])
  assert.deepEqual(actions({...proposal,state:'filed'}),[])
  assert.deepEqual(actions({...candidate,state:'rejected'}),['restore'])
  assert.deepEqual(actions({...candidate,status:'validated'}),[])
  assert.deepEqual(actions({...candidate,skip:true}),['validate','unskip','edit','reject'])
  for (const action of ['skip','restore','file']) assert.throws(() => reviewRequest(candidate,action))
  assert.throws(() => reviewRequest(proposal,'validate'))
  const fields = new Map([['body','original']])
  assert.throws(() => reviewRequest({...truth,body:'original'},'edit',fields))
  fields.set('body','new')
  assert.deepEqual(reviewRequest(truth,'edit',fields),{action:'edit',ref:truth.ref,revision:'before',body:'new'})
})

test('a filing needs a reviewed check and a choice, with a prior write taking precedence', () => {
  const duplicates = {matches:[{id:'loom/new-4567'},{id:'other/b-1234'}],check:'token'}
  const response = {state:'ok',ref:proposal.ref,revision:proposal.revision,duplicates}
  const fields = new Map()
  const file = check => reviewRequest(proposal,'file',fields,check)
  assert.throws(() => file(),/duplicates/)
  assert.throws(() => checkFiling(proposal,{...response,revision:'changed'}),/changed/)
  assert.throws(() => file(checkFiling(proposal,response)),/Choose/)
  assert.equal(filingTarget(ws,duplicates,'ticket/a-1234'),true)
  assert.equal(filingTarget(ws,duplicates,'loom/new-4567'),true)
  assert.equal(filingTarget(ws,duplicates,'loom/missing-1234'),false)
  assert.equal(filingTarget(ws,duplicates,'other/b-1234'),false)
  fields.set('choice','note')
  fields.set('ticket',' ticket/a-1234 ')
  const common = {action:'file',ref:proposal.ref,revision:proposal.revision,check:'token'}
  assert.deepEqual(file(duplicates),{...common,ticket:'ticket/a-1234'})
  fields.set('choice','create')
  assert.deepEqual(file(duplicates),{...common,create:true})
  assert.deepEqual(file({...duplicates,filed_as:'loom/new-4567'}),{...common,ticket:'loom/new-4567'})
})

test('late sessions update just the citation and leave the current reader in place', async () => {
  globalThis.location = {origin:'http://localhost'}
  const {renderCitations} = await import('../web/knowledge.js')
  const item = {sources:[{project:'loom'},{project:'ticket',session:'source'}]}
  const link = {dataset:{citation:'1'}}
  const reader = Object.freeze({querySelectorAll(selector) {
    assert.equal(selector,'[data-citation]')
    return [link]
  }})
  const loom = {state:'loading',rows:[],byID:new Map()}
  renderCitations(reader,{loom},item)
  assert.match(link.innerHTML,/Reading sessions/)
  loom.state = 'offline'
  renderCitations(reader,{loom},item)
  assert.match(link.innerHTML,/Sessions unavailable/)
  const session = {agent:'codex-cli',session_id:'source',projects:['ticket'],id:'codex-cli/source'}
  loom.rows.push(session)
  loom.byID.set(session.id,session)
  loom.state = 'ready'
  renderCitations(reader,{loom},item)
  assert.match(link.innerHTML,/href="#sessions\/codex-cli\/source"/)
  loom.rows.push({...session,agent:'other'})
  renderCitations(reader,{loom},item)
  assert.match(link.innerHTML,/No unique session/)
  renderCitations(null,{loom},item)
  renderCitations(reader,{loom},undefined)
})
