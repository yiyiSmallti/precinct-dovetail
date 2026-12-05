/**
 * 真实 Engine（src/core）＋内存仓库的测试夹具，照 tests/core-engine.spec.ts 的 harness 写（那个文件是测试文件，不能 import）。
 * Executor 是记录型假件：start 记下待启动的 Assignment，`settle` 模拟 launch 效果跑完（assignmentStarted）和送达 Inputs。
 */
import { vi } from 'vitest'
import { Engine, MemoryRepositories, runningAssignment } from '../../src/core/index.ts'
import type { Assessor, Assignment, Candidate, EngineOptions, Executor, OutboundMessage, Outcome, Policy, Ticket, Trigger } from '../../src/core/index.ts'

export const member = { source: 'chat', id: 'alice' }
let seq = 0
export function trigger(id: string, overrides: Partial<Trigger> = {}): Trigger {
  return { id, source: 'chat', threads: [{ source: 'chat', id: 't1' }], actor: member, human: true,
    at: new Date(Date.UTC(2026, 8, 23, 0, 0, 0) + (++seq) * 1000).toISOString(), text: `message ${id}`,
    channel: { source: 'chat', thread: 't1', address: { message: id } }, meta: {}, ...overrides }
}

export function harness(policyOverrides: Partial<Policy> = {}, hooks: { isProjectDispatch?: EngineOptions['isProjectDispatch'] } = {}) {
  const repo = new MemoryRepositories()
  const outbox: OutboundMessage[] = []
  const requests: Candidate[] = []
  const assessor: Assessor = { request: vi.fn(candidate => { requests.push(candidate) }), release: vi.fn() }
  /** 排着的 launch：executor.start 的调用，按顺序。 */
  const launches: [string, string][] = []
  const deliveries = new Set<string>()
  const stops: [string, string][] = []
  const executor: Executor = {
    start: (ticket, assignment) => { launches.push([ticket.id, assignment.id]) },
    deliver: ticket => { deliveries.add(ticket.id) },
    stop: (ticket, assignment) => { stops.push([ticket.id, assignment.id]) },
  }
  let version = 'v1'
  const policy: Policy = {
    get version() { return version }, paused: false, evalTimeoutMs: 60_000,
    gate: (t, thread) => !t.human ? { admissible: false, reason: 'not human' } : t.actor.id === 'alice'
      ? { admissible: true, strength: 'explicit', basis: { via: 'listed' } }
      : thread.subscriptions.length ? { admissible: true, strength: 'inferred', basis: { via: 'followup' } } : { admissible: false, reason: 'not a member' },
    revalidate: () => version !== 'revoked',
    admitsInferred: rules => rules.length > 0,
    ...policyOverrides,
  }
  let clock = 0
  const scope: EngineOptions['scope'] = { scope: () => ({ listened: true, observed: false }) }
  const queued: EngineOptions['outbox'] = {
    send: message => { if (!outbox.some(item => item.id === message.id)) outbox.push(message) },
    status: id => outbox.some(item => item.id === id) ? 'pending' : undefined,
    withdraw: () => {},
  }
  const engine = new Engine({ repo, scope, policy: () => policy, assessor, executor, outbox: queued,
    ...hooks.isProjectDispatch ? { isProjectDispatch: hooks.isProjectDispatch } : {},
    now: () => new Date(Date.UTC(2026, 8, 23, 0, 0, 0) + (clock += 1000)).toISOString() })
  /**
   * 模拟 launch 效果：与 dsh.ts launchQueued / host.ts launch 相同，只在 ticket live、该 Assignment 仍是最新且 pending 时启动。
   * `only` 给出时只跑这个 ticket 的。
   */
  function launch(only?: string) {
    for (let i = 0; i < launches.length;) {
      const [ticketId, assignmentId] = launches[i]!
      if (only && ticketId !== only) { i++; continue }
      launches.splice(i, 1)
      const ticket = repo.tickets.get(ticketId)!
      const latest = ticket.assignments.at(-1)
      if (!ticket.ended && latest?.id === assignmentId && latest.state === 'pending') engine.assignmentStarted(ticketId, assignmentId)
    }
  }
  function deliver() {
    for (const ticketId of [...deliveries]) {
      deliveries.delete(ticketId)
      const ticket = repo.tickets.get(ticketId)!
      const assignment = runningAssignment(ticket)
      if (ticket.ended || !assignment) continue
      engine.inputsDelivered(ticketId, assignment.id, [...ticket.undelivered])
    }
  }
  const settle = () => { launch(); deliver() }
  const pump = () => { engine.evaluateDue(); settle() }
  const decide = (candidate: Candidate, outcome: Outcome) => engine.decide(candidate.triggers[0]!.id, { ...outcome, evalId: candidate.evalId })
  /** 收一条 alice 的消息、接受成 Ticket，返回 ticket id。 */
  function accept(id: string, thread: string, extra: Partial<Trigger> = {}): string {
    engine.receive(trigger(id, { threads: [{ source: 'chat', id: thread }], channel: { source: 'chat', thread, address: { message: id } }, ...extra }))
    engine.evaluateDue()
    const decision = decide(requests.at(-1)!, { kind: 'accept', title: `T${id}`, scope: 'small', reason: 'requested' })
    return decision.ticketId!
  }
  return { repo, engine, outbox, requests, launches, stops, settle, launch, deliver, pump, decide, accept,
    setVersion: (value: string) => { version = value } }
}
export type Harness = ReturnType<typeof harness>
export type { Assignment, Ticket }
