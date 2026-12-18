/**
 * The host refuses a coding task's commit for a state only a person can change (found 2026-12-18: following its project's
 * one-branch-per-change rule, the lead executor made and checked out `alcove/fix/same-site-iframe-embed` in the task's
 * worktree; Alcove refused `worktree.commit` and the engine retried it silently while the card said the task ran). Alcove
 * now answers that refusal with JSON-RPC `-32032` (`sidecar.CodeRefused`), carried unchanged over mesh and through the
 * daily sidecar. A scripted host plays the sidecar and both executors over the real wire, refuses chosen commits with
 * `-32032`, and records every call. `pnpm exec vitest run --config e2e/c.config.ts e2e/c-commit-refused.spec.ts` writes
 * e2e/report/C-commit-refused.md.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const PLAN = '阶段：计划\n目标：同站 iframe 能嵌入\nplaybook：fix\n检查：单元 + e2e\n分支：fix/same-site-iframe-embed\n完成条件：同站页面能嵌入，跨站仍被拒'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`
/** Alcove's words for it (precinct-alcove#466 `worktree.OffBranchError`), for the task branch `branch`. */
const offBranch = (branch: string) => `worktree 被切到了分支 alcove/fix/same-site-iframe-embed，不是任务的分支 ${branch}：它不是接着任务分支往下做的（任务分支的提交 0a1b2c3d 不在它的历史里）。宿主不替它提交或推送；把要留的提交合进 ${branch}，在 worktree 里 git switch ${branch} 后再继续`
const REFUSED = -32032

interface Call { at: number; method: string; params: any; error?: { code: number; message: string } }
interface Script {
  capabilities: string[]
  /** Refuses the n-th `worktree.commit` (1-based) with `-32032`. */
  refuse: (n: number) => boolean
  publish?: (params: any, n: number) => object
  /** `pr.status` answers, in order. */
  status?: object[]
}

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-commit-refused.md'), ['# 编码任务的提交被宿主以 -32032 拒绝', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-commit-refused.spec.ts`：真实引擎 + 真实宿主线协议，脚本宿主扮演 Alcove daily 边车与两个执行者，'
      + '按脚本对指定的 `worktree.commit` 回 JSON-RPC 错误 `-32032`（消息取 Alcove `worktree.OffBranchError` 的写法），记下每个调用。', '',
    ...sections].join('\n') + '\n')
})

