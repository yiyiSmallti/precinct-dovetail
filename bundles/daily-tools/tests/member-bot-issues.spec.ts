// A member's bot taking the organisation's code Issues (ADR 0012, alcove_bots.member_bots_take_code_issues): the org Index's
// host lists it as executor `bot:<id>` with the repositories it takes (`repos`), and the router's accept gives it the code
// Issues of matching repositories, whatever the model chose, and nothing else. Real Runtime, real orchestrator_route.
//
// Ways this could pass while the product is wrong, and what rules each out:
//   - the model's choice wins over the repository: accepts name `code`, another runtime, a second matching bot, or nothing;
//     the ticket's executor must be the first matching bot every time;
//   - the pin leaks to Issues it must not take: a non-matching repository, an answer Issue of a matching one, a person's chat
//     request; each named for the bot must be refused, and without naming it no ticket goes to it;
//   - the person starts without knowing who does it: the start plan and the ticket the host's panel gets must name the bot;
//   - a split or a retry moves the Issue off the bot (to `code` above all): children and the new assignment stay on it;
//   - the engine and the sidecar match repositories differently: both run conformance/repo-patterns.json.
import '../src/dsh/runtime.ts'
import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it } from 'vitest'
import { ticketChanged } from '../src/app/ticket-projection.ts'
import { repoPatternMatches } from '../src/sources/project-dispatch.ts'
import { startRuntime, type Host } from './fixtures/host.ts'

const BOT = { id: 'bot:gxqt-dev', label: '阿桂', kind: 'bot', repos: ['gxqt*'] }
const SECOND = { id: 'bot:helper', label: '帮手', kind: 'bot', repos: ['gxqt-*', 'acme/tools'] }
const EXECUTORS = [
  { id: 'claude-code', label: 'Claude Code', kind: 'claude-code', mode: 'managed' as const },
  { id: 'code', label: '编码（组织）', kind: 'bot' },
  BOT, SECOND,
  { id: 'cloud-sandbox', label: '云沙盒', kind: 'cloud-sandbox' },
]
const PLAN = '1. 改导航栏\n2. 跑 e2e 验证窄屏菜单'

let h: Host | undefined
afterEach(async () => { await h?.stop(); h = undefined })

async function orgIndex() {
  h = await startRuntime()
  const settings = h.runtime.store.settings()
  h.runtime.store.saveSettings({ ...settings, policy: { ...settings.policy, sources: { ...settings.policy.sources, org: { allowed: [{ id: 'creator' }] } } } })
  h.runtime.setHostExecutors(EXECUTORS, 'device')
  return h
}
/** A project Issue assigned to the member, as Cloister's bothost delivers it (meta.repo for a code Issue). */
async function issue(id: string, repo: string | undefined, deliverable: 'code' | 'answer' = 'code') {
  h!.runtime.receive({ id, source: 'org', threads: [{ source: 'org', id: `issue:${id}` }], actor: { source: 'org', id: 'creator' }, human: true,
    addressed: 'direct', text: `Issue ${id}`, at: new Date().toISOString(), deliverable,
    meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'p', issue_id: id, generation: 1, ...repo ? { repo } : {} } } as never)
  await h!.runtime.pump()
}
async function accept(id: string, executor?: string) {
  const { results: [result] } = await h!.runTool(h!.runtime.masterId, 'orchestrator_route', { decisions: [{ kind: 'accept', trigger_id: id,
    title: `Issue ${id}`, worktree_name: 'fix-nav', acknowledgement: '收到', plan: PLAN, ...executor ? { executor } : {} }] }) as { results: Record<string, unknown>[] }
  return result!
}
const ticketOf = (result: Record<string, unknown>) => h!.runtime.store.tickets.get((result.ticket as { ticket_id: string }).ticket_id)!

