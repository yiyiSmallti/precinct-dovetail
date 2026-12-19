/**
 * An organisation Issue a member's bot takes, end to end (found 2026-12-18 with 阿桂, the member bot gxqt-dev):
 *   1. its receipt, plan and outcome went to the person's Index chat, the plan as 「Index · 通知」;
 *   2. its title became the model's English label on the ticket, the card and the plan;
 *   3. 阿桂 had no code_task, so its held coding task (code-e30e3e5d, the review executor got a gateway 401) could not take the
 *      person's answer: the reply that named the task opened a new ticket (caa6700f, earlier 49f56f9a), and a message about a
 *      running card asked them to pick a workspace for a new one. An answer that surely is the task's (it names it, or answers
 *      on its card) goes to it; any other message, while a task waits too, is still the model's to read.
 * The engine half runs the real Runtime: the organisation's Index routes the Issue, and 阿桂's engine, behind a scripted host
 * that says hello as the daily sidecar does for a member's bot (capability `worktree`, the person's conversation on), runs a
 * card's coding task while the person talks to 阿桂. The host half is the daily sidecar's Go test TestOrgIssueNoticesOnBot,
 * run from here: the real sidecar with a scripted Alcove and engines, writing what Alcove was shown. `pnpm exec vitest run
 * --config e2e/c.config.ts e2e/c-org-issue-bot.spec.ts` writes e2e/report/C-org-issue-bot.md.
 */
import { execFile } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer, type Socket } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import { afterAll, expect, it, vi } from 'vitest'
import { ticketChanged } from '../src/app/ticket-projection.ts'
import { key } from '../src/core/index.ts'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const ISSUE_TITLE = '修复导航栏在窄屏下不能折叠的问题'
const LABEL = 'Fix navbar collapse on narrow screens'
const PLAN = '阶段：计划\n目标：窄屏下导航栏能折叠\nplaybook：fix\n检查：单元 + e2e\n分支：fix/navbar-collapse\n完成条件：窄屏下能折叠、宽屏不变'
const pass = (stage: string) => `阶段：${stage} · 结论：PASS\n改了什么：改好了\n证据：go test ./... 通过`
const OWNER = { source: 'chat', id: 'owner', name: '我' }

interface Call { at: number; method: string; params: any }

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'C-org-issue-bot.md'), ['# 成员 bot 接组织 Issue：通知归 bot、原标题、对话里的话交给卡片的任务', '',
    '`pnpm exec vitest run --config e2e/c.config.ts e2e/c-org-issue-bot.spec.ts`。引擎一半是真实 Runtime：组织 Index 路由 Issue；'
      + '阿桂的引擎接在脚本宿主上，宿主按 daily 边车给成员 bot 的样子握手（能力 `worktree`、主人的对话开着），跑一张卡片的编码任务，主人同时跟阿桂说话。'
      + '宿主一半是从这里跑的 daily 边车 Go 测试 `TestOrgIssueNoticesOnBot`：真实边车 + 脚本 Alcove 与脚本引擎，写下 Alcove 被要求显示的每一条。', '',
    ...sections].join('\n') + '\n')
})