/** One engine connection, as the sidecar holds it. */
async function sidecar(h: Host, script: Script) {
  const endpoint = join(h.directory, 'refused.sock')
  const calls: Call[] = []
  const counts: Record<string, number> = {}
  const status = [...script.status ?? []]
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
  const server = createServer(socket => {
    current = socket
    createInterface({ input: socket }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) { pending.get(frame.id)?.(frame); pending.delete(frame.id); return }
      const record: Call = { at: Date.now(), method: frame.method, params: frame.params }
      calls.push(record)
      const respond = (result: object) => { if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'scripted-sidecar', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org', 'chat'],
            capabilities: script.capabilities, executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'task.launch':
          respond({ accepted: true })
          if (p.taskId.endsWith('-owner')) {
            event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.ticketId}`, branch: `alcove/${p.ticketId}`, baseSha: 'base000' })
            event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
          } else {
            event(p.taskId, p.ticketId, { kind: 'started' })
            event(p.taskId, p.ticketId, { kind: 'report', text: '阶段：独立审查 · 结论：PASS\n问题：无', final: true })
          }
          break
        case 'task.input':
          respond({ delivered: true })
          event(p.taskId, p.taskId.replace(/-owner$/, ''), { kind: 'report', text: pass(/^阶段：(\S+)/m.exec(p.text)?.[1] ?? ''), final: true })
          break
        case 'worktree.commit': {
          const n = count('commit')
          if (script.refuse(n)) {
            record.error = { code: REFUSED, message: offBranch(`alcove/${p.worktree}`) }
            send(socket, { id: frame.id, error: record.error })
          } else respond({ committed: true, sha: `c${n}` })
          break
        }
        case 'worktree.restore': respond({ changed: false }); break
        case 'worktree.publish': {
          const n = count('publish')
          respond(script.publish?.(p, n) ?? { ok: true, head: `c${counts.commit}`, remoteBranch: 'fix/same-site-iframe-embed', url: 'https://gitea.example/team/app/compare/main...fix/same-site-iframe-embed' })
          break
        }
        case 'pr.status': respond(status.shift() ?? { state: 'open', checks: [{ name: 'ci', state: 'pending' }], threads: [] }); break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'refused-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  const fired: Record<string, number> = {}
  return {
    calls, call,
    of: (method: string) => calls.filter(c => c.method === method),
    /** The wake-up the task set last, fired as the host's timer would. */
    async fire(taskId: string) {
      const sets = () => calls.filter(c => c.method === 'schedule.set' && c.params.schedule.id === `code-wake:${taskId}`)
      const set = await vi.waitFor(() => {
        expect(sets().length, 'a wake-up was set').toBeGreaterThan(fired[taskId] ?? 0)
        return sets().at(-1)!
      })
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
const reportsOf = (host: { of(method: string): Call[] }, id: string) =>
  host.of('channel.send').map(c => c.params.message).filter(m => String(m.id).startsWith(`code-report:${id}:`))
const route = (h: Host, id: string) => h.runtime.code.get(id)!.history.map(item => `${item.stage}/${item.event}`).join(' → ')

it('组织卡片：主理自己开了分支，提交被拒 → 卡片当场 waiting、带宿主原话、不重试；人经卡片回话 → 交主理 → 再提交成功、审查、推送', async () => {
  const h = await startRuntime()
  // As the daily sidecar declares for a member's bot that takes the organisation's code Issues: `worktree`, not `code`.
  const capabilities = ['task.local', 'schedule', 'tickets', 'worktree']
  const host = await sidecar(h, { capabilities, refuse: n => n === 1 })
  try {
    const started = await host.call('code.start', { goal: '同站 iframe 能嵌入', title: '同站 iframe', direct: true, actor: { source: 'org', id: 'tk-1' },
      cardId: 'card-1', issue: { projectId: 'p1', issueId: 'i1', repo: 'team/app', ticketId: 'tk-1' } })
    const id = started.id as string
    expect(id).toMatch(/^code-/)
    const branch = `alcove/${id}`

    // The refusal: one commit call, the card waiting with the host's words right after it, the main Session told.
    const refused = await vi.waitFor(() => { const [c] = host.of('worktree.commit'); expect(c?.error).toBeTruthy(); return c! }, { timeout: 10_000 })
    const waiting = await vi.waitFor(() => {
      const card = host.of('card.update').find(c => c.params.cardId === 'card-1' && c.params.state === 'waiting')
      expect(card).toBeTruthy()
      return card!
    })
    expect(waiting.params.question).toContain(offBranch(branch))
    expect(waiting.at - refused.at).toBeLessThan(1000)
    await vi.waitFor(() => expect(notices(h).some(n => n.includes('宿主拒绝提交') && n.includes('等你'))).toBe(true))
    const task = h.runtime.code.get(id)!
    expect(task).toMatchObject({ stage: 'fix', held: { reason: `宿主拒绝提交：${offBranch(branch)}` } })
    expect(task.stuck).toBeUndefined()
    // Nothing retries it: the queue empties, no codeStep waits, and no review of the commit that was not made was launched.
    await vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]))
    await new Promise(resolve => setTimeout(resolve, 1500))
    expect(host.of('worktree.commit')).toHaveLength(1)
    expect(host.of('task.launch')).toHaveLength(1)

    // The person answers on the card (the Ticket's input): the lead gets the host's words with theirs, and commits again.
    const inputsBefore = host.of('task.input').length
    expect(await host.call('code.input', { cardId: 'card-1', text: '我在终端里把提交合回任务分支、切回去了，接着做' })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('handback'), { timeout: 10_000 })
    const answer = host.of('task.input').slice(inputsBefore)[0]!.params.text as string
    expect(answer).toMatch(/^阶段：修正/)
    expect(answer).toContain(`宿主拒绝了提交：${offBranch(branch)}`)
    expect(answer).toContain('切回去了，接着做')
    const commits = host.of('worktree.commit')
    expect(commits.slice(1).every(c => !c.error)).toBe(true)
    expect(host.of('worktree.publish')).toHaveLength(1)
    // The review round dropped with the refused commit is not counted: the one that ran is the first.
    expect(host.of('task.launch').map(c => c.params.taskId)).toEqual([`${id}-owner`, `${id}-review-1`])
    expect(h.runtime.code.get(id)!.rounds.reviews).toBe(1)
    const states = await vi.waitFor(() => {
      const list = host.of('card.update').filter(c => c.params.cardId === 'card-1').map(c => c.params)
      expect(list.at(-1)).toMatchObject({ state: 'waiting', question: expect.stringContaining('compare') })
      return list.map(c => c.state)
    })
    expect(h.runtime.code.get(id)!.held).toBeUndefined()

    // The briefs: the plan's launch comes before the branch is named, every later turn names it; the reviewer stays put.
    const [plan, review] = host.of('task.launch').map(c => c.params.prompt as string)
    const implement = host.of('task.input')[0]!.params.text as string
    expect(plan).toContain('本地分支固定是 Alcove 建的任务分支（worktree 现在检出的那条）：只在它上面改和提交，不新建、不切换、不删除分支，不分离 HEAD；项目规范要求每个改动单独开分支时，这条任务分支就是那条分支')
    expect(plan).toContain('它只是 Alcove 推送用的远端名，本地不建这个名字的分支')
    expect(implement).toContain(`约束：本地分支固定是 ${branch}：只在它上面改和提交，不新建、不切换、不删除分支，不分离 HEAD；项目规范要求每个改动单独开分支时，这条任务分支就是那条分支。`)
    expect(answer).toContain(`本地分支固定是 ${branch}`)
    expect(review).toContain('只读：不改文件、不提交、不推送、不切换分支。')

    const delivery = host.calls.filter(c => ['worktree.commit', 'worktree.restore', 'worktree.publish', 'task.launch', 'task.input'].includes(c.method))
      .map(c => c.error ? `${c.method}（${c.error.code}）` : c.method)
    sections.push('## 组织卡片（成员 bot，能力 `worktree`）：实现后的提交被拒', '',
      `- 宿主声明 ${capabilities.map(c => `\`${c}\``).join('、')}；卡片 card-1 的 \`code.start\`（direct，带 Issue i1），任务 ${id}，任务分支 \`${branch}\`。`,
      `- 第 1 次 \`worktree.commit\` 回 \`${REFUSED}\`：「${offBranch(branch)}」。`,
      `- ${waiting.at - refused.at} ms 后 \`card.update\` card-1 → \`waiting\`：「${waiting.params.question}」。主 Session 收到注入的「编码任务 … 停在「修正」（等你）」。`,
      `- 不重试：没有排着的 codeStep，等 1.5 s 仍只有 1 次提交；审查没有开（\`task.launch\` 只有主理那一次），任务停在「修正」，队列为空。`,
      `- 人经 \`code.input\`（cardId）回话后交给主理（「阶段：修正」，带宿主原话和人的话），之后的提交都成功：${commits.slice(1).map(c => `\`${c.method}\``).join('、')}。`,
      `- 调用顺序：${delivery.join(' → ')}；随被拒提交一起丢掉的那轮审查不计数，真正跑的审查是 \`${id}-review-1\`。`,
      `- 历史：${route(h, id)}；卡片 ${[...new Set(states)].join(' → ')}，停在「交还」等 compare 页开 PR。`,
      '- 简报：计划（拉起时宿主还没给分支名）写「本地分支固定是 Alcove 建的任务分支（worktree 现在检出的那条）…」并说明「分支：」只是推送用的远端名、本地不建；'
        + `实现与修正的每一轮写「约束：本地分支固定是 \`${branch}\`：只在它上面改和提交，不新建、不切换、不删除分支，不分离 HEAD；项目规范要求每个改动单独开分支时，这条任务分支就是那条分支。」；审查者写「不切换分支」。`, '')
  } finally { await host.stop(); await h.stop() }
})

