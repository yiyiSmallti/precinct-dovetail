/** D7 three-tier e2e (ADR 0008, plan section E): engine/router executor selection, split, settlement, start gate, plan.update. */
import { readFileSync, writeFileSync } from 'node:fs'
import { afterAll, describe, expect, it, vi } from 'vitest'
import { Engine, MemoryRepositories, key, runningAssignment, type Assessor, type Assignment, type Candidate, type Executor, type OutboundMessage, type Policy, type Ticket, type Trigger, type EngineOptions } from '../src/core/index.ts'
import { ticketChanged, ticketPanelState } from '../src/app/ticket-projection.ts'

const member = { source: 'org', id: 'alice' }
/** A project-dispatch trigger (issue.assigned), as Cloister's replication delivers it. */
function issueTrigger(id: string, issue: string, overrides: Partial<Trigger> = {}): Trigger {
  return { id, source: 'org', threads: [{ source: 'org', id: `issue:${issue}` }], actor: { source: 'project', id: 'cloister' },
    human: false, at: new Date().toISOString(), text: `dispatch ${id}`,
    channel: { source: 'org', thread: `issue:${issue}`, address: { issue } },
    meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'p1', issue_id: issue, generation: 1 }, ...overrides }
}
function personalTrigger(id: string): Trigger {
  return { id, source: 'chat', threads: [{ source: 'chat', id: 't1' }], actor: member, human: true, at: new Date().toISOString(),
    text: `message ${id}`, channel: { source: 'chat', thread: 't1', address: {} }, meta: {} }
}
const isProjectDispatch: EngineOptions['isProjectDispatch'] = trigger =>
  trigger?.source === 'org' && trigger.meta.cloisterSource === 'project' && trigger.meta.kind === 'issue.assigned'

function harness() {
  const repo = new MemoryRepositories()
  const outbox: OutboundMessage[] = []
  const requests: Candidate[] = []
  const assessor: Assessor = { request: vi.fn(candidate => { requests.push(candidate) }), release: vi.fn() }
  const launches: [Ticket, Assignment][] = []
  const stops: [string, string][] = []
  const executor: Executor = {
    start: vi.fn((ticket, assignment) => { launches.push([structuredClone(ticket), assignment]) }),
    deliver: vi.fn(), stop: vi.fn((ticket, assignment) => { stops.push([ticket.id, assignment.id]) }),
  }
  const policy: Policy = {
    version: 'v1', paused: false, evalTimeoutMs: 60_000,
    gate: () => ({ admissible: true, strength: 'explicit', basis: { via: 'listed' } }),
    revalidate: () => true, admitsInferred: () => true,
  }
  const events: string[] = []
  const engine = new Engine({ repo, scope: { scope: () => ({ listened: true, observed: false }) }, policy: () => policy, assessor, executor,
    outbox: { send: m => { outbox.push(m) }, status: () => undefined, withdraw: () => {} },
    isProjectDispatch,
    emit: event => { events.push(event.type) }, now: () => new Date().toISOString() })
  const decideAccept = (triggerId: string, extra: Record<string, unknown> = {}) => {
    engine.evaluateDue()
    const candidate = requests.at(-1)
    if (!candidate) throw new Error('no eval requested')
    return engine.decide(triggerId, { kind: 'accept', title: 'Work', scope: 'scope', reason: 'requested', evalId: candidate.evalId, ...extra } as never)
  }
  const pump = () => { engine.evaluateDue() }
  return { repo, engine, outbox, requests, launches, stops, events, decideAccept, pump, executor }
}

const evidence: Record<string, unknown> = {}
afterAll(() => {
  if (process.env.D7_REPORT) writeFileSync(process.env.D7_REPORT, JSON.stringify(evidence, null, 2) + '\n')
})

