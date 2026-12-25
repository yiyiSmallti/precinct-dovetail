// 假宿主：daily-tools 宿主接口 v1 的宿主端参考实现（内存态）。
// 用途：daily-tools 引擎开发时的对端；也是 Alcove daily 边车与 Cloister bot 宿主行为的可执行说明。
import { createServer } from 'node:net'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { rmSync } from 'node:fs'
import { join } from 'node:path'
import { Peer, RpcError } from './rpc.mjs'

export class FakeHost {
  /** @param {{ endpoint: string, botDir: string, engineCmd: string[], capabilities?: string[], acceptMode?: 'off'|'observe'|'auto', log?: Function }} opts */
  constructor(opts) {
    Object.assign(this, { capabilities: ['task.local', 'schedule'], log: () => {} }, opts)
    /** Decisions the engine reported (capability `decisions`). */
    this.decisions = []
    this.peer = null; this.engine = null; this.token = null
    this.backlog = []            // 待确认的 Trigger（引擎没落盘前不删）
    this.chatView = []           // 对话视图里出现过的消息（按 id 去重）
    this.delivered = new Set()
    this.schedules = new Map()   // id -> { schedule, timer }
    this.fired = new Set()       // 已触发的发生次（`${id}@${at}`），宿主持久化；对账时据此不重复触发
    this.unacked = []            // 引擎尚未确认的 schedule.fired
    this.tasks = new Map()       // taskId -> launch 结果，task.launch 按 taskId 幂等
    this.taskEvents = []         // 引擎尚未确认的 task.update，握手后按原 id 重放
    this.cards = new Map()       // 带按钮的消息：id -> { message, answered }；同一条只认第一次点击
    this.settled = []            // 引擎尚未确认的 action.settled；引擎不在就拉起它，连上后重发
    this.offline = false         // 为 true 时 channel.send 回 retry_later，模拟投递失败
    this.ticketChanges = []      // 收到的 ticket.changed（capability `tickets`）
    this.knowledgeWrites = []    // knowledge.write 调用记录
    this.issueProposals = []     // issue.propose 调用记录
    this.boardCards = new Map()  // card.create 建的卡片，按 id
    this.cardChecks = []         // card.check 调用记录
    // 这个 bot 所在的群（握手 rooms）。变了由宿主发 rooms.changed（宿主 → 引擎，见 run.mjs 的场景）并替换这里。
    this.rooms = opts.rooms ?? []
    this.violations = []
    this.events = []
  }
  start() {
    if (process.platform !== 'win32') rmSync(this.endpoint, { force: true })
    this.server = createServer(socket => this.#attach(socket))
    return new Promise((resolve, reject) => { this.server.once('error',reject); this.server.listen(this.endpoint, resolve) })
  }
  async stop() {
    for (const { timer } of this.schedules.values()) clearTimeout(timer)
    this.agent?.close(); this.engine?.kill(); await new Promise(r => this.server.close(r))
  }
  #attach(socket) {
    let helloDone = false
    const guard = fn => async params => { if (!helloDone) throw new RpcError(-32013, 'not ready'); return fn(params) }
    const peer = new Peer(socket, 'host', {
      'host.hello': async ({ protocol, token }) => {
        if (this.peer) throw new RpcError(-32010, 'already attached')
        if (!/^daily-tools-host\/1$/.test(protocol)) throw new RpcError(-32011, 'protocol mismatch', { supported: ['daily-tools-host/1'] })
        if (token !== this.token) throw new RpcError(-32012, 'unauthorized')
        helloDone = true; this.peer = peer; this.events.push('hello')
        setImmediate(() => { this.#replayFired(); this.#replayTaskEvents(); this.#replaySettled(); this.#replay() })
        return { host: { name: 'fake-host', version: '0.0.0' }, mode: 'personal', capabilities: this.capabilities, now: new Date().toISOString(),
          // 对话视图里能显示按钮并把点击带回来。
          ...(this.agent ? {agents:{kind:'index',models:['default','tool']},trustedSources:['chat']} : {}),
          confirmSources: this.confirmSources ?? ['chat'],
          ...(this.executors ? { executors: this.executors } : {}),
          ...(this.primary ? { primary: this.primary } : {}),
          ...(this.acceptMode ? { acceptMode: this.acceptMode } : {}),
          ...(this.contacts ? { contacts: this.contacts } : {}),
          ...(this.rooms.length ? { rooms: this.rooms } : {}) }
      },
      'agent.ensure': guard(async () => {
        if (!this.agent) throw new RpcError(-32021,'unsupported')
        return {runtimeId:'index-conf',home:join(this.botDir,'.alcove-index')}
      }),
      'agent.prompt': guard(async params => this.agent.accept(peer,params)),
      'agent.cancel': guard(async ({sessionId}) => {
        const cancelled = this.agent.turns.delete(sessionId)
        if (cancelled) peer.notify('agent.idle',{runtimeId:'index-conf',sessionId,text:''})
        return {cancelled}
      }),
      'channel.send': guard(async ({ message }) => this.#post(message)),
      'decision.recorded': guard(async ({ decision }) => {
        if (!this.capabilities.includes('decisions')) throw new RpcError(-32021, 'unsupported')
        this.decisions.push(decision)
        this.events.push(`decision:${decision.kind}${decision.wouldAccept ? ':wouldAccept' : ''}`)
        return { ok: true }
      }),
      'schedule.sync': guard(async ({ schedules }) => {
        for (const id of [...this.schedules.keys()]) this.#unschedule(id)
        for (const s of schedules) this.#schedule(s)
      }),
      'schedule.set': guard(async ({ schedule }) => { this.#schedule(schedule); return { ok: true } }),
      'schedule.cancel': guard(async ({ id }) => { this.#unschedule(id); return { ok: true } }),
      'task.launch': guard(async params => {
        if (!this.capabilities.includes('task.local')) throw new RpcError(-32021, 'unsupported')
        if (this.tasks.has(params.taskId)) return this.tasks.get(params.taskId)
        const result = { accepted: true }
        this.tasks.set(params.taskId, result)
        this.events.push(`task.launch:${params.title}`)
        this.#simulateWorker(this.agent ? {...params,prompt:params.title} : params)
        return result
      }),
      'task.input': guard(async () => ({ delivered: true })),
      'task.stop': guard(async () => ({ ok: true })),
      'ticket.changed': guard(async ({ ticket }) => {
        if (!this.capabilities.includes('tickets')) throw new RpcError(-32021, 'unsupported')
        this.ticketChanges.push(ticket)
        return { ok: true }
      }),
      'project.read': guard(async params => {
        if (!this.capabilities.includes('project.read')) throw new RpcError(-32021, 'unsupported')
        return { items: this.projectItems ?? [], }
      }),
      'knowledge.write': guard(async params => {
        if (!this.capabilities.includes('knowledge.write')) throw new RpcError(-32021, 'unsupported')
        this.knowledgeWrites.push(params)
        return { revision: `rev-${this.knowledgeWrites.length}` }
      }),
      'issue.propose': guard(async params => {
        if (!this.capabilities.includes('issues.propose')) throw new RpcError(-32021, 'unsupported')
        this.issueProposals.push(params)
        return { proposalId: `proposal-${this.issueProposals.length}` }
      }),
      // T19：带 for 的建卡是把手上的卡片（for）的一部分派给同伴。只有 bot 能带；不能同时带 parent、workspace、needs
      // （ Alcove 真宿主自己得出群和项目）。群、项目这里没有，只核对互斥。blocks 为 true 时原卡片等待新卡片；
      // 群里已有同样的、没做完的卡片时不新建，reused: true。
      'card.create': guard(async params => {
        if (!this.capabilities.includes('cards')) throw new RpcError(-32021, 'unsupported')
        if (!params?.title || !params?.assignee) throw new RpcError(-32602, 'card.create needs title and assignee')
        if (params.for) {
          if (!this.rooms.length) throw new RpcError(-32602, '只有群里的 Bot 才能带 for：这个 bot 不在任何群里')
          const room = this.rooms.find(r => r.peers.includes(params.assignee))
          if (!room) throw new RpcError(-32602, `「${params.assignee}」不是你能派活的同伴；能派的群：${this.rooms.map(r => r.name).join('、') || '无'}`)
          if (room.paused) throw new RpcError(-32602, `群「${room.name}」已暂停，现在不能派活；等主人恢复后再派`)
          if (params.parent || params.workspace || params.needs?.length) throw new RpcError(-32602, '带 for 时不能再带 parent、workspace 或 needs：群和项目由原卡片得出')
          const origin = [...this.boardCards.values()].find(c => c.id === params.for)
          if (!origin) throw new RpcError(-32602, `没有 id 为 ${params.for} 的卡片`)
          const same = [...this.boardCards.values()].find(c => c.assignee === params.assignee && c.title === params.title && c.state !== 'done' && c.for === params.for)
          if (same) { this.events.push(`card.create:${same.id}:reused`); return { card: same, reused: true } }
        }
        const id = `card-${this.boardCards.size + 1}`
        const card = { id, title: params.title, body: params.body ?? '', assignee: params.assignee, state: 'queued',
          ...(params.parent ? { parentId: params.parent } : {}), ...(params.workspace ? { workspaceId: params.workspace } : {}),
          ...(params.doneMeans ? { doneMeans: params.doneMeans } : {}), ...(params.userWords ? { userWords: params.userWords } : {}),
          ...(params.needs?.length ? { needs: params.needs } : {}), ...(params.for ? { for: params.for, blocks: params.blocks === true } : {}) }
        this.boardCards.set(id, card)
        if (params.for && params.blocks) { this.boardCards.get(params.for).state = 'waiting'; this.boardCards.get(params.for).waitingFor = id }
        this.events.push(`card.create:${id}`)
        return { card, reused: false }
      }),
      'card.check': guard(async params => {
        if (!this.capabilities.includes('cards')) throw new RpcError(-32021, 'unsupported')
        if (!params?.cardId || !['pass', 'return', 'ask'].includes(params?.verdict) || !params?.note)
          throw new RpcError(-32602, 'card.check needs cardId, verdict and note')
        this.cardChecks.push({ cardId: params.cardId, verdict: params.verdict, note: params.note })
        this.events.push(`card.check:${params.cardId}:${params.verdict}`)
        return { ok: true }
      }),
      'card.update': guard(async params => {
        if (!this.capabilities.includes('tickets')) throw new RpcError(-32021, 'unsupported')
        this.events.push(`card.update:${params.cardId}:${params.state}`)
        return { ok: true }
      }),
    }, { log: this.log })
    socket.on('close', () => {
      this.violations.push(...peer.violations)
      if (this.peer === peer) { this.peer = null; this.events.push('detached') }
      // 断开前刚收到的点击还没送到：引擎已经不在了，拉起它。
      setImmediate(() => this.#deliverSettled())
    })
  }
  #post(message) {
    if (this.offline) { this.offlineAttempted = true; throw new RpcError(-32020, 'retry later') }
    if (!this.delivered.has(message.id)) { this.delivered.add(message.id); this.chatView.push({ id: message.id, text: message.text, kind: message.kind }) }
    if (message.actions?.length && !this.cards.has(message.id)) this.cards.set(message.id, { message, answered: null })
    return { status: 'sent' }
  }
  /**
   * 人点了一张卡片上的按钮。宿主先落账（同一条消息只认第一次），消息要求回报（settlement: "report"）的再告诉引擎：
   * 引擎不在就拉起它，没确认就在下次连上后重发。返回这次点击是否算数。
   */
  click(messageId, actionId) {
    const card = this.cards.get(messageId)
    const action = card?.message.actions.find(a => a.id === actionId)
    if (!action || action.kind === 'deeplink') throw new Error(`message ${messageId} has no button ${actionId}`)
    if (card.answered) return card.answered === actionId
    card.answered = actionId
    this.events.push(`click:${action.kind}:engine=${this.peer ? 'up' : 'down'}`)
    if (card.message.settlement === 'report') {
      this.settled.push({ messageId, actionId, kind: action.kind, at: new Date().toISOString() })
      this.#deliverSettled()
    }
    return true
  }
  /**
   * 还有没被引擎确认的点击时：引擎连着就发给它，不连着就拉起它（连上后会补发）。
   * 引擎进程退出和连接断开是两件事：点击落在两者之间时，这里看到的还是那条已经没用的连接，
   * 发过去会失败。失败后、以及连接断开时都要再来一次，否则这次点击既没送到、也没人拉起引擎。
   */
  #deliverSettled() {
    if (!this.settled.length) return
    if (this.peer) this.#replaySettled(); else this.launch()
  }
  async #replaySettled() {
    if (this.replayingSettled) return
    this.replayingSettled = true
    try {
      while (this.settled.length && this.peer) {
        const ok = await this.peer.request('action.settled', this.settled[0]).then(() => true, () => false)
        if (!ok) { setTimeout(() => this.#deliverSettled(), 200); return }
        this.settled.shift()
      }
    } finally { this.replayingSettled = false }
  }
  #schedule(s) {
    this.#unschedule(s.id)
    if (this.fired.has(`${s.id}@${s.at}`)) return
    this.schedules.set(s.id, { schedule: s, timer: null })
    this.#arm(s)
  }
  // Node 定时器上限约 24.8 天，超过会立即触发；分段等待，每段醒来重新核对。
  #arm(s) {
    const entry = this.schedules.get(s.id)
    if (!entry || entry.schedule !== s) return
    const left = Date.parse(s.at) - Date.now()
    entry.timer = left > 0 ? setTimeout(() => this.#arm(s), Math.min(left, 2 ** 31 - 1)) : setTimeout(() => this.#fire(s), 0)
  }
  #unschedule(id) { const e = this.schedules.get(id); if (e) { clearTimeout(e.timer); this.schedules.delete(id) } }
  #fire(s) {
    this.schedules.delete(s.id)
    this.fired.add(`${s.id}@${s.at}`)
    this.unacked.push({ id: s.id, at: s.at }); this.#replayFired()
    this.events.push(`fire:${s.id}:engine=${this.peer ? 'up' : 'down'}`)
    if (s.action.kind === 'notify') this.chatView.push({ id: `schedule:${s.id}`, text: `⏰ ${s.action.text}`, kind: 'notice' }) // 程序化层直接投递，不唤醒引擎
    else this.receive({ source: 'schedule', text: s.action.text, actor: s.createdBy })
  }
  async #replayFired() {
    for (const f of [...this.unacked]) {
      if (!this.peer) return
      const r = await this.peer.request('schedule.fired', f).catch(() => null)
      if (r) this.unacked = this.unacked.filter(x => x !== f)
    }
  }
  #simulateWorker({ taskId, ticketId, prompt }) {
    const emit = (event, delay) => setTimeout(() => { this.taskEvents.push({ taskId, ticketId, event }); this.#replayTaskEvents() }, delay)
    emit({ id: randomUUID(), kind: 'started' }, 10)
    emit({ id: randomUUID(), kind: 'report', text: `已完成「${prompt}」`, final: true }, this.agent ? 800 : 60)
  }
  // worker 事件保留到引擎确认为止；引擎不在时等下次握手重放（按原 event.id，引擎幂等）。
  async #replayTaskEvents() {
    if (this.replayingTasks) return
    this.replayingTasks = true
    try {
      while (this.taskEvents.length && this.peer) {
        const ok = await this.peer.request('task.update', this.taskEvents[0]).then(() => true, () => false)
        if (!ok) { if (this.peer) setTimeout(() => this.#replayTaskEvents(), 200); return }
        this.taskEvents.shift()
      }
    } finally { this.replayingTasks = false }
  }
  /** 本地 Source：对话视图输入等。需要 Eval 的 Trigger 进积压队列，确保引擎在跑，再投递。 */
  receive({ source = 'chat', text, actor = { source: 'chat', id: 'me' }, id = randomUUID() }) {
    const thread = { source, id: this.agent ? id : 'main' }
    const trigger = { id, source, threads: [thread], actor, human: source === 'chat', addressed: 'direct', at: new Date().toISOString(), text,
      channel: { source: 'chat', thread: 'main', address: { view: 'daily' } }, meta: {} }
    this.backlog.push(trigger)
    if (this.peer) this.#replay(); else this.launch()
    return trigger
  }
  launch() {
    if (this.engine) return
    this.token = randomUUID()
    const [cmd, ...args] = this.engineCmd
    this.engine = spawn(cmd, args, { cwd: this.botDir, stdio: ['ignore', 'inherit', 'inherit'],
      env: { ...process.env, ...this.engineEnv, DAILY_TOOLS_HOST: this.endpoint, DAILY_TOOLS_HOST_TOKEN: this.token } })
    this.events.push('launch')
    this.engine.on('exit', code => { this.events.push(`exit:${code}`); this.engine = null })
  }
  async #replay() {
    for (const trigger of [...this.backlog]) {
      if (!this.peer) return
      const r = await this.peer.request('source.deliver', { trigger }).catch(() => null)
      // 失败（如引擎正在关闭）不丢：留在积压里稍后再试，或等下次拉起重放。
      if (!r) { setTimeout(() => this.peer ? this.#replay() : this.launch(), 200); return }
      this.backlog = this.backlog.filter(t => t !== trigger); if (r.duplicate) this.events.push(`duplicate:${trigger.id}`)
    }
  }
  /** 宿主判定空闲：请引擎退出。 */
  async idle() {
    for (;;) {
      if (!this.peer) return { quiescent: true, pendingOutbox: 0 }
      const r = await this.peer.request('engine.idle', {})
      if (r.quiescent) { await new Promise(res => this.engine ? this.engine.once('exit', res) : res()); return r }
      await new Promise(res => setTimeout(res, r.retryAfterMs))
    }
  }
  /** 测试用：直接重发一条 Trigger（模拟宿主重启后重放）。 */
  async redeliver(trigger) { return this.peer.request('source.deliver', { trigger }) }
  /**
   * T19：派出去的卡片做完了，宿主把结果告诉原卡片（Alcove onCardAnswer，id 是 h-<做完的那张卡>，宿主写的说明）。
   * 到引擎这里是一条 Trigger：不是人发的话（human: false），meta.cardResult 标明，投在原卡片的线程上；引擎只把它交给原卡片的 Ticket。
   */
  async endDelegated(cardId, made, text, answer = `h-${made}`) {
    const trigger = { id: `card-${cardId}-a-${answer}`, source: 'chat', threads: [{ source: 'chat', id: `card:${cardId}` }], actor: { source: 'card', id: cardId },
      human: false, addressed: 'direct', at: new Date().toISOString(), text: `派出去的活有结果了（宿主写的说明，不是主人说的话）：${text}`,
      channel: { source: 'chat', thread: `card:${cardId}`, address: { view: 'daily' } }, meta: { card: cardId, answer, cardResult: true } }
    this.backlog.push(trigger)
    if (this.peer) this.#replay(); else this.launch()
    return trigger
  }
}