it('组织 Index：模型给了英文标签，工单（之后的卡片和方案）仍用 Issue 原标题，标签留作范围', async () => {
  const h = await startRuntime()
  try {
    const settings = h.runtime.store.settings()
    h.runtime.store.saveSettings({ ...settings, policy: { ...settings.policy, sources: { ...settings.policy.sources, org: { allowed: [{ id: 'creator' }] } } } })
    h.runtime.setHostExecutors([{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'code', label: '编码（组织）', kind: 'bot' },
      { id: 'bot:gxqt-dev', label: '阿桂', kind: 'bot', repos: ['gxqt*'] }, { id: 'cloud-sandbox', label: '云沙盒', kind: 'cloud-sandbox' }], 'device')
    h.runtime.receive({ id: 'iss-1', source: 'org', threads: [{ source: 'org', id: 'issue:i1' }], actor: { source: 'org', id: 'creator' }, human: true,
      addressed: 'direct', text: ISSUE_TITLE, at: new Date().toISOString(), deliverable: 'code',
      meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'p1', issue_id: 'i1', generation: 1, title: ISSUE_TITLE, repo: 'acme/gxqt-web' } } as never)
    await h.runtime.pump()
    const routed = await h.route({ kind: 'accept', trigger_id: 'iss-1', title: LABEL, worktree_name: 'fix-navbar', acknowledgement: '收到，修导航栏折叠。',
      plan: '1. 窄屏下导航栏改为可折叠\n2. 跑 e2e 验证' })
    const ticket = h.runtime.store.tickets.get((routed.ticket as { ticket_id: string }).ticket_id)!
    expect(ticket.title).toBe(ISSUE_TITLE)
    expect(ticket.mandate.scope).toBe(LABEL)
    expect(ticket.executor).toBe('bot:gxqt-dev')
    const changed = ticketChanged(ticket)
    expect(changed).toMatchObject({ title: ISSUE_TITLE, state: 'awaiting_start', executor: 'bot:gxqt-dev' })
    expect(changed.startPlan).toContain('执行者：阿桂（bot:gxqt-dev')
    sections.push('## 1. 原标题（引擎）', '',
      `- 组织 Index 收到 \`issue.assigned\`，meta.title「${ISSUE_TITLE}」，仓库 acme/gxqt-web；主 Session 的 \`orchestrator_route\` accept 写了英文标签「${LABEL}」。`,
      `- 工单 ${ticket.id}：title「${ticket.title}」，mandate.scope「${ticket.mandate.scope}」，executor \`${ticket.executor}\`（按仓库钉给阿桂）。`,
      `- 宿主收到的 \`ticket.changed\`：title「${changed.title}」，state \`${changed.state}\`；startPlan 末行「${changed.startPlan!.split('\n').at(-1)}」。`
        + '边车拿这个标题建卡（`cards.create` Title）、写方案卡，所以卡片和方案都是原标题。', '')
  } finally { await h.stop() }
})

