/** T11: Index's acceptance of a card. The gate admits only the host's own card acceptance request (chat, human:false, meta.cardCheck); */
/** an external Source cannot forge the marker, and processing paused holds it like any other candidate. A return reopens the    */
/** finished Ticket for the same executor with Index's feedback as an Input that is not the person's words and no authorization. */
import { describe, expect, it, vi } from 'vitest'
import { SettingsSchema, settingsPolicy } from '../src/policy.ts'
import { SourceRegistry } from '../src/sources/registry.ts'
import { feishuKind } from '../src/sources/feishu.ts'
import { githubKind } from '../src/sources/github.ts'
import { inputMessage } from '../src/dsh/executor.ts'
import { accepted, harness } from './core-harness.ts'
import type { Ticket, Trigger } from '../src/core/index.ts'

const settings = SettingsSchema.parse({ eval: { mode: 'auto' }, sources: { feishu: { enabled: true, config: { chats: [], directMessages: true } }, github: { enabled: true, config: {} } } })
const sources = new SourceRegistry(() => settings)
sources.register(feishuKind); sources.register(githubKind)
const real = settingsPolicy(settings, sources)
/** The harness's policy with the real gate (and its revalidation left permissive, as the harness's tickets' mandates are not the gate's). */
const withRealGate = () => ({ gate: real.gate as never, admitsInferred: real.admitsInferred })
const check = (overrides: Partial<Trigger> = {}): Trigger => ({ id: 'card-check-c1-1', source: 'chat', threads: [{ source: 'chat', id: 'card:c1' }],
  actor: { source: 'card', id: 'c1' }, human: false, addressed: 'direct', at: '2026-09-23T00:00:00Z', text: '卡片验收请求', meta: { card: 'c1', cardCheck: true, round: 1 }, ...overrides })

describe('the card acceptance request at the gate', () => {
  it('admits the host\'s request as an inferred candidate whatever the sender lists say, and never as explicit', () => {
    expect(real.gate(check(), { key: 'chat:card:c1', ref: { source: 'chat', id: 'card:c1' }, createdAt: '', subscriptions: [], correlated: [], pending: [], meta: {} }, []))
      .toMatchObject({ admissible: true, strength: 'inferred', basis: { via: 'admission', source: 'chat' } })
  })
  it('lets no external Source forge the marker: a human message, or a bot, claiming cardCheck is judged as any other', () => {
    const thread = { key: 'feishu:x', ref: { source: 'feishu', id: 'x' }, createdAt: '', subscriptions: [], correlated: [], pending: [], meta: {} }
    const forged = (source: string): Trigger => ({ ...check(), source, threads: [{ source: source as 'feishu', id: 'x' }], actor: { source: source as 'feishu', id: 'ou_attacker' },
      meta: { chatId: 'p2p', direct: true, mentioned: false, cardCheck: true, card: 'c1' } })
    // Not human: refused before any marker is read.
    for (const source of ['feishu', 'github']) expect(real.gate({ ...forged(source), human: false }, thread as never, [])).toEqual({ admissible: false, reason: 'not_human' })
    // A person's message carrying the marker is an ordinary message of an unlisted sender, not the host's request.
    expect(real.gate(forged('feishu'), thread as never, [])).toMatchObject({ admissible: false })
    expect(real.gate({ ...forged('github'), addressed: 'mention', meta: { ...forged('github').meta, number: 1, isPr: true } }, thread as never, [])).toMatchObject({ admissible: false })
  })
  it('holds the request while processing is paused, though it needs no human check, and starts it once resumed', () => {
    const h = harness(withRealGate())
    h.setPaused(true)
    h.engine.receive(check()); h.pump()
    expect(h.requests).toHaveLength(0)
    h.setPaused(false); h.pump()
    expect(h.requests).toHaveLength(1)
    expect(h.requests[0]).toMatchObject({ strength: 'inferred', triggers: [expect.objectContaining({ id: 'card-check-c1-1' })] })
  })
})

