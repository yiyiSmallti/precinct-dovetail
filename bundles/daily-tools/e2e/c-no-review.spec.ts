/**
 * Coding tasks an older engine left in its review, after the update that took the review stage out (2026-12-19: card
 * code-e30e3e5d held in 独立审查 with 「审查修正已到上限 3 轮，审查还报问题」 over a one-file change the team had approved).
 * A scripted host plays the Alcove daily sidecar and the lead executor over the real wire and records every call. It keeps
 * running while the engine stops and a new one starts on the same state, as a plugin update does; between the two, the
 * tasks are written as the older engine left them. `pnpm exec vitest run --config e2e/c.config.ts e2e/c-no-review.spec.ts`
 * writes e2e/report/C-no-review.md.
 *
 * Ways this could pass while the product is wrong, and what rules each out:
 * - the task held at the review's limit stays held, waits for the person, or launches a reviewer: after the start it is
 *   pushed with no word from anyone (the worktree put back to the commit the review began at, commit, push, 交还), no
 *   reviewer is launched, the card's question is the compare page's, not the hold's, and the main Session is told why, not
 *   asked;
 * - the review the older engine left mid-step (its restore refused for the card's closed hand, the person told) stays stuck,
 *   or its worktree work runs into the closed hand: the lead stands by first, then the restore, commit and push, nothing
 *   refused, the stuck step gone, the task off the list of those waiting for the person;
 * - a reviewer that still runs keeps running, or one that never started, or one done, is stopped: only the reviewer a review
 *   was waiting on is stopped, once;
 * - the wall clock's hold is dropped and the work pushed without the person: a review held by its deadline moves to 交付
 *   and stays held, nothing is pushed until the person speaks, then it is;
 * - the update reaches tasks it should not: one the lead's own BLOCKED holds in 实现与自检, one delivered in 交还, and one
 *   the person stopped in its review keep what they were; nothing is launched, committed or pushed for them;
 * - a later start does it again: a third engine on the same state calls nothing and says nothing.
 * - an Issue's pull request handed back before the card learnt of the organisation's review keeps the older view (in 等你)
 *   until some step touches its task: the new engine sends it `review` on its own, once, and calls nothing else for it.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { cardView, type CodeTask } from '../src/app/code-tasks.ts'
import { family } from '../src/kv.ts'
import type { Store } from '../src/app/store.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const PLAN = '阶段：计划\n目标：窄屏导航栏折叠\nplaybook：fix\n检查：单元 + e2e\n分支：fix/nav-collapse\n完成条件：375px 下导航栏折叠成菜单'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`
const STANDBY = '回一句「待命」'
const TASK = family<CodeTask>('code-task:')
const LIMIT = '审查修正已到上限 3 轮，审查还报问题'
const IN_THE_HAND = ['worktree.commit', 'worktree.restore', 'worktree.publish', 'pr.status']
const WORK = ['task.launch', 'task.input', 'task.stop', ...IN_THE_HAND]

type Turn = 'pass' | 'blocked' | 'hang'
interface Call { at: number; connection: number; method: string; params: any; result?: any; error?: { code: number; message: string } }

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-no-review.md'), ['# 升级后不再有独立审查：老引擎留在审查里的任务自己交付', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-no-review.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者，'
      + '照 Alcove 的「手」的规则：带 cardId 的 `task.launch` 打开卡片的手，卡片被收回时关掉，手没开时 `worktree.*`、`pr.status` 回 `-32030`。'
      + '宿主一直开着；引擎停下、按老引擎留下的样子写好任务、在同一状态目录上起新引擎（同插件更新），记下每个调用。', '',
    ...sections].join('\n') + '\n')
})

/** The daily sidecar, one engine connection at a time; it outlives the engines. */
async function sidecar(endpoint: string, turn: (card: string, stage: string) => Turn) {
  const calls: Call[] = []
  const counts: Record<string, number> = {}
  const hands = new Set<string>()
  const cardOf = new Map<string, string>()
  const pending = new Map<number, (frame: any) => void>()
  const attached: (() => void)[] = []
  let current: Socket | undefined, connections = 0, sequence = 0, events = 0
  const count = (key: string) => (counts[key] = (counts[key] ?? 0) + 1)
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const event = (taskId: string, ticketId: string, body: object) =>
    setTimeout(() => { void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, ...body } }) }, 5)
  const lead = (taskId: string, text: string) => {
    const stage = [...text.matchAll(/^阶段：([^<\s]\S*)/gm)].at(-1)?.[1] ?? ''
    const how = turn(cardOf.get(taskId.replace(/-owner(-\d+)?$/, '')) ?? '', stage)
    if (how === 'hang') return
    event(taskId, taskId.replace(/-owner(-\d+)?$/, ''), { kind: 'report', final: true,
      text: how === 'pass' ? pass(stage) : `阶段：${stage} · 结论：BLOCKED\n要人定的事：窄屏的断点用 768px 还是 640px` })
  }
  const server = createServer(socket => {
    current = socket
    const connection = ++connections
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), connection, method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { record.result = result; if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      if (IN_THE_HAND.includes(frame.method) && !hands.has(cardOf.get(p.worktree) ?? '')) {
        record.error = { code: -32030, message: `not permitted: no worktree ${p.worktree} of this plugin in workspace ${p.workspaceId}` }
        send(socket, { id: frame.id, error: record.error })
        return
      }
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: ['task.local', 'schedule', 'tickets', 'worktree'],
            executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          for (const done of attached.splice(0)) done()
          break
        case 'task.launch': {
          // As Alcove's cardTaskStart: the hand opens before the launch is answered.
          cardOf.set(p.worktree.name, p.cardId)
          hands.add(p.cardId)
          respond({ accepted: true })
          if (!/-owner(-\d+)?$/.test(p.taskId)) break
          const again = p.base !== 'remote-default'
          event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.worktree.name}`, branch: `alcove/${p.worktree.name}`,
            baseSha: again ? 'head999' : 'base000' })
          if (!again) event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
          else if (String(p.prompt).includes(STANDBY)) event(p.taskId, p.ticketId, { kind: 'report', text: '待命', final: true })
          else lead(p.taskId, p.prompt)
          break
        }
        case 'task.input': respond({ delivered: true }); lead(p.taskId, p.text); break
        case 'task.stop': respond({ ok: true }); break
        case 'worktree.commit': respond({ committed: true, sha: `c${count('commit')}` }); break
        case 'worktree.restore': respond({ changed: false }); break
        case 'worktree.publish':
          respond({ ok: true, head: `c${counts.commit}`, remoteBranch: 'fix/nav-collapse', url: 'https://gitea.example/team/app/compare/main...fix/nav-collapse' })
          break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  return {
    calls, call,
    of: (method: string) => calls.filter(c => c.method === method),
    /** Resolves once the next engine said hello. */
    attached: () => new Promise<void>(resolve => { attached.push(resolve) }),
    /** The card leaves this device (Alcove restarted): its hand closes, and the sidecar stops its task. */
    takeAway(cardId: string) { hands.delete(cardId); return call('code.stop', { cardId, reason: '执行设备已不再持有这张卡片', by: 'card' }) },
    refused: () => calls.filter(c => c.error).map(c => `${c.method}: ${c.error!.message}`),
    close: () => new Promise<void>(resolve => { current?.destroy(); server.close(() => resolve()) }),
  }
}
type Sidecar = Awaited<ReturnType<typeof sidecar>>

/** One engine on the sidecar. */
async function attach(h: Host, host: Sidecar) {
  const attached = host.attached()
  const fiber = h.ctx.plugin(daily)
  await attached
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  return { h, fiber }
}
type Engine = Awaited<ReturnType<typeof attach>>

async function begin(turn: (card: string, stage: string) => Turn) {
  const h = await startRuntime()
  const host = await sidecar(join(h.directory, 'no-review.sock'), turn)
  vi.stubEnv('DAILY_TOOLS_HOST', join(h.directory, 'no-review.sock'))
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'no-review-local')
  return { host, engine: await attach(h, host) }
}
/** As a plugin update: this engine stops, the records are written as `seed` says, and a new engine starts on that state. */
async function upgrade(engine: Engine, host: Sidecar, seed?: (store: Store) => void) {
  engine.fiber.dispose()
  await engine.h.runtime.stop()
  return attach(await startRuntime(seed, { directory: engine.h.directory }), host)
}
async function end(engine: Engine | undefined, host: Sidecar) {
  engine?.fiber.dispose()
  await engine?.h.stop()
  await host.close()
  vi.unstubAllEnvs()
}

const startOf = (card: string) => ({ goal: '窄屏下导航栏折叠成菜单', title: '修好导航栏', direct: true, actor: { source: 'org', id: `tk-${card}` },
  cardId: card, issue: { projectId: 'p1', issueId: `i-${card}`, repo: 'team/app', ticketId: `tk-${card}` } })
const settled = (h: Host, id: string, timeout = 10_000) =>
  vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]), { timeout })
const notices = (h: Host) => (h.agents.get(h.runtime.masterId) as unknown as { inject: { mock: { calls: unknown[][] } } }).inject.mock.calls.map(c => JSON.stringify(c))
const route = (h: Host, id: string) => h.runtime.code.get(id)!.history.map(item => `${item.stage}/${item.event}`).join(' → ')
const flow = (host: Sidecar, id: string, from = 0) => host.calls.slice(from)
  .filter(c => WORK.includes(c.method) && JSON.stringify(c.params).includes(id))
  .map(c => c.method === 'task.launch' || c.method === 'task.input' || c.method === 'task.stop' ? `${c.method} ${c.params.taskId}`
    : c.error ? `${c.method}（${c.error.code}）` : c.method === 'worktree.restore' ? `${c.method} ${c.params.sha}` : c.method).join(' → ')
/** Starts a card's task and waits until the lead works on its implementation (its turn hangs). */
async function working(host: Sidecar, h: Host, card: string) {
  const { id } = await host.call('code.start', startOf(card)) as { id: string }
  await vi.waitFor(() => expect(host.of('task.input').some(c => c.params.taskId === `${id}-owner` && String(c.params.text).startsWith('阶段：实现与自检'))).toBe(true), { timeout: 10_000 })
  await settled(h, id)
  return id
}
/** The record as an engine with the review stage keeps it: the lead's pass, then the review. */
function reviewing(store: Store, id: string, extra: (task: CodeTask & Record<string, any>, at: string) => void) {
  const task = store.get<CodeTask>(TASK(id))! as CodeTask & Record<string, any>
  const at = new Date(Date.now() - 30 * 60_000).toISOString()
  task.history.push({ at, stage: 'implement', event: 'pass' })
  Object.assign(task, { stage: 'review', reviewer: 'codex', sameModel: false, reviewHead: 'c1', queue: [], rounds: { review: 0, ci: 0, comments: 0, reviews: 1 } })
  extra(task, at)
  task.cardShown = JSON.stringify(cardView(task))
  store.set(TASK(id), task)
}

it('线上那张：停在独立审查、审查修正到上限停着；升级后没人说话也自己放回审查者的改动、提交、推送、交还；再起引擎什么都不重做', async () => {
  const { host, engine } = await begin(() => 'hang')
  let current: Engine | undefined = engine
  try {
    const id = await working(host, engine.h, 'card-1')
    const from = host.calls.length
    current = await upgrade(engine, host, store => reviewing(store, id, (task, at) => {
      task.history.push({ at, stage: 'review', event: 'findings' }, { at, stage: 'fix', event: 'pass' }, { at, stage: 'review', event: 'findings' },
        { at, stage: 'fix', event: 'pass' }, { at, stage: 'review', event: 'findings' }, { at, stage: 'fix', event: 'pass' }, { at, stage: 'review', event: 'findings' })
      Object.assign(task, { reviewHead: 'c4', findings: '375px 下菜单按钮没有 aria-label', rounds: { review: 3, ci: 0, comments: 0, reviews: 4 },
        held: { reason: LIMIT, at, limit: true } })
    }))
    const h = current.h
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settled(h, id)
    const task = h.runtime.code.get(id)!

    expect(host.refused()).toEqual([])
    expect(flow(host, id, from)).toBe('worktree.restore c4 → worktree.commit → worktree.publish')
    expect(host.of('task.launch').map(c => c.params.taskId)).toEqual([`${id}-owner`])
    expect(host.of('task.stop')).toEqual([])
    for (const key of ['held', 'reviewHead', 'stuck', 'retries', 'deferred', 'suspended', 'staleReview'] as const) expect(task[key]).toBeUndefined()
    expect(route(h, id)).toMatch(/review\/findings → review\/pass → deliver\/published_no_pr$/)
    expect(task.history.findLast(item => item.event === 'pass')).toMatchObject({ stage: 'review', note: '升级：不再有独立审查，当作实现已通过，直接交付' })
    const publish = host.of('worktree.publish').at(-1)!.params
    expect(String(publish.body)).not.toContain('审查')
    const told = notices(h).filter(n => n.includes(id))
    const migrated = told.find(n => n.includes('编码任务不再有独立审查'))!
    const said = `编码任务不再有独立审查。这个任务原来在审查，停着：${LIMIT}；现在当作实现已通过，照现在的结果交付，合并由你来。`
    expect(migrated).toContain(said)
    expect(told.some(n => n.includes('等你'))).toBe(false)
    const cards = host.calls.slice(from).filter(c => c.method === 'card.update' && c.params.cardId === 'card-1').map(c => c.params)
    expect(cards.length).toBeGreaterThan(0)
    expect(cards.some(c => String(c.question).includes(LIMIT))).toBe(false)
    expect(cards.at(-1)).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') })
    expect(h.runtime.code.waiting()).toEqual([])
    const history = route(h, id)

    // The next start finds nothing of the review: no call, no word.
    const again = host.calls.length
    current = await upgrade(current, host)
    await new Promise(resolve => setTimeout(resolve, 1500))
    expect(flow(host, id, again)).toBe('')
    expect(notices(current.h).some(n => n.includes('不再有独立审查'))).toBe(false)
    expect(current.h.runtime.code.get(id)).toMatchObject({ stage: 'handback' })

    sections.push('## 线上那张：停在「独立审查」、审查修正到上限', '',
      `- 任务 ${id}（卡片 card-1，组织 Issue）：老引擎留下的样子是停在「独立审查」，held「${LIMIT}」、limit: true，rounds.review 3、reviews 4，审查从 c4 开始；卡片显示等你。`,
      `- 新引擎起来后，没有任何人说话，调用：${flow(host, id, from)}；没有起审查者，没有停任何执行者，宿主没有拒过调用。`,
      `- 主 Session 收到（不是等你）：「${said}」。`,
      `- 卡片：新引擎起来后 ${cards.map(c => c.state).join(' → ')}，问题换成 compare 页，不再是审查的上限；PR 描述里没有审查；任务不在等人的列表里。`,
      `- 历史：${history}。`,
      '- 再起一次引擎（同一状态）：这张任务没有任何调用，也没有再发通知。', '')
  } finally { await end(current, host) }
})

it('升级前卡住的那张（12-19 现场：收回又派回后排着 restore → launch_review，restore 被关着的手拒绝、已告诉人）：先开主理待命，再放回、提交、推送；不起审查者', async () => {
  const { host, engine } = await begin(() => 'hang')
  let current: Engine | undefined = engine
  try {
    const id = await working(host, engine.h, 'card-2')
    expect(await host.takeAway('card-2')).toEqual({ stopped: true })
    await settled(engine.h, id)
    const from = host.calls.length
    const since = new Date(Date.now() - 40 * 60_000).toISOString()
    current = await upgrade(engine, host, store => reviewing(store, id, task => {
      // The stop was in the review; the card came back, and the resume queued the review's restore first, refused since.
      const stop = task.history.findLast(item => item.event === 'stop')!
      task.history.splice(task.history.indexOf(stop), 1)
      task.history.push({ ...stop, stage: 'review' }, { at: since, stage: 'review', event: 'resume' })
      delete task.ended
      delete task.note
      Object.assign(task, { ownerRun: 1, relaunch: true, rounds: { review: 0, ci: 0, comments: 0, reviews: 2 } })
      task.queue = (['restore', 'launch_review', 'sync_card'] as const).map(action => ({ id: ++task.seq, action }))
      task.stuck = { item: task.queue[0]!.id, action: 'restore', failures: 9, error: `not permitted: no worktree ${id} of this plugin in workspace ws-1`, since, told: true }
    }))
    const h = current.h
    expect(h.runtime.code.get(id)!.stuck).toBeUndefined()
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settled(h, id)
    const task = h.runtime.code.get(id)!

    expect(host.refused()).toEqual([])
    expect(flow(host, id, from)).toBe(`task.launch ${id}-owner-1 → worktree.restore c1 → worktree.commit → worktree.publish`)
    const standby = host.of('task.launch').find(c => c.params.taskId === `${id}-owner-1`)!.params
    expect(standby).toMatchObject({ cardId: 'card-2', worktree: { name: id } })
    expect(standby.base).toBeUndefined()
    expect(String(standby.prompt)).toContain('现在在「交付」')
    expect(host.of('task.stop').map(c => c.params.taskId)).toEqual([`${id}-owner`])
    for (const key of ['held', 'standby', 'relaunch', 'stuck', 'staleReview'] as const) expect(task[key]).toBeUndefined()
    expect(notices(h).some(n => n.includes(id) && n.includes('原来在审查；现在当作实现已通过'))).toBe(true)
    const cards = host.calls.slice(from).filter(c => c.method === 'card.update' && c.params.cardId === 'card-2').map(c => c.params)
    expect(cards.length).toBeGreaterThan(0)
    expect(cards.some(c => String(c.question).includes('not permitted'))).toBe(false)
    expect(cards.at(-1)).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') })
    expect(h.runtime.code.waiting()).toEqual([])

    sections.push('## 升级前卡住的那张（code-e30e3e5d 12-19 的现场）', '',
      `- 任务 ${id}（卡片 card-2）：卡片被收回（手关掉）；老引擎派回后停在「独立审查」，\`relaunch\` 还在，队列 restore → launch_review → sync_card，卡在 restore（9 次「not permitted: no worktree …」），已告诉人。`,
      `- 新引擎起来后的调用：${flow(host, id, from)}。先起 \`${id}-owner-1\` 待命（带 cardId，打开卡片的手，简报说现在在「交付」），restore 一次就成；排着的 launch_review 去掉了，没有起审查者，也没有去停一个从没起过的审查者。`,
      `- 卡片：${cards.map(c => c.state).join(' → ')}；任务不再在等人的列表里。历史：${route(h, id)}。`, '')
  } finally { await end(current, host) }
})

