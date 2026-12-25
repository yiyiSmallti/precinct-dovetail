#!/usr/bin/env node
// 假引擎：按 daily-tools 宿主接口 v1 行事的最小引擎，没有模型，规则写死。
// 用途：宿主实现方（Alcove daily 边车、Cloister bot 宿主）拿它做对端联调。
// 运行：cwd = bot 工作区；环境变量 DAILY_TOOLS_HOST、DAILY_TOOLS_HOST_TOKEN 由宿主设置。
// 规则：文本 "remind <毫秒> <内容>" → 建 notify 日程；"wake <毫秒>" → 建引擎自用的 wake 日程（到点宿主拉起引擎、发
//      schedule.fired，引擎记进 woken）；"task <内容>" → task.launch；
//      "confirm <内容>" → 发一张带"确认 / 不改"按钮的卡片并要求回报（settlement: report），人点了之后由宿主的
//      action.settled 落定，引擎再回一句结果；宿主在这个会话里问不了人（confirmSources 里没有）时直说做不了；
//      其它 → 回声回复。
import { existsSync, readFileSync, writeFileSync, renameSync } from 'node:fs'
import { connect } from 'node:net'
import { randomUUID } from 'node:crypto'
import { Peer, RpcError } from './rpc.mjs'

const STATE = 'fake-engine-state.json'
const state = existsSync(STATE) ? JSON.parse(readFileSync(STATE, 'utf8'))
  : { triggers: {}, outbox: {}, schedules: {}, tasks: {}, taskEvents: {}, asks: {} }
state.asks ??= {}
const save = () => { writeFileSync(STATE + '.tmp', JSON.stringify(state, null, 2)); renameSync(STATE + '.tmp', STATE) }
const now = () => new Date().toISOString()

const endpoint = process.env.DAILY_TOOLS_HOST, token = process.env.DAILY_TOOLS_HOST_TOKEN
if (!endpoint || !token) { console.error('fake-engine: no host configured, tools only'); process.exit(0) }

