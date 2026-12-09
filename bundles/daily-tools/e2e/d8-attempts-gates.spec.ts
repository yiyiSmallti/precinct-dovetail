/** D8 e2e (ADR 0016): every run has its own id, decision gates, and the integrator of a split. */
import { writeFileSync } from 'node:fs'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { Engine, MemoryRepositories, UserError, key, type Assessor, type Assignment, type Candidate, type Executor, type OutboundMessage, type Policy, type Ticket, type Trigger } from '../src/core/index.ts'
import { ticketChanged } from '../src/app/ticket-projection.ts'

function personalTrigger(id: string): Trigger {
  return { id, source: 'chat', threads: [{ source: 'chat', id: `t-${id}` }], actor: { source: 'org', id: 'alice' }, human: true,
    at: new Date().toISOString(), text: `message ${id}`, channel: { source: 'chat', thread: `t-${id}`, address: {} }, meta: {} }
}
function harness() {
  const repo = new MemoryRepositories()
  const requests: Candidate[] = []
  const assessor: Assessor = { request: vi.fn(candidate => { requests.push(candidate) }), release: vi.fn() }
  const launches: [Ticket, Assignment][] = []
  const delivered: string[] = []
  const executor: Executor = {
    start: vi.fn((ticket, assignment) => { launches.push([structuredClone(ticket), assignment]) }),
    deliver: vi.fn(ticket => { delivered.push(...ticket.undelivered) }), stop: vi.fn(),
  }
  const policy: Policy = { version: 'v1', paused: false, evalTimeoutMs: 60_000,
    gate: () => ({ admissible: true, strength: 'explicit', basis: { via: 'listed' } }), revalidate: () => true, admitsInferred: () => true }
  const outbox: OutboundMessage[] = []
  const engine = new Engine({ repo, scope: { scope: () => ({ listened: true, observed: false }) }, policy: () => policy, assessor, executor,
    outbox: { send: m => { outbox.push(m) }, status: () => undefined, withdraw: () => {} }, now: () => new Date().toISOString() })
  const accept = (id: string) => {
    engine.receive(personalTrigger(id))
    engine.evaluateDue()
    const decision = engine.decide(id, { kind: 'accept', title: 'Work', scope: 'scope', reason: 'requested', evalId: requests.at(-1)!.evalId } as never)
    return decision.ticketId!
  }
  const run = (ticketId: string) => {
    const assignment = repo.tickets.get(ticketId)!.assignments.at(-1)!
    if (assignment.state === 'pending') engine.assignmentStarted(ticketId, assignment.id)
    return assignment.id
  }
  return { repo, engine, launches, delivered, accept, run }
}

const evidence: Record<string, unknown> = {}
afterAll(() => { if (process.env.D8_REPORT) writeFileSync(process.env.D8_REPORT, JSON.stringify(evidence, null, 2) + '\n') })

describe('ADR 0016 决定 1: each run has its own id', () => {
  it('a late ready of the run a retry replaced is refused, recorded, and leaves the ticket open; the current run ends it', () => {
    const h = harness()
    const ticketId = h.accept('p1')
    const first = h.run(ticketId)
    h.engine.report(ticketId, { assignmentId: first, state: 'failed', summary: 'offline' })
    h.engine.retryTicket(ticketId)
    // The new run has not started yet: the old worker's ready used to land on it and end the ticket.
    const second = h.repo.tickets.get(ticketId)!.assignments.at(-1)!
    expect(second).toMatchObject({ state: 'pending', attempt: 2, retryOf: first })
    expect(h.engine.staleReport(ticketId, first, 'worker', 'ready')).toBe(true)
    expect(() => h.engine.report(ticketId, { assignmentId: first, state: 'ready', summary: 'late' })).toThrow(new UserError('staleAssignment'))
    const open = h.repo.tickets.get(ticketId)!
    expect(open.ended).toBeUndefined()
    expect(open.staleReports).toEqual([expect.objectContaining({ assignmentId: first, via: 'worker', state: 'ready' })])
    h.run(ticketId)
    h.engine.report(ticketId, { assignmentId: second.id, state: 'ready', summary: 'done' })
    expect(h.repo.tickets.get(ticketId)!.ended?.outcome).toBe('completed')
    evidence.staleRefused = { staleReports: open.staleReports!.length, endedBy: 'attempt 2' }
  })
  it('the panel lists every run: attempt, end reason and report, through a retry and a reassignment', () => {
    const h = harness()
    const ticketId = h.accept('p2')
    const first = h.run(ticketId)
    h.engine.report(ticketId, { assignmentId: first, state: 'blocked', summary: 'stuck' })
    h.engine.retryTicket(ticketId)
    h.run(ticketId)
    expect(h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })).toEqual({ applied: true })
    h.engine.stopTicket(ticketId)
    const attempts = ticketChanged(h.repo.tickets.get(ticketId)!).attempts!
    expect(attempts.map(a => [a.attempt, a.endedReason])).toEqual([[1, 'retried'], [2, 'reassigned'], [3, 'cancelled']])
    expect(attempts[0]!.report).toMatchObject({ state: 'blocked', summary: 'stuck' })
    expect(attempts[1]!.retryOf).toBe(attempts[0]!.id)
    evidence.attempts = attempts.map(a => ({ attempt: a.attempt, endedReason: a.endedReason, retryOf: !!a.retryOf }))
  })
})

