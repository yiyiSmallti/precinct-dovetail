/**
 * A code Issue's first attempt fails at launch (found 2026-12-18: the org repository's `git fetch` had no credential). The
 * member's bot ran the Issue as a coding card; the host refused the lead's launch with git's words, the card said only
 * `failed`, the daily sidecar made up "的任务结束了，没有交付", and the organisation's Index recorded a `failed` report,
 * which Cloister answers by handing the Issue back unassigned (SPEC 3.7, services/project projection.ts). Now the card
 * carries the host's reason (a remote's token taken out), the sidecar reports the Ticket `blocked` with it, and the Index
 * keeps the Ticket open for a retry: the replicated row Cloister reads says `blocked`, not `failed`.
 *
 * Two runs of the real engine over the real host wire, a scripted host playing the daily sidecar:
 *  - the member's bot (capability `worktree`): `code.start` of an Issue card, the lead's launch refused both ways the host
 *    may refuse it (accepted, then a `failed` event, as HOST-INTERFACE 4.2 says for a failed fetch; or `accepted: false`);
 *  - the organisation's Index (`task.project`, replicated): a project Ticket whose host task reports what the daily
 *    sidecar now sends for that card, against the `failed` event it sent before;
 *  - the organisation's Index again, its host refusing an Issue's `task.launch` on the spot (`accepted: false`) with the
 *    words the daily sidecar's orgcode.launch, the cloister plugin and Alcove use: the Ticket is blocked with them, and a
 *    retry after the cause is fixed runs.
 * `pnpm exec vitest run --config e2e/c.config.ts e2e/c-launch-refused.spec.ts` writes e2e/report/C-launch-refused.md.
 *
 * Ways this could pass while the product is wrong:
 *  - the card shows the reason but the token too: every frame the engine sends must be free of it, with `***@` in its place;
 *  - only one refusal path carries the reason: both cards must;
 *  - the Index records the blocked report but ends the Ticket or its assignment: the Ticket must stay live and retryable,
 *    and a retry must launch a new assignment;
 *  - the replicated row differs from the in-memory one: the check reads the `ticket` row the host was asked to replicate;
 *  - a launch refused on the spot still reports `failed`, or shows as queued on the panel though it waits for the person:
 *    each of the three refusals must replicate `blocked` with its reason (token taken out) and project to `waiting`.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import type { LoggedChange } from '../src/app/replica.ts'
import * as daily from '../src/sources/daily.ts'
import { ticketPanelState } from '../src/app/ticket-projection.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const TOKEN = 'tok-0123456789abcdef'
/** Alcove's words for a fetch without the member's credential (worktree.RemoteBase), the remote written with a token. */
const FETCH = `git fetch 失败：fatal: Authentication failed for 'https://lss:${TOKEN}@gitea.example/acme/app.git/'`
const SHOWN = `git fetch 失败：fatal: Authentication failed for 'https://***@gitea.example/acme/app.git/'`

interface Call { at: number; method: string; params: any }
const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-launch-refused.md'), ['# 代码 Issue 第一次拉起失败：留着负责人、带真实原因、能重试', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-launch-refused.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车，'
      + '按脚本拒绝主理的拉起（原因取 Alcove `worktree.RemoteBase` 的写法，远端地址里带令牌），记下引擎发出的每个调用和要复制的行。', '',
    ...sections].join('\n') + '\n')
})

/** The daily sidecar as one engine connection sees it. */
async function sidecar(h: Host, hello: object, launch: (params: any, event: (body: object) => void) => object) {
  const endpoint = join(h.directory, 'launch.sock')
  const calls: Call[] = []
  const replicated: LoggedChange[] = []
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, events = 0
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
      calls.push({ at: Date.now(), method: frame.method, params: frame.params })
      const respond = (result: object) => { if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello': respond({ host: { name: 'scripted-sidecar', version: '1' }, now: new Date().toISOString(), ...hello }); break
        case 'task.launch':
          respond(launch(p, body => setTimeout(() => { void call('task.update', { taskId: p.taskId, ticketId: p.ticketId, event: { id: `ev-${++events}`, ...body } }) }, 5)))
          break
        case 'replica.push': replicated.push(...p.changes); respond({ ok: true }); break
        case 'replica.log.pull': respond({ events: [], length: 0 }); break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'launch-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  return {
    calls, call, replicated,
    of: (method: string) => calls.filter(c => c.method === method),
    /** The last replicated row of ticket `id`, parsed as Cloister's projection parses it (`row.value`, JSON text). */
    row: (id: string) => {
      const value = replicated.filter(c => c.table === 'ticket' && c.pk.id === id).at(-1)?.row?.value
      return typeof value === 'string' ? JSON.parse(value) : value as any
    },
    async stop() {
      fiber.dispose()
      current?.destroy()
      await new Promise<void>(resolve => server.close(() => resolve()))
      vi.unstubAllEnvs()
    },
  }
}