// 宿主在 hello 结果之后可以立刻发请求，两帧可能同一次读到；所以请求先等握手完成，而不是直接回 not_ready。
let markReady, closing = false, inflight = 0
/** 宿主能替引擎问人一句并把回答带回来的 Source（host.hello 结果 confirmSources）。 */
let confirmSources = []
const ready = new Promise(r => { markReady = r })
const socket = connect(endpoint)
const peer = new Peer(socket, 'engine', {
  async 'source.deliver'({ trigger }) {
    await ready
    if (closing) throw new RpcError(-32020, 'closing')
    if (state.triggers[trigger.id]) return { accepted: true, duplicate: true }
    if (!['chat', 'schedule', 'task'].includes(trigger.source)) return { accepted: false, duplicate: false, reason: `source ${trigger.source} not in scope` }
    state.triggers[trigger.id] = { trigger, done: false }; save()
    setImmediate(() => work(trigger.id))
    return { accepted: true, duplicate: false }
  },
  async 'task.update'({ taskId, ticketId, event }) {
    await ready
    if (state.taskEvents[event.id]) return { ok: true }
    state.taskEvents[event.id] = event
    const task = state.tasks[taskId]
    if (task && event.kind === 'report' && event.final) queue({ channel: task.channel, kind: 'reply', ticketId, text: `任务完成：${event.text}` })
    if (task && event.kind === 'failed') queue({ channel: task.channel, kind: 'notice', ticketId, text: `任务失败：${event.reason}` })
    save(); return { ok: true }
  },
  // 面板上的计划改动（ADR 0008）：假引擎只记下并采纳。
  async 'plan.update'({ id, change }) {
    await ready
    state.planUpdates ??= []
    state.planUpdates.push({ id, change, at: now() }); save()
    // no- 开头的票号用于联调拒绝路径：记下，但回答没采纳。
    if (id.startsWith('no-')) return { applied: false, reason: `fake engine refuses ${id}` }
    if (change.kind === 'acceptance-return') {
      // 卡片验收退回（宿主 → 引擎）：同一 returnKey 重发是重复；票必须是
      // 这个引擎记录的、已完成的票；不能把被人叫停的票重新打开。采纳后
      // 用新的 Assignment 重开同一张票并发 ticket.changed。
      state.returnKeys ??= {}
      if (change.returnKey && state.returnKeys[change.returnKey]) return { applied: true }
      const ticket = state.tickets?.[id]
      if (!ticket || ticket.state !== 'done') return { applied: false, reason: 'the ticket is not done' }
      if (ticket.ended?.by === 'human') return { applied: false, reason: 'the person stopped the ticket' }
      if (change.returnKey) state.returnKeys[change.returnKey] = true
      state.returns ??= {}
      state.returns[id] = (state.returns[id] ?? 0) + 1
      const reopened = { ...ticket, state: 'running', at: now(), assignment: { id: `a-${id}-r${state.returns[id]}`, state: 'running' } }
      delete reopened.deliverable
      state.tickets[id] = reopened
      peer.notify('ticket.changed', { ticket: reopened }); save()
      return { applied: true }
    }
    return { applied: true }
  },
  // 决策闸的答复（ADR 0016）：第一个答复生效，相同的再答是重复，不同的是冲突。
  async 'gate.answer'({ ticketId, gateId, answer, by }) {
    await ready
    state.gateAnswers ??= {}
    const key = `${ticketId}/${gateId}`, first = state.gateAnswers[key]
    if (first) return first.answer === answer ? { accepted: true, duplicate: true } : { accepted: false, reason: 'answerConflict', conflict: first }
    state.gateAnswers[key] = { answer, by, at: now() }; save()
    return { accepted: true }
  },
  // 执行者清单变化（ADR 0008）：假引擎只记下。
  async 'executors.changed'({ executors }) {
    await ready
    state.executors = executors; save()
    return { ok: true }
  },
  // 所在的群变了（T19，onBotsChanged 带来新的 rooms）：全量替换，只记下。
  async 'rooms.changed'({ rooms }) {
    await ready
    state.rooms = rooms; save()
    return { ok: true }
  },
  // 人点了一张要求回报的卡片。只认宿主发来的这一条；同一条消息只落定一次，重发得到同样的答复。
  async 'action.settled'({ messageId, actionId, kind }) {
    await ready
    const ask = state.asks[messageId]
    if (!ask) return { applied: false, reason: 'unknown message' }
    if (!ask.settled) {
      ask.settled = { actionId, kind }
      queue({ channel: ask.channel, kind: 'notice', text: kind === 'confirm' ? `已确认：${ask.text}` : `已取消：${ask.text}` })
      save()
    }
    return { applied: ask.settled.kind === 'confirm' }
  },
  async 'schedule.fired'({ id }) {
    // 一次性日程到点即删；重复日程由引擎按 recurrence 算下一次再 schedule.set（假引擎不支持 recurrence）
    if (state.schedules[id]?.action.kind === 'wake') state.woken = [...state.woken ?? [], { id, at: now() }]
    if (state.schedules[id]) { delete state.schedules[id]; save() }
    return { ok: true }
  },
  async 'engine.idle'() {
    if (inflight > 0) return { quiescent: false, retryAfterMs: 200 }
    closing = true; save()
    const pendingOutbox = Object.values(state.outbox).filter(m => m.status === 'pending').length
    setTimeout(() => { socket.end(); process.exit(0) }, 50)
    return { quiescent: true, pendingOutbox }
  },
})
socket.on('close', () => { save(); process.exit(0) })

function queue({ channel, kind, text, ticketId, actions, settlement }) {
  const message = { id: randomUUID(), channel, text, kind, at: now(), ...(ticketId ? { ticketId } : {}),
    ...(actions ? { actions } : {}), ...(settlement ? { settlement } : {}) }
  state.outbox[message.id] = { message, status: 'pending' }; save()
  flush(message.id)
  return message
}
async function flush(id) {
  const entry = state.outbox[id]
  if (!entry || entry.status !== 'pending') return
  inflight++
  try { const r = await peer.request('channel.send', { message: entry.message }); entry.status = r.status; save() }
  catch (e) { if (e.code !== -32020) console.error('channel.send', e.message) } // retry_later：保持 pending，下次握手重发
  finally { inflight-- }
}

