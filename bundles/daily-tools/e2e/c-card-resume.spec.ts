/**
 * An organisation Issue's card that Alcove takes from its bot and gives back (found 2026-12-18: Alcove hung and restarted,
 * found the card's hand on this device gone, stopped the card and placed it with the same bot two seconds later; the daily
 * sidecar stopped the coding task, then only held the card again, and the task, cut in its review, never went on: the card
 * stayed queued with the review's old question). The sidecar now says who stopped a task (`code.stop` `by`) and asks the
 * engine to go on when the card comes back or when it starts (`code.resume`, plugins/alcove/daily/sidecar/orgresume_test.go).
 * A scripted host plays the sidecar and both executors over the real wire and records every call.
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts` writes e2e/report/C-card-resume.md.
 *
 * Ways this could pass while the product is wrong, and what rules each out:
 * - it starts over (a new plan, a new worktree from the remote, a new branch): exactly one plan launch with
 *   `base: remote-default`, every later launch on the same worktree name without `base`, the base commit unchanged by the
 *   relaunched lead's `started`, the commits before the stop still under review;
 * - it relaunches under the stopped ids, which the host takes as a resend that starts nothing: a new reviewer id
 *   (`-review-2`) and a new lead id (`-owner-1`);
 * - what the stop queued stops the new executors (the resume races the stop's `task.stop`s): only the old ids are stopped;
 * - the host's stop shows 「cancelled」 on a card the host placed again, which ends the organisation's Issue: no
 *   `card.update` cancelled after a card stop;
 * - the card keeps the old question, or the resume is silent: the card goes running with an empty question and a note that
 *   says so, and the conversation's main Session hears of it;
 * - a fresh lead knows nothing of the task: its brief carries the goal, the plan, the fixed branch and why it starts again;
 * - a task stopped before stops said by whom (the stuck card of 12-18) is left stuck, or a long stop runs it past the wall
 *   clock at once: it goes on, not held;
 * - the person's or the organisation's stop, a delivered or refused task, comes back to life: `resumed: false`, nothing
 *   launched; a second ask (the sidecar starting) launches nothing again; a card that never had a task starts one.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import type { CodeTask } from '../src/app/code-tasks.ts'
import { family } from '../src/kv.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const PLAN = '阶段：计划\n目标：窄屏导航栏折叠\nplaybook：fix\n检查：单元 + e2e\n分支：fix/nav-collapse\n完成条件：375px 下导航栏折叠成菜单'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`
const CUT = '执行设备已不再持有这张卡片'
const TASK = family<CodeTask>('code-task:')

interface Call { at: number; method: string; params: any; result?: any; error?: { code: number; message: string } }
interface Script {
  /** The lead's turn the brief of which matches never reports: the turn the restart cut. */
  hangLead?: RegExp
  /** Reviewer launches (1-based) that never report. */
  hangReview?: number[]
  /** Cards whose lead's launch the host refuses. */
  refuse?: string[]
}

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-card-resume.md'), ['# 组织 Issue 卡片被收回又派回后，编码任务接着做', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与两个执行者，'
      + '照 daily 边车的做法在卡片被收回时发 `code.stop`（`by: "card"`），卡片派回或边车启动时发 `code.resume`；卡片不在这个 bot 手里时，'
      + '`card.update` 回 `-32602`（宿主的做法）。记下每个调用。', '',
    ...sections].join('\n') + '\n')
})

