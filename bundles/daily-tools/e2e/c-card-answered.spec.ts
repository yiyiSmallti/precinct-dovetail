/**
 * A board card its bot starts no work for (found 2026-12-19, Alcove's TestBotsB6: the bot answered a card and ignored its
 * Trigger, nothing told the board, and the card stayed queued, held its bot's place and kept another bot's card from starting
 * while the machine was short of memory). A scripted host plays the Alcove daily sidecar over the real wire and the main
 * Session's turn is played with its real tools; every `card.update` is recorded.
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-answered.spec.ts` writes e2e/report/C-card-answered.md.
 *
 * Ways this could pass while the product is wrong, and what rules each out:
 * - the card ends while the turn still goes on, and a coding task or an answer that comes after the Decision finds it over:
 *   nothing is sent before the turn ended, and an answer sent after the Decision is the card's;
 * - a card that has a ticket or a coding task is ended over their heads: no word but theirs;
 * - a card left alone is shown as done: it waits with the reason, and only a timed one is done;
 * - the person's answer to such a card goes nowhere: it reaches the main Session, which starts the work, and the card is the
 *   ticket's from then on;
 * - a refusal for a card that went elsewhere is sent again for good: it is asked once.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const OWNER = { source: 'chat', id: 'owner' }
const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-card-answered.md'), ['# 没有开工的卡片也有结果', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-answered.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车，'
      + '照边车的做法投卡片的 Trigger；主 Session 的一轮用它真实的工具走。记下每个 `card.update`。', '',
    '| 主 Session 这一轮做的 | 卡片 | 内容 |', '| --- | --- | --- |', ...sections].join('\n') + '\n')
})

async function sidecar(h: Host, gone: string[] = []) {
  const endpoint = join(h.directory, 'card.sock')
  const calls: { method: string; params: any }[] = []
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, answers = 0
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const server = createServer(socket => {
    current = socket
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      calls.push({ method: frame.method, params: frame.params })
      const respond = (result: object) => { if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'alcove-daily', version: '1' }, mode: 'personal', now: new Date().toISOString(), owner: OWNER, trustedSources: ['chat'],
            capabilities: ['task.local', 'schedule', 'tickets', 'code'], executors: [{ id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'card.update':
          if (gone.includes(frame.params.cardId)) send(socket, { id: frame.id, error: { code: -32602, message: 'not held by this bot' } })
          else respond({ ok: true })
          break
        case 'task.launch': respond({ accepted: true }); break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'card-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  const master = h.runtime.masterId
  const deliver = async (id: string, cardId: string, text: string, meta: object) => {
    const thread = { source: 'chat', id: `card:${cardId}` }
    expect(await call('source.deliver', { trigger: { id, source: 'chat', threads: [thread], actor: OWNER, human: true, addressed: 'direct',
      at: new Date().toISOString(), text, channel: { source: 'chat', thread: 'main', address: { view: 'daily', route: `chat:card:${cardId}` } },
      deliverable: 'answer', meta: { card: cardId, ...meta } } })).toMatchObject({ accepted: true })
    await h.runtime.pump()
    // The main Session has it and its turn runs.
    await vi.waitFor(() => expect(h.deliveries.mock.calls.some(([d]) => d.sessionId === master && d.text.includes(id))).toBe(true))
    expect(h.agents.get(master)!.status).toBe('running')
    return id
  }
  const updates = (cardId: string) => calls.filter(c => c.method === 'card.update' && c.params.cardId === cardId).map(c => c.params)
  return {
    calls, updates,
    /** As cards.go CardAssigned and CardAnswer hand them over. */
    assign: (cardId: string, title: string, origin?: string) => deliver(`card-${cardId}`, cardId, `卡片 ${cardId}：${title}`, origin ? { origin } : {}),
    answer: (cardId: string, text: string) => { const id = `a${++answers}`; return deliver(`card-${cardId}-a-${id}`, cardId, text, { answer: id }) },
    reply: (trigger_id: string, text: string) => h.runTool(master, 'orchestrator_reply', { trigger_id, purpose: 'answer', text }),
    /** The main Session's turn ends, as dsh says it; `card` is what its card was told by then, which must be nothing. */
    async endTurn(quiet?: string) {
      await h.runtime.idle()
      if (quiet) expect(updates(quiet)).toEqual([])
      const agent = h.agents.get(master)!
      agent.status = 'idle'
      h.ctx.emit('agent/status', { agent, status: 'idle' } as never)
      await h.runtime.idle()
    },
    async stop() {
      fiber.dispose()
      current?.destroy()
      await new Promise<void>(resolve => server.close(() => resolve()))
      vi.unstubAllEnvs()
    },
  }
}
const row = (did: string, update: any) => sections.push(`| ${did} | \`${update.state}\` | ${update.question || update.deliverable?.text || ''} |`)
const settled = (h: Host) => expect(h.runtime.effects.pending('cardOutcome')).toBe(false)