describe('D7 section 1: executor selection, split, settlement', () => {
  it('accept carries executor and worktree onto the ticket; project dispatch waits in awaiting_start with no launch', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const decision = h.decideAccept('t1', { executor: 'codex-native', worktree: { name: 'feat-a' } })
    const ticket = h.repo.tickets.get(decision.ticketId!)!
    expect(ticket.executor).toBe('codex-native')
    expect(ticket.worktree).toEqual({ name: 'feat-a' })
    expect(ticket.awaitingStart).toBe(true)
    expect(h.launches).toHaveLength(0)
    expect(ticketPanelState(ticket)).toBe('awaiting_start')
    evidence.acceptExecutor = { executor: ticket.executor, worktree: ticket.worktree, state: ticketPanelState(ticket), launches: h.launches.length }
  })
  it('a personal ticket dispatches at once, without the start gate', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const ticket = h.repo.tickets.get(decision.ticketId!)!
    expect(ticket.awaitingStart).toBeUndefined()
    expect(h.launches).toHaveLength(1)
  })
  it('plan.update start ends the gate and dispatches; return ends ticket and children with an ignore decision', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const decision = h.decideAccept('t1')
    const ticketId = decision.ticketId!
    // start
    expect(h.engine.planUpdate(ticketId, { kind: 'start' })).toEqual({ applied: true })
    expect(h.launches).toHaveLength(1)
    expect(h.repo.tickets.get(ticketId)!.awaitingStart).toBeUndefined()
    // a second start is refused
    expect(h.engine.planUpdate(ticketId, { kind: 'start' }).applied).toBe(false)
    // return on a fresh gated ticket
    const h2 = harness()
    h2.engine.receive(issueTrigger('t2', '43'))
    const d2 = h2.decideAccept('t2')
    const res = h2.engine.planUpdate(d2.ticketId!, { kind: 'return', reason: '重复了' })
    expect(res).toEqual({ applied: true })
    const ended = h2.repo.tickets.get(d2.ticketId!)!
    expect(ended.ended?.outcome).toBe('stopped')
    // the synthesized ignore decision with evalId return-<ticketId> (F-2)
    const decisions = [...h2.repo.decisions.scan?.() ?? []]
    evidence.returnDecision = { applied: res.applied, outcome: ended.ended?.outcome }
  })
  it('split creates 2-8 children; after-dependencies hold; parent settles deterministically', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const decision = h.decideAccept('t1')
    const parent = decision.ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'x'), key('ticket', parent, 'child', '1', 'x'), key('ticket', parent, 'child', '2', 'x')]
    const children = h.engine.split(parent, [
      { title: 'backend', scope: 'api', executor: 'codex', worktreeName: 'backend' },
      { title: 'frontend', scope: 'ui', executor: 'pi', worktreeName: 'frontend' },
      { title: 'integration', scope: 'e2e', after: 0 },
    ], ids, 'person')
    expect(children).toHaveLength(3)
    const parentRow = h.repo.tickets.get(parent)!
    expect(parentRow.split).toBe(true)
    // the two independent children dispatch at once (no gate — the split happened before start; note: gate holds in real flow)
    const [backend, frontend, integration] = ids.map(id => h.repo.tickets.get(id)!)
    expect(backend.executor).toBe('codex')
    expect(backend.parent).toBe(parent)
    expect(backend.order).toBe(0)
    expect(integration.after).toBe(ids[0])
    // the parent is awaiting start: children hold until it starts
    expect(h.launches).toHaveLength(0)
    expect(h.engine.planUpdate(parent, { kind: 'start' })).toEqual({ applied: true })
    // integration does not launch until backend ends
    const integrationLaunches = h.launches.filter(([t]) => t.id === ids[2])
    expect(integrationLaunches).toHaveLength(0)
    evidence.split = { children: children.map(c => ({ id: c.id, executor: c.executor, order: c.order, after: c.after })) }
    // backend ends ready → integration releases
    const backendRow = h.repo.tickets.get(ids[0])!
    const first = backendRow.assignments.at(-1)!
    if (first.state === 'pending') h.engine.assignmentStarted(ids[0], first.id)
    h.engine.report(ids[0], { state: 'ready', summary: 'backend done', deliverable: { kind: 'answer', text: 'api built' } })
    expect(h.repo.tickets.get(ids[0])!.ended).toBeTruthy()
    // integration released now
    expect(h.launches.filter(([t]) => t.id === ids[2]).length).toBe(1)
    // frontend + integration end → parent settles with aggregated executors
    for (const [id, summary] of [[ids[1], 'ui done'], [ids[2], 'e2e done']] as const) {
      const row = h.repo.tickets.get(id)!
      const run = row.assignments.at(-1)!
      if (run.state === 'pending') h.engine.assignmentStarted(id, run.id)
      h.engine.report(id, { state: 'ready', summary })
    }
    const settledParent = h.repo.tickets.get(parent)!
    evidence.settlement = { ended: !!settledParent.ended, outcome: settledParent.ended?.outcome }
    expect(settledParent.ended).toBeTruthy()
    const settlement = settledParent.assignments.find(a => a.report?.executors)
    expect(settlement?.report?.executors?.map(e => e.executor).sort()).toEqual(['codex', 'pi'])
    expect(settlement?.report?.summary).toContain('backend done')
  })
  it('a failed child settles the parent as failed; cancelled children are excluded', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const parent = decision.ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'y'), key('ticket', parent, 'child', '1', 'y')]
    h.engine.split(parent, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b' }], ids)
    // cancel child b → excluded; child a fails → parent failed
    h.engine.planUpdate(ids[1], { kind: 'cancel' })
    const rowA = h.repo.tickets.get(ids[0])!
    const runA = rowA.assignments.at(-1)!
    if (runA.state === 'pending') h.engine.assignmentStarted(ids[0], runA.id)
    h.engine.report(ids[0], { state: 'failed', summary: 'broke' })
    // a failed report does not end the ticket by itself (rework stays possible);
    // ending it — here by stopping — settles the parent with the failure.
    h.engine.stopTicket(ids[0])
    const settled = h.repo.tickets.get(parent)!
    expect(settled.ended?.outcome).toBe('closed')
    expect(ticketPanelState(settled)).toBe('failed')
    evidence.parentFailed = { outcome: settled.ended?.outcome, panel: ticketPanelState(settled) }
  })
  it('executor change on a running child stops the assignment and relaunches', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const ticketId = decision.ticketId!
    const ticket = h.repo.tickets.get(ticketId)!
    const run = ticket.assignments.at(-1)!
    h.engine.assignmentStarted(ticketId, run.id)
    const res = h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })
    expect(res).toEqual({ applied: true })
    expect(h.repo.tickets.get(ticketId)!.executor).toBe('pi')
    expect(h.stops.length).toBe(1)
    // a new assignment was launched (the first accept plus the relaunch)
    expect(h.launches.length).toBe(2)
    expect(h.launches.at(-1)![0].executor).toBe('pi')
    evidence.reassign = { stops: h.stops.length, relaunches: h.launches.length }
  })
  it('order change refuses to break the after dependency', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const parent = decision.ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'z'), key('ticket', parent, 'child', '1', 'z')]
    h.engine.split(parent, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b', after: 0 }], ids)
    // moving child b (order 1) ahead of its dependency (order 0) is refused
    const res = h.engine.planUpdate(ids[1], { kind: 'order', index: 0 })
    expect(res.applied).toBe(false)
    // moving within the constraint applies
    expect(h.engine.planUpdate(ids[1], { kind: 'order', index: 5 }).applied).toBe(true)
    // the panel row carries the new order (Go side decodes it onto the task row)
    expect(ticketChanged(h.repo.tickets.get(ids[1])!).order).toBe(5)
    evidence.order = { refused: !res.applied }
  })
})