it('到时限停着的审查：升级后停掉还在跑的审查者，转到交付但仍等人；人回话后才放回、提交、推送', async () => {
  const { host, engine } = await begin(() => 'hang')
  let current: Engine | undefined = engine
  try {
    const id = await working(host, engine.h, 'card-3')
    const from = host.calls.length
    current = await upgrade(engine, host, store => reviewing(store, id, (task, at) => {
      task.history.push({ at, stage: 'review', event: 'deadline' })
      task.held = { reason: '编码任务做了 4 小时还没交付，到时限先停下', at, deadline: true }
      task.suspended = []
    }))
    const h = current.h
    await vi.waitFor(() => expect(host.of('task.stop').map(c => c.params.taskId)).toContain(`${id}-review-1`))
    await settled(h, id)
    await new Promise(resolve => setTimeout(resolve, 1500))
    const waiting = h.runtime.code.get(id)!
    expect(waiting).toMatchObject({ stage: 'deliver', held: { deadline: true }, suspended: ['restore', 'commit', 'publish'] })
    expect(waiting.staleReview).toBeUndefined()
    expect(flow(host, id, from)).toBe(`task.stop ${id}-review-1`)
    expect(h.runtime.code.waiting().map(task => task.id)).toEqual([id])
    const migrated = notices(h).find(n => n.includes(id) && n.includes('不再有独立审查'))!
    expect(migrated).toContain('现在当作实现已通过，你回话后照现在的结果交付')

    const spoken = host.calls.length
    expect(await host.call('code.input', { cardId: 'card-3', text: '可以，交付吧' })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(host.calls.slice(spoken).filter(c => c.method === 'worktree.publish')).toHaveLength(1), { timeout: 10_000 })
    expect(flow(host, id, spoken).startsWith('worktree.restore c1 → worktree.commit → worktree.publish')).toBe(true)
    expect(h.runtime.code.get(id)!.held).toBeUndefined()

    sections.push('## 到时限停着的审查', '',
      `- 任务 ${id}（卡片 card-3）：老引擎停在「独立审查」，审查者 \`${id}-review-1\` 还在跑时到了时限，held deadline。`,
      `- 新引擎起来后只有 \`task.stop ${id}-review-1\`；任务转到「交付」但仍 held deadline，提交、推送挂在 suspended 里，1.5 秒内没有推送，仍在等人的列表里；主 Session 收到「…你回话后照现在的结果交付…」。`,
      `- 人在卡片上说「可以，交付吧」后：${flow(host, id, spoken)}。`, '')
  } finally { await end(current, host) }
})