it('答复、忽略、并入别的任务：这一轮结束后卡片各有结果；定时的卡片没事做就算做完', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, ['gone'])
  try {
    // Answered, then decided; and decided first, answered after.
    let trigger = await host.assign('c1', '暗号是什么')
    await host.reply(trigger, '我这里没有记过暗号。')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '已直接回答' })
    await host.endTurn('c1')
    expect(host.updates('c1')).toEqual([{ cardId: 'c1', state: 'done', question: '', deliverable: { kind: 'answer', text: '我这里没有记过暗号。' } }])
    row('答复，然后忽略', host.updates('c1')[0])

    trigger = await host.assign('c2', '今天几号')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '直接回答就行' })
    await host.reply(trigger, '今天 12 月 19 日。')
    await host.endTurn('c2')
    expect(host.updates('c2')).toEqual([{ cardId: 'c2', state: 'done', question: '', deliverable: { kind: 'answer', text: '今天 12 月 19 日。' } }])
    row('忽略，然后才答复', host.updates('c2')[0])

    trigger = await host.assign('c3', '整理周报')
    await host.reply(trigger, '周报按项目排还是按人排？')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '等主人回答' })
    await host.endTurn('c3')
    expect(host.updates('c3')).toEqual([{ cardId: 'c3', state: 'waiting', question: '周报按项目排还是按人排？' }])
    row('反问主人，然后忽略', host.updates('c3')[0])

    // Left alone: it waits with the reason; the person's word starts the work, and the card is the ticket's.
    trigger = await host.assign('c4', '登录页再查一次')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '和上一张卡片重复' })
    await host.endTurn('c4')
    expect(host.updates('c4')).toEqual([{ cardId: 'c4', state: 'waiting', question: '没有为这张卡片开工：和上一张卡片重复。要做的话回一句，我接着办。' }])
    row('忽略，没有答复', host.updates('c4')[0])
    const word = await host.answer('c4', '不重复，照做')
    const routed = await h.route({ kind: 'accept', trigger_id: word, title: '登录页再查一次', worktree_name: 'login-check', acknowledgement: '好，这就查。' })
    const ticket = h.runtime.store.tickets.get((routed.ticket as { ticket_id: string }).ticket_id)!
    expect(ticket.origin.triggerId).toBe(word)
    await host.endTurn()
    expect(host.updates('c4')).toHaveLength(1)
    expect(host.calls.some(c => c.method === 'ticket.changed' && c.params.ticket.trigger === word)).toBe(true)

    // A card about work already under way goes into it.
    trigger = await host.assign('c5', '登录页顺便看看手机版')
    await h.route({ kind: 'attach', trigger_id: trigger, ticket_id: ticket.id, note: '顺便看手机版' })
    await host.endTurn('c5')
    expect(host.updates('c5')).toEqual([{ cardId: 'c5', state: 'done', question: '',
      deliverable: { kind: 'answer', text: `已并入任务「登录页再查一次」（${ticket.id}），进展和结果看那里。` } }])
    row('并入别的任务', { ...host.updates('c5')[0], deliverable: { text: '已并入任务「登录页再查一次」（…），进展和结果看那里。' } })

    trigger = await host.assign('c6', '网页巡检', 'schedule')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '网页没有变化' })
    await host.endTurn('c6')
    expect(host.updates('c6')).toEqual([{ cardId: 'c6', state: 'done', question: '', deliverable: { kind: 'answer', text: '这次没有要做的：网页没有变化' } }])
    row('定时的卡片：忽略，没有答复', host.updates('c6')[0])

    // Taken away meanwhile: the host refuses, and it is not asked again.
    trigger = await host.assign('gone', '改派走的卡片')
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '不归我' })
    await host.endTurn('gone')
    expect(host.updates('gone')).toHaveLength(1)
    settled(h)
  } finally { await host.stop(); await h.stop() }
})

it('开了编码任务的卡片由编码任务说话：主 Session 随后忽略这条 Trigger，卡片不被收尾', async () => {
  const h = await startRuntime()
  const host = await sidecar(h)
  try {
    const trigger = await host.assign('k1', '修复登录超时')
    await h.runTool(h.runtime.masterId, 'code_task', { op: 'start', trigger_id: trigger, title: '修复登录超时', goal: '登录超时后能重试' })
    await h.route({ kind: 'ignore', trigger_id: trigger, reason: '已开编码任务' })
    await host.endTurn()
    settled(h)
    expect(h.runtime.code.byCard('k1')).toBeTruthy()
    expect(host.updates('k1').length).toBeGreaterThan(0)
    expect(host.updates('k1').every(u => u.state === 'planning')).toBe(true)
    sections.push('| 开编码任务，然后忽略 | `planning` | （编码任务自己报阶段） |')
  } finally { await host.stop(); await h.stop() }
})