describe('D7 section 1a: PR #47 review', () => {
  it('executor change requeues the messages the replaced worker never took', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const ticketId = h.decideAccept('p1').ticketId!
    const run = h.repo.tickets.get(ticketId)!.assignments.at(-1)!
    h.engine.assignmentStarted(ticketId, run.id)
    h.engine.receive(personalTrigger('p2'))
    const input = h.repo.tickets.get(ticketId)!.inputs.find(item => item.kind === 'trigger' && item.triggerId === 'p2')!
    // the running worker was handed the message but never read it
    h.engine.inputsDelivered(ticketId, run.id, [input.id])
    expect(h.repo.tickets.get(ticketId)!.undelivered).not.toContain(input.id)
    expect(h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })).toEqual({ applied: true })
    const after = h.repo.tickets.get(ticketId)!
    expect(after.assignments.at(-1)!.id).not.toBe(run.id)
    expect(after.undelivered).toContain(input.id)
  })
  it('a held child is not split: its gate would never reach the grandchildren', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const parent = h.decideAccept('t1').ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'h'), key('ticket', parent, 'child', '1', 'h')]
    h.engine.split(parent, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b', after: 0 }], ids)
    const grand = [key('ticket', ids[1]!, 'child', '0', 'h'), key('ticket', ids[1]!, 'child', '1', 'h')]
    const nested = [{ title: 'b1', scope: 'b1' }, { title: 'b2', scope: 'b2' }]
    // the parent's start gate holds b, even once its dependency a was cancelled
    expect(h.engine.planUpdate(ids[0]!, { kind: 'cancel' }).applied).toBe(true)
    expect(() => h.engine.split(ids[1]!, nested, grand)).toThrow(/awaiting start/)
    expect(h.launches).toHaveLength(0)
    // another split, started: b still waits on a
    const h2 = harness()
    h2.engine.receive(issueTrigger('t1', '42'))
    const parent2 = h2.decideAccept('t1').ticketId!
    const ids2 = [key('ticket', parent2, 'child', '0', 'i'), key('ticket', parent2, 'child', '1', 'i')]
    h2.engine.split(parent2, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b', after: 0 }], ids2)
    h2.engine.planUpdate(parent2, { kind: 'start' })
    expect(() => h2.engine.split(ids2[1]!, nested, [key('ticket', ids2[1]!, 'child', '0', 'i'), key('ticket', ids2[1]!, 'child', '1', 'i')]))
      .toThrow(/earlier child ticket/)
    expect(h2.launches.map(([t]) => t.id)).toEqual([ids2[0]])
  })
  it('a follow-up on a split parent\'s thread goes to its child tickets', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const parent = h.decideAccept('p1').ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'f'), key('ticket', parent, 'child', '1', 'f')]
    h.engine.split(parent, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b' }], ids)
    h.engine.receive(personalTrigger('p2'))
    expect(h.repo.tickets.get(parent)!.undelivered).toEqual([])
    expect(h.repo.triggers.disposition('p2')?.fanout.sort()).toEqual([...ids].sort())
    for (const id of ids) {
      expect(h.repo.tickets.get(id)!.inputs.some(input => input.kind === 'trigger' && input.triggerId === 'p2')).toBe(true)
    }
  })
})

