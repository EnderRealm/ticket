import test from 'node:test'
import assert from 'node:assert/strict'
import {loadObservers, notebookIndex, notebookSettings, observers} from '../web/observers.js'
import {resourceFilters, resourceRows} from '../web/resource.js'

const observer = 'ops/nightly'
const rows = ['ticket/a-0001',null,'other/a-0001','loom/a-0001'].map((ticket,i) =>
  ({id:observer+'/q-'+i, kind:'question', question:'Check '+i, ticket,
    latest:i === 0 ? {outcome:'effect-observed',facts:['confirmed'],at:'2026-01-06'} : null}))
function model(mapping) {
  return {shuttle:{state:'ready',host:'host',capabilities:new Map([['notebook',{state:'served'}]])},
    selection:new Set(['ticket','loom']),notebookProjects:mapping,catalogs:{}}
}
const calls = []
const read = async path => {
  calls.push(path)
  if (path === 'observers') return {observers:[{id:observer,domain:'ops',observer:'nightly'},
    {id:'ops/offline',domain:'ops',observer:'offline'}]}
  if (path.includes('offline')) throw new Error('offline')
  if (path.endsWith('entries')) return {observer,entries:rows,revision:72}
  const i = Number(path.at(-1))
  return {revision:i===3?73:72,entry:{...rows[i],asked:'2026-01-0'+(i+1),observations:[]}}
}
test('an explicit notebook project applies only without a ticket, and stale or hidden evidence is excluded', async()=>{
  const ws = model({})
  ws.catalogs.observers = await loadObservers(ws,read)
  assert.equal(ws.catalogs.observers.items.length,2)
  assert.match(ws.catalogs.observers.issue,/Partial/)
  assert.match(ws.catalogs.observers.issue,/Assign/)
  assert(!calls.some(path => path.endsWith('q-1') || path.endsWith('q-2')))
  ws.notebookProjects[observer] = 'loom'
  ws.catalogs.observers = await loadObservers(ws,read)
  const list = f => resourceRows(ws,observers,{...resourceFilters(observers),...f})
  assert.equal(list({}).length,3)
  assert.equal(list({query:'confirmed'})[0].project,'ticket')
  assert.equal(list({link:'unlinked',outcome:'No reading'})[0].project,'loom')
  const [stale] = list({link:'linked',project:'loom'})
  assert.match(stale.issue,/changed/)
  assert.equal(stale.entry,undefined)
  assert(!calls.some(path => path.endsWith('q-2')))
})

test('Settings can assign before opening Observers without loading readings or exposing hidden projects', async () => {
  const ws = {...model({}),projects:['ticket','loom']}
  const requests = []
  const track = path => {
    requests.push(path)
    return read(path)
  }
  const index = await notebookIndex(ws,track)
  assert.deepEqual(index.notebooks,[observer])
  assert.deepEqual(requests,['observers','observers/ops/nightly/entries','observers/ops/offline/entries'])
  assert.equal(index.entries.some(e => e.ticket === 'other/a-0001'),false)
  const html = notebookSettings(ws,index)
  assert.match(html,/data-notebook="ops\/nightly"/)
  assert.match(html,/Some notebooks/)
  assert.doesNotMatch(html,/value="other"/)
  ws.notebookProjects[observer] = 'loom'
  const {items} = await loadObservers(ws,track)
  assert.equal(requests.filter(p => p === 'observers').length,1)
  assert.equal(items.find(r => r.link === 'unlinked').project,'loom')
  assert.equal(items.find(r => r.ticket === 'ticket/a-0001').project,'ticket')
  ws.notebookProjects[observer] = 'other'
  assert.match(notebookSettings(ws,index),/Outside selection/)
  assert.equal((await loadObservers(ws,track)).items.some(r => r.link === 'unlinked'),false)
})

test('a failed notebook lookup can be retried without reloading the workspace', async () => {
  const ws = model({})
  await assert.rejects(notebookIndex(ws,async () => { throw new Error('offline') }),/offline/)
  const result = await notebookIndex(ws,async () => ({observers:[]}))
  assert.match(notebookSettings(ws,result),/No questions/)
})
