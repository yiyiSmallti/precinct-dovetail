/**
 * The engine goes idle while a coding task's step waits for its retry (found 2026-12-18: the host kept refusing
 * `worktree.commit`, the engine exited between two retries and nothing started it again for 20 minutes, while the card said
 * the task ran). A scripted host plays the Alcove daily sidecar over the real wire: it refuses the commit three times, asks
 * `engine.idle` as the sidecar does once it was idle, lets the engine exit, and starts a new engine on the same state only
 * when the wake-up the old one left comes due, as the sidecar's timer does. Nothing else reaches the engine in between.
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-idle-wake.spec.ts` writes e2e/report/C-idle-wake.md.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'
import { expect, it, vi } from 'vitest'
import { EFFECTS_WAKE } from '../src/app/runtime.ts'
import * as daily from '../src/sources/daily.ts'
import { startRuntime } from '../tests/fixtures/host.ts'

const PLAN = '阶段：计划\n目标：放宽手机号校验\nplaybook：feature\n检查：单元\n分支：feat/phone\n完成条件：+852 开头能登录'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`
const REFUSAL = 'worktree.commit: the executor switched the worktree to branch other (expected alcove/code-x)'
const CAPABILITIES = ['task.local', 'schedule', 'tickets', 'worktree']

interface Call { at: number; connection: number; method: string; params: any; error?: string }

/** One engine connection at a time, like the sidecar; `call` goes to the current one. */
async function sidecar(endpoint: string, options: { refuseCommits: number; holdFirstCommit: Promise<void> }) {
  const calls: Call[] = []
  const counts: Record<string, number> = {}
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, connections = 0, sequence = 0, events = 0
  const attached: (() => void)[] = []
  const count = (key: string) => (counts[key] = (counts[key] ?? 0) + 1)
  const send = (socket: Socket, frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, frame => resolve(frame.error ? { error: frame.error } : frame.result))
    send(current!, { id, method, params })
  })
  const event = (taskId: string, ticketId: string, body: object) =>
    setTimeout(() => { void call('task.update', { taskId, ticketId, event: { id: `ev-${++events}`, ...body } }) }, 5)
  const server = createServer(socket => {
    current = socket
    const connection = ++connections
    createInterface({ input: socket }).on('line', async line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), connection, method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: CAPABILITIES, executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          for (const done of attached.splice(0)) done()
          break
        case 'task.launch':
          respond({ accepted: true })
          event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.ticketId}`, branch: `alcove/${p.ticketId}`, baseSha: 'base000' })
          event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
          break
        case 'task.input':
          respond({ delivered: true })
          event(p.taskId, p.taskId.replace(/-owner$/, ''), { kind: 'report', text: pass(/^阶段：(\S+)/m.exec(p.text)?.[1] ?? ''), final: true })
          break
        case 'worktree.commit': {
          const n = count('commit')
          if (n === 1) await options.holdFirstCommit
          if (n <= options.refuseCommits) {
            record.error = REFUSAL
            send(socket, { id: frame.id, error: { code: -32000, message: REFUSAL } })
          } else respond({ committed: true, sha: `c${n}` })
          break
        }
        case 'worktree.restore': respond({ changed: false }); break
        case 'worktree.publish':
          respond({ ok: true, head: `c${counts.commit}`, remoteBranch: 'feat/phone', url: 'https://gitea.example/team/app/compare/main...feat/phone' })
          break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  return {
    calls, call,
    of: (method: string, connection?: number) => calls.filter(c => c.method === method && (connection === undefined || c.connection === connection)),
    /** Resolves once the next engine said hello. */
    attached: () => new Promise<void>(resolve => { attached.push(resolve) }),
    get connections() { return connections },
    close: () => new Promise<void>(resolve => { current?.destroy(); server.close(() => resolve()) }),
  }
}

it('引擎在重试退避中空闲退出：留下唤醒，宿主到点拉起新引擎，提交照常重试，卡片和对话先后看到卡住与恢复', async () => {
  const exit = vi.spyOn(daily.lifecycle, 'exit').mockImplementation(() => {})
  const first = await startRuntime()
  const directory = first.directory
  const endpoint = join(directory, 'idle.sock')
  let releaseCommit!: () => void
  let fiber: { dispose(): unknown } | undefined
  const host = await sidecar(endpoint, { refuseCommits: 3, holdFirstCommit: new Promise<void>(resolve => { releaseCommit = resolve }) })
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'idle-local')
  const timeline: string[] = []
  const t0 = Date.now()
  const at = (time: number) => `+${((time - t0) / 1000).toFixed(1)}s`
  let second: Awaited<ReturnType<typeof startRuntime>> | undefined
  try {
    const attachedFirst = host.attached()
    fiber = first.ctx.plugin(daily)
    await attachedFirst
    await vi.waitFor(() => expect(first.runtime.health.host?.state).toBe('ready'))
    // As the sidecar hands a member's bot an organisation code Issue: a card, straight on, no start gate.
    const started = await host.call('code.start', { goal: '登录页的手机号校验放宽到 +852', title: '登录页校验', direct: true,
      actor: { source: 'org', id: 'tk-1' }, cardId: 'card-1', issue: { projectId: 'p1', issueId: 'i1', repo: 'team/app', ticketId: 'tk-1' } })
    const id = started.id as string
    expect(id).toMatch(/^code-/)

    // 1. The host asks while the first commit is still with it: an effect in flight keeps the engine.
    await vi.waitFor(() => expect(host.of('worktree.commit')).toHaveLength(1), { timeout: 10_000 })
    const busy = await host.call('engine.idle', {})
    expect(busy).toMatchObject({ quiescent: false, retryAfterMs: expect.any(Number) })
    timeline.push(`- ${at(Date.now())} 第 1 次 \`worktree.commit\` 还在宿主那里时问 \`engine.idle\`：${JSON.stringify(busy)}（在跑的 Effect 不让引擎退出）`)
    releaseCommit()

    // 2. Three refusals: the card and the main Session hear of it once (the sidecar's card task has no conversation of its own).
    await vi.waitFor(() => expect(host.of('worktree.commit').filter(c => c.error)).toHaveLength(3), { timeout: 40_000, interval: 100 })
    const refused = host.of('worktree.commit')
    for (const c of refused) timeline.push(`- ${at(c.at)} \`worktree.commit\` 被拒：${c.error}`)
    const stuckCard = await vi.waitFor(() => {
      const card = host.of('card.update').find(c => c.params.cardId === 'card-1' && c.params.state === 'waiting' && String(c.params.question).includes('没做成'))
      expect(card).toBeTruthy()
      return card!
    }, { timeout: 5000 })
    timeline.push(`- ${at(stuckCard.at)} \`card.update\` card-1 → \`waiting\`：${stuckCard.params.question}`)
    const notices = (runtime: typeof first) => JSON.stringify((runtime.agents.get(runtime.runtime.masterId) as unknown as { inject: { mock: { calls: unknown[][] } } }).inject.mock.calls)
    await vi.waitFor(() => expect(notices(first)).toContain('卡住了'), { timeout: 5000 })
    expect(notices(first)).toContain('switched the worktree')
    timeline.push('- 主 Session 收到注入的通知「编码任务 … 卡住了（等你）」（不唤醒），带拒绝原因；卡片任务没有自己的会话，不发 `channel.send`')
    expect(host.of('card.update').filter(c => String(c.params.question).includes('没做成'))).toHaveLength(1)

    // 3. The sidecar's idle time ran out: the engine leaves a wake-up at the retry's due time and exits.
    const idle = await host.call('engine.idle', {})
    expect(idle).toMatchObject({ quiescent: true })
    const answeredAt = Date.now()
    await vi.waitFor(() => expect(exit).toHaveBeenCalledWith(0))
    const wake = host.of('schedule.set').map(c => c.params.schedule).filter(s => s.id === EFFECTS_WAKE).at(-1)
    expect(wake).toMatchObject({ id: EFFECTS_WAKE, action: { kind: 'wake' } })
    const wakeAt = Date.parse(wake.at)
    timeline.push(`- ${at(answeredAt)} \`engine.idle\` → ${JSON.stringify(idle)}；之前 \`schedule.set\` ${EFFECTS_WAKE} 到 ${at(wakeAt)}`)
    // The process is gone: its effects stop, its database and lock are released.
    fiber.dispose()
    fiber = undefined
    await first.runtime.stop()
    const db = new DatabaseSync(join(directory, 'orchestrator.sqlite'), { readOnly: true })
    const row = db.prepare("SELECT due, attempts, error FROM effect WHERE kind = 'codeStep'").get() as { due: number; attempts: number; error: string }
    db.close()
    expect(row).toMatchObject({ attempts: 3, error: expect.stringContaining('switched the worktree') })
    // Three failures took the backoff to 20 s, below codeStep's cap: the wake-up is the retry's own due time.
    expect(wakeAt).toBe(row.due)
    expect(wakeAt - answeredAt).toBeGreaterThan(5000)
    timeline.push(`- 引擎退出后 SQLite 里的 codeStep：attempts=${row.attempts}，due=${at(row.due)}，与唤醒时间相同`)

    // 4. Nothing reaches the engine until the host's timer fires; then the host starts a new one on the same state.
    const before = host.calls.length
    await new Promise(resolve => setTimeout(resolve, Math.max(0, wakeAt - Date.now())))
    expect(host.calls.length).toBe(before)
    expect(host.connections).toBe(1)
    const firedAt = Date.now()
    timeline.push(`- ${at(firedAt)} 唤醒到点：期间宿主没收到任何调用，也没有别的输入；宿主拉起新引擎（同一状态目录）`)
    const attachedSecond = host.attached()
    second = await startRuntime(undefined, { directory })
    fiber = second.ctx.plugin(daily)
    await attachedSecond
    expect(await host.call('schedule.fired', { id: EFFECTS_WAKE, at: wake.at })).toMatchObject({ ok: true })
    const retried = await vi.waitFor(() => {
      const commit = host.of('worktree.commit', 2)[0]
      expect(commit).toBeTruthy()
      return commit!
    }, { timeout: 15_000, interval: 50 })
    expect(retried.error).toBeUndefined()
    expect(retried.at).toBeGreaterThanOrEqual(wakeAt)
    expect(retried.at - wakeAt).toBeLessThan(10_000)
    timeline.push(`- ${at(retried.at)} 新引擎的第 4 次 \`worktree.commit\` 成功（唤醒后 ${((retried.at - wakeAt) / 1000).toFixed(1)}s）`)

    // 5. It goes on to the push, and says it recovered.
    await vi.waitFor(() => expect(second!.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 15_000 })
    await vi.waitFor(() => expect(notices(second!)).toContain('恢复'), { timeout: 5000 })
    // The push follows the commit at once: the card goes from the stuck step's question to the compare page.
    await vi.waitFor(() => expect(host.of('card.update', 2).at(-1)?.params).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') }))
    const updates = host.of('card.update', 2).filter(c => c.params.cardId === 'card-1').map(c => c.params)
    expect(updates.some(c => String(c.question).includes('没做成'))).toBe(false)
    const states = host.of('card.update', 2).filter(c => c.params.cardId === 'card-1').map(c => c.params.state)
    expect(host.of('worktree.publish', 2)).toHaveLength(1)
    expect(second.runtime.code.get(id)?.stuck).toBeUndefined()
    timeline.push('- 新引擎的主 Session 收到「恢复」通知',
      `- 新引擎接着做：卡片 ${states.join(' → ')}，\`worktree.publish\` 一次，任务停在「交还」`)

    const dir = fileURLToPath(new URL('./report/', import.meta.url))
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, 'C-idle-wake.md'), ['# 编码任务在重试退避中，引擎空闲退出后按时重试', '',
      '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-idle-wake.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车（成员 bot，能力 '
        + `${CAPABILITIES.map(c => `\`${c}\``).join('、')}）。宿主拒绝前三次 \`worktree.commit\`，在第三次之后问 \`engine.idle\`；引擎退出后，宿主只在引擎留下的唤醒到点时拉起新引擎，期间没有任何输入。`, '',
      '## 时间线', '', ...timeline, '',
      '## 结论', '',
      '- 引擎退出前把重试的到期时间交给宿主的定时器（日程动作 `wake`，id `effects-wake`），没有它时这次重试要等下一条消息才会发生。',
      '- 新引擎在唤醒时间被拉起，第 4 次提交成功，任务接着推送；卡住时卡片转为 `waiting` 并写明原因，推送后换成 compare 页；主 Session 收到一次「卡住了」，恢复后再收到一次「恢复」。', ''].join('\n'))
  } finally {
    // The engine's connection closes as expected first: a close it did not ask for ends the process (`lifecycle.exit(1)`).
    fiber?.dispose()
    if (second) await second.stop()
    else await first.stop()
    await host.close()
    vi.unstubAllEnvs()
  }
}, 120_000)

