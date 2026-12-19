/**
 * Coding tasks that go on by themselves where nothing needs the person (2026-12-18/19, card code-e30e3e5d: the host refused
 * a restore 21 times over 1 h 52 min, that time ran the four-hour wall clock out and the deadline held the task; the hold's
 * card sync waited behind the failing restore, so the card kept showing the old error). A scripted host plays the daily
 * sidecar and the lead executor over the real wire and records every call; there is no review stage (2026-12-19).
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-autonomy.spec.ts` writes e2e/report/C-autonomy.md.
 *
 * Ways this could pass while the product is wrong, and what rules each out:
 * - A, time the host keeps failing a step still runs the wall clock out: the deadline fires while the commit is failing and
 *   holds nothing; the clock is moved on by that time once the commit goes through, and the deadline is set again;
 * - A, the clock never counts again (the stuck time given back twice, or no deadline set after): `clockFrom` moves by the
 *   stuck time only, and a new deadline wake-up is set after the recovery;
 * - B, a hold that comes while the head step is in flight waits behind it once it starts failing: the card shows the hold's
 *   reason right after the first failure, not after the third (when the person is told) or never;
 * - B, a card view that changes while the head step keeps failing waits behind it, or gets there by trying that step again
 *   at once (its backoff started over): the card shows it within a second, nothing is queued for it, and the step's next try
 *   comes after its backoff, with what was queued meanwhile after it;
 * - C, a lead whose session ended mid-turn holds, or starts over: a new session in the same worktree under a new id, its
 *   brief says the last one broke off and to look at the worktree; a lead's report with no verdict is asked for the verdict
 *   once, not redone; a turn the host could not deliver (session gone) goes to a new session with the person's words;
 *   a new session the host did not take is tried again after a while, under another id; a session that broke off while
 *   revising the plan with the person's words starts again with the plan and those words, not with a plain new plan;
 * - C, a session that ends while the host still takes its turn (the word of its end comes before the host's answer) leaves the
 *   task in its stage with nothing queued and nobody told (2026-12-19: the organisation's policy stopped the card's hand as
 *   the implementation went to it): the turn goes again to the new session with the person's words; the new one ending the
 *   same way holds with why, and what the person says then starts another, not a turn of a session that never was;
 * - C, the automatic goes never end (a lead that keeps failing): one per stage and kind, then the person, with why;
 * - C, an automatic go asks the person (等你) or says nothing: a notice 「自动接续」, never 等你;
 * - D, a task that still moves on is held at four hours: extended (notice 「延长时限」) while it moved on within the window,
 *   at most the set number of times, then held saying so; a task that did not move on is held at once, saying why.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const PLAN = '阶段：计划\n目标：窄屏导航栏折叠\nplaybook：fix\n检查：单元 + e2e\n分支：fix/nav-collapse\n完成条件：375px 下导航栏折叠成菜单'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`

type Lead = 'pass' | 'none' | 'fail' | 'hang'
interface Call { at: number; method: string; params: any; result?: any; error?: { code: number; message: string }; answered?: number }
interface Script {
  /** Each lead turn after the plan (a `task.input`, or the launch that starts a new session), 1-based. pass by default. */
  lead?: (n: number) => Lead
  /** `task.input`s the host could not deliver (the session is gone), 1-based. */
  undelivered?: (n: number) => boolean
  /**
   * Each turn after the plan, 1-based as `lead`'s but counted on its own: its session ends with this reason before the host
   * answers the `task.input` or the launch that carried it (the card's hand stopped under it).
   */
  lost?: (n: number) => string | undefined
  /** Launches the host does not take (no device for the card, say). */
  refuseLaunch?: (taskId: string) => boolean
  /** How long after its launch the lead's plan comes (ms). */
  planDelay?: number
  /** Each `schedule.set` of a deadline wake-up, 1-based: refused. */
  wakeFails?: (n: number) => boolean
  /** Each `worktree.commit`: an error after `delay` ms, or committed. */
  commit?: (n: number) => { delay?: number; error?: string } | undefined
}

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-autonomy.md'), ['# 编码任务少等人：可自愈的情况自己接着走', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-autonomy.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者'
      + '（Claude Code），按脚本让主理会话中断、不给结论或收不到输入，让提交失败或挂住；'
      + '时限用 `DAILY_CODE_LIMITS` 缩成秒级，到点由脚本宿主按引擎设的时间发 `schedule.fired`。记下每个调用。', '',
    ...sections].join('\n') + '\n')
})

