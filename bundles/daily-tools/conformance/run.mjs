#!/usr/bin/env node
// 宿主接口一致性场景：假宿主 + 引擎（默认假引擎；ENGINE_CMD 可换成真 daily-tools，例如 "dsh --profile daily"）。
// 运行：node run.mjs        通过退出 0；失败打印原因退出 1。VERBOSE=1 打印每一帧。
import { mkdtempSync, rmSync, mkdirSync, writeFileSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { ScriptedAgent } from './scripted-agent.mjs'
import { FakeHost } from './fake-host.mjs'
import { endpointFor } from './rpc.mjs'

const botDir = mkdtempSync(join(tmpdir(), 'daily-bot-'))
const agents = process.env.AGENTS === '1'
const scripted = agents ? new ScriptedAgent(botDir) : undefined
const engineCmd = process.env.ENGINE_CMD ? process.env.ENGINE_CMD.split(' ') : [process.execPath, fileURLToPath(new URL(agents ? '../engine/engine.mjs' : './fake-engine.mjs', import.meta.url))]
if (agents && engineCmd[1]?.endsWith('.mjs')) engineCmd[1] = resolve(engineCmd[1])
const host = new FakeHost({ endpoint: endpointFor(`daily-tools-conf-${process.pid}`, botDir), botDir, engineCmd,
  agent: scripted, capabilities: [...(agents ? ['agents'] : []), 'task.local', 'schedule', 'tickets', 'cards'],
  // T19：这个 bot 在一个群里，能派活给 beta；Alpha 在另一个暂停的群。
  rooms: [{ roomId: 'r1', name: '发布组', goal: '每周发一版', members: ['me', 'beta'], peers: ['beta'], hasIndex: true },
    { roomId: 'r2', name: '停用的组', members: ['me', 'alpha'], peers: ['alpha'], paused: true }],
  executors: [{ id: 'dsh', label: '内置', kind: 'dsh' }, { id: 'codex-native', label: 'Codex（本机）', kind: 'codex-native', mode: 'native' }],
  log: process.env.VERBOSE ? (side, dir, f) => console.log(side, dir, JSON.stringify(f,(k,v) => k === 'token' ? '[redacted]' : v)) : undefined })
const sleep = ms => new Promise(r => setTimeout(r, ms))
const until = async (what, fn, ms = agents ? 15000 : 3000) => { const end = Date.now() + ms; while (!fn()) { if (Date.now() > end) throw new Error(`timeout: ${what}`); await sleep(20) } }
const chat = () => host.chatView.map(m => m.text)
const steps = []
const step = async (name, fn) => { await fn(); steps.push(name); console.log(`ok  ${name}`) }

try {
  if (agents) {
    const home = join(botDir, 'home')
    host.engineEnv = { HOME: home, USERPROFILE: home }
    for (const [root, name, description] of [
      [join(home, '.agents'), 'shared-only', 'shared description'],
      [join(home, '.agents'), 'overlap', 'shadowed description'],
      [join(botDir, '.dsh'), 'overlap', 'local description'],
    ]) {
      const dir = join(root, 'skills', name + '-folder')
      mkdirSync(dir, {recursive:true})
      writeFileSync(join(dir, 'SKILL.md'), `---\nname: ${name}\ndescription: ${description}\n---\n${description} body`)
    }
  }
  await host.start()
  await scripted?.start()
  await step('首条 Trigger 拉起引擎，握手后投递并得到回复', async () => {
    host.receive({ text: '你好' })
    await until('reply', () => chat().includes('收到：你好'))
  })
  await step('设提醒：引擎 schedule.set，宿主持有日程副本', async () => {
    host.receive({ text: 'remind 800 喝水' })
    await until('ack', () => chat().some(t => t.startsWith('好的，到点提醒你')))
    if (host.schedules.size !== 1) throw new Error('host has no schedule')
  })
  await step('engine.idle：引擎落库后退出', async () => {
    if (agents) await until('agent idle', () => !scripted.turns.size)
    const r = await host.idle()
    if (!r.quiescent) throw new Error('not quiescent')
    if (host.engine) throw new Error('engine still running')
  })
  await step('引擎不在时到点提醒由宿主直接投递（PRD F2）', async () => {
    await until('notify', () => chat().includes('⏰ 喝水'))
    if (!host.events.some(e => e.endsWith('engine=down'))) throw new Error('fired while engine up')
  })
  let pendingId
  await step('投递失败时消息保持 pending，重启引擎后重发且不重复', async () => {
    host.offline = true
    host.receive({ text: '离线时的消息' })
    await until('engine handled', () => host.backlog.length === 0)
    if (agents) await until('offline reply queued', () => !!scripted.main && !scripted.turns.size && host.offlineAttempted)
    else await sleep(100)
    if (chat().includes('收到：离线时的消息')) throw new Error('delivered while offline')
    if (agents) await until('agent idle', () => !scripted.turns.size)
    const r = await host.idle()
    if (r.pendingOutbox !== 1) throw new Error(`pendingOutbox=${r.pendingOutbox}`)
    host.offline = false
    const t = host.receive({ text: '回来了' })
    pendingId = t
    await until('both', () => chat().includes('收到：离线时的消息') && chat().includes('收到：回来了'))
    if (chat().filter(x => x === '收到：离线时的消息').length !== 1) throw new Error('duplicated')
  })
  await step('重放同一 Trigger 返回 duplicate', async () => {
    const r = await host.redeliver(pendingId)
    if (!r.duplicate) throw new Error('not duplicate')
  })
  await step('card.create 带验收标准、原话透传，card.check 回报结论', async () => {
    host.receive({ text: 'card beta 修导航' })
    await until('card created', () => chat().includes('卡片：card-1'))
    const card = host.boardCards.get('card-1')
    if (!card || card.assignee !== 'beta' || card.doneMeans !== '验收标准' || card.userWords !== '原话') throw new Error('card fields not passed through')
    host.receive({ text: 'check card-1 pass 窄屏可用' })
    await until('card checked', () => chat().includes('验收：pass'))
    if (host.cardChecks[0]?.cardId !== 'card-1' || host.cardChecks[0]?.verdict !== 'pass' || host.cardChecks[0]?.note !== '窄屏可用') throw new Error('card.check not recorded')
  })
  await step('T19：for + blocks 把手上的卡片派给群里的同伴，原卡片等待；结果以 h- 回到原卡片（不是人发的话）', async () => {
    host.boardCards.set('A', { id: 'A', title: '季度报告', assignee: 'me', state: 'running' })
    host.receive({ text: 'cardfor A beta 做图表' })
    await until('delegated', () => chat().some(t => /^派卡：card-\d+$/.test(t)))
    const made = chat().find(t => /^派卡：card-\d+$/.test(t)).slice('派卡：'.length), card = host.boardCards.get(made)
    if (card?.for !== 'A' || card.blocks !== true || card.assignee !== 'beta') throw new Error('for/blocks not passed through')
    if (host.boardCards.get('A').state !== 'waiting') throw new Error('the origin card does not wait')
    // 同样的活再派一次：复用群里没做完的那张，不新建。
    const before = host.boardCards.size
    host.receive({ text: 'cardfor A beta 做图表' })
    await until('reused', () => chat().includes(`派卡：${made}（复用）`))
    if (host.boardCards.size !== before) throw new Error('a duplicate card was created')
    // 派给别的群（暂停）的同伴：宿主拒绝，原因原样回到引擎。
    host.receive({ text: 'cardfor A alpha 写说明' })
    await until('refused', () => chat().some(t => t.startsWith('派不了：群「停用的组」已暂停')))
    // 派出去的活做完了：宿主把结果送到原卡片的线程上，human:false；假引擎记下，不当成人发的话。
    const word = await host.endDelegated('A', made, '「做图表」做完了，验收通过')
    await until('word taken', () => host.backlog.length === 0 && chat().some(t => t.startsWith('收到：派出去的活有结果了')))
    if (agents) return   // 真引擎下这条由原卡片的 Ticket 处理，不回声
    const st = JSON.parse(readFileSync(join(botDir, 'fake-engine-state.json'), 'utf8'))
    const took = st.triggers[word.id]?.trigger
    if (!took || took.human !== false || took.meta?.cardResult !== true) throw new Error('the word was not taken as the host\'s (human:false, cardResult)')
    // 同一条再送：重复，不产生第二条回复。
    const r = await host.redeliver(word)
    if (!r.duplicate) throw new Error('the word twice is not a duplicate')
  })
  await step('T19：rooms.changed 全量替换所在的群（onBotsChanged 之后）', async () => {
    // onBotsChanged 带来新的 rooms：宿主先改自己的，再全量告诉引擎。
    const rooms = [{ roomId: 'r3', name: '新群', members: ['me', 'gamma'], peers: ['gamma'] }]
    host.rooms = rooms
    const r = await host.peer.request('rooms.changed', { rooms })
    if (!r.ok) throw new Error('rooms.changed not ok')
    if (agents) return
    await until('rooms stored', () => JSON.parse(readFileSync(join(botDir, 'fake-engine-state.json'), 'utf8')).rooms?.[0]?.roomId === 'r3')
  })
  await step('task.launch → worker task.update → 引擎转达结果', async () => {
    host.receive({ text: 'task 整理本周周报' })
    await until('task done', () => chat().includes('任务完成：已完成「整理本周周报」'))
  })
  await step('task.launch 按 taskId 幂等；引擎断开期间的 worker 事件在重连后重放', async () => {
    host.receive({ text: 'task 断线也要完成' })
    await until('launched', () => host.events.includes('task.launch:断线也要完成'))
    if (agents) await until('routing call finished', () => !scripted.turns.size)
    host.engine.kill('SIGKILL')                     // 引擎在 worker 报告前崩溃
    await until('detached', () => !host.peer && !host.engine)
    await sleep(agents ? 31000 : 100)                // 独立引擎崩溃后需等 30 秒状态锁过期；worker 事件在引擎不在时产生
    if (!host.taskEvents.length) throw new Error('worker events were dropped')
    host.receive({ text: 'ping-after-crash' })
    await until('task done after restart', () => chat().includes('任务完成：已完成「断线也要完成」'))
    if (host.events.filter(e => e === 'task.launch:断线也要完成').length !== 1) throw new Error('task launched twice')
  })
  if (agents) {
    await step('主会话与整理会话并发调用工具，拒绝越权与缺失会话', async () => {
      await host.peer.request('tidy.run',{id:'roles',text:'检查记忆'})
      await until('housekeeping agent', () => scripted.housekeeping)
      await scripted.checkRoles()
    })
  } else {
    await step('要人确认的消息：点"确认"之前什么都不发生，点了之后经 action.settled 落定，同一张卡只认第一次', async () => {
      host.receive({ text: 'confirm 把接受模式改成自动' })
      await until('card', () => chat().includes('要这样做吗？把接受模式改成自动'))
      const card = host.chatView.find(m => m.text === '要这样做吗？把接受模式改成自动')
      // 说一句"确认"不算点击：它只是又一条消息。
      host.receive({ text: '确认' })
      await until('echo', () => chat().includes('收到：确认'))
      if (chat().some(t => t.startsWith('已确认'))) throw new Error('a message saying so settled the card')
      if (!host.click(card.id, 'confirm')) throw new Error('the click did not count')
      await until('settled', () => chat().includes('已确认：把接受模式改成自动'))
      // 再点"不改"：已经落定，不算数，引擎也不会再收到。
      if (host.click(card.id, 'reject')) throw new Error('a second click counted')
      await sleep(150)
      if (chat().some(t => t.startsWith('已取消'))) throw new Error('settled twice')
    })
    await step('引擎不在时的点击会拉起引擎并补发；点"不改"则落定为取消', async () => {
      host.receive({ text: 'confirm 暂停处理' })
      await until('card', () => chat().includes('要这样做吗？暂停处理'))
      const card = host.chatView.find(m => m.text === '要这样做吗？暂停处理')
      await host.idle()
      const launches = host.events.filter(e => e === 'launch').length
      host.click(card.id, 'reject')
      await until('relaunch', () => host.events.filter(e => e === 'launch').length === launches + 1)
      await until('settled', () => chat().includes('已取消：暂停处理'))
      // 引擎先发出这句话、后答复 action.settled，两者走的不是同一条路，谁先到不一定：等答复，不是立刻查。
      await until('action.settled acknowledged', () => !host.settled.length)
    })
    await step('远期提醒不会因定时器溢出而提前触发', async () => {
      host.receive({ text: 'remind 2592000000 下个月' })
      await until('ack', () => chat().includes('好的，到点提醒你：下个月'))
      await sleep(100)
      if (chat().includes('⏰ 下个月')) throw new Error('fired early')
    })
    await step('重启后 schedule.sync 全量对账', async () => {
      host.receive({ text: 'remind 60000 开会' })
      await until('ack', () => chat().includes('好的，到点提醒你：开会'))
      await host.idle()
      host.schedules.clear()
      host.receive({ text: 'ping' })
      await until('resynced', () => host.schedules.size === 2 && chat().includes('收到：ping'))
      if (chat().filter(x => x === '⏰ 喝水').length !== 1) throw new Error('reminder fired more than once')
      if (host.unacked.length) throw new Error('schedule.fired not acked')
    })
    await step('plan.update 往返：宿主改计划，假引擎采纳并记下', async () => {
      const r = await host.peer.request('plan.update', { id: 'ticket-x', change: { kind: 'start' } })
      if (!r.applied) throw new Error('plan.update not applied')
    })
    await step('executors.changed 往返：宿主推送新清单', async () => {
      const r = await host.peer.request('executors.changed', { executors: [{ id: 'dsh', label: '内置', kind: 'dsh' }] })
      if (!r.ok) throw new Error('executors.changed not ok')
    })
  }
  await host.idle()
  if (host.violations.length) throw new Error('schema violations:\n' + host.violations.join('\n'))
  console.log(`\n${steps.length} steps passed; host events: ${host.events.join(' ')}`)
  await host.stop(); rmSync(botDir, { recursive: true, force: true }); process.exit(0)
} catch (e) {
  console.error(`FAIL: ${e.message}\nchat: ${JSON.stringify(chat())}\nevents: ${host.events.join(' ')}`)
  await host.stop().catch(() => {}); process.exit(1)
}