describe('ADR 0016 决定 2: decision gates', () => {
  it('a gate holds new runs; the first answer counts, the same again is a duplicate, another a conflict; the answer reaches the worker', () => {
    const h = harness()
    const ticketId = h.accept('p3')
    const first = h.run(ticketId)
    const gate = h.engine.askGate(ticketId, first, '改共享组件还是只改这一页？', ['改共享组件', '只改这一页'])
    expect(ticketChanged(h.repo.tickets.get(ticketId)!)).toMatchObject({ state: 'waiting', gates: [expect.objectContaining({ id: gate.id, state: 'open', attempt: 1 })] })
    expect(() => h.engine.askGate(ticketId, 'not-a-run', 'q', ['a', 'b'])).toThrow(new UserError('staleAssignment'))
    h.engine.report(ticketId, { assignmentId: first, state: 'failed', summary: 'waits' })
    expect(() => h.engine.retryTicket(ticketId)).toThrow(new UserError('gateOpen'))
    expect(h.engine.answerGate(ticketId, gate.id, '随便', 'iPhone')).toEqual({ accepted: false, reason: 'notAnOption' })
    expect(h.engine.answerGate(ticketId, gate.id, '只改这一页', 'iPhone')).toEqual({ accepted: true })
    expect(h.engine.answerGate(ticketId, gate.id, '只改这一页', 'iPhone')).toEqual({ accepted: true, duplicate: true })
    const conflict = h.engine.answerGate(ticketId, gate.id, '改共享组件', 'MacBook')
    expect(conflict).toMatchObject({ accepted: false, reason: 'answerConflict', conflict: { answer: '只改这一页', by: 'iPhone' } })
    const answered = h.repo.tickets.get(ticketId)!
    const input = answered.inputs.find(item => item.kind === 'text' && item.text.includes('只改这一页'))!
    expect(h.delivered).toContain(input.id)
    evidence.gate = { conflict, delivered: true }
  })
  it('an executor change while a gate is open records the change and launches only once the person answered', () => {
    const h = harness()
    const ticketId = h.accept('p4')
    const first = h.run(ticketId)
    const gate = h.engine.askGate(ticketId, first, 'Which?', ['a', 'b'])
    const before = h.launches.length
    h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })
    expect(h.launches.length).toBe(before)
    h.engine.answerGate(ticketId, gate.id, 'a', 'cloud')
    expect(h.launches.length).toBe(before + 1)
    expect(h.repo.tickets.get(ticketId)!.inputs.at(-1)).toMatchObject({ text: expect.stringContaining('asked during attempt 1') })
    evidence.gateHoldsLaunch = { launchedAfterAnswer: true }
  })
  it('a host restart while a gate is open starts no run; the answer starts it, on the executor recorded per run', () => {
    const h = harness()
    const ticketId = h.accept('p4b')
    const first = h.run(ticketId)
    const gate = h.engine.askGate(ticketId, first, 'Which?', ['a', 'b'])
    const before = h.launches.length
    h.engine.assignmentInterrupted(ticketId, first)
    expect(h.launches.length).toBe(before)
    h.engine.answerGate(ticketId, gate.id, 'a', 'iPhone')
    expect(h.launches.length).toBe(before + 1)
    // A run keeps the executor it was started on through a later reassignment.
    h.run(ticketId)
    h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })
    const attempts = ticketChanged(h.repo.tickets.get(ticketId)!).attempts!
    expect(attempts.at(-1)!.executor).toBe('pi')
    expect(attempts.at(-2)!.executor).not.toBe('pi')
    evidence.restartHeldByGate = { launchedAfterAnswer: true, executorPerRun: attempts.map(a => a.executor ?? null) }
  })
  it('a ticket that ends withdraws its open gates', () => {
    const h = harness()
    const ticketId = h.accept('p5')
    const gate = h.engine.askGate(ticketId, h.run(ticketId), 'Which?', ['a', 'b'])
    h.engine.stopTicket(ticketId)
    expect(h.repo.tickets.get(ticketId)!.gates![0]!.state).toBe('withdrawn')
    expect(h.engine.answerGate(ticketId, gate.id, 'a', 'iPhone')).toEqual({ accepted: false, reason: 'gateWithdrawn' })
  })
})