it('对话里的任务：交付前的提交被拒、推送回 off_branch、跟进修复的提交被拒，各自当场停下；人回话后照常走完到合并', async () => {
  const h = await startRuntime()
  const commitRefusals = [2, 5]
  const host = await sidecar(h, {
    capabilities: ['task.local', 'schedule', 'code'],
    refuse: n => commitRefusals.includes(n),
    publish: (p, n) => n === 1 ? { ok: false, reason: 'off_branch', detail: offBranch(`alcove/${p.worktree}`) }
      : p.update ? { ok: true, head: 'c6', remoteBranch: 'fix/same-site-iframe-embed' }
      : { ok: true, head: 'c4', remoteBranch: 'fix/same-site-iframe-embed', url: 'https://github.com/acme/w/pull/11', number: 11 },
    status: [
      { state: 'open', url: 'https://github.com/acme/w/pull/11', head: 'c4', checks: [{ name: 'ci', state: 'success' }], threads: [{ id: 'r1', author: 'bob', body: '跨站的拒绝也加个用例' }] },
      { state: 'merged', url: 'https://github.com/acme/w/pull/11', head: 'c6', checks: [], threads: [] },
    ],
  })
  try {
    h.runtime.receive({ id: 'req-1', source: 'chat', threads: [{ source: 'chat', id: 't1' }], actor: { source: 'chat', id: 'alice' }, human: true,
      at: new Date().toISOString(), text: '直接做：同站 iframe 能嵌入', channel: { source: 'chat', thread: 't1', address: {} }, meta: {} } as never)
    await h.runtime.idle()
    await vi.waitFor(() => expect(h.tools.get(h.runtime.masterId)?.has('code_task')).toBe(true))
    const { started } = await h.runTool(h.runtime.masterId, 'code_task', { op: 'start', trigger_id: 'req-1', goal: '同站 iframe 能嵌入', direct: true }) as any
    const id = started.id as string
    const branch = `alcove/${id}`
    const held = (stage: string) => vi.waitFor(() => {
      const task = h.runtime.code.get(id)!
      expect(task.held && task.stage === stage).toBe(true)
      return task
    }, { timeout: 10_000 })
    const heard = (text: string) => vi.waitFor(() => {
      const report = reportsOf(host, id).find(m => m.text.includes(text))
      expect(report).toBeTruthy()
      return report!.text as string
    })
    const lines: string[] = []

    // 交付: the review passed and the commit before the push is refused; no push, held in 修正 for the lead.
    const atDeliver = await held('fix')
    expect(host.of('worktree.commit').map(c => !!c.error)).toEqual([false, true])
    expect(host.of('worktree.publish')).toHaveLength(0)
    await vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]))
    const deliverReport = await heard('宿主拒绝提交')
    expect(deliverReport).toContain('停在「修正」')
    expect(deliverReport).toContain(offBranch(branch))
    lines.push(`- 交付前（审查 PASS 后）第 2 次提交被拒：没有推送，任务 ${route(h, id).split(' → ').slice(-2).join(' → ')}，停在「修正」；对话收到：「${deliverReport.split('\n').slice(0, 2).join(' / ')}」。`)
    expect(atDeliver.held!.reason).toContain(offBranch(branch))
    expect(await h.runTool(h.runtime.masterId, 'code_task', { op: 'input', id, text: '已经切回任务分支了，接着推' })).toMatchObject({ delivered: true })

    // The lead's pass commits again, a new review, then the push: the host answers off_branch, the existing refusal holds.
    await held('deliver')
    expect(h.runtime.code.get(id)!.held!.reason).toContain(offBranch(branch))
    expect(host.of('worktree.publish')).toHaveLength(1)
    lines.push(`- 人回话后主理再交、提交成功、再审一轮，推送回 \`off_branch\`：照旧的 publish_refused 当场停在「交付」，原因是宿主的 detail；人说再推（\`retry\`）后推送成功开 PR。`)
    expect(await h.runTool(h.runtime.masterId, 'code_task', { op: 'retry', id })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('follow'), { timeout: 10_000 })

    // 跟进: a review comment, the lead's fix, and its commit is refused: no push of it, held in 跟进修复.
    await host.fire(id)
    await held('follow_fix')
    expect(host.of('worktree.commit').map(c => !!c.error)).toEqual([false, true, false, false, true])
    expect(host.of('worktree.publish')).toHaveLength(2)
    await vi.waitFor(() => expect([h.runtime.code.get(id)!.queue, h.runtime.effects.pending('codeStep', id)]).toEqual([[], false]))
    const followReport = await heard('停在「跟进修复」')
    expect(followReport).toContain(offBranch(branch))
    lines.push(`- 跟进：评审意见交主理修，修完第 5 次提交被拒：没有 \`publish_update\`，停在「跟进修复」，对话收到「停在「跟进修复」」与宿主原话。`)
    const inputsBefore = host.of('task.input').length
    expect(await h.runTool(h.runtime.masterId, 'code_task', { op: 'input', id, text: '切回来了，再交一次' })).toMatchObject({ delivered: true })
    await vi.waitFor(() => expect(host.of('worktree.publish')).toHaveLength(3), { timeout: 10_000 })
    expect(host.of('worktree.publish')[2]!.params).toMatchObject({ update: true })
    const followAnswer = host.of('task.input').slice(inputsBefore)[0]!.params.text as string
    expect(followAnswer).toMatch(/^阶段：跟进修复/)
    expect(followAnswer).toContain('宿主拒绝了提交')

    // Merged: the task ends.
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.stage).toBe('follow'))
    await host.fire(id)
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.ended?.outcome).toBe('merged'), { timeout: 10_000 })
    expect(host.of('worktree.commit').filter(c => c.error)).toHaveLength(commitRefusals.length)
    expect(host.calls.some(c => c.method.includes('merge'))).toBe(false)
    lines.push(`- 人回话后交主理（「阶段：跟进修复」，带宿主原话），提交成功、\`publish_update\` 推到同一分支；PR 合并，任务结束（merged）。`,
      `- 提交共 ${host.of('worktree.commit').length} 次，被拒的第 ${commitRefusals.join('、')} 次各只调了一次；推送 ${host.of('worktree.publish').length} 次。`,
      `- 历史：${route(h, id)}。`)
    sections.push('## 对话里的任务（能力 `code`）：交付前与跟进修复的提交被拒、推送回 off_branch', '', ...lines, '')
  } finally { await host.stop(); await h.stop() }
})
