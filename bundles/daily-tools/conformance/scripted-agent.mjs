// 失败模式：代理未重连、丢失会话身份、并发调用串线、允许越权工具、重复投递或没有报告空闲。
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'

export class ScriptedAgent {
  constructor(cwd) {
    this.cwd = cwd
    this.pending = new Map()
    this.seen = new Set()
    this.next = 0
    this.turns = new Map()
    this.errors = []
  }
  async start() {
    this.process = spawn(process.execPath,[fileURLToPath(new URL('../engine/mcp.mjs', import.meta.url))], {cwd:this.cwd,stdio:['pipe','pipe','inherit']})
    createInterface({input:this.process.stdout}).on('line', line => {
      const frame = JSON.parse(line)
      const p = this.pending.get(frame.id)
      if (!p) return
      this.pending.delete(frame.id)
      if (frame.error) p.reject(new Error(frame.error.message)); else p.resolve(frame.result)
    })
    this.process.on('exit', () => { for (const p of this.pending.values()) p.reject(new Error('MCP proxy exited')); this.pending.clear() })
    await this.request('initialize', {protocolVersion:'2025-03-26',clientInfo:{name:'scripted-agent',version:'1'},capabilities:{}})
  }
  request(method,params) {
    const id = ++this.next
    const p = Promise.withResolvers()
    this.pending.set(id,p)
    this.process.stdin.write(JSON.stringify({jsonrpc:'2.0', id, method, params}) + '\n')
    return p.promise
  }
  call(sessionId,name,args) { return this.request('tools/call',{name,arguments:args,_meta:{'alcove/sessionId':sessionId}}) }
  async tool(session,name,args) {
    const r = await this.call(session,name,args)
    assert.ok(!r.isError, name + ' ' + JSON.stringify(r.content))
    return JSON.parse(r.content[0].text)
  }
  accept(peer, params) {
    const {sessionId:id, messageId, mode, agent} = params
    const key = id + '/' + messageId
    const duplicate = this.seen.has(key)
    this.seen.add(key)
    if (!duplicate && mode !== 'inject') {
      const run = (this.turns.get(id) ?? Promise.resolve()).then(() => this.act(params))
        .catch(error => { this.errors.push(error); console.error(error.message) })
      this.turns.set(id,run)
      void run.then(() => {
        if (this.turns.get(id) !== run) return
        this.turns.delete(id)
        peer.notify('agent.idle',{runtimeId:'index-conf',sessionId:id,text:''})
      })
    }
    if (id.startsWith('housekeeping-')) this.housekeeping = {id,agent}
    else this.main = {id,agent}
    return {messageId,duplicate,running:this.turns.has(id)}
  }
  async act({sessionId:id,text}) {
    if (id.startsWith('housekeeping-')) return this.tool(id,'memory_read',{})
    const card = JSON.parse(text)
    if (card.kind === 'worker_report') return this.tool(id,'orchestrator_reply',{purpose:'result',ticket_id:card.ticket.ticket_id,text:'任务完成：' + card.summary})
    if (card.kind !== 'candidate') return
    const trigger_id = card.trigger_id
    const task = /^task (.+)$/.exec(card.text)
    const reminder = /^remind (\d+) (.+)$/.exec(card.text)
    if (!task) {
      if (reminder) await this.tool(id,'schedule_create',{kind:'notify',timezone:'UTC',at:new Date(Date.now()+Number(reminder[1])).toISOString(),text:reminder[2],trigger_id})
      await this.tool(id,'orchestrator_reply',{purpose:'answer',trigger_id,text:reminder ? '好的，到点提醒你：' + reminder[2] : '收到：' + card.text})
    }
    const item = task ? {kind:'accept',title:task[1],acknowledgement:'正在准备周报。',worktree_name:'weekly-report'} : {kind:'ignore',reason:'已经回复'}
    const r = await this.tool(id,'orchestrator_route',{decisions:[{...item,trigger_id}]})
    assert.ok(!r.results[0].refused, r.results[0].refused)
  }
  async checkRoles() {
    const main = this.main, tidy = this.housekeeping
    assert.equal(main.agent.model,'default')
    assert.equal(tidy.agent.model,'tool')
    assert.match(main.agent.systemPrompt, /shared-only: shared description/)
    assert.match(main.agent.systemPrompt, /overlap: local description/)
    assert.doesNotMatch(main.agent.systemPrompt, /overlap: shadowed description/)
    for (const [name, body] of [['shared-only','shared description body'], ['overlap','local description body']]) {
      assert.ok((await this.tool(main.id,'skill',{name})).content.endsWith(body))
    }
    assert.ok(main.agent.tools.includes('web_search') && !main.agent.tools.includes('bash'))
    assert.ok(!tidy.agent.tools.includes('orchestrator_route'))
    const {tools} = await this.request('tools/list',{})
    assert.ok(tools.some(t => t.name === 'skill'))
    assert.ok(tools.some(t => t.name === 'memory_tidy'))
    await Promise.all([this.tool(main.id,'skill',{name:'dsh-superagent-github'}), this.tool(tidy.id,'memory_read',{})])
    for (const [id,name,args] of [[tidy.id,'skill',{name:'dsh-superagent-github'}],['foreign','memory_read',{}],[undefined,'memory_read',{}]]) {
      assert.equal((await this.call(id,name,args)).isError,true)
    }
    assert.deepEqual(this.errors,[])
  }
  close() { this.process?.stdin.end(); this.process?.kill() }
}