it('不该动的不动：主理自己 BLOCKED 停在实现与自检的、已交还的、人在审查时停掉的，升级后照旧', async () => {
  const { host, engine } = await begin((card, stage) => card === 'card-4' && stage === '实现与自检' ? 'blocked' : card === 'card-6' ? 'hang' : 'pass')
  let current: Engine | undefined = engine
  try {
    const h1 = engine.h
    const { id: blocked } = await host.call('code.start', startOf('card-4')) as { id: string }
    await vi.waitFor(() => expect(h1.runtime.code.get(blocked)?.held).toBeTruthy(), { timeout: 10_000 })
    const { id: delivered } = await host.call('code.start', startOf('card-5')) as { id: string }
    await vi.waitFor(() => expect(h1.runtime.code.get(delivered)?.stage).toBe('handback'), { timeout: 10_000 })
    const stopped = await working(host, h1, 'card-6')
    expect(await host.call('code.stop', { cardId: 'card-6', reason: '你在对话里说停止' })).toEqual({ stopped: true })
    for (const id of [blocked, delivered, stopped]) await settled(h1, id)
    const before = { blocked: h1.runtime.code.get(blocked)!, delivered: h1.runtime.code.get(delivered)! }
    const from = host.calls.length

    current = await upgrade(engine, host, store => {
      // Stopped by the person while an older engine reviewed it.
      const task = store.get<CodeTask>(TASK(stopped))! as CodeTask & Record<string, any>
      const stop = task.history.findLast(item => item.event === 'stop')!
      Object.assign(stop, { stage: 'review' })
      Object.assign(task, { reviewer: 'codex', sameModel: false, reviewHead: 'c9', rounds: { review: 0, ci: 0, comments: 0, reviews: 1 } })
      store.set(TASK(stopped), task)
    })
    const h = current.h
    await new Promise(resolve => setTimeout(resolve, 1500))
    for (const id of [blocked, delivered, stopped]) await settled(h, id)
    expect(host.calls.slice(from).filter(c => WORK.includes(c.method))).toEqual([])
    expect(h.runtime.code.get(blocked)).toMatchObject({ stage: 'implement', held: before.blocked.held, history: before.blocked.history })
    expect(h.runtime.code.get(delivered)).toMatchObject({ stage: 'handback', history: before.delivered.history })
    expect(h.runtime.code.get(stopped)).toMatchObject({ ended: { outcome: 'stopped', by: 'person' } })
    expect(notices(h).some(n => n.includes('不再有独立审查'))).toBe(false)
    const resumed = await host.call('code.resume', startOf('card-6'))
    expect(resumed).toEqual({ id: stopped, resumed: false, reason: 'The card\'s coding task ended stopped by the person' })

    sections.push('## 不该动的不动', '',
      `- 主理自己回 BLOCKED 停在「实现与自检」的 ${blocked}（「${before.blocked.held!.reason}」）、已交还的 ${delivered}、人在「独立审查」时停掉的 ${stopped}：`
        + '新引擎起来 1.5 秒内没有任何执行者或 worktree 调用，阶段、停着的原因和历史都没变，没有发「不再有独立审查」的通知。',
      `- 人停掉的那张再派回（\`code.resume\`）：${JSON.stringify(resumed)}。`, '')
  } finally { await end(current, host) }
})