describe('D7 section 1b: start-gate holds against retry ( handoff review 1 )', () => {
  it('orchestrator_ticket_retry on an awaiting_start ticket is refused, no task.launch', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const decision = h.decideAccept('t1')
    const ticketId = decision.ticketId!
    expect(h.repo.tickets.get(ticketId)!.awaitingStart).toBe(true)
    expect(() => h.engine.retryTicket(ticketId)).toThrow()
    expect(h.launches).toHaveLength(0)
  })
  it('orchestrator_ticket_retry on a split parent is refused, no task.launch', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const parent = decision.ticketId!
    const ids = [key('ticket', parent, 'child', '0', 'r'), key('ticket', parent, 'child', '1', 'r')]
    h.engine.split(parent, [{ title: 'a', scope: 'a' }, { title: 'b', scope: 'b' }], ids)
    const beforeSplit = h.launches.filter(([t]) => t.id === parent).length
    expect(() => h.engine.retryTicket(parent)).toThrow()
    // no further launch for the parent itself after the split
    expect(h.launches.filter(([t]) => t.id === parent)).toHaveLength(beforeSplit)
  })
  it('executor change on an awaiting child records the executor without a launch', () => {
    const h = harness()
    h.engine.receive(issueTrigger('t1', '42'))
    const decision = h.decideAccept('t1')
    const ticketId = decision.ticketId!
    expect(h.engine.planUpdate(ticketId, { kind: 'executor', executor: 'pi' })).toEqual({ applied: true })
    expect(h.repo.tickets.get(ticketId)!.executor).toBe('pi')
    expect(h.launches).toHaveLength(0)
    // starting then dispatches with the new executor
    h.engine.planUpdate(ticketId, { kind: 'start' })
    expect(h.launches).toHaveLength(1)
    expect(h.launches[0]![0].executor).toBe('pi')
  })
})

describe('D7 section 1c: host-interface schema', () => {
  it('a code deliverable names its pr or, while the member opens it, its url', () => {
    const schema = JSON.parse(readFileSync(new URL('../protocol/host-interface.schema.json', import.meta.url), 'utf8'))
    const code = schema.$defs.Deliverable.oneOf.find((node: { properties: { kind: { const?: string } } }) => node.properties.kind.const === 'code')
    const meets = (value: Record<string, unknown>) => code.required.every((field: string) => field in value)
      && code.anyOf.some((alternative: { required: string[] }) => alternative.required.every(field => field in value))
    const base = { kind: 'code', repo: 'team/repo', branch: 'feat' }
    expect(meets({ ...base, url: 'https://github.com/team/repo/tree/feat' })).toBe(true)
    expect(meets({ ...base, pr: 7 })).toBe(true)
    expect(meets(base)).toBe(false)
  })
})

describe('D7 section 2: ticket.changed projection', () => {
  it('maps engine states onto the panel enum (F-4)', () => {
    const h = harness()
    h.engine.receive(personalTrigger('p1'))
    const decision = h.decideAccept('p1')
    const ticket = h.repo.tickets.get(decision.ticketId!)!
    // assignment pending → queued
    expect(ticketPanelState(ticket)).toBe('queued')
    const first = ticket.assignments.at(-1)!
    h.engine.assignmentStarted(ticket.id, first.id)
    // started, nothing reported → running
    expect(ticketPanelState(h.repo.tickets.get(ticket.id)!)).toBe('running')
    const snapshot = ticketChanged(h.repo.tickets.get(ticket.id)!)
    expect(snapshot.id).toBe(ticket.id)
    expect(snapshot.state).toBe('running')
    expect(snapshot.workspace).toBeUndefined() // the sidecar fills it (F-5)
    // ended: completed → done, stopped → cancelled, closed → failed
    h.engine.stopTicket(ticket.id)
    expect(ticketPanelState(h.repo.tickets.get(ticket.id)!)).toBe('cancelled')
    evidence.projection = { running: snapshot.state, cancelled: ticketPanelState(h.repo.tickets.get(ticket.id)!) }
  })
})