/** One engine connection, as the sidecar holds it. */
async function sidecar(h: Host, script: Script) {
  const endpoint = join(h.directory, 'resume.sock')
  const calls: Call[] = []
  let commits = 0, reviews = 0
  const away = new Set<string>()
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, events = 0
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const event = (taskId: string, ticketId: string, body: object) =>
    setTimeout(() => { void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, ...body } }) }, 5)
  const lastStage = (text: string) => [...text.matchAll(/^阶段：([^<\s]\S*)/gm)].at(-1)?.[1] ?? ''
  const server = createServer(socket => {
    current = socket
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { record.result = result; if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: ['task.local', 'schedule', 'tickets', 'worktree'],
            executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'task.launch': {
          if (script.refuse?.includes(p.cardId)) { respond({ accepted: false, reason: 'git fetch 失败：没有凭据' }); break }
          respond({ accepted: true, awaits: 'start' })
          if (/-owner(-\d+)?$/.test(p.taskId)) {
            // Alcove reuses the worktree by its name: a lead started again gets its path, and the HEAD it is at now.
            const again = p.base !== 'remote-default'
            event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.worktree.name}`, branch: `alcove/${p.worktree.name}`,
              baseSha: again ? 'head999' : 'base000' })
            if (!again) event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
            else if (!script.hangLead?.test(p.prompt)) event(p.taskId, p.ticketId, { kind: 'report', text: pass(lastStage(p.prompt)), final: true })
          } else {
            event(p.taskId, p.ticketId, { kind: 'started' })
            if (!script.hangReview?.includes(++reviews)) event(p.taskId, p.ticketId, { kind: 'report', text: '阶段：独立审查 · 结论：PASS\n问题：无', final: true })
          }
          break
        }
        case 'task.input':
          respond({ delivered: true })
          if (!script.hangLead?.test(p.text)) event(p.taskId, p.ticketId ?? p.taskId.replace(/-owner(-\d+)?$/, ''), { kind: 'report', text: pass(lastStage(p.text)), final: true })
          break
        case 'task.stop':
          // As the daily host: the stopped task's end reaches the engine.
          respond({ ok: true })
          event(p.taskId, p.taskId.replace(/-(owner|review)(-\d+)?$/, ''), { kind: 'ended', reason: p.reason ?? '' })
          break
        case 'worktree.commit': respond({ committed: true, sha: `c${++commits}` }); break
        case 'worktree.restore': respond({ changed: false }); break
        case 'worktree.publish':
          respond({ ok: true, head: `c${commits}`, remoteBranch: 'fix/nav-collapse', url: 'https://gitea.example/team/app/compare/main...fix/nav-collapse' })
          break
        case 'card.update':
          // The daily host refuses a card its bot does not hold now.
          if (away.has(p.cardId)) {
            record.error = { code: -32602, message: `card ${p.cardId} is not held by this bot` }
            send(socket, { id: frame.id, error: record.error })
          } else respond({ ok: true })
          break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'resume-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  return {
    calls, call,
    of: (method: string) => calls.filter(c => c.method === method),
    /** The sidecar's stop of a card that left the bot (onCardStopped), and the card coming back (onCardAssigned). */
    async takeAway(cardId: string) {
      away.add(cardId)
      return call('code.stop', { cardId, reason: CUT, by: 'card' })
    },
    async giveBack(start: object) {
      away.delete((start as { cardId: string }).cardId)
      return call('code.resume', start)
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

const notices = (h: Host) => (h.agents.get(h.runtime.masterId) as unknown as { inject: { mock: { calls: unknown[][] } } }).inject.mock.calls.map(c => JSON.stringify(c))
const route = (h: Host, id: string) => h.runtime.code.get(id)!.history.map(item => `${item.stage}/${item.event}`).join(' → ')
const startOf = (card: string, issue: string) => ({ goal: '窄屏下导航栏折叠成菜单', title: '修好导航栏', direct: true, actor: { source: 'org', id: `tk-${issue}` },
  cardId: card, issue: { projectId: 'p1', issueId: issue, repo: 'team/app', ticketId: `tk-${issue}` } })
const settledQueue = (h: Host, id: string) => vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]), { timeout: 10_000 })

it('停在独立审查时 Alcove 重启：卡片收回又派回，同一个 worktree 起新的审查者接着审，审完推送交还', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { hangReview: [1] })
  try {
    const start = startOf('card-1', 'i1')
    const { id } = await host.call('code.start', start) as { id: string }
    const worktree = id
    // The lead implements and passes; the first reviewer is cut by the restart before it reports.
    await vi.waitFor(() => expect(host.of('task.launch').map(c => c.params.taskId)).toContain(`${id}-review-1`), { timeout: 10_000 })
    await settledQueue(h, id)
    expect(h.runtime.code.get(id)).toMatchObject({ stage: 'review', reviewHead: 'c1' })
    const cardsBefore = host.of('card.update').length

    // Alcove restarts: the sidecar stops the card's task, and two seconds later the card is placed with the bot again. The
    // resume is asked before the stop's own work ran.
    expect(await host.takeAway('card-1')).toEqual({ stopped: true })
    const asked = await host.giveBack(start)
    expect(asked).toEqual({ id, resumed: true })
    const resumedAt = Date.now()
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settledQueue(h, id)
    const task = h.runtime.code.get(id)!

    // Same worktree, a new reviewer, one plan; the stop stopped only the executors it had.
    const launches = host.of('task.launch').map(c => c.params)
    expect(launches.map(l => l.taskId)).toEqual([`${id}-owner`, `${id}-review-1`, `${id}-review-2`])
    expect(launches.map(l => l.worktree.name)).toEqual([worktree, worktree, worktree])
    expect(launches.map(l => l.base)).toEqual(['remote-default', undefined, undefined])
    expect(launches.every(l => l.cardId === 'card-1')).toBe(true)
    expect(host.of('task.stop').map(c => c.params.taskId)).toEqual([`${id}-owner`, `${id}-review-1`])
    const stopsDone = Math.max(...host.of('task.stop').map(c => c.at))
    const second = host.of('task.launch').find(c => c.params.taskId === `${id}-review-2`)!
    expect(second.at).toBeGreaterThanOrEqual(stopsDone)
    // What the stopped reviewer may have changed is put back to the commit under review before the new one looks.
    const restore = host.of('worktree.restore').find(c => c.at >= resumedAt)!
    expect(restore.params).toMatchObject({ worktree, sha: 'c1' })
    expect(restore.at).toBeLessThanOrEqual(second.at)
    expect(task).toMatchObject({ baseSha: 'base000', branch: `alcove/${worktree}`, rounds: { reviews: 2, review: 0 } })
    expect(task.ended).toBeUndefined()
    expect(host.of('worktree.publish')).toHaveLength(1)

    // The card: nothing cancelled while it was away, then running with the question cleared and the note, then handed back.
    const cards = host.of('card.update').slice(cardsBefore).map(c => ({ ...c.params, refused: !!c.error }))
    expect(cards.some(c => c.state === 'cancelled')).toBe(false)
    expect(cards[0]).toMatchObject({ cardId: 'card-1', state: 'running', question: '', refused: false })
    expect(cards[0].note).toBe(`Alcove 重启后接着做：从「独立审查」继续，worktree 和分支 alcove/${worktree} 不变，已有的提交都在。`)
    expect(cards.slice(1).every(c => c.note === undefined)).toBe(true)
    expect(cards.at(-1)).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') })
    expect(notices(h).some(n => n.includes(`编码任务 ${id} 恢复`) && n.includes('Alcove 重启后接着做'))).toBe(true)
    expect(route(h, id)).toContain('review/stop → review/resume → review/clean → deliver/published_no_pr')
    expect(task.history.find(item => item.event === 'stop')?.note).toBe(CUT)

    // The sidecar starting asks again: the task runs, nothing more is launched.
    expect(await host.giveBack(start)).toMatchObject({ id, resumed: false })
    await new Promise(resolve => setTimeout(resolve, 300))
    expect(host.of('task.launch')).toHaveLength(3)

    sections.push('## 停在「独立审查」时卡片被收回又派回', '',
      `- 卡片 card-1 的 \`code.start\`（direct，带 Issue i1），任务 ${id}，worktree \`${worktree}\`：主理实现 PASS、提交 c1，第一个审查者 \`${id}-review-1\` 起了但没回报。`,
      `- 边车照 onCardStopped 发 \`code.stop { by: "card" }\`，紧接着照 onCardAssigned 发 \`code.resume\`（不等停止那一步做完），回 \`${JSON.stringify(asked)}\`。`,
      `- 停止只停了原来的两个执行者：${host.of('task.stop').map(c => `\`${c.params.taskId}\``).join('、')}；之后 \`worktree.restore\` 到 c1，再起 \`${id}-review-2\`。`,
      `- \`task.launch\` 依次：${launches.map(l => `\`${l.taskId}\`（worktree ${l.worktree.name}${l.base ? `，base ${l.base}` : ''}）`).join('、')}；计划只拉起一次，基线仍是 base000。`,
      `- 卡片：收回期间没有发 cancelled；派回后第一条 \`card.update\` 是 running、question 为空、note「${cards[0].note}」；最后 ${cards.at(-1)!.state}（compare 页）。主 Session 收到「编码任务 ${id} 恢复」。`,
      `- 历史：${route(h, id)}。`,
      '- 边车启动时再问一次：回 `resumed: false`（任务在跑），没有再拉起执行者。', '')
  } finally { await host.stop(); await h.stop() }
})