/** 阿桂's engine connection, as the daily sidecar holds it for a member's bot taking the organisation's code Issues. */
async function memberBot(h: Host, failReview: (n: number) => boolean, silent: (cardId: string) => boolean) {
  const endpoint = join(h.directory, 'member.sock')
  const calls: Call[] = []
  const pending = new Map<number, (frame: any) => void>()
  let current: Socket | undefined, sequence = 0, events = 0, reviews = 0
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
      calls.push({ at: Date.now(), method: frame.method, params: frame.params })
      const respond = (result: object) => { if (frame.id !== undefined) send(socket, { id: frame.id, result }) }
      const p = frame.params
      switch (frame.method) {
        case 'host.hello':
          // As engine.go says hello to a bot's engine: the person's own conversation, `worktree` without `code` (IssuesOnly).
          respond({ host: { name: 'alcove-daily', version: '0.1.0-alpha.48' }, mode: 'personal', now: new Date().toISOString(), owner: OWNER,
            trustedSources: ['org', 'wecom', 'schedule', 'lark'], confirmSources: ['chat'], conversation: true,
            capabilities: ['task.local', 'schedule', 'tickets', 'worktree'],
            executors: [{ id: 'claude-code', label: 'Claude Code', kind: 'claude-code' }, { id: 'codex', label: 'Codex', kind: 'codex' }] })
          break
        case 'task.launch':
          respond({ accepted: true })
          if (p.taskId.endsWith('-owner')) {
            if (silent(p.cardId)) { event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.ticketId}`, branch: `alcove/${p.ticketId}`, baseSha: 'base000' }); break }
            event(p.taskId, p.ticketId, { kind: 'started', workspaceId: 'ws-1', worktreePath: `/w/${p.ticketId}`, branch: `alcove/${p.ticketId}`, baseSha: 'base000' })
            event(p.taskId, p.ticketId, { kind: 'report', text: PLAN, final: true })
          } else if (failReview(++reviews)) {
            // As the live one did: the review executor's gateway refused it.
            event(p.taskId, p.ticketId, { kind: 'failed', reason: 'gateway 401 Unauthorized' })
          } else {
            event(p.taskId, p.ticketId, { kind: 'started' })
            event(p.taskId, p.ticketId, { kind: 'report', text: '阶段：独立审查 · 结论：PASS\n问题：无', final: true })
          }
          break
        case 'task.input':
          respond({ delivered: true })
          event(p.taskId, p.taskId.replace(/-owner$/, ''), { kind: 'report', text: pass(/^阶段：(\S+)/m.exec(p.text)?.[1] ?? ''), final: true })
          break
        case 'worktree.commit': respond({ committed: true, sha: `c${calls.length}` }); break
        case 'worktree.restore': respond({ changed: false }); break
        case 'worktree.publish': respond({ ok: true, head: 'c9', remoteBranch: 'fix/navbar-collapse', url: 'https://gitea.example/acme/gxqt-web/compare/main...fix/navbar-collapse' }); break
        case 'pr.status': respond({ state: 'open', checks: [], threads: [] }); break
        case 'channel.send': respond({ status: 'sent' }); break
        default: respond({ ok: true })
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'member-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  let inputs = 0
  return {
    calls, call,
    of: (method: string) => calls.filter(c => c.method === method),
    /** The person types in 阿桂's conversation, as host.go Input hands it to the engine. */
    async say(text: string) {
      const id = `in-${++inputs}`
      const trigger = { id: `chat-${id}`, source: 'chat', threads: [{ source: 'chat', id: 'main' }], actor: OWNER, human: true, addressed: 'direct',
        at: new Date().toISOString(), text, channel: { source: 'chat', thread: 'main', address: { view: 'daily' } }, meta: { inputId: id } }
      expect(await call('source.deliver', { trigger })).toMatchObject({ accepted: true })
      await h.runtime.pump()
      return trigger.id
    },
    /** The person answers a card's question on the board, as cards.go CardAnswer hands it to the engine. */
    async answer(cardId: string, text: string) {
      const id = `ans-${++inputs}`
      const thread = { source: 'chat', id: `card:${cardId}` }
      const trigger = { id: `card-${cardId}-a-${id}`, source: 'chat', threads: [thread], actor: OWNER, human: true, addressed: 'direct',
        at: new Date().toISOString(), text, channel: { source: 'chat', thread: 'main', address: { view: 'daily', route: `chat:card:${cardId}` } },
        meta: { card: cardId, answer: id } }
      expect(await call('source.deliver', { trigger })).toMatchObject({ accepted: true })
      await h.runtime.pump()
      return trigger.id
    },
    async stop() {
      fiber.dispose()
      current?.destroy()
      await new Promise<void>(resolve => server.close(() => resolve()))
      vi.unstubAllEnvs()
    },
  }
}

it('成员 bot（能力 worktree）：有 code_task 但不能 start；任务停下等人时，点名它的话或卡片上的回答直接交给它，别的话（只说「停止」也算）照常交给主会话', async () => {
  const h = await startRuntime()
  const host = await memberBot(h, n => n <= 9, cardId => cardId === 'card-2')
  try {
    const master = h.runtime.masterId
    const lines: string[] = []

    // code_task is there for its tasks; starting one from conversation is not its to do.
    await vi.waitFor(() => expect(h.tools.get(master)?.has('code_task')).toBe(true))
    await expect(h.runTool(master, 'code_task', { op: 'start', trigger_id: 'chat-x', goal: '随便改点什么' })).rejects.toThrow(/only from board cards and organisation Issues/)
    expect(await h.runTool(master, 'code_task', { op: 'status' })).toEqual({ tasks: [] })
    lines.push('- 宿主声明 `task.local`、`schedule`、`tickets`、`worktree`（没有 `code`），对话开着：主 Session 有 `code_task`；`op start` 被拒（「This bot takes coding work only from board cards and organisation Issues…」），`op status` 可用。')

    // The Issue's card: its coding task, the review executor fails → held in 独立审查, waiting for the person.
    const started = await host.call('code.start', { goal: ISSUE_TITLE, title: ISSUE_TITLE, direct: true, actor: { source: 'org', id: 'tk-1' },
      cardId: 'card-1', issue: { projectId: 'p1', issueId: 'i1', repo: 'acme/gxqt-web', ticketId: 'tk-1' } })
    const id = started.id as string
    const heldAfter = (reviews: number) => vi.waitFor(() => {
      const task = h.runtime.code.get(id)!
      expect(task.held && task.stage === 'review' && task.rounds.reviews >= reviews).toBeTruthy()
      return task
    }, { timeout: 10_000 })
    // Each hold comes after the review went again by itself twice (the same reviewer, then another: c-autonomy.spec.ts).
    const first = await heldAfter(3)
    expect(first.held!.reason).toBe('审查执行者的任务失败了：gateway 401 Unauthorized；已重开过审查、也换过审查者')
    expect(first.title).toBe(ISSUE_TITLE)
    lines.push(`- 卡片 card-1 的 \`code.start\`（direct，Issue i1）→ 任务 ${id}「${first.title}」；审查执行者回 \`failed\`（gateway 401），重开一次、换执行者再审都一样 → 停在「独立审查」：「${first.held!.reason}」。`)

    const asks = (trigger: string) => h.deliveries.mock.calls.some(([d]) => d.sessionId === master && d.text.includes(trigger))
    const promptOf = (trigger: string) => vi.waitFor(() => {
      const d = h.deliveries.mock.calls.map(([x]) => x).find(x => x.sessionId === master && x.text.includes(trigger))
      expect(d).toBeTruthy()
      return d!.text as string
    })
    const decisionOf = (trigger: string) => vi.waitFor(() => {
      const d = h.runtime.store.decisions.get(h.runtime.store.triggers.disposition(trigger)?.decisionId ?? '')
      expect(d).toBeTruthy()
      return d!
    })
    // The conversation's answer to a message, under the id a turn's answer would have had.
    const answerTo = (trigger: string) => vi.waitFor(() => {
      const sent = host.of('channel.send').find(c => c.params.message?.id === key('conversation-answer', trigger))
      expect(sent).toBeTruthy()
      return sent!.params.message
    })
    const leadInputs = (from: number) => vi.waitFor(() => { const c = host.of('task.input').slice(from)[0]; expect(c).toBeTruthy(); return c!.params.text as string })

    // A message about something else while the task waits: not the task's, whatever the count of waiting tasks.
    let inputsBefore = host.of('task.input').length
    const other = await host.say('明天上午十点提醒我开组会')
    const otherPrompt = await promptOf('明天上午十点提醒我开组会')
    expect(otherPrompt).toContain(`- ${id} 「${ISSUE_TITLE}」 stage 独立审查, waits for the person: 审查执行者的任务失败了：gateway 401 Unauthorized；已重开过审查、也换过审查者, card card-1`)
    expect(otherPrompt).toContain('When it does not say which and only one is open, take it to be that one and say so in your answer.')
    expect(await decisionOf(other)).toMatchObject({ kind: 'ignore', reason: [{ code: 'conversation' }] })
    expect(h.runtime.code.get(id)?.held).toBeTruthy()
    expect(host.of('task.input').length).toBe(inputsBefore)
    lines.push(`- 任务停着等人时，主人说「明天上午十点提醒我开组会」：照常交给主 Session（Decision \`ignore\`，\`conversation\`），任务仍停着、没收到这句；消息下面附了还开着的任务：`,
      '', '```', otherPrompt.slice(otherPrompt.indexOf('[Your open coding tasks')), '```', '')

    // The person's answer names the task, as the live one did: it goes to the task, not to the model's routing.
    inputsBefore = host.of('task.input').length
    const answer = `编码任务 ${id}：请按原审查要求重跑一次独立审查，通过后提交、推送并开 PR`
    const said = await host.say(answer)
    expect(await decisionOf(said)).toMatchObject({ kind: 'ignore', reason: [{ code: 'codeInput', values: { task: id } }] })
    expect(h.runtime.store.tickets.list()).toEqual([])
    expect(asks(said)).toBe(false)
    const reply = await answerTo(said)
    expect(reply.channel).toMatchObject({ source: 'chat', thread: 'main' })
    expect(reply.text).toBe(`已交给编码任务「${ISSUE_TITLE}」（${id}），它从「修正」接着做。`)
    expect(await leadInputs(inputsBefore)).toContain('请按原审查要求重跑一次独立审查')
    const told = () => JSON.stringify((h.agents.get(master) as unknown as { inject: { mock: { calls: unknown[][] } } }).inject.mock.calls)
    expect(told()).toContain(`编码任务 ${id} 收到你的话`)
    lines.push(`- 主人说「${answer}」（点了任务 id）：Decision \`ignore\`（\`codeInput\`，task ${id}），没有新工单（工单数 0），主 Session 没收到这句；`
      + `对话当场回「${reply.text}」；主理收到的 \`task.input\` 带着这句（「阶段：修正」）；主 Session 被注入「编码任务 ${id} 收到你的话…」。`)

    // The second review fails too: the person answers on the card, whose question is the hold's.
    const second = await heldAfter(6)
    inputsBefore = host.of('task.input').length
    const updatesBefore = host.of('card.update').length
    const onCard = await host.answer('card-1', '审查执行者的网关已经修好了，再审一次')
    expect(await decisionOf(onCard)).toMatchObject({ kind: 'ignore', reason: [{ code: 'codeInput', values: { task: id } }] })
    expect(asks(onCard)).toBe(false)
    expect(await leadInputs(inputsBefore)).toContain('审查执行者的网关已经修好了，再审一次')
    await vi.waitFor(() => expect(host.of('card.update').slice(updatesBefore).some(c => c.params.cardId === 'card-1' && c.params.state === 'running')).toBe(true))
    expect(h.runtime.store.tickets.list()).toEqual([])
    lines.push(`- 第 ${second.rounds.reviews} 轮审查又失败，卡片 card-1 显示 waiting 和这个问题；主人在卡片上回答「审查执行者的网关已经修好了，再审一次」：`
      + 'Decision `ignore`（`codeInput`），主理收到这句，卡片回到 running；主 Session 没收到，没有新工单。')

    // The third review fails: a bare 「停止」 is the model's to read; one that names the task by its title stops it.
    const third = await heldAfter(9)
    const bare = await host.say('停止')
    await promptOf(bare)
    expect(await decisionOf(bare)).toMatchObject({ kind: 'ignore', reason: [{ code: 'conversation' }] })
    expect(h.runtime.code.get(id)?.ended).toBeUndefined()
    const named = await host.say(`「${ISSUE_TITLE}」停止`)
    await vi.waitFor(() => expect(h.runtime.code.get(id)?.ended?.outcome).toBe('stopped'))
    const stopReply = (await answerTo(named)).text as string
    expect(stopReply).toBe(`编码任务「${ISSUE_TITLE}」（${id}）停下了。`)
    expect(asks(named)).toBe(false)
    expect(h.runtime.store.tickets.list()).toEqual([])
    lines.push(`- 第 ${third.rounds.reviews} 轮审查又失败：主人只说「停止」（没点名）→ 照常交给主 Session（\`conversation\`），引擎不替它认定，任务仍停着；`
      + `主人说「「${ISSUE_TITLE}」停止」（用完整标题点名）→ 任务结束（stopped），对话回「${stopReply}」，仍没有新工单。`)

    // A card whose task runs (planning, not waiting): a word about it goes to the main Session with the open tasks under it.
    const running = await host.call('code.start', { goal: '首页加载慢', title: '首页加载慢', direct: true, actor: { source: 'org', id: 'tk-2' },
      cardId: 'card-2', issue: { projectId: 'p1', issueId: 'i2', repo: 'acme/gxqt-web', ticketId: 'tk-2' } })
    await vi.waitFor(() => expect(h.runtime.code.get(running.id)?.stage).toBe('plan'))
    const about = await host.say('这个改完记得把前后对比截图发我')
    const prompt = await promptOf(about)
    expect(prompt).toContain(`- ${running.id} 「首页加载慢」 stage 计划, card card-2`)
    expect(prompt).toContain('A message about one of them goes to it with code_task op input')
    expect(prompt).not.toContain(id)
    lines.push(`- 卡片 card-2 的任务 ${running.id} 在「计划」里跑着（不在等人）：主人说「这个改完记得把前后对比截图发我」→ 照常交给主 Session，消息下面列着这个任务（已结束的 ${id} 不列）。`,
      '  `prompts/conversation.md` 同时写明：关于这些任务的话用 `code_task op input` 交给它；没说哪个而只有一个开着时，模型认定是它并在回答里说明；只有明确是别的活才开新任务。')
    sections.push('## 2. 成员 bot 的对话与卡片任务（引擎，能力 `worktree`）', '', ...lines, '')
  } finally { await host.stop(); await h.stop() }
})