describe('a member\'s bot takes the code Issues of its repositories', () => {
  it('pins a matching code Issue to the first matching bot, whatever the model chose, and shows it in the plan', async () => {
    await orgIndex()
    const asked: Record<string, string | undefined> = { i1: 'code', i2: 'claude-code', i3: undefined, i4: 'bot:helper', i5: 'bot:gxqt-dev', i6: 'nobody' }
    for (const [id, executor] of Object.entries(asked)) {
      await issue(id, 'acme/gxqt-web')
      const result = await accept(id, executor)
      expect(result.refused, `${id} asked ${executor}`).toBeUndefined()
      const ticket = ticketOf(result)
      expect(ticket.executor, `${id} asked ${executor}`).toBe('bot:gxqt-dev')
      // The 待确认 the person starts from names who does it: the plan line, and the row the host's panel shows.
      expect(ticket.awaitingStart).toBe(true)
      expect(ticket.startPlan).toBe(`${PLAN}\n\n执行者：阿桂（bot:gxqt-dev，接仓库 gxqt* 的代码 Issue）`)
      expect(ticketChanged(ticket)).toMatchObject({ state: 'awaiting_start', executor: 'bot:gxqt-dev', startPlan: ticket.startPlan })
      // The model hears why its choice did not count.
      if (executor !== 'bot:gxqt-dev') expect(String(result.reason)).toContain('bot:gxqt-dev (阿桂) takes the code Issues of this repository')
    }
    // The second bot's own repository (owner/name pattern) is its.
    await issue('i7', 'acme/tools')
    expect(ticketOf(await accept('i7', 'code')).executor).toBe('bot:helper')
  })

  it('refuses the bot for anything else, and leaves other Issues as they were', async () => {
    await orgIndex()
    // A code Issue of another repository: not the bot's; `code` takes it as before, with the plan as written.
    await issue('o1', 'acme/app')
    expect(String((await accept('o1', 'bot:gxqt-dev')).refused)).toContain("this Issue's repository is acme/app")
    const other = ticketOf(await accept('o1', 'code'))
    expect([other.executor, other.startPlan]).toEqual(['code', PLAN])
    // Without naming one it still needs an executor, as before: no pin to fall back on.
    await issue('o2', 'acme/app')
    expect(String((await accept('o2')).refused)).toContain('A project Issue needs an executor')
    // An answer Issue of a matching repository is not a code Issue.
    await issue('o3', 'acme/gxqt-web', 'answer')
    expect(String((await accept('o3', 'bot:gxqt-dev')).refused)).toContain('takes only code Issues')
    expect(ticketOf(await accept('o3', 'cloud-sandbox')).executor).toBe('cloud-sandbox')
    // A code Issue whose repository Cloister did not say: no pin, and the bot is refused.
    await issue('o4', undefined)
    expect(String((await accept('o4', 'bot:gxqt-dev')).refused)).toContain('takes only code Issues')
    // A person's own request in the org chat.
    h!.runtime.receive({ id: 'c1', source: 'org', threads: [{ source: 'org', id: 'g' }], actor: { source: 'org', id: 'creator' }, human: true,
      addressed: 'direct', text: '帮我改一下 gxqt-web', at: new Date().toISOString(), meta: {} } as never)
    await h!.runtime.pump()
    const { results: [chat] } = await h!.runTool(h!.runtime.masterId, 'orchestrator_route', { decisions: [{ kind: 'accept', trigger_id: 'c1',
      title: '改 gxqt-web', worktree_name: 'fix-nav', acknowledgement: '收到', executor: 'bot:gxqt-dev' }] }) as { results: Record<string, unknown>[] }
    expect(String(chat!.refused)).toContain('takes only code Issues')
  })

  it('keeps a split or a retried Issue on the bot', async () => {
    await orgIndex()
    await issue('s1', 'acme/gxqt-web')
    const parent = ticketOf(await accept('s1', 'code'))
    const split = await h!.runTool(h!.runtime.masterId, 'orchestrator_ticket_split', { ticket_id: parent.id, children: [
      { title: 'A', scope: 'a', executor: 'code' }, { title: 'B', scope: 'b', after: 0 }] })
    expect(split.error).toBeUndefined()
    const children = (split.children as { id: string }[]).map(child => h!.runtime.store.tickets.get(child.id)!)
    expect(children.map(child => child.executor)).toEqual(['bot:gxqt-dev', 'bot:gxqt-dev'])
    // Another Issue's children may not go to the bot.
    await issue('s2', 'acme/app')
    const plain = ticketOf(await accept('s2', 'code'))
    const refused = await h!.runTool(h!.runtime.masterId, 'orchestrator_ticket_split', { ticket_id: plain.id, children: [
      { title: 'A', scope: 'a', executor: 'bot:gxqt-dev' }, { title: 'B', scope: 'b', after: 0 }] })
    expect(String(refused.error)).toContain('takes only code Issues')
    expect(h!.runtime.store.tickets.get(plain.id)!.split).toBeUndefined()
  })
})

describe('repository patterns', () => {
  it('match as conformance/repo-patterns.json says, the cases the sidecar runs too', () => {
    const { cases } = JSON.parse(readFileSync(new URL('../conformance/repo-patterns.json', import.meta.url), 'utf8')) as
      { cases: { patterns: string[]; repo: string; match: boolean; why: string }[] }
    expect(cases.length).toBeGreaterThan(30)
    for (const item of cases) expect(repoPatternMatches(item.patterns, item.repo), `${JSON.stringify(item.patterns)} ${item.repo}: ${item.why}`).toBe(item.match)
  })
})
