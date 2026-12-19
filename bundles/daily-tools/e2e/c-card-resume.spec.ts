/**
 * An organisation Issue's card that Alcove takes from its bot and gives back (found 2026-12-18: Alcove hung and restarted,
 * found the card's hand on this device gone, stopped the card and placed it with the same bot two seconds later; the daily
 * sidecar stopped the coding task, then only held the card again, and the task, cut in its review, never went on: the card
 * stayed queued with the review's old question). The sidecar now says who stopped a task (`code.stop` `by`) and asks the
 * engine to go on when the card comes back or when it starts (`code.resume`, plugins/alcove/daily/sidecar/orgresume_test.go).
 *
 * The host does a card's worktree work (`worktree.*`, `pr.status`) only in the card's hand, which goes with the card and
 * opens again only with a `task.launch` of that card (Alcove `handDelivery.route`, `hostWorktree`; found 2026-12-19: the
 * resumed review's restore was refused, 「not permitted: no worktree … of this plugin in workspace …」, until the card showed
 * 等你). A scripted host plays the sidecar and the lead executor over the real wire, keeps that rule, and records every call.
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts` writes e2e/report/C-card-resume.md.
 *
 * Ways this could pass while the product is wrong, and what rules each out:
 * - the host's work in the worktree comes before the card's hand is open again (the 12-19 restore): the host refuses every
 *   `worktree.*` and `pr.status` of a card until a launch of the card, and no such call may be refused, in a review an
 *   older engine left, a delivery and a pull request's follow-up cut by the stop;
 * - a review an older engine left (there is no review stage since 2026-12-19) resumed as a review, or delivered with what
 *   its reviewer changed: no reviewer is launched, the worktree is put back to the commit the review began at (the host
 *   says it changed, and the person hears so), then the commit and the push;
 * - the standing-by turn's end is taken for the stage's (a hold for a report with no verdict), or shown as a report: no
 *   hold, and no notice carries it;
 * - the standing-by lead is set to work (the skill that starts the goal, no word that it only waits): its brief has the
 *   goal, the plan and the fixed branch, says the step is the host's and not to touch the worktree, and has no `/poteto-mode`;
 * - a host that does not take the lead's new session lets the worktree work run into the closed hand, or drops the step:
 *   the step waits and is tried again, and the commit is sent only after the session was taken;
 * - it starts over (a new plan, a new worktree from the remote, a new branch): one plan launch with `base: remote-default`,
 *   every later launch on the same worktree name without `base`, the base commit unchanged by the relaunched lead's `started`;
 * - it relaunches under the stopped ids, which the host takes as a resend that starts nothing: a new id (`-owner-1`); what
 *   the stop queued stops only the old one;
 * - the host's stop shows 「cancelled」 on a card the host placed again, which ends the organisation's Issue: no
 *   `card.update` cancelled after a card stop; the card runs again with an empty question and a note that says so;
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
const STANDBY = '回一句「待命」'
const TASK = family<CodeTask>('code-task:')
/** Alcove's answer to worktree work of a card whose hand is not open here (`sidecar.ErrNotPermitted`). */
const notPermitted = (p: { worktree: string; workspaceId: string }) => ({ code: -32030, message: `not permitted: no worktree ${p.worktree} of this plugin in workspace ${p.workspaceId}` })
const IN_THE_HAND = ['worktree.commit', 'worktree.restore', 'worktree.publish', 'pr.status']