it('宿主：收到、方案、结果、方案暂未就绪进阿桂的对话（不进 Index）；待处理的面板行归阿桂、用原标题；两处点哪个都两处一起结', async () => {
  const sidecarDir = fileURLToPath(new URL('../../../plugins/alcove/daily/', import.meta.url))
  const scratch = mkdtempSync(join(tmpdir(), 'org-issue-bot-'))
  const evidence = join(scratch, 'shown.json')
  const { stdout } = await promisify(execFile)('go', ['test', './sidecar', '-run', '^TestOrgIssueNoticesOnBot$', '-count=1', '-v'],
    { cwd: sidecarDir, env: { ...process.env, ORG_ISSUE_BOT_EVIDENCE: evidence }, maxBuffer: 1 << 24 })
  expect(stdout).toContain('--- PASS: TestOrgIssueNoticesOnBot')
  const shown = JSON.parse(readFileSync(evidence, 'utf8')) as Record<string, any>
  rmSync(scratch, { recursive: true })
  expect(shown.receipt).toMatchObject({ method: 'bots.post', bot: 'gxqt-dev', title: '组织 · 收到新 Issue' })
  expect(shown.plan).toMatchObject({ method: 'bots.post', bot: 'gxqt-dev', title: '组织 · 阿桂 · Issue 方案待审核', actions: ['通过并开工', '退回待分派'] })
  expect(shown.approved).toMatchObject({ method: 'bots.post', bot: 'gxqt-dev', title: '组织 · 阿桂 · Issue 方案已通过' })
  expect(shown.panelRow).toMatchObject({ method: 'tasks.upsert', title: ISSUE_TITLE, executor: 'bot:gxqt-dev', actions: ['开工', '退回'] })
  expect(shown.rowAfter.actions ?? []).toEqual([])
  expect(shown.panelSettled).toMatchObject({ method: 'bots.post', bot: 'gxqt-dev', title: '组织 · 阿桂 · Issue 已退回或取消' })
  expect(shown.retry).toMatchObject({ method: 'bots.post', bot: 'gxqt-dev', id: 'org-msg-retry_iss-1' })
  expect(shown.retryIndex).toMatchObject({ method: 'inbox.post', id: 'org-msg-retry_iss-2' })
  expect((shown.shown as { method: string; text: string; id: string }[]).filter(s => s.method === 'inbox.post' && (s.id === 'org-issue-plan-iss-1' || s.text.includes(ISSUE_TITLE)))).toEqual([])
  const line = (s: any) => `\`${s.method}\`${s.bot ? ` → ${s.bot}` : s.method === 'tasks.upsert' ? '（任务面板）' : '（Index 对话）'} \`${s.id}\`「${s.title}」`
    + `${s.executor ? ` executor \`${s.executor}\`` : ''}${s.actions?.length ? ` [${s.actions.join(' / ')}]` : ''}`
  sections.push('## 3. 通知落在哪（daily 边车，`go test ./sidecar -run TestOrgIssueNoticesOnBot`）', '',
    `- 阿桂的 Issue i1（仓库 acme/gxqt-web，按 gxqt* 钉给阿桂）：收到 ${line(shown.receipt)}：「${shown.receipt.text}」。`,
    `- 引擎发来 \`ticket.changed\`（awaiting_start，executor \`bot:gxqt-dev\`）：方案 ${line(shown.plan)}，正文首行「${shown.plan.text.split('\n')[0]}」。`,
    `- 同一工单的任务面板行 ${line(shown.panelRow)}：待处理里这条审批归阿桂（Alcove 按 executor \`bot:<id>\` 显示 bot 名、计入它的角标），标题是 Issue 原标题。`,
    `- 在阿桂的对话里点「通过并开工」→ 组织 Index 的引擎收到 \`plan.update\` ${JSON.stringify(shown.click)}；卡片变成 ${line(shown.approved)}；`
      + `引擎随后的 \`ticket.changed\`（queued）让面板行变成 ${line(shown.rowAfter)}，按钮没了。`,
    `- 反过来，阿桂的另一个 Issue i4：在面板行点「退回」（\`onTaskEdit\`）→ 引擎收到 \`plan.update\` ${JSON.stringify(shown.panelClick)}；阿桂对话里的方案卡变成 ${line(shown.panelSettled)}。`,
    `- 云端的「方案暂未就绪」：cloister 把 outbox 消息 meta 里的 issue_id、repo 随 \`org.notify\` 带过来（cloister 的 TestJoinApproveTurnAndWipe 覆盖这一半）。`
      + `带 acme/gxqt-web 的去了 ${line(shown.retry)}；没有仓库的（老服务端或 Issue 没仓库）照旧 ${line(shown.retryIndex)}。`,
    `- Index 对话里没有任何一条关于阿桂这个 Issue 的消息。`,
    `- 对照：另一仓库的 Issue i2 收到时没有成员 bot 接，留在 Index 对话；路由给编码（组织）后仍归 Index：方案 ${line(shown.indexPlan)}，面板行 ${line(shown.indexRow)}`
      + '（组织 bot 的对话里来消息 Alcove 不提醒，也不进待处理，放过去会没人看见）。',
    `- 收到时没有成员 bot 接（比如 Alcove 的 bot 清单晚到）、方案又给了阿桂的 i3：方案去了 ${line(shown.movedPlan)}，Index 对话同一 id 换成 ${line(shown.pointer)}：「${shown.pointer.text}」。`,
    '', 'Alcove 被要求显示的全部条目（按顺序）：', '', ...(shown.shown as any[]).map(s => `1. ${line(s)}`), '')
}, 300_000)