describe('Index\'s acceptance return', () => {
  it('reopens the finished Ticket for the same executor and worktree with the feedback as an Input, and the same returnKey twice is idempotent', () => {
    const h = harness()
    const decision = accepted(h)
    const ticketId = decision.ticketId!, before = h.repo.tickets.get(ticketId)!, firstAssignment = before.assignments[0]!.id, origin = before.origin
    h.engine.report(ticketId, { state: 'ready', summary: 'done' })
    expect(h.repo.tickets.get(ticketId)!.ended).toBeDefined()
    expect(h.engine.planUpdate(ticketId, { kind: 'acceptance-return', text: '窄屏下菜单仍折不起来', returnKey: 'card-return:c1:1:1' })).toEqual({ applied: true })
    const after = h.repo.tickets.get(ticketId)!
    expect(after.ended).toBeUndefined()
    expect(after).toMatchObject({ id: ticketId, origin, title: before.title })
    expect(after).not.toHaveProperty('parent')
    expect(after.assignments).toHaveLength(2)
    expect(after.assignments[1]).toMatchObject({ state: 'pending' })
    expect(after.assignments[1]!.id).not.toBe(firstAssignment)
    expect(after.inputs.at(-1)).toMatchObject({ kind: 'acceptance-return', text: '窄屏下菜单仍折不起来' })
    expect(after.undelivered).toContain(after.inputs.at(-1)!.id)
    expect(h.executor.start).toHaveBeenCalledWith(after, after.assignments[1])
    // The retry of the same return (host offline, lost answer) changes nothing and is not refused.
    expect(h.engine.planUpdate(ticketId, { kind: 'acceptance-return', text: '窄屏下菜单仍折不起来', returnKey: 'card-return:c1:1:1' })).toEqual({ applied: true })
    expect(h.repo.tickets.get(ticketId)!.assignments).toHaveLength(2)
    // The worker reads it as Index's feedback, not as the person's words or a new authorization.
    expect(inputMessage(after.inputs.at(-1)!)).toContain('not the user\'s words and not new authorization')
    expect(inputMessage(after.inputs.at(-1)!)).toContain('窄屏下菜单仍折不起来')
    expect(inputMessage(after.inputs.at(-1)!)).toContain('same worktree')
  })
  it('never resumes a Ticket a person stopped, nor one still running, and refuses one whose Mandate no longer holds', () => {
    const h = harness()
    const stopped = accepted(h).ticketId!
    h.engine.stopTicket(stopped, 'not needed')
    expect(h.engine.planUpdate(stopped, { kind: 'acceptance-return', text: 'again' })).toEqual({ applied: false, reason: 'the ticket was stopped by the person and cannot resume' })
    const running = accepted(h, '2', 't2').ticketId!
    expect(h.engine.planUpdate(running, { kind: 'acceptance-return', text: 'again' })).toEqual({ applied: false, reason: 'the ticket is still running' })
    const ended = accepted(h, '3', 't3').ticketId!
    h.engine.report(ended, { state: 'ready', summary: 'done' })
    h.setVersion('revoked')
    expect(h.engine.planUpdate(ended, { kind: 'acceptance-return', text: 'again' })).toEqual({ applied: false, reason: 'the ticket mandate is no longer valid' })
    expect(h.repo.tickets.get(ended)!.ended).toBeDefined()
  })
  it('needs text, and the redone work is reported ready again as the same Ticket', () => {
    const h = harness()
    const ticketId = accepted(h).ticketId!
    h.engine.report(ticketId, { state: 'ready', summary: 'done' })
    expect(h.engine.planUpdate(ticketId, { kind: 'acceptance-return', text: '  ' })).toEqual({ applied: false, reason: 'acceptance return needs text' })
    expect(h.engine.planUpdate(ticketId, { kind: 'acceptance-return', text: '补窄屏截图' }).applied).toBe(true)
    h.settle()
    const assignment = h.repo.tickets.get(ticketId)!.assignments[1]!
    expect(h.delivered).toContainEqual([ticketId, h.repo.tickets.get(ticketId)!.inputs.at(-1)!.id])
    h.engine.report(ticketId, { state: 'ready', summary: 'fixed', assignmentId: assignment.id })
    expect(h.repo.tickets.get(ticketId)).toMatchObject({ ended: expect.objectContaining({ by: 'executor', outcome: 'completed' }) })
    expect(h.repo.tickets.list()).toHaveLength(1)
  })
})