interface Call { at: number; method: string; params: any; result?: any; error?: { code: number; message: string } }
interface Script {
  capabilities?: string[]
  /** The lead's turn the brief of which matches never reports: the turn the restart cut. */
  hangLead?: RegExp
  /** `worktree.restore` answers that it put changes back. */
  restoreChanged?: boolean
  /** Cards whose launches the host refuses. */
  refuse?: string[]
  /** How many standing-by launches of the lead the host refuses first. */
  refuseStandby?: number
  /** This card is taken away while its first push is under way. */
  stopOnPublish?: string
  publish?: (params: any, n: number) => object
  /** `pr.status` answers, in order. */
  status?: object[]
}

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-card-resume.md'), ['# 组织 Issue 卡片被收回又派回后，编码任务接着做', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-card-resume.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与主理执行者，'
      + '照 daily 边车的做法在卡片被收回时发 `code.stop`（`by: "card"`），卡片派回或边车启动时发 `code.resume`；卡片不在这个 bot 手里时，'
      + '`card.update` 回 `-32602`（宿主的做法）。宿主照 Alcove 的「手」的规则：卡片被收回时它的手跟着关掉，带这张卡片的 `task.launch` 才重新打开；'
      + '手没开时这张卡片 worktree 上的 `worktree.*` 和 `pr.status` 一律回 `-32030`「not permitted: no worktree … of this plugin in workspace …」。记下每个调用。', '',
    ...sections].join('\n') + '\n')
})