describe('ADR 0016 决定 3: the integrator of a split', () => {
  const split = (h: ReturnType<typeof harness>, parent: string, integrator?: 'parent' | 'person') => {
    const ids = [key('ticket', parent, 'child', '0', 'i'), key('ticket', parent, 'child', '1', 'i')]
    h.engine.split(parent, [{ title: 'backend', scope: 'api', worktreeName: 'backend' }, { title: 'frontend', scope: 'ui', worktreeName: 'frontend' }], ids, integrator)
    return ids
  }
  it('two children in worktrees of their own need an integrator; one chained by after does not', () => {
    const h = harness()
    const parent = h.accept('p6')
    expect(() => split(h, parent)).toThrow(new UserError('integratorRequired'))
    const ids = [key('ticket', parent, 'child', '0', 'c'), key('ticket', parent, 'child', '1', 'c')]
    expect(h.engine.split(parent, [{ title: 'a', scope: 'a', worktreeName: 'a' }, { title: 'b', scope: 'b', after: 0 }], ids)).toHaveLength(2)
  })
  it('the parent integrates: once both children are ready it runs an integration Assignment whose deliverable settles it', () => {
    const h = harness()
    const parent = h.accept('p7')
    const ids = split(h, parent, 'parent')
    for (const id of ids) {
      h.engine.report(id, { assignmentId: h.run(id), state: 'ready', summary: `${id} done`, deliverable: { kind: 'answer', text: 'branch pushed' } })
    }
    const integrating = h.repo.tickets.get(parent)!
    expect(integrating.ended).toBeUndefined()
    expect(integrating.integrating).toBeTruthy()
    const launch = h.launches.at(-1)!
    expect(launch[0].id).toBe(parent)
    expect(integrating.inputs.at(-1)).toMatchObject({ text: expect.stringContaining('You are its integrator') })
    const run = h.run(parent)
    // A child resumed meanwhile (its own follow-up): the integrator may not settle the split before it ended.
    const child = h.repo.tickets.get(ids[0]!)!
    const ended = child.ended
    delete child.ended
    h.repo.tickets.save(child)
    expect(() => h.engine.report(parent, { assignmentId: run, state: 'ready', summary: 'merged', deliverable: { kind: 'answer', text: 'one PR' } }))
      .toThrow(new UserError('subtasksRunning'))
    child.ended = ended
    h.repo.tickets.save(child)
    h.engine.report(parent, { assignmentId: run, state: 'ready', summary: 'merged', deliverable: { kind: 'answer', text: 'one PR' } })
    const settled = h.repo.tickets.get(parent)!
    expect(settled.ended?.outcome).toBe('completed')
    expect(ticketChanged(settled).deliverable).toEqual({ kind: 'answer', text: 'one PR' })
    // A follow-up on the original thread resumes the integrator, not the ended children.
    const before = h.launches.length
    h.engine.receive({ ...personalTrigger('p7-follow'), threads: [{ source: 'chat', id: 't-p7' }], channel: { source: 'chat', thread: 't-p7', address: {} } })
    const resumed = h.repo.tickets.get(parent)!
    expect(resumed.ended).toBeUndefined()
    expect(h.launches.slice(before).map(([t]) => t.id)).toEqual([parent])
    for (const id of ids) expect(h.repo.tickets.get(id)!.ended).toBeTruthy()
    evidence.integration = { outcome: settled.ended?.outcome, deliverable: ticketChanged(settled).deliverable, followupResumes: 'integrator' }
  })
  it('the person integrates: the parent settles at once and says so', () => {
    const h = harness()
    const parent = h.accept('p8')
    for (const id of split(h, parent, 'person')) h.engine.report(id, { assignmentId: h.run(id), state: 'ready', summary: 'done' })
    const settled = h.repo.tickets.get(parent)!
    expect(settled.ended?.outcome).toBe('completed')
    expect(settled.assignments.at(-1)!.report!.summary).toContain('The person integrates the subtasks.')
  })
})
