import test from 'node:test'
import assert from 'node:assert/strict'
import {books,loadBooks} from '../web/books.js'
import {resourceFilters,resourceRows} from '../web/resource.js'
import {workspace} from '../web/model.js'

const epic = '_root/plan-0001'
const items = [{epic,name:'Plan',revision:5},{epic:'hidden/plan-0001',name:'Hidden',revision:6}]
function model(){
  const ws = workspace({snapshot:'x', complete:true, namespaces:['_root','ticket','loom','hidden'],
    tickets:[{ticket:{type:'epic',id:epic,status:'open',title:'Plan',book_artifact:'launch',book_revision:'doc-4'}},
      {parent:epic,ticket:{id:'ticket/a-0001',status:'done',title:'One'}},
      {ticket:{id:'loom/a-0001',status:'ready',title:'Two'}},
      {parent:epic,ticket:{id:'hidden/a-0001',status:'open',title:'Secret'}}]})
  ws.catalogs = {}
  return ws
}
const document = {...items[0],phases:[{name:'Publish',steps:['s1','s2','s3','s4']}],
  steps:['ticket/a-0001','loom/a-0001','hidden/a-0001','ticket/b-0002'].map((ticket,i) => ({ticket,id:'s'+(i+1)}))}
const load = (ws,book) => loadBooks(ws,async path => {
  if (path === 'books') return {books:items,as_of:8}
  assert.equal(path,'books/'+epic)
  return {book,as_of:9}
})

test('project-scoped documents use canonical epic membership and retain labels for unresolved steps',async()=>{
  const ws = model()
  ws.catalogs.books = await load(ws,document)
  const rows = resourceRows(ws,books,{...resourceFilters(books),query:'publish',source:'folio'})
  assert.equal(rows.length,1)
  assert.equal(rows[0].progress,1)
  assert.equal(rows[0].total,1)
  const panel = {}
  books.detail(panel,ws,rows[0],{})
  assert.match(panel.innerHTML,/Outside epic/)
  assert.match(panel.innerHTML,/Step outside your selection/)
  assert.match(panel.innerHTML,/Linked ticket unavailable/)
  assert.doesNotMatch(panel.innerHTML,/Secret|hidden\//)
  assert.match(panel.innerHTML,/doc-4/)
})

test('unsupported hosts and stale or missing documents have no made-up progress',async()=>{
  const ws = model()
  ws.shuttle = {state:'ready',host:'h-id',capabilities:new Map()}
  assert.match(books.problem(ws),/Unavailable on this host/)
  for(const bad of [{...document,revision:4},{...document,phases:[]},null]){
    const [row] = (await load(ws,bad)).items
    assert.equal(row.progress,null)
    assert(row.issue)
    assert.equal(row.book,undefined)
  }
})