/** One engine connection, as the sidecar holds it. */
async function sidecar(h: Host, script: Script = {}) {
  const endpoint = join(h.directory, 'resume.sock')
  const calls: Call[] = []
  const counts: Record<string, number> = {}
  const status = [...script.status ?? []]
  let standbyRefusals = script.refuseStandby ?? 0
  const away = new Set<string>()
  /** The cards whose hand is open on this device, and the card of each worktree. */
  const hands = new Set<string>()
  const cardOf = new Map<string, string>()
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, events = 0
  const count = (key: string) => (counts[key] = (counts[key] ?? 0) + 1)
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const event = (taskId: string, ticketId: string, body: object) =>
    setTimeout(() => { void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, ...body } }) }, 5)
  const lastStage = (text: string) => [...text.matchAll(/^阶段：([^<\s]\S*)/gm)].at(-1)?.[1] ?? ''
  const takeAway = (cardId: string) => {
    // The card's stop ends its hand on this device (Alcove handEnded).
    away.add(cardId)
    hands.delete(cardId)
    return call('code.stop', { cardId, reason: CUT, by: 'card' })
  }
  const server = createServer(socket => {
    current = socket
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { record.result = result; if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const refuse = (error: { code: number; message: string }) => { record.error = error; send(socket, { id: frame.id, error }) }
      const p = frame.params
      if (IN_THE_HAND.includes(frame.method) && cardOf.has(p.worktree) && !hands.has(cardOf.get(p.worktree)!)) { refuse(notPermitted(p)); return }
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: script.capabilities ?? ['task.local', 'schedule', 'tickets', 'worktree'],
            executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'task.launch': {
          const standby = String(p.prompt).includes(STANDBY)
          if (script.refuse?.includes(p.cardId)) { respond({ accepted: false, reason: 'git fetch 失败：没有凭据' }); break }
          if (standby && standbyRefusals > 0) { standbyRefusals--; respond({ accepted: false, reason: '没有设备能做这张卡片：本机离线' }); break }
          // As Alcove's cardTaskStart: the hand opens, with this executor in it, before the launch is answered.
          if (p.cardId) { cardOf.set(p.worktree.name, p.cardId); hands.add(p.cardId) }
          respond({ accepted: true, awaits: 'start' })
          // Alcove reuses the worktree by its name: a lead started again gets its path, and the HEAD it is at now.
          const again = p.base !== 'remote-default'
          event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.worktree.name}`, branch: `alcove/${p.worktree.name}`,
            baseSha: again ? 'head999' : 'base000' })
          if (!again) event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
          else if (standby) event(p.taskId, p.ticketId, { kind: 'report', text: '待命', final: true })
          else if (!script.hangLead?.test(p.prompt)) event(p.taskId, p.ticketId, { kind: 'report', text: pass(lastStage(p.prompt)), final: true })
          break
        }
        case 'task.input': {
          respond({ delivered: true })
          if (!script.hangLead?.test(p.text)) event(p.taskId, p.taskId.replace(/-owner(-\d+)?$/, ''), { kind: 'report', text: pass(lastStage(p.text)), final: true })
          break
        }
        case 'task.stop':
          // As the daily host: the stopped task's end reaches the engine.
          respond({ ok: true })
          event(p.taskId, p.taskId.replace(/-owner(-\d+)?$/, ''), { kind: 'ended', reason: p.reason ?? '' })
          break
        case 'worktree.commit': respond({ committed: true, sha: `c${count('commit')}` }); break
        case 'worktree.restore': respond({ changed: !!script.restoreChanged }); break
        case 'worktree.publish': {
          const n = count('publish')
          const answer = script.publish?.(p, n) ?? { ok: true, head: `c${counts.commit}`, remoteBranch: 'fix/nav-collapse', url: 'https://gitea.example/team/app/compare/main...fix/nav-collapse' }
          // Alcove restarts while it pushes: the card is stopped before the push is answered.
          if (n === 1 && script.stopOnPublish) void takeAway(script.stopOnPublish).then(() => respond(answer))
          else respond(answer)
          break
        }
        case 'pr.status': respond(status.shift() ?? { state: 'open', checks: [{ name: 'ci', state: 'pending' }], threads: [] }); break
        case 'card.update':
          // The daily host refuses a card its bot does not hold now.
          if (away.has(p.cardId)) refuse({ code: -32602, message: `card ${p.cardId} is not held by this bot` })
          else respond({ ok: true })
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
  const fired: Record<string, number> = {}
  return {
    calls, call, takeAway,
    of: (method: string) => calls.filter(c => c.method === method),
    /** Calls the host refused, but for cards it does not hold (`card.update` while away). */
    refused: () => calls.filter(c => c.error && c.method !== 'card.update').map(c => `${c.method}: ${c.error!.message}`),
    /** The card placed with the bot again (onCardAssigned): its code.resume. */
    async giveBack(start: object) {
      away.delete((start as { cardId: string }).cardId)
      return call('code.resume', start)
    },
    /** The wake-up the task set last, fired as the host's timer would. */
    async fire(taskId: string) {
      const sets = () => calls.filter(c => c.method === 'schedule.set' && c.params.schedule.id === `code-wake:${taskId}`)
      const set = await vi.waitFor(() => {
        expect(sets().length, 'a wake-up was set').toBeGreaterThan(fired[taskId] ?? 0)
        return sets().at(-1)!
      }, { timeout: 10_000 })
      fired[taskId] = sets().length
      expect(await call('schedule.fired', { id: set.params.schedule.id, at: set.params.schedule.at })).toMatchObject({ ok: true })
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
const settledQueue = (h: Host, id: string, timeout = 10_000) =>
  vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]), { timeout })
const indexOf = (host: { calls: Call[] }, method: string, test: (c: Call) => boolean = () => true) => host.calls.findIndex(c => c.method === method && test(c))
const flow = (host: { calls: Call[] }, from: number) => host.calls.slice(from)
  .filter(c => ['task.launch', 'task.input', 'worktree.commit', 'worktree.restore', 'worktree.publish', 'pr.status'].includes(c.method))
  .map(c => c.method === 'task.launch' ? `task.launch ${c.params.taskId}${c.result?.accepted === false ? '（没接）' : ''}`
    : c.method === 'task.input' ? `task.input ${c.params.taskId}` : c.error ? `${c.method}（${c.error.code}）` : c.method).join(' → ')

it('升级前停在「独立审查」时卡片被收回又派回：不再起审查者，先开主理待命（重新打开卡片的手），放回审查者的改动，再提交、推送', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { hangLead: /^阶段：实现与自检/, restoreChanged: true })
  try {
    const start = startOf('card-1', 'i1')
    const { id } = await host.call('code.start', start) as { id: string }
    const worktree = id
    await vi.waitFor(() => expect(host.of('task.input').some(c => String(c.params.text).startsWith('阶段：实现与自检'))).toBe(true), { timeout: 10_000 })
    await settledQueue(h, id)
    // Alcove restarts: the card's hand ends, and the sidecar stops the card's task. The engine before this one had the task
    // in its review then (the lead's pass committed as c1, the review begun there), as the 12-18 card: it is put so.
    expect(await host.takeAway('card-1')).toEqual({ stopped: true })
    await settledQueue(h, id)
    h.runtime.store.atomic(() => {
      const task = h.runtime.code.get(id)!
      const stop = task.history.at(-1)!
      expect(stop.event).toBe('stop')
      task.history.splice(-1, 0, { at: stop.at, stage: 'implement', event: 'pass' })
      Object.assign(stop, { stage: 'review' })
      Object.assign(task, { reviewer: 'codex', sameModel: false, reviewHead: 'c1', rounds: { ...task.rounds, review: 0, reviews: 1 } })
      h.runtime.store.set(TASK(id), task)
    })
    const from = host.calls.length
    const cardsBefore = host.of('card.update').length

    const asked = await host.giveBack(start)
    expect(asked).toEqual({ id, resumed: true })
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await settledQueue(h, id)
    const task = h.runtime.code.get(id)!

    // Nothing ran into the closed hand: the lead's new session opened it before the restore. No reviewer.
    expect(host.refused()).toEqual([])
    expect(flow(host, from)).toBe(`task.launch ${id}-owner-1 → worktree.restore → worktree.commit → worktree.publish`)
    const launches = host.of('task.launch').map(c => c.params)
    expect(launches.map(l => l.taskId)).toEqual([`${id}-owner`, `${id}-owner-1`])
    expect(launches.map(l => l.worktree.name)).toEqual([worktree, worktree])
    expect(launches.map(l => l.base)).toEqual(['remote-default', undefined])
    expect(launches.every(l => l.cardId === 'card-1')).toBe(true)
    expect(host.of('worktree.restore').map(c => c.params.sha)).toEqual(['c1'])
    expect(host.of('task.stop').map(c => c.params.taskId)).toEqual([`${id}-owner`])
    // The standing-by brief: what the task is, and that this step is not the lead's.
    const brief = launches[1]!.prompt as string
    for (const part of ['目标：窄屏下导航栏折叠成菜单', '已定的计划：\n阶段：计划', `本地分支固定是 alcove/${id}`, '现在在「交付」', '不用你动手', '不改文件、不提交', STANDBY]) {
      expect(brief).toContain(part)
    }
    expect(brief).not.toContain('/poteto-mode')
    expect(route(h, id)).toContain('implement/pass → review/stop → deliver/resume → deliver/published_no_pr')
    expect(task).toMatchObject({ baseSha: 'base000', branch: `alcove/${worktree}`, ownerRun: 1 })
    for (const key of ['held', 'standby', 'relaunch', 'stuck', 'ended', 'reviewHead'] as const) expect(task[key]).toBeUndefined()
    expect(notices(h).some(n => n.includes('待命'))).toBe(false)
    const restored = notices(h).find(n => n.includes('升级前的审查者在 worktree 里改了东西'))
    expect(restored).toBeTruthy()
    expect(restored).not.toContain('等你')
    const published = host.of('worktree.publish')
    expect(published).toHaveLength(1)
    expect(String(published[0]!.params.body)).not.toContain('审查')

    // The card: nothing cancelled while it was away, then the note (with the push, as quick as it was here), then handed back.
    const cards = host.of('card.update').slice(cardsBefore).map(c => ({ ...c.params, refused: !!c.error }))
    expect(cards.some(c => c.state === 'cancelled')).toBe(false)
    expect(cards[0]).toMatchObject({ cardId: 'card-1', refused: false })
    expect(cards[0].note).toBe(`Alcove 重启后接着做：从「交付」继续，worktree 和分支 alcove/${worktree} 不变，已有的提交都在。`)
    expect(cards.at(-1)).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') })
    expect(notices(h).some(n => n.includes(`编码任务 ${id} 恢复`) && n.includes('Alcove 重启后接着做'))).toBe(true)

    // The sidecar starting asks again: the task runs, nothing more is launched.
    expect(await host.giveBack(start)).toMatchObject({ id, resumed: false })
    await new Promise(resolve => setTimeout(resolve, 300))
    expect(host.of('task.launch')).toHaveLength(2)

    sections.push('## 升级前停在「独立审查」时卡片被收回又派回', '',
      `- 卡片 card-1 的 \`code.start\`（direct，带 Issue i1），任务 ${id}，worktree \`${worktree}\`：主理实现这一轮还没回报时卡片被收回（手跟着关掉），边车发 \`code.stop { by: "card" }\`；`
        + '把任务改成升级前的引擎留下的样子：停在「独立审查」（主理 PASS、提交 c1、审查从 c1 开始，`reviewer`、`sameModel`、`rounds.reviews` 都在）。',
      `- 照 onCardAssigned 发 \`code.resume\`，回 \`${JSON.stringify(asked)}\`。之后的调用：${flow(host, from)}。没有起审查者；先起 \`${id}-owner-1\` 待命（带 cardId，重新打开卡片的手），\`worktree.restore\` 回到 c1 没有被拒。`,
      '- 待命简报：目标、已定的计划、固定分支，「现在在「交付」，这一步 Alcove 来做，不用你动手：不改文件、不提交、不切换分支。回一句「待命」…」；没有 `/poteto-mode`；待命的回报（没有结论）没有停下任务，也没有发成通知。',
      '- 宿主说放回了改动：主 Session 收到「升级前的审查者在 worktree 里改了东西；审查本该只读，已恢复到审查前的提交。」（不是等你）；PR 描述里没有审查。',
      `- 卡片：收回期间没有发 cancelled；派回后第一条 \`card.update\` 带 note「${cards[0].note}」（${cards[0].state}，这里推送很快，它和推送的结果一起到）；最后 ${cards.at(-1)!.state}（compare 页）。`,
      `- 历史：${route(h, id)}。`,
      '- 边车启动时再问一次：回 `resumed: false`（任务在跑），没有再拉起执行者。', '')
  } finally { await host.stop(); await h.stop() }
})