it('停在实现与自检、按升级前的样子停下（没有 by）且已停了 5 小时：新开主理会话接着实现，不从头来、不超时', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { hangLead: /^阶段：实现与自检/ })
  try {
    const start = startOf('card-2', 'i2')
    const { id } = await host.call('code.start', start) as { id: string }
    await vi.waitFor(() => expect(host.of('task.input').map(c => c.params.text as string).some(t => t.startsWith('阶段：实现与自检'))).toBe(true), { timeout: 10_000 })
    await settledQueue(h, id)
    expect(await host.takeAway('card-2')).toEqual({ stopped: true })
    await settledQueue(h, id)
    // As an engine before this change left it (12-18): no `by`; stopped five hours ago, ten minutes after it started.
    const hours = (n: number) => new Date(Date.now() - n * 3_600_000).toISOString()
    h.runtime.store.atomic(() => {
      const task = h.runtime.code.get(id)!
      delete task.ended!.by
      task.ended!.at = hours(5)
      task.startedAt = hours(5 + 1 / 6)
      h.runtime.store.set(TASK(id), task)
    })

    expect(await host.giveBack(start)).toEqual({ id, resumed: true })
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settledQueue(h, id)
    const task = h.runtime.code.get(id)!
    expect(task.held).toBeUndefined()
    expect(Date.now() - Date.parse(task.clockFrom!)).toBeLessThan(20 * 60_000)

    const launches = host.of('task.launch').map(c => c.params)
    expect(launches.map(l => l.taskId)).toEqual([`${id}-owner`, `${id}-owner-1`, `${id}-review-1`])
    expect(launches.map(l => l.base)).toEqual(['remote-default', undefined, undefined])
    expect(new Set(launches.map(l => l.worktree.name))).toEqual(new Set([id]))
    // The new lead's brief: the goal, the plan, the fixed branch, why it starts again, and to look at the worktree first.
    const relaunch = launches[1]!.prompt as string
    for (const part of ['/poteto-mode 窄屏下导航栏折叠成菜单', '已定的计划：\n阶段：计划', '分支：fix/nav-collapse', '阶段：实现与自检',
      `本地分支固定是 alcove/${id}`, 'Alcove 重启时这张卡片被收回又派回，你上一轮被中断了，这是新开的会话', 'git status、git log']) {
      expect(relaunch).toContain(part)
    }
    // Its `started` names the HEAD it is at: the review still diffs against the task's base.
    expect(task).toMatchObject({ baseSha: 'base000', ownerRun: 1, inputs: [] })
    expect(task.relaunch).toBeUndefined()
    expect(host.of('task.launch')[2]!.params.prompt).toContain('git diff base000')
    expect(route(h, id)).toContain('implement/stop → implement/resume → implement/pass → review/clean')
    const card = host.of('card.update').filter(c => c.params.cardId === 'card-2' && c.params.note)
    expect(card.map(c => c.params.note)).toEqual([`Alcove 重启后接着做：从「实现与自检」继续，worktree 和分支 alcove/${id} 不变，已有的提交都在。`])

    sections.push('## 停在「实现与自检」、按升级前的样子停下（12-18 卡住的那种）', '',
      `- 卡片 card-2，任务 ${id}：主理的实现这一轮没回报时卡片被收回；把任务改成升级前引擎留下的样子：\`ended\` 没有 \`by\`，5 小时前停下，开始后 10 分钟停的。`,
      `- \`code.resume\` 回 resumed: true；新开主理 \`${id}-owner-1\`（同一 worktree、没有 base），简报开头是目标、已定的计划、固定分支，带「Alcove 重启时这张卡片被收回又派回…先用 git status、git log 看…」。`,
      `- 新主理的 \`started\` 报了现在的 HEAD（head999），基线仍是 base000，审查看 \`git diff base000\`；墙钟往后挪了停下的 5 小时，没有到时限停住。`,
      `- 历史：${route(h, id)}。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('人停的、组织停的、已交付的、宿主没接的不拉起；从没有编码任务的卡片照常开工', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { refuse: ['card-6'] })
  try {
    const lines: string[] = []
    const run = async (card: string, issue: string) => {
      const { id } = await host.call('code.start', startOf(card, issue)) as { id: string }
      await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 10_000 })
      await settledQueue(h, id)
      return id
    }
    // Delivered and handed back: open, nothing to resume.
    const delivered = await run('card-3', 'i3')
    // The person (conversation, code_task) and the organisation's Index (its Ticket's stop) stopped these.
    const byPerson = await run('card-4', 'i4')
    expect(await host.call('code.stop', { cardId: 'card-4', reason: '你在对话里说停止' })).toEqual({ stopped: true })
    const byOrg = await run('card-5', 'i5')
    expect(await host.call('code.stop', { cardId: 'card-5', reason: 'Issue 关了', by: 'org' })).toEqual({ stopped: true })
    // The host refused the lead's launch (no credential for the fetch): ended refused.
    const { id: refused } = await host.call('code.start', startOf('card-6', 'i6')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(refused)?.ended?.outcome).toBe('refused'), { timeout: 10_000 })
    await settledQueue(h, byPerson)
    await settledQueue(h, byOrg)
    const launched = host.of('task.launch').length

    const answers: Record<string, unknown> = {}
    for (const [card, issue] of [['card-3', 'i3'], ['card-4', 'i4'], ['card-5', 'i5'], ['card-6', 'i6']] as const) {
      answers[card] = await host.giveBack(startOf(card, issue))
    }
    expect(answers).toEqual({
      'card-3': { id: delivered, resumed: false, reason: 'The card\'s coding task is open' },
      'card-4': { id: byPerson, resumed: false, reason: 'The card\'s coding task ended stopped by the person' },
      'card-5': { id: byOrg, resumed: false, reason: 'The card\'s coding task ended stopped by the org' },
      'card-6': { id: refused, resumed: false, reason: 'The card\'s coding task ended refused' },
    })
    await new Promise(resolve => setTimeout(resolve, 500))
    expect(host.of('task.launch')).toHaveLength(launched)
    for (const id of [byPerson, byOrg, refused]) expect(h.runtime.code.get(id)?.ended).toBeTruthy()
    expect(h.runtime.code.get(byPerson)!.ended!.by).toBe('person')
    expect(h.runtime.code.get(byOrg)!.ended!.by).toBe('org')
    lines.push(`- 已交还（${delivered}）回「${(answers['card-3'] as { reason: string }).reason}」；人停的（${byPerson}，\`code.stop\` 不带 by）、组织停的（${byOrg}，by org）、`
      + `宿主没接的（${refused}，ended refused）都回 resumed: false，原因分别是「${['card-4', 'card-5', 'card-6'].map(c => (answers[c] as { reason: string }).reason).join('」「')}」；没有拉起任何执行者。`)

    // A card that never had a coding task here (stopped before the handoff): code.resume starts it as code.start would.
    const fresh = await host.giveBack(startOf('card-7', 'i7')) as { id: string; resumed: boolean }
    expect(fresh.resumed).toBe(true)
    await vi.waitFor(() => expect(h.runtime.code.get(fresh.id)?.stage).toBe('handback'), { timeout: 10_000 })
    const first = host.of('task.launch').find(c => c.params.cardId === 'card-7')!
    expect(first.params).toMatchObject({ taskId: `${fresh.id}-owner`, base: 'remote-default', worktree: { name: fresh.id } })
    expect(h.runtime.code.get(fresh.id)).toMatchObject({ cardId: 'card-7', direct: true, issue: { issueId: 'i7' } })
    lines.push(`- 从没有编码任务的卡片 card-7：\`code.resume\` 照 \`code.start\` 开工（${fresh.id}，计划从远端默认分支建 worktree），走到交还。`)
    sections.push('## 不该拉起的不拉起', '', ...lines, '')
  } finally { await host.stop(); await h.stop() }
})