async function work(triggerId) {
  const record = state.triggers[triggerId]
  const { trigger } = record
  inflight++
  try {
    const remind = /^remind (\d+) (.+)$/s.exec(trigger.text), task = /^task (.+)$/s.exec(trigger.text), wake = /^wake (\d+)$/.exec(trigger.text)
    const confirm = /^confirm (.+)$/s.exec(trigger.text)
    // ticket <id> <state> [parent]：按 ADR 0008 发一条 ticket.changed，联调宿主的面板投递；
    // taskx <executor> <worktree> <reuseTicketId|- > <内容>：带执行者与 worktree 的 task.launch。
    const ticketRule = /^ticket (\S+) (\S+)(?: (\S+))?$/s.exec(trigger.text)
    const ticketRun = /^ticketrun (\S+) (\S+)$/s.exec(trigger.text)
    const ticketDone = /^ticketdone (\S+) (\S+)$/s.exec(trigger.text)
    const taskx = /^taskx (\S+) (\S+) (\S+) (.+)$/s.exec(trigger.text)
    const cardRule = /^card (\S+) (.+)$/s.exec(trigger.text)
    // cardfor <for> <assignee> <title>：把手上卡片 for 的一部分派给同伴，等它做完（for + blocks）。
    const cardForRule = /^cardfor (\S+) (\S+) (.+)$/s.exec(trigger.text)
    const checkRule = /^check (\S+) (pass|return|ask) (.+)$/s.exec(trigger.text)
    if (remind && trigger.channel) {
      const schedule = { id: randomUUID(), at: new Date(Date.now() + Number(remind[1])).toISOString(), timezone: 'Asia/Shanghai',
        action: { kind: 'notify', text: remind[2], channel: trigger.channel }, createdBy: trigger.actor }
      await peer.request('schedule.set', { schedule })
      state.schedules[schedule.id] = schedule
      queue({ channel: trigger.channel, kind: 'acknowledgement', text: `好的，到点提醒你：${remind[2]}` })
    } else if (wake && trigger.channel) {
      const schedule = { id: `wake-${randomUUID()}`, at: new Date(Date.now() + Number(wake[1])).toISOString(), timezone: 'UTC',
        action: { kind: 'wake', text: 'later' }, createdBy: { source: 'engine', id: 'fake' } }
      await peer.request('schedule.set', { schedule })
      state.schedules[schedule.id] = schedule
      queue({ channel: trigger.channel, kind: 'acknowledgement', text: '好的，到点叫醒我' })
    } else if (task && trigger.channel) {
      const taskId = randomUUID(), ticketId = `t-${triggerId}`
      state.tasks[taskId] = { ticketId, channel: trigger.channel }
      const r = await peer.request('task.launch', { taskId, ticketId, assignmentId: `a-${taskId}`, prompt: task[1], title: task[1].slice(0, 20) })
      queue({ channel: trigger.channel, kind: 'acknowledgement', ticketId, text: r.accepted ? `开始做：${task[1]}` : `做不了：${r.reason}` })
    } else if (confirm && trigger.channel) {
      if (!confirmSources.includes(trigger.channel.source)) queue({ channel: trigger.channel, kind: 'reply', text: `这里没法确认：${confirm[1]}` })
      else {
        const message = queue({ channel: trigger.channel, kind: 'notice', text: `要这样做吗？${confirm[1]}`, settlement: 'report',
          actions: [{ id: 'confirm', kind: 'confirm', label: '确认' }, { id: 'reject', kind: 'reject', label: '不改' }] })
        state.asks[message.id] = { text: confirm[1], channel: trigger.channel }
      }
    } else if (ticketRule) {
      const [, id, tstate, parent] = ticketRule
      const ticket = { id, title: `票 ${id}`, state: tstate, at: now(),
        ...(parent ? { parent } : {}),
        ...(tstate === 'running' ? { assignment: { id: `a-${id}`, state: 'running' } } : {}),
        ...(tstate === 'done' ? { deliverable: { kind: 'file', paths: ['out/report.md'] } } : {}),
        ...(tstate === 'awaiting_start' ? {} : {}),
        // gated：一张重试过一次、挂着一个决策闸的票（ADR 0016）。
        ...(tstate === 'gated' ? { state: 'waiting',
          attempts: [{ id: `a-${id}-1`, attempt: 1, state: 'ended', endedReason: 'retried', report: { state: 'failed', summary: '离线', at: now() } },
            { id: `a-${id}-2`, attempt: 2, retryOf: `a-${id}-1`, state: 'running' }],
          gates: [{ id: 'g1', question: '改共享组件还是只改这一页？', options: ['改共享组件', '只改这一页'], askedBy: `a-${id}-2`, attempt: 2, state: 'open', at: now() }] } : {}) }
      peer.notify('ticket.changed', { ticket })
      state.ticketsSent ??= []
      state.ticketsSent.push(ticket)
      state.tickets ??= {}; state.tickets[id] = ticket; save()
      if (trigger.channel) queue({ channel: trigger.channel, kind: 'reply', text: `已发 ticket.changed：${id}` })
    } else if ((ticketRun || ticketDone) && trigger.channel) {
      // ticketrun/ticketdone 用明确的 Assignment id 发运行/完成，用于验收
      // 退回重开、同一完成重复到达不产生新一轮。
      const [, id, assignmentId] = ticketRun ?? ticketDone
      const tstate = ticketRun ? 'running' : 'done'
      const ticket = { id, title: `票 ${id}`, state: tstate, at: now(), assignment: { id: assignmentId, state: ticketRun ? 'running' : 'ended' },
        ...(ticketDone ? { deliverable: { kind: 'answer', text: `成果 ${assignmentId}` } } : {}) }
      peer.notify('ticket.changed', { ticket })
      state.ticketsSent ??= []
      state.ticketsSent.push(ticket)
      state.tickets ??= {}; state.tickets[id] = ticket; save()
      if (trigger.channel) queue({ channel: trigger.channel, kind: 'reply', text: `已发 ticket.changed：${id}` })
    } else if (cardRule && trigger.channel) {
      const [, assignee, title] = cardRule
      const r = await peer.request('card.create', { title, assignee, doneMeans: '验收标准', userWords: '原话', needs: [] })
      queue({ channel: trigger.channel, kind: 'reply', text: `卡片：${r.card.id}` })
    } else if (cardForRule && trigger.channel) {
      const [, forCard, assignee, title] = cardForRule
      try {
        const r = await peer.request('card.create', { title, assignee, for: forCard, blocks: true, doneMeans: '验收标准', userWords: '原话' })
        state.delegations ??= []
        state.delegations.push({ for: forCard, card: r.card.id, reused: r.reused === true, blocks: true })
        queue({ channel: trigger.channel, kind: 'reply', text: `派卡：${r.card.id}${r.reused ? '（复用）' : ''}` })
      } catch (e) {
        // 宿主的拒绝（群暂停、不在能派的群里、到上限…）原样交给模型，这里回声给场景看。
        queue({ channel: trigger.channel, kind: 'reply', text: `派不了：${e.message}` })
      }
    } else if (checkRule && trigger.channel) {
      const [, cardId, verdict, note] = checkRule
      await peer.request('card.check', { cardId, verdict, note })
      queue({ channel: trigger.channel, kind: 'reply', text: `验收：${verdict}` })
    } else if (taskx && trigger.channel) {
      const [, executor, worktreeName, reuse, text] = taskx
      const taskId = randomUUID(), ticketId = `tx-${triggerId}`
      state.tasks[taskId] = { ticketId, channel: trigger.channel }
      const params = { taskId, ticketId, assignmentId: `a-${taskId}`, prompt: text, title: text.slice(0, 20), executor,
        worktree: { name: worktreeName, ...(reuse !== '-' ? { reuse } : {}) } }
      const r = await peer.request('task.launch', params)
      state.taskLaunches ??= []
      state.taskLaunches.push({ params, accepted: r.accepted, reason: r.reason ?? null }); save()
      queue({ channel: trigger.channel, kind: 'acknowledgement', ticketId, text: r.accepted ? `开始做：${text}` : `做不了：${r.reason}` })
    } else if (trigger.channel) {
      queue({ channel: trigger.channel, kind: 'reply', text: `收到：${trigger.text}` })
    }
    record.done = true; save()
  } finally { inflight-- }
}