it('升级前已交还、开了 PR 的组织 Issue：新引擎起来就把卡片改成等组织评审（review），只发一次，不做别的', async () => {
  const { host, engine } = await begin(() => 'pass')
  let current: Engine | undefined = engine
  try {
    const h1 = engine.h
    const { id } = await host.call('code.start', startOf('card-7')) as { id: string }
    await vi.waitFor(() => expect(h1.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 10_000 })
    await settled(h1, id)
    const pr = 'https://git.example/team/app/pulls/7'
    const from = host.calls.length
    current = await upgrade(engine, host, store => {
      // As the older engine left it: the pull request opened as the member, the card shown without `review`.
      const task = store.get<CodeTask>(TASK(id))!
      Object.assign(task, { pr: { url: pr, number: 7, head: 'c1' } })
      delete task.compare
      const { review: _review, ...older } = cardView(task)
      task.cardShown = JSON.stringify(older)
      store.set(TASK(id), task)
    })
    const h = current.h
    const cards = () => host.calls.slice(from).filter(c => c.method === 'card.update' && c.params.cardId === 'card-7').map(c => c.params)
    await vi.waitFor(() => expect(cards().at(-1)).toMatchObject({ state: 'waiting', review: true, question: expect.stringContaining(`已开 PR：${pr}`),
      deliverable: { kind: 'code', pr: 7, url: pr } }), { timeout: 10_000 })
    await settled(h, id)
    expect(cards()).toHaveLength(1)
    expect(host.calls.slice(from).filter(c => WORK.includes(c.method))).toEqual([])
    expect(h.runtime.code.get(id)).toMatchObject({ stage: 'handback' })

    // The next start finds the card as the engine shows it: nothing to send.
    const again = host.calls.length
    current = await upgrade(current, host)
    await new Promise(resolve => setTimeout(resolve, 1500))
    expect(host.calls.slice(again).filter(c => c.method === 'card.update' && c.params.cardId === 'card-7')).toEqual([])

    sections.push('## 升级前已交还、开了 PR 的组织 Issue', '',
      `- 任务 ${id}（卡片 card-7）：老引擎留下的是已交还、PR ${pr}，卡片上的样子没有 review。新引擎起来后没人说话，发了一次 card.update：`
        + `${JSON.stringify(cards()[0])}；没有任何执行者或 worktree 调用，阶段还是交还。`,
      '- 再起一次引擎：这张卡片没有再收到 card.update。', '')
  } finally { await end(current, host) }
})