/** One engine connection, as the sidecar holds it. */
async function sidecar(h: Host, script: Script = {}) {
  const endpoint = join(h.directory, 'autonomy.sock')
  const calls: Call[] = []
  const counts: Record<string, number> = {}
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, events = 0
  const count = (key: string) => (counts[key] = (counts[key] ?? 0) + 1)
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const event = (taskId: string, ticketId: string, body: object, delay = 5) =>
    setTimeout(() => { void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, ...body } }) }, delay)
  const stageOf = (text: string) => /^阶段：(\S+)/m.exec(text)?.[1] ?? ''
  /** A lead turn's end, as the script says. */
  const lead = (taskId: string, ticketId: string, text: string) => {
    const how = script.lead?.(count('lead')) ?? 'pass'
    if (how === 'pass') event(taskId, ticketId, { kind: 'report', text: pass(stageOf(text)), final: true })
    else if (how === 'none') event(taskId, ticketId, { kind: 'report', text: '改好了，测试也跑过了。', final: true })
    else if (how === 'fail') event(taskId, ticketId, { kind: 'failed', reason: 'claude 进程退出（exit 137）' })
  }
  /** Answers a turn's call; a session lost while it is taken (`Script.lost`) is told first. True when it was lost. */
  const take = (taskId: string, ticketId: string, answer: () => void) => {
    const reason = script.lost?.(count('turn'))
    if (!reason) { answer(); return false }
    void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, kind: 'failed', reason } }).then(answer)
    return true
  }
  const server = createServer(socket => {
    current = socket
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { record.result = result; if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const refuse = (error: { code: number; message: string }) => { record.error = error; record.answered = Date.now(); send(socket, { id: frame.id, error }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: ['task.local', 'schedule', 'tickets', 'worktree'],
            executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'task.launch': {
          if (script.refuseLaunch?.(p.taskId)) { respond({ accepted: false, reason: '没有设备能做这张卡片：本机离线' }); break }
          const first = p.base === 'remote-default'
          if (first) respond({ accepted: true })
          else if (take(p.taskId, p.ticketId, () => respond({ accepted: true }))) break
          event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.worktree.name}`, branch: `alcove/${p.worktree.name}`, baseSha: 'base000' })
          if (first) event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true }, script.planDelay)
          else lead(p.taskId, p.ticketId, p.prompt.slice(p.prompt.indexOf('\n阶段：') + 1))
          break
        }
        case 'task.input': {
          const delivered = !script.undelivered?.(count('input'))
          const ticketId = p.taskId.replace(/-owner(-\d+)?$/, '')
          if (!take(p.taskId, ticketId, () => respond({ delivered })) && delivered) lead(p.taskId, ticketId, p.text)
          break
        }
        case 'task.stop':
          respond({ ok: true })
          break
        case 'worktree.commit': {
          const n = count('commit')
          const fault = script.commit?.(n)
          if (fault?.error) setTimeout(() => refuse({ code: -32603, message: fault.error! }), fault.delay ?? 0)
          else respond({ committed: true, sha: `c${n}` })
          break
        }
        case 'worktree.restore': respond({ changed: false }); break
        case 'schedule.set':
          if (String(p.schedule.id).endsWith(':deadline') && script.wakeFails?.(count('wake'))) refuse({ code: -32603, message: 'timers: store is busy' })
          else respond({ ok: true })
          break
        case 'worktree.publish':
          respond({ ok: true, head: `c${counts.commit}`, remoteBranch: 'fix/nav-collapse', url: 'https://gitea.example/team/app/compare/main...fix/nav-collapse' })
          break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'autonomy-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  let fired = 0
  return {
    calls, call,
    of: (method: string) => calls.filter(c => c.method === method),
    /** The deadline wake-up the task set last, fired when it is due, as the host's timer would. */
    async deadline(taskId: string) {
      const sets = () => calls.filter(c => c.method === 'schedule.set' && c.params.schedule.id === `code-wake:${taskId}:deadline`)
      const set = await vi.waitFor(() => { expect(sets().length).toBeGreaterThan(fired); return sets().at(-1)! }, { timeout: 10_000 })
      fired = sets().length
      await new Promise(resolve => setTimeout(resolve, Math.max(0, Date.parse(set.params.schedule.at) - Date.now()) + 50))
      expect(await call('schedule.fired', { id: set.params.schedule.id, at: set.params.schedule.at })).toMatchObject({ ok: true })
      return set
    },
    async stop() {
      // The engine's connection closes as expected first: a close it did not ask for ends the process.
      fiber.dispose()
      current?.destroy()
      await new Promise<void>(resolve => server.close(() => resolve()))
      vi.unstubAllEnvs()
    },
  }
}

async function begin(limits?: object) {
  if (limits) vi.stubEnv('DAILY_CODE_LIMITS', JSON.stringify(limits))
  return startRuntime()
}
const startOf = (card: string) => ({ goal: '窄屏下导航栏折叠成菜单', title: '修好导航栏', direct: true, actor: { source: 'org', id: `tk-${card}` },
  cardId: card, issue: { projectId: 'p1', issueId: `i-${card}`, repo: 'team/app', ticketId: `tk-${card}` } })
const notices = (h: Host) => (h.agents.get(h.runtime.masterId) as unknown as { inject: { mock: { calls: unknown[][] } } }).inject.mock.calls.map(c => JSON.stringify(c))
const route = (h: Host, id: string) => h.runtime.code.get(id)!.history.map(item => `${item.stage}/${item.event}`).join(' → ')
const settled = (h: Host, id: string) =>
  vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]), { timeout: 15_000 })
const flow = (host: { calls: Call[] }, id: string) => host.calls
  .filter(c => ['task.launch', 'task.input', 'worktree.commit', 'worktree.restore', 'worktree.publish'].includes(c.method) && JSON.stringify(c.params).includes(id))
  .map(c => c.method === 'task.launch' ? `launch ${c.params.taskId.replace(id, '')}${c.params.executor ? `（${c.params.executor}${c.result?.accepted === false ? '，没接' : ''}）` : ''}`
    : c.method === 'task.input' ? `input ${c.params.taskId.replace(id, '')}${c.result?.delivered === false ? '（没送到）' : ''}` : c.error ? `${c.method.replace('worktree.', '')}（失败）` : c.method.replace('worktree.', ''))
  .join(' → ')

it('A 宿主一直失败的那段时间不算时限：提交失败、退避重试期间到点不挂起，成了以后时钟往后挪、重新定时限', async () => {
  const h = await begin({ taskMs: 1500, progressMs: 1 })
  const host = await sidecar(h, { commit: n => n === 1 ? { error: 'hand call: device 本机 unreachable' } : undefined })
  try {
    const { id } = await host.call('code.start', startOf('card-a')) as { id: string }
    const stuck = await vi.waitFor(() => { const s = h.runtime.code.get(id)?.stuck; expect(s).toBeTruthy(); return s! }, { timeout: 10_000 })
    // The wall clock (1.5 s here) runs out while the commit waits for its retry (5 s): nothing holds.
    const due = await host.deadline(id)
    await new Promise(resolve => setTimeout(resolve, 200))
    expect(h.runtime.code.get(id)).toMatchObject({ stage: 'deliver', stuck: { action: 'commit' } })
    expect(h.runtime.code.get(id)!.held).toBeUndefined()
    // The retry goes through: the task goes on, and the clock is moved on by the stuck time.
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settled(h, id)
    const task = h.runtime.code.get(id)!
    const recovered = host.of('worktree.commit').find(c => !c.error)!.at
    const moved = Date.parse(task.clockFrom!) - Date.parse(task.startedAt)
    expect(moved).toBeGreaterThanOrEqual(recovered - Date.parse(stuck.since) - 100)
    expect(moved).toBeLessThanOrEqual(recovered - Date.parse(stuck.since) + 500)
    const again = host.of('schedule.set').filter(c => c.params.schedule.id === `code-wake:${id}:deadline` && c.at >= recovered)
    expect(again).toHaveLength(1)
    expect(Date.parse(again[0]!.params.schedule.at)).toBe(Date.parse(task.clockFrom!) + 1500 + 1000)
    expect(route(h, id)).not.toContain('deadline')
    for (const key of ['held', 'stuck'] as const) expect(task[key]).toBeUndefined()

    sections.push('## A 宿主侧失败卡住的时间不算时限', '',
      `- DAILY_CODE_LIMITS taskMs=1500：任务 ${id} 实现 PASS 后第一次 \`worktree.commit\` 失败（「hand call: device 本机 unreachable」），退避 5 秒重试；`
        + `其间时限 \`${due.params.schedule.id}\` 到点（${due.params.schedule.at}），任务没有挂起，仍在等提交重试（推送排在提交后面）。`,
      `- 重试成功后时钟往后挪了 ${moved} ms（卡住 ${stuck.since} 到提交成功），重新设了时限（at = clockFrom + 1.5 s + 1 s）；之后推送，停在「交还」。历史：${route(h, id)}。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('B 挂起时队首正在失败：卡片在第一次失败后就显示挂起的原因，不排在失败的那一步后面', async () => {
  const h = await begin({ taskMs: 1500, progressMs: 1 })
  // The first commit hangs past the deadline, then fails; so does the next try (the hold's step request runs it at once), and
  // the one after waits for the backoff.
  const host = await sidecar(h, { commit: n => n === 1 ? { delay: 3500, error: 'hand call: device 本机 timed out' } : n <= 3 ? { error: 'hand call: device 本机 unreachable' } : undefined })
  try {
    const { id } = await host.call('code.start', startOf('card-b')) as { id: string }
    await vi.waitFor(() => expect(host.of('worktree.commit')).toHaveLength(1), { timeout: 10_000 })
    // The deadline fires while the commit is in flight (not failing yet): the task holds, its card sync queued behind it.
    await host.deadline(id)
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.held?.deadline).toBe(true))
    const reason = h.runtime.code.get(id)!.held!.reason
    expect(reason).toBe('整个任务已超过 0 小时，最近 0 小时没有新进展')
    expect(h.runtime.code.get(id)!.queue.map(item => item.action)).toEqual(['commit', 'sync_card'])
    // The commit fails: the card shows the hold at once, not after the third failure.
    const failedAt = await vi.waitFor(() => { const c = host.of('worktree.commit')[0]!; expect(c.error).toBeTruthy(); return c.answered! }, { timeout: 10_000 })
    const shown = await vi.waitFor(() => {
      const card = host.of('card.update').find(c => c.params.cardId === 'card-b' && c.params.question === reason)
      expect(card).toBeTruthy()
      return card!
    }, { timeout: 1_500 })
    expect(shown.params.state).toBe('waiting')
    // Not by the commit going through: none went through (its retry may be under way), and the card sync that waited behind
    // it is gone.
    expect(host.of('worktree.commit').some(c => c.result)).toBe(false)
    expect(h.runtime.code.get(id)!.stuck).toMatchObject({ action: 'commit' })
    expect(h.runtime.code.get(id)!.queue.map(item => item.action)).toEqual(['commit'])
    expect(await host.call('code.stop', { cardId: 'card-b', reason: '测完了' })).toEqual({ stopped: true })

    sections.push('## B 卡片不被失败的队首挡住', '',
      `- DAILY_CODE_LIMITS taskMs=1500、progressMs=1：任务 ${id} 的第一次提交挂住 3.5 秒；其间时限到点，任务挂起「${reason}」，队列是 commit → sync_card。`,
      `- 提交失败（第 1 次）后 ${shown.at - failedAt} ms 卡片 card-b 就显示 waiting 和「${shown.params.question}」，排在后面的 sync_card 被这次直接发送取代；这时提交一次也没成，队列只剩 commit。以前卡片要等提交成功才更新，宿主一直失败就一直停在旧状态。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('B 卡住时状态变了：卡片当场显示，不排队；卡住的那一步照退避再试，后来排的动作跟在它后面', async () => {
  const h = await begin()
  // The deadline's wake-up is refused once while the lead plans: the plan comes while that step waits for its retry.
  const host = await sidecar(h, { planDelay: 800, wakeFails: n => n === 1 })
  try {
    const { id } = await host.call('code.start', startOf('card-b2')) as { id: string }
    const wakes = () => host.of('schedule.set').filter(c => c.params.schedule.id === `code-wake:${id}:deadline`)
    const failedAt = await vi.waitFor(() => { const c = wakes()[0]; expect(c?.error).toBeTruthy(); return c!.answered! }, { timeout: 10_000 })
    // The plan moves the task to its implementation: the card shows it at once, and nothing waits in the queue to show it.
    const running = await vi.waitFor(() => {
      const card = host.of('card.update').find(c => c.params.cardId === 'card-b2' && c.params.state === 'running')
      expect(card).toBeTruthy()
      return card!
    }, { timeout: 3_000 })
    const planned = Date.parse(h.runtime.code.get(id)!.history.find(item => item.event === 'planned')!.at)
    expect(running.at - planned).toBeLessThan(1_000)
    expect(h.runtime.code.get(id)!.queue.map(item => item.action)).toEqual(['arm_deadline', 'send_implement'])
    expect(h.runtime.code.get(id)!.stuck).toMatchObject({ action: 'arm_deadline' })
    // The failing step's next try keeps its backoff (5 s), and the implementation goes to the lead after it.
    await vi.waitFor(() => expect(wakes().length).toBeGreaterThanOrEqual(2), { timeout: 10_000 })
    const retried = wakes()[1]!
    expect(retried.at - failedAt).toBeGreaterThanOrEqual(4_500)
    const implement = await vi.waitFor(() => { const c = host.of('task.input').find(c => c.params.taskId === `${id}-owner`); expect(c).toBeTruthy(); return c! })
    expect(host.calls.indexOf(implement)).toBeGreaterThan(host.calls.indexOf(retried))
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settled(h, id)
    expect(h.runtime.code.get(id)!.held).toBeUndefined()

    sections.push('## B 卡住时状态变了：卡片当场显示，卡住的那一步退避不重来', '',
      `- 任务 ${id}：开始时设时限的 \`schedule.set\` 被宿主拒了一次（「timers: store is busy」），这一步等 5 秒后重试；主理 0.8 秒后交来计划，任务进「实现与自检」。`,
      `- 卡片 card-b2 在计划到后 ${running.at - planned} ms 显示 running（直接 \`card.update\`），队列里没有为它排同步（队列：arm_deadline → send_implement）。`,
      `- 卡住的那一步在第一次失败后 ${retried.at - failedAt} ms 才再试（退避没有重来），实现那一轮在它成了以后才交给主理；之后照常走到「交还」。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('C 主理会话中断：同一 worktree 新开会话接着实现；没给结论补问一次；输入送不到也换新会话；同一阶段再中断才等人', async () => {
  const h = await begin()
  // Lead turns: 1 implement (the session dies), 2 the new session's implement (no verdict), 3 the verdict; then the person's
  // fix of the pushed branch goes to a session that is gone (input 3), 4 its new session; then 5/6 a second task that dies
  // twice; then 7 a third task whose new session the host does not take at first.
  let third = ''
  const host = await sidecar(h, {
    lead: n => (['fail', 'none', 'pass', 'pass', 'fail', 'fail', 'fail'] as const)[n - 1] ?? 'pass',
    undelivered: n => n === 3,
    refuseLaunch: taskId => taskId === `${third}-owner-1`,
  })
  try {
    const { id } = await host.call('code.start', startOf('card-c4')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settled(h, id)
    // The pull request's review comes back as the card's input: its turn cannot be delivered, a new session takes it.
    const words = '评审意见：375px 下菜单按钮没有 aria-label'
    expect(await host.call('code.input', { cardId: 'card-c4', text: words })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(host.of('worktree.publish').filter(c => JSON.stringify(c.params).includes(id))).toHaveLength(2), { timeout: 15_000 })
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'))
    await settled(h, id)
    const task = h.runtime.code.get(id)!
    expect(task.held).toBeUndefined()
    expect(flow(host, id)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → input -owner-1 → commit → publish → input -owner-1（没送到） → launch -owner-2（claude-code） → commit → publish')
    const launches = host.of('task.launch').map(c => c.params)
    const relaunch = launches.find(l => l.taskId === `${id}-owner-1`)!
    expect(relaunch.base).toBeUndefined()
    expect(relaunch.worktree.name).toBe(id)
    for (const part of ['/poteto-mode 窄屏下导航栏折叠成菜单', '已定的计划：', '阶段：实现与自检', '上一轮的会话中断了：主理执行者的任务失败了：claude 进程退出（exit 137）', 'git status、git log']) {
      expect(relaunch.prompt).toContain(part)
    }
    const verdict = host.of('task.input').find(c => c.params.taskId === `${id}-owner-1` && c.params.text.includes('没有给出结论'))!
    expect(verdict.params.text).toMatch(/^阶段：实现与自检\n/)
    expect(verdict.params.text).toContain('不用重做，照实补一段最后的回报')
    // The fix went to a new session with the person's words.
    const fix = launches.find(l => l.taskId === `${id}-owner-2`)!
    expect(fix.prompt).toContain('阶段：跟进修复')
    expect(fix.prompt).toContain(words)
    expect(route(h, id)).toContain('implement/pass → deliver/published_no_pr → handback/input → follow_fix/pass → follow_fix/published_no_pr')
    const told = notices(h).filter(n => n.includes(id))
    expect(told.filter(n => n.includes('自动接续'))).toHaveLength(3)
    expect(told.some(n => n.includes('等你'))).toBe(false)

    // A second task whose lead's session dies twice in its implementation: once on its own, then the person.
    const { id: twice } = await host.call('code.start', startOf('card-c5')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(twice)?.held).toBeTruthy(), { timeout: 15_000 })
    const held = h.runtime.code.get(twice)!
    expect(held).toMatchObject({ stage: 'implement', held: { reason: '主理执行者的任务失败了：claude 进程退出（exit 137）；已在同一个 worktree 重开过一次主理会话' } })
    expect(flow(host, twice)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code）')

    // A third: the lead's session dies, and the host does not take the new one at first: it is tried again a while later.
    const { id: refused } = await host.call('code.start', startOf('card-c6')) as { id: string }
    third = refused
    await vi.waitFor(() => expect(h.runtime.code.get(refused)?.stage).toBe('handback'), { timeout: 20_000 })
    await settled(h, refused)
    expect(h.runtime.code.get(refused)!.held).toBeUndefined()
    expect(flow(host, refused)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code，没接） → launch -owner-2（claude-code） → commit → publish')
    const launched = host.of('task.launch').filter(c => c.params.taskId.startsWith(`${refused}-owner-`))
    const waited = launched[1]!.at - launched[0]!.at
    expect(waited).toBeGreaterThanOrEqual(4_500)
    const toldThird = notices(h).filter(n => n.includes(refused))
    expect(toldThird.filter(n => n.includes('自动接续'))).toHaveLength(2)
    expect(toldThird.some(n => n.includes('主理执行者没能重新开始，过一会儿再试一次'))).toBe(true)
    expect(toldThird.some(n => n.includes('等你'))).toBe(false)

    sections.push('## C 主理会话中断 / 没给结论 / 输入送不到', '',
      `- 任务 ${id}：调用 ${flow(host, id)}。`,
      '- 实现这一轮主理会话失败（exit 137）→ 同一 worktree 新开 `-owner-1`（没有 base），简报带目标、已定的计划和「上一轮的会话中断了：…先用 git status、git log 看…」；'
        + '它的回报没有结论 → 补问一次（「上一轮的回报最后没有给出结论。不用重做，照实补一段最后的回报。」），补上 PASS 后照常交付。',
      `- 交还后评审意见经卡片回来（\`code.input\`），跟进修复这一轮 \`task.input\` 送不到（会话不在了）→ 新开 \`-owner-2\`，简报带这句话。三条「自动接续」，没有「等你」。历史：${route(h, id)}。`,
      `- 另一个任务 ${twice}：实现时主理会话中断两次 → 第二次停下等人：「${held.held!.reason}」。`,
      `- 第三个任务 ${refused}：主理会话中断，新会话宿主第一次没接（「没有设备能做这张卡片：本机离线」）→ 发「自动接续」，${Math.round(waited / 100) / 10} 秒后用新 id 再开成功，接着做完。调用：${flow(host, refused)}。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('D 到时限时还在推进就自动延长，最多两次；没推进就当场挂起并说明', async () => {
  const h = await begin({ taskMs: 1000, extendMs: 1000, extensions: 2, progressMs: 60_000 })
  const host = await sidecar(h, { lead: () => 'hang' })
  try {
    const { id } = await host.call('code.start', startOf('card-d1')) as { id: string }
    await vi.waitFor(() => expect(host.of('task.input')).toHaveLength(1), { timeout: 10_000 })
    const at = [await host.deadline(id)]
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.extended).toBe(1))
    expect(h.runtime.code.get(id)!.held).toBeUndefined()
    at.push(await host.deadline(id))
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.extended).toBe(2))
    at.push(await host.deadline(id))
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.held?.deadline).toBe(true))
    const task = h.runtime.code.get(id)!
    expect(task.held!.reason).toBe('整个任务已超过 0 小时，自动延长过 2 次')
    // Each extension set the deadline a second (extendMs) later.
    const gaps = at.map(set => Date.parse(set.params.schedule.at) - Date.parse(task.clockFrom ?? task.startedAt))
    expect(gaps).toEqual([2000, 3000, 4000])
    const told = notices(h).filter(n => n.includes(id))
    expect(told.filter(n => n.includes('延长时限'))).toHaveLength(2)
    expect(told.filter(n => n.includes('等你'))).toHaveLength(1)
    await host.call('code.stop', { cardId: 'card-d1', reason: '测完了' })
    sections.push('## D 到时限仍在推进就延长', '',
      `- DAILY_CODE_LIMITS taskMs=1000、extendMs=1000、extensions=2、progressMs=60000：任务 ${id} 计划完成后主理一直在实现（没回报）。`,
      `- 时限 wake 依次设在开始后 ${gaps.join(' / ')} ms：前两次到点时最近一分钟里有推进（计划完成），各自动延长一次并发「延长时限」通知；第三次延长用完，挂起「${task.held!.reason}」。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('D 到时限时最近没有推进：不延长，当场挂起，原因写明', async () => {
  const h = await begin({ taskMs: 1000, extendMs: 1000, extensions: 2, progressMs: 1 })
  const host = await sidecar(h, { lead: () => 'hang' })
  try {
    const { id } = await host.call('code.start', startOf('card-d2')) as { id: string }
    await vi.waitFor(() => expect(host.of('task.input')).toHaveLength(1), { timeout: 10_000 })
    await host.deadline(id)
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.held?.deadline).toBe(true))
    const task = h.runtime.code.get(id)!
    expect(task.extended).toBeUndefined()
    expect(task.held!.reason).toBe('整个任务已超过 0 小时，最近 0 小时没有新进展')
    expect(notices(h).some(n => n.includes(id) && n.includes('延长时限'))).toBe(false)
    await host.call('code.stop', { cardId: 'card-d2', reason: '测完了' })
    sections.push('## D 到时限时最近没有推进', '',
      `- progressMs=1：任务 ${id} 到第一次时限时窗口里没有推进 → 不延长，挂起「${task.held!.reason}」。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('C 按人的意见改计划时主理会话中断：新会话带着计划和人的话接着改，不是重出一份计划', async () => {
  const h = await begin()
  const host = await sidecar(h, { lead: n => n === 1 ? 'fail' : 'pass' })
  try {
    const master = h.runtime.masterId
    await vi.waitFor(() => expect(h.tools.get(master)?.has('code_task')).toBe(true))
    const { id } = await host.call('code.start', { ...startOf('card-p'), direct: false }) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('awaiting_start'), { timeout: 10_000 })
    const words = '分支改成 fix/nav-menu，计划里加上 375px 下的截图对比'
    expect(await h.runTool(master, 'code_task', { op: 'input', id, text: words })).toMatchObject({ delivered: true })
    // The revision's turn breaks off; a new session revises with the plan and the words, then the start gate asks again.
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.history.filter(item => item.event === 'planned')).toHaveLength(2), { timeout: 10_000 })
    await settled(h, id)
    const task = h.runtime.code.get(id)!
    expect(task).toMatchObject({ stage: 'awaiting_start', ownerRun: 1 })
    expect(task.held).toBeUndefined()
    expect(task.revising).toBeUndefined()
    expect(flow(host, id)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code）')
    const revised = host.of('task.input').find(c => c.params.taskId === `${id}-owner`)!.params.text as string
    expect(revised).toContain(words)
    const again = host.of('task.launch').find(c => c.params.taskId === `${id}-owner-1`)!.params
    expect(again.base).toBeUndefined()
    for (const part of ['/poteto-mode 窄屏下导航栏折叠成菜单', '已定的计划：\n阶段：计划', '按主人的意见改计划', words]) expect(again.prompt).toContain(part)
    const told = notices(h).filter(n => n.includes(id) && n.includes('自动接续'))
    expect(told).toHaveLength(1)

    sections.push('## C 改计划时主理会话中断', '',
      `- 任务 ${id}（不是直接做，有开工门）：计划出来后人说「${words}」，改计划那一轮主理会话失败（exit 137）。`,
      `- 调用：${flow(host, id)}。新会话 \`${id}-owner-1\` 没有 base（同一个 worktree），简报带目标、已定的计划和「按主人的意见改计划…主人说：> ${words}」，改完回到开工门；一条「自动接续」通知。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('C 宿主还没应答，主理会话就没了：这一轮连同人的话交给新会话；新会话也这样没了就停下等人，人回话后再开一个', async () => {
  const h = await begin()
  const policy = '『设备乙』不再能做这张卡片：组织策略只允许在本人同账号的设备上跑 bot（alcove_bots.devices: own）'
  const nowhere = 'Alcove 没有开始这个任务：没有设备能做这张卡片：设备乙：组织策略只允许在本人同账号的设备上跑 bot（alcove_bots.devices: own）'
  // Turns: 1 implement (lost), 2 the new session's implement; a second task: 3 the plan's revision (lost), 4 the new session's;
  // a third: 5 implement (lost), 6 the new session's (lost), 7 the person's words.
  const host = await sidecar(h, { lost: n => n === 6 ? nowhere : [1, 3, 5].includes(n) ? policy : undefined })
  const told = (id: string, what: string) => notices(h).filter(n => n.includes(id) && n.includes(what))
  try {
    const { id } = await host.call('code.start', startOf('card-l1')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 10_000 })
    await settled(h, id)
    expect(flow(host, id)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → commit → publish')
    const again = host.of('task.launch').find(c => c.params.taskId === `${id}-owner-1`)!.params
    expect(again.base).toBeUndefined()
    for (const part of ['已定的计划：', '阶段：实现与自检', `上一轮的会话中断了：主理执行者的任务失败了：${policy}`]) expect(again.prompt).toContain(part)
    expect(told(id, '自动接续')).toHaveLength(1)
    expect(told(id, '等你')).toHaveLength(0)

    // The person's words went with the turn that was lost: the new session has them.
    const master = h.runtime.masterId
    await vi.waitFor(() => expect(h.tools.get(master)?.has('code_task')).toBe(true))
    const { id: plan } = await host.call('code.start', { ...startOf('card-l2'), direct: false }) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(plan)?.stage).toBe('awaiting_start'), { timeout: 10_000 })
    const words = '计划里加上 375px 下的截图对比'
    expect(await h.runTool(master, 'code_task', { op: 'input', id: plan, text: words })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(h.runtime.code.get(plan)?.history.filter(item => item.event === 'planned')).toHaveLength(2), { timeout: 10_000 })
    await settled(h, plan)
    expect(h.runtime.code.get(plan)).toMatchObject({ stage: 'awaiting_start', inputs: [] })
    expect(flow(host, plan)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code）')
    const revised = host.of('task.launch').find(c => c.params.taskId === `${plan}-owner-1`)!.params
    for (const part of ['按主人的意见改计划', words]) expect(revised.prompt).toContain(part)

    // No device may take the new session either: the card waits for the person with why, and nothing is tried meanwhile.
    const { id: held } = await host.call('code.start', startOf('card-l3')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(held)?.held).toBeTruthy(), { timeout: 10_000 })
    await settled(h, held)
    const reason = `主理执行者的任务失败了：${nowhere}；已在同一个 worktree 重开过一次主理会话`
    expect(h.runtime.code.get(held)).toMatchObject({ stage: 'implement', held: { reason } })
    expect(host.of('card.update').filter(c => c.params.cardId === 'card-l3').at(-1)!.params).toMatchObject({ state: 'waiting', question: reason })
    expect(flow(host, held)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code）')
    expect(told(held, '自动接续')).toHaveLength(1)
    expect(told(held, '等你')).toHaveLength(1)
    // The person answers: another session takes the turn with their words.
    const answer = '策略改回来了，接着做'
    expect(await host.call('code.input', { cardId: 'card-l3', text: answer })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(h.runtime.code.get(held)?.stage).toBe('handback'), { timeout: 10_000 })
    await settled(h, held)
    expect(flow(host, held)).toBe('launch -owner（claude-code） → input -owner → launch -owner-1（claude-code） → launch -owner-2（claude-code） → commit → publish')
    expect(host.of('task.launch').find(c => c.params.taskId === `${held}-owner-2`)!.params.prompt).toContain(answer)

    sections.push('## C 宿主还没应答，主理会话就没了', '',
      `- 任务 ${id}：实现那一轮的 \`task.input\` 还没得到应答，宿主先报会话失败（「${policy}」），随后才答「已送达」。调用：${flow(host, id)}：这一轮由新会话 \`-owner-1\` 接着做到交付，一条「自动接续」，没有「等你」。以前「已送达」把这一轮当成交出去了，任务停在「实现与自检」、队列空着，谁也不知道。`,
      `- 任务 ${plan}：改计划那一轮同样没了，人说的「${words}」在新会话的简报里，改完回到开工门。`,
      `- 任务 ${held}：新会话在宿主应答前也没了（没有设备能接）→ 停下，卡片 waiting「${reason}」；人回「${answer}」后再开 \`-owner-2\` 带着这句话做完。调用：${flow(host, held)}。`, '')
  } finally { await host.stop(); await h.stop() }
})