it('成员的 bot：组织 Issue 的编码卡片，主理拉起被宿主拒绝（两种拒法）→ 卡片 failed，带宿主原话，远端地址里的令牌去掉', async () => {
  const h = await startRuntime()
  // As the daily sidecar declares for a member's bot that takes the organisation's code Issues.
  const capabilities = ['task.local', 'schedule', 'tickets', 'worktree']
  const host = await sidecar(h, { mode: 'org', trustedSources: ['org', 'chat'], capabilities,
    executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }] },
  (p, event) => {
    if (!String(p.taskId).endsWith('-owner')) return { accepted: true }
    // card-1: taken, then the fetch fails (HOST-INTERFACE 4.2); card-2: refused outright.
    if (p.cardId === 'card-1') { event({ kind: 'failed', reason: FETCH }); return { accepted: true } }
    return { accepted: false, reason: FETCH }
  })
  try {
    const lines: string[] = []
    for (const [card, how] of [['card-1', '先接下、再以 `failed` 事件说明'], ['card-2', '`accepted: false` 带原因']] as const) {
      const started = await host.call('code.start', { goal: '首页标题改成 Hello', title: '首页标题', direct: true, actor: { source: 'org', id: `tk-${card}` },
        cardId: card, issue: { projectId: 'p1', issueId: `i-${card}`, repo: 'acme/app', ticketId: `tk-${card}` } })
      const id = started.id as string
      const failed = await vi.waitFor(() => {
        const update = host.of('card.update').find(c => c.params.cardId === card && c.params.state === 'failed')
        expect(update).toBeTruthy()
        return update!
      }, { timeout: 10_000 })
      expect(failed.params.question).toBe(SHOWN)
      expect(h.runtime.code.get(id)!.ended).toMatchObject({ outcome: 'refused', reason: SHOWN })
      lines.push(`- ${card}（${how}）：任务 ${id} 结束为 refused；\`card.update\` ${card} → \`failed\`，question「${failed.params.question}」。`)
    }
    // Nothing the engine sent carries the token: not the cards, not what the person is told, not a replicated row.
    expect(JSON.stringify(host.calls)).not.toContain(TOKEN)
    expect(JSON.stringify(host.calls)).toContain('https://***@gitea.example')
    sections.push('## 成员的 bot：编码卡片的主理拉起被拒', '',
      `- 宿主声明 ${capabilities.map(c => `\`${c}\``).join('、')}；两张卡片各一个 \`code.start\`（direct，带 Issue），宿主给的原因是「${FETCH.replace(TOKEN, '<令牌>')}」。`,
      ...lines,
      `- 引擎发给宿主的 ${host.calls.length} 个调用里都没有令牌，地址写成 \`https://***@gitea.example/…\`。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('组织的 Index：Issue 的 Ticket 收到这张卡片失败的回报 → blocked、带原因、Ticket 不结束、能重试；对照旧的 failed 事件', async () => {
  const h = await startRuntime()
  const launches: string[] = []
  const host = await sidecar(h, { mode: 'org', capabilities: ['task.project'], trustedSources: ['org'], replica: { origin: 'device' } },
    p => { launches.push(p.taskId); return { accepted: true } })
  try {
    expect(await host.call('replica.apply', { changes: [], done: true })).toMatchObject({ applied: 0 })
    const ticketOf = async (issue: string) => {
      const trigger = { id: `project-${issue}`, source: 'org', threads: [{ source: 'org', id: `issue:${issue}` }],
        actor: { source: 'project', id: 'owner' }, human: true, addressed: 'direct', text: `Issue ${issue}：首页标题改成 Hello`,
        at: new Date().toISOString(), review: true, deliverable: 'code', repo: 'acme/app',
        meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'p1', issue_id: issue, generation: 1 } }
      expect(await host.call('source.deliver', { trigger })).toMatchObject({ accepted: true })
      await h.runtime.pump()
      const accepted = await h.route({ kind: 'accept', trigger_id: trigger.id, title: trigger.text, worktree_name: `fix-home-${issue}`, acknowledgement: '收到',
        plan: '步骤：改首页标题\n验证：打开首页看到 Hello' })
      const id = (accepted.ticket as { ticket_id: string }).ticket_id
      // The assignee starts it (Cloister's 开工 reaches the engine as plan.update start, ADR 0008).
      expect(await host.call('plan.update', { id, change: { kind: 'start' } })).toMatchObject({ applied: true })
      await vi.waitFor(() => expect(h.runtime.store.tickets.get(id)?.assignments.at(-1)?.state).toBe('running'))
      return id
    }
    const report = (id: string) => h.runtime.store.tickets.get(id)!.assignments.at(-1)!.report

    // What the daily sidecar now sends when the member's card failed at launch.
    const blocked = await ticketOf('i1')
    const first = h.runtime.store.tickets.get(blocked)!.assignments.at(-1)!.id
    expect(await host.call('task.update', { taskId: first, ticketId: blocked,
      event: { id: `${first}:end`, kind: 'report', text: SHOWN, final: false, state: 'blocked' } })).toMatchObject({ ok: true })
    await vi.waitFor(() => expect(report(blocked)).toMatchObject({ state: 'blocked', summary: SHOWN }))
    const row = await vi.waitFor(() => {
      const r = host.row(blocked)
      expect(r?.assignments?.at(-1)?.report?.state).toBe('blocked')
      return r
    })
    expect(row.assignments.at(-1).report.summary).toBe(SHOWN)
    expect(row.ended).toBeUndefined()
    expect(h.runtime.store.tickets.get(blocked)!.ended).toBeUndefined()

    // The person retries (the Index's retry, or a new dispatch from the board): a new assignment is launched on the host.
    const retried = await h.runTool(h.runtime.masterId, 'orchestrator_ticket_retry', { ticket_id: blocked })
    expect(retried.refused).toBeUndefined()
    await vi.waitFor(() => expect(launches.filter(id => id !== first && h.runtime.store.tickets.get(blocked)!.assignments.some(a => a.id === id))).toHaveLength(1))
    const second = h.runtime.store.tickets.get(blocked)!.assignments.at(-1)!.id

    // Against what it sent before: a failed event, the report Cloister hands the Issue back unassigned for.
    const failed = await ticketOf('i2')
    const old = h.runtime.store.tickets.get(failed)!.assignments.at(-1)!.id
    expect(await host.call('task.update', { taskId: old, ticketId: failed,
      event: { id: `${old}:end`, kind: 'failed', reason: '「阿桂」的任务结束了，没有交付' } })).toMatchObject({ ok: true })
    await vi.waitFor(() => expect(host.row(failed)?.assignments?.at(-1)?.report?.state).toBe('failed'))

    sections.push('## 组织的 Index：Issue 的 Ticket 收到回报', '',
      `- 宿主声明 \`task.project\`、复制 bot 工作区；Issue i1 的派单接下后 Ticket ${blocked} 的任务 ${first} 在跑。`,
      `- daily 边车现在为拉起失败的卡片发 \`report\`（state \`blocked\`，final false）：引擎记成 blocked，summary「${row.assignments.at(-1).report.summary}」；`
        + '要复制的 `ticket` 行（连廊的 projection 读它）最后一个任务的回报是 `blocked`，Ticket 没有结束。连廊对 blocked 回报把 Issue 记成「受阻」并带上这段原因，负责人不变（`failed`、`dropped` 才退回待分派）。',
      `- 人要求重试（\`orchestrator_ticket_retry\`）后，宿主收到新任务 ${second} 的 \`task.launch\`。`,
      `- 对照：以前发的 \`failed\` 事件（「「阿桂」的任务结束了，没有交付」）让 Ticket ${failed} 复制出去的回报是 \`failed\`，连廊据此把 Issue 退回待分派。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('组织的 Index：宿主当场拒绝 Issue 的 task.launch（三种来源）→ blocked、带原因、令牌去掉、面板是等人；修好后重试能跑', async () => {
  const h = await startRuntime()
  // The words each refuser uses (the daily sidecar's orgcode.launch, the cloister plugin, Alcove through the sidecar).
  const refusals: Record<string, [string, string]> = {
    i1: ['daily 边车 orgcode.launch（仓库不符合 bot 的规则）', '「阿桂」只接仓库符合 gxqt* 的代码 Issue，这个 Issue 的仓库是 acme/app'],
    i2: ['连廊插件（没有代码工作区）', '仓库 acme/app 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区'],
    i3: ['宿主的其它拒绝（原话里带远端地址和令牌）', `Alcove 没有开始这个任务：${FETCH}`],
  }
  const fixed = new Set<string>(), launches: { issue: string; taskId: string; accepted: boolean }[] = []
  const host = await sidecar(h, { mode: 'org', capabilities: ['task.project'], trustedSources: ['org'], replica: { origin: 'device' } }, p => {
    const issue = String(p.triggerId).replace(/^project-/, '')
    const accepted = fixed.has(issue) || !refusals[issue]
    launches.push({ issue, taskId: p.taskId, accepted })
    return accepted ? { accepted: true } : { accepted: false, reason: refusals[issue]![1] }
  })
  try {
    expect(await host.call('replica.apply', { changes: [], done: true })).toMatchObject({ applied: 0 })
    const lines: string[] = []
    const tickets: Record<string, string> = {}
    for (const [issue, [who, reason]] of Object.entries(refusals)) {
      const trigger = { id: `project-${issue}`, source: 'org', threads: [{ source: 'org', id: `issue:${issue}` }],
        actor: { source: 'project', id: 'owner' }, human: true, addressed: 'direct', text: `Issue ${issue}：首页标题改成 Hello`,
        at: new Date().toISOString(), review: true, deliverable: 'code', repo: 'acme/app',
        meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'p1', issue_id: issue, generation: 1 } }
      expect(await host.call('source.deliver', { trigger })).toMatchObject({ accepted: true })
      await h.runtime.pump()
      const accepted = await h.route({ kind: 'accept', trigger_id: trigger.id, title: trigger.text, worktree_name: `fix-home-${issue}`, acknowledgement: '收到',
        plan: '步骤：改首页标题\n验证：打开首页看到 Hello' })
      const id = tickets[issue] = (accepted.ticket as { ticket_id: string }).ticket_id
      expect(await host.call('plan.update', { id, change: { kind: 'start' } })).toMatchObject({ applied: true })
      const shown = `The host did not start the task: ${reason.replace(`lss:${TOKEN}@`, '***@')}`
      const row = await vi.waitFor(() => {
        const r = host.row(id)
        expect(r?.assignments?.at(-1)?.report).toMatchObject({ state: 'blocked', summary: shown })
        return r
      }, { timeout: 10_000 })
      const ticket = h.runtime.store.tickets.get(id)!
      expect(row.ended).toBeUndefined()
      expect(ticket.ended).toBeUndefined()
      expect(ticket.assignments.at(-1)!.state).toBe('pending')
      expect(ticketPanelState(ticket)).toBe('waiting')
      lines.push(`- ${issue}，${who}：\`task.launch\` 回 \`accepted: false\`；复制出去的 \`ticket\` 行最后一个任务的回报是 \`${row.assignments.at(-1).report.state}\`，`
        + `summary「${row.assignments.at(-1).report.summary}」；Ticket 没有结束，派单留在 pending，面板状态 \`${ticketPanelState(ticket)}\`。`)
    }
    expect(JSON.stringify(host.calls)).not.toContain(TOKEN)
    expect(JSON.stringify(host.replicated)).not.toContain(TOKEN)

    // The member sets up the code workspace the cloister plugin asked for, and retries: the host takes the new launch.
    fixed.add('i2')
    const retried = await h.runTool(h.runtime.masterId, 'orchestrator_ticket_retry', { ticket_id: tickets.i2 })
    expect(retried.refused).toBeUndefined()
    await vi.waitFor(() => expect(h.runtime.store.tickets.get(tickets.i2!)!.assignments.at(-1)!.state).toBe('running'))
    const relaunch = launches.filter(l => l.issue === 'i2')
    expect(relaunch.map(l => l.accepted)).toEqual([false, true])

    sections.push('## 组织的 Index：宿主当场拒绝 Issue 的派单', '',
      '- 宿主声明 `task.project`、复制 bot 工作区；三个 Issue 各自开工后，宿主对 `task.launch` 当场回 `accepted: false`，原因取三处拒绝的原话。',
      ...lines,
      `- 引擎发给宿主的调用和复制出去的行里都没有令牌。`,
      `- i2 在连廊设置里设好代码工作区后人要求重试（\`orchestrator_ticket_retry\`）：宿主接下新任务 ${relaunch.at(-1)!.taskId}，派单在跑。`, '')
  } finally { await host.stop(); await h.stop() }
})