it('停在交付（推送时）：派回后先开主理待命再提交、推送；宿主第一次没接待命，提交等着重试，不打到关着的手上', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { stopOnPublish: 'card-2', refuseStandby: 1 })
  try {
    const start = startOf('card-2', 'i2')
    const { id } = await host.call('code.start', start) as { id: string }
    // Implemented and committed; Alcove restarts while the branch is pushed, and the push's answer comes after the stop.
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.ended).toMatchObject({ outcome: 'stopped', by: 'card' }), { timeout: 10_000 })
    await settledQueue(h, id)
    expect(route(h, id)).toContain('implement/pass → deliver/stop')
    const from = host.calls.length

    expect(await host.giveBack(start)).toEqual({ id, resumed: true })
    // The host does not take the lead's new session at first: the commit is not sent, the step is tried again, and the
    // commit and the push follow the session the host took.
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 20_000 })
    await settledQueue(h, id)
    const task = h.runtime.code.get(id)!

    expect(host.refused()).toEqual([])
    expect(flow(host, from)).toBe(`task.launch ${id}-owner-1（没接） → task.launch ${id}-owner-1 → worktree.commit → worktree.publish`)
    const relaunches = host.of('task.launch').filter(c => c.params.taskId === `${id}-owner-1`)
    expect(relaunches.every(c => String(c.params.prompt).includes('现在在「交付」') && c.params.base === undefined && c.params.cardId === 'card-2')).toBe(true)
    expect(host.of('task.launch').map(c => c.params.taskId)).toEqual([`${id}-owner`, `${id}-owner-1`, `${id}-owner-1`])
    expect(host.of('worktree.publish')).toHaveLength(2)
    expect(route(h, id)).toContain('deliver/stop → deliver/resume → deliver/published_no_pr')
    for (const key of ['held', 'standby', 'relaunch', 'stuck'] as const) expect(task[key]).toBeUndefined()
    expect(task.compare).toContain('compare')

    sections.push('## 停在「交付」（推送时 Alcove 重启）', '',
      `- 卡片 card-2，任务 ${id}：主理实现 PASS 后提交、推送；第一次 \`worktree.publish\` 在路上时卡片被收回（手关掉），推送的回答到时任务已停，结果丢弃。`,
      `- 派回后的调用：${flow(host, from)}。`,
      `- 宿主第一次没接待命的主理（「没有设备能做这张卡片：本机离线」）：提交这一步算没做成、留在队列里重试，没有去调 \`worktree.commit\`；重试时主理待命起来，再提交、推送，宿主没有拒过任何 worktree 调用。`,
      `- 历史：${route(h, id)}；停在「交还」等 compare 页开 PR。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('停在跟进 PR（不带 Issue 的卡片）：派回后到读 PR 时先开主理待命，再读，PR 合并后结束', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, {
    capabilities: ['task.local', 'schedule', 'tickets', 'code', 'worktree'],
    publish: () => ({ ok: true, head: 'c2', remoteBranch: 'fix/nav-collapse', url: 'https://github.com/acme/w/pull/11', number: 11 }),
    status: [
      { state: 'open', url: 'https://github.com/acme/w/pull/11', head: 'c2', checks: [{ name: 'ci', state: 'pending' }], threads: [] },
      { state: 'merged', url: 'https://github.com/acme/w/pull/11', head: 'c2', checks: [], threads: [] },
    ],
  })
  try {
    const start = { goal: '窄屏下导航栏折叠成菜单', title: '修好导航栏', direct: true, actor: { source: 'chat', id: 'alice' }, cardId: 'card-3' }
    const { id } = await host.call('code.start', start) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('follow'), { timeout: 10_000 })
    await host.fire(id)
    await vi.waitFor(() => expect(host.of('pr.status')).toHaveLength(1))
    await settledQueue(h, id)
    expect(h.runtime.code.get(id)).toMatchObject({ stage: 'follow', pr: { number: 11 } })

    expect(await host.takeAway('card-3')).toEqual({ stopped: true })
    await settledQueue(h, id)
    const from = host.calls.length
    expect(await host.giveBack(start)).toEqual({ id, resumed: true })
    await host.fire(id)
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.ended?.outcome).toBe('merged'), { timeout: 10_000 })
    await settledQueue(h, id)

    expect(host.refused()).toEqual([])
    expect(host.of('task.launch').map(c => c.params.taskId)).toEqual([`${id}-owner`, `${id}-owner-1`])
    const standby = indexOf(host, 'task.launch', c => c.params.taskId === `${id}-owner-1`)
    expect(String(host.calls[standby]!.params.prompt)).toContain('现在在「跟进」')
    expect(standby).toBeLessThan(indexOf(host, 'pr.status', c => host.calls.indexOf(c) > from))
    expect(host.of('pr.status')).toHaveLength(2)
    expect(route(h, id)).toContain('follow/stop → follow/resume → follow/merged')
    const last = host.of('card.update').filter(c => c.params.cardId === 'card-3').at(-1)!.params
    expect(last).toMatchObject({ state: 'done', deliverable: { kind: 'code', pr: 11, url: 'https://github.com/acme/w/pull/11' } })

    sections.push('## 停在「跟进」（PR 已开，不带 Issue 的卡片）', '',
      `- 卡片 card-3，任务 ${id}：PR #11 开了，第一次读 PR 还在跑 CI；这时卡片被收回又派回。`,
      `- 派回后排的是唤醒（不进 worktree，不用手）；唤醒到点后的调用：${flow(host, from)}。读 PR 之前先起 \`${id}-owner-1\` 待命，\`pr.status\` 没有被拒。`,
      `- PR 合并，任务结束，卡片 done 带 PR #11。历史：${route(h, id)}。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('停在实现与自检、按升级前的样子停下（没有 by）且已停了 5 小时：新开主理会话接着实现，不从头来、不超时', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { hangLead: /^阶段：实现与自检/ })
  try {
    const start = startOf('card-5', 'i5')
    const { id } = await host.call('code.start', start) as { id: string }
    await vi.waitFor(() => expect(host.of('task.input').map(c => c.params.text as string).some(t => t.startsWith('阶段：实现与自检'))).toBe(true), { timeout: 10_000 })
    await settledQueue(h, id)
    expect(await host.takeAway('card-5')).toEqual({ stopped: true })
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

    // The lead's turn is itself the launch that opens the hand: no standing by, nothing refused.
    expect(host.refused()).toEqual([])
    const launches = host.of('task.launch').map(c => c.params)
    expect(launches.map(l => l.taskId)).toEqual([`${id}-owner`, `${id}-owner-1`])
    expect(launches.map(l => l.base)).toEqual(['remote-default', undefined])
    expect(new Set(launches.map(l => l.worktree.name))).toEqual(new Set([id]))
    // The new lead's brief: the goal, the plan, the fixed branch, why it starts again, and to look at the worktree first.
    const relaunch = launches[1]!.prompt as string
    for (const part of ['/poteto-mode 窄屏下导航栏折叠成菜单', '已定的计划：\n阶段：计划', '分支：fix/nav-collapse', '阶段：实现与自检',
      `本地分支固定是 alcove/${id}`, 'Alcove 重启时这张卡片被收回又派回，你上一轮被中断了，这是新开的会话', 'git status、git log']) {
      expect(relaunch).toContain(part)
    }
    expect(relaunch).not.toContain(STANDBY)
    // Its `started` names the HEAD it is at: the task's base stays.
    expect(task).toMatchObject({ baseSha: 'base000', ownerRun: 1, inputs: [] })
    expect(task.relaunch).toBeUndefined()
    expect(route(h, id)).toContain('implement/stop → implement/resume → implement/pass → deliver/published_no_pr')
    const card = host.of('card.update').filter(c => c.params.cardId === 'card-5' && c.params.note)
    expect(card.map(c => c.params.note)).toEqual([`Alcove 重启后接着做：从「实现与自检」继续，worktree 和分支 alcove/${id} 不变，已有的提交都在。`])

    sections.push('## 停在「实现与自检」、按升级前的样子停下（12-18 卡住的那种）', '',
      `- 卡片 card-5，任务 ${id}：主理的实现这一轮没回报时卡片被收回；把任务改成升级前引擎留下的样子：\`ended\` 没有 \`by\`，5 小时前停下，开始后 10 分钟停的。`,
      `- \`code.resume\` 回 resumed: true；新开主理 \`${id}-owner-1\`（同一 worktree、没有 base）就是这一轮实现本身，带 cardId 重新打开卡片的手，不用先待命；简报开头是目标、已定的计划、固定分支，带「Alcove 重启时这张卡片被收回又派回…先用 git status、git log 看…」。`,
      `- 新主理的 \`started\` 报了现在的 HEAD（head999），基线仍是 base000；墙钟往后挪了停下的 5 小时，没有到时限停住；实现 PASS 后提交、推送；宿主没有拒过任何 worktree 调用。`,
      `- 历史：${route(h, id)}。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('人停的、组织停的、已交付的、宿主没接的不拉起；从没有编码任务的卡片照常开工', async () => {
  const h = await startRuntime()
  const host = await sidecar(h, { refuse: ['card-9'] })
  try {
    const lines: string[] = []
    const run = async (card: string, issue: string) => {
      const { id } = await host.call('code.start', startOf(card, issue)) as { id: string }
      await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 10_000 })
      await settledQueue(h, id)
      return id
    }
    // Delivered and handed back: open, nothing to resume.
    const delivered = await run('card-6', 'i6')
    // The person (conversation, code_task) and the organisation's Index (its Ticket's stop) stopped these.
    const byPerson = await run('card-7', 'i7')
    expect(await host.call('code.stop', { cardId: 'card-7', reason: '你在对话里说停止' })).toEqual({ stopped: true })
    const byOrg = await run('card-8', 'i8')
    expect(await host.call('code.stop', { cardId: 'card-8', reason: 'Issue 关了', by: 'org' })).toEqual({ stopped: true })
    // The host refused the lead's launch (no credential for the fetch): ended refused.
    const { id: refused } = await host.call('code.start', startOf('card-9', 'i9')) as { id: string }
    await vi.waitFor(() => expect(h.runtime.code.get(refused)?.ended?.outcome).toBe('refused'), { timeout: 10_000 })
    await settledQueue(h, byPerson)
    await settledQueue(h, byOrg)
    const launched = host.of('task.launch').length

    const answers: Record<string, unknown> = {}
    for (const [card, issue] of [['card-6', 'i6'], ['card-7', 'i7'], ['card-8', 'i8'], ['card-9', 'i9']] as const) {
      answers[card] = await host.giveBack(startOf(card, issue))
    }
    expect(answers).toEqual({
      'card-6': { id: delivered, resumed: false, reason: 'The card\'s coding task is open' },
      'card-7': { id: byPerson, resumed: false, reason: 'The card\'s coding task ended stopped by the person' },
      'card-8': { id: byOrg, resumed: false, reason: 'The card\'s coding task ended stopped by the org' },
      'card-9': { id: refused, resumed: false, reason: 'The card\'s coding task ended refused' },
    })
    await new Promise(resolve => setTimeout(resolve, 500))
    expect(host.of('task.launch')).toHaveLength(launched)
    for (const id of [byPerson, byOrg, refused]) expect(h.runtime.code.get(id)?.ended).toBeTruthy()
    expect(h.runtime.code.get(byPerson)!.ended!.by).toBe('person')
    expect(h.runtime.code.get(byOrg)!.ended!.by).toBe('org')
    lines.push(`- 已交还（${delivered}）回「${(answers['card-6'] as { reason: string }).reason}」；人停的（${byPerson}，\`code.stop\` 不带 by）、组织停的（${byOrg}，by org）、`
      + `宿主没接的（${refused}，ended refused）都回 resumed: false，原因分别是「${['card-7', 'card-8', 'card-9'].map(c => (answers[c] as { reason: string }).reason).join('」「')}」；没有拉起任何执行者。`)

    // A card that never had a coding task here (stopped before the handoff): code.resume starts it as code.start would.
    const fresh = await host.giveBack(startOf('card-10', 'i10')) as { id: string; resumed: boolean }
    expect(fresh.resumed).toBe(true)
    await vi.waitFor(() => expect(h.runtime.code.get(fresh.id)?.stage).toBe('handback'), { timeout: 10_000 })
    const first = host.of('task.launch').find(c => c.params.cardId === 'card-10')!
    expect(first.params).toMatchObject({ taskId: `${fresh.id}-owner`, base: 'remote-default', worktree: { name: fresh.id } })
    expect(h.runtime.code.get(fresh.id)).toMatchObject({ cardId: 'card-10', direct: true, issue: { issueId: 'i10' } })
    expect(host.refused()).toEqual([])
    lines.push(`- 从没有编码任务的卡片 card-10：\`code.resume\` 照 \`code.start\` 开工（${fresh.id}，计划从远端默认分支建 worktree），走到交还。`)
    sections.push('## 不该拉起的不拉起', '', ...lines, '')
  } finally { await host.stop(); await h.stop() }
})