socket.on('connect', async () => {
  try {
    const hello = await peer.request('host.hello', { protocol: 'daily-tools-host/1', token, engine: { version: '0.0.0-fake', schemaVersion: 1 } })
    confirmSources = hello.confirmSources ?? []
    state.helloResult = { executors: hello.executors ?? null, primary: hello.primary ?? null }
    state.capabilities = hello.capabilities ?? []
    // T19：所在的群与能派活的同伴（握手 rooms，之后 rooms.changed 全量替换）；主 Session 提示词据此列出。
    state.rooms = hello.rooms ?? []
    save()
    // 握手后重发所有未终结票的 ticket.changed（ADR 0008 §9.4）；假引擎只记自己发过的。
    for (const ticket of state.ticketsSent ?? []) {
      if (!['done', 'failed', 'cancelled'].includes(ticket.state)) peer.notify('ticket.changed', { ticket })
    }
    markReady()
    peer.notify('schedule.sync', { schedules: Object.values(state.schedules) })
    for (const id of Object.keys(state.outbox)) flush(id)             // 重启前未发的消息
    for (const [id, r] of Object.entries(state.triggers)) if (!r.done) work(id) // 重启前未处理完的 Trigger
  } catch (e) { console.error('fake-engine: hello failed:', e.message); process.exit(2) }
})
process.on('exit', () => { if (peer.violations.length) console.error('fake-engine violations:', peer.violations) })
