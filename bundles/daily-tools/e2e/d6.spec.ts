import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import { ticketStage, type Thread, type Ticket } from '../src/core/index.ts'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const thread = (id: string) => ({ source: 'org', id: `issue:${id}` })
const editor = { source: 'org', id: 'creator' }
const reviewer = { source: 'org', id: 'reviewer' }
const ci = { source: 'org', id: 'ci' }
const changedFile = { kind: 'file', paths: ['docs/report.md'] }
const message = (id: string, issue: string, actor = editor, text = id) => ({
  id, source: 'org', threads: [thread(issue)], actor, at: new Date().toISOString(), text,
  human: actor !== ci, ...(actor === editor ? { addressed: 'direct' } : {}),
  channel: { source: 'org', thread: `issue:${issue}`, address: { issue } },
  meta: {},
})
let evidence: Record<string, unknown> = {}

afterAll(() => {
  if (evidence.wire && evidence.projectWorker && process.env.D6_REPORT) {
    writeFileSync(process.env.D6_REPORT, JSON.stringify(evidence, null, 2) + '\n')
  }
})

const report = (summary: string, deliverable?: object) => ({ state: 'ready', summary, ...(deliverable ? { deliverable } : {}) })

async function stdinHost(h: Host, options: { local?: boolean; project?: boolean; replica?: boolean; trustedSources?: string[] } = {}) {
  const endpoint = join(h.directory, 'd6.sock')
  const child = spawn(process.execPath, [fileURLToPath(new URL('../../../e2e/d6-stdin.mjs', import.meta.url)), endpoint])
  const lines = createInterface({ input: child.stdout })
  const pending = new Map<number, (frame: any) => void>()
  const outbound: { method: string; params: any }[] = []
  const pushes: any[] = []
  let sequence = 0
  let holdReplica = true
  const workers = new Map<string, ReturnType<typeof spawn>>()
  const send = (frame: object) => child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const [ready] = await once(lines, 'line')
  expect(ready).toBe('listening')
  lines.on('line', line => {
    const frame = JSON.parse(line)
    if (!frame.method) {
      pending.get(frame.id)?.(frame)
      pending.delete(frame.id)
      return
    }
    outbound.push({ method: frame.method, params: frame.params })
    const respond = (result: object) => send({ id: frame.id, result })
    switch (frame.method) {
      case 'host.hello':
        respond({ host: { name: 'd6-stdin', version: '1' }, mode: 'org', now: new Date().toISOString(),
          trustedSources: options.trustedSources ?? ['org'], capabilities: [...options.local ? ['task.local'] : [], ...options.project ? ['task.project'] : []],
          ...(options.replica ? { replica: { origin: 'd6-stdin' } } : {}) })
        break
      case 'channel.send': respond({ status: 'sent' }); break
      case 'task.launch': {
        if (options.project && frame.params.origin === 'project') {
          const { taskId, ticketId, prompt } = frame.params
          const worker = spawn(process.execPath, [fileURLToPath(new URL('../../../e2e/d6-project-worker.mjs', import.meta.url)), h.directory, prompt])
          workers.set(taskId, worker)
          createInterface({ input: worker.stdout }).on('line', line => {
            void call('task.update', { taskId, ticketId, event: JSON.parse(line) })
          })
        }
        respond({ accepted: true })
        break
      }
      case 'task.input':
        workers.get(frame.params.taskId)?.stdin?.write(JSON.stringify(frame.params) + '\n')
        respond({ delivered: true })
        break
      case 'task.stop':
        workers.get(frame.params.taskId)?.stdin?.end()
        respond({ ok: true })
        break
      case 'replica.push':
        // Leave the pusher waiting for its ACK so the SQLite snapshot can include the actual replica_log.
        pushes.push(frame)
        if (!holdReplica) respond({ ok: true })
        break
      case 'replica.log.pull': respond({ events: [], length: 0 }); break
      default: respond({ ok: true })
    }
  })
  const call = (method: string, params: object): Promise<any> => new Promise(resolve => {
    const id = ++sequence
    pending.set(id, resolve)
    send({ id, method, params })
  })
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'd6-local')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  if (options.replica) expect(await call('replica.apply', { changes: [], done: true })).toMatchObject({ result: { applied: 0 } })
  return {
    call, outbound, pushes,
    workerExited(taskId: string) {
      const worker = workers.get(taskId)
      return !!worker && (worker.exitCode !== null || worker.signalCode !== null)
    },
    async waitForWorkerExit(taskId: string) {
      const worker = workers.get(taskId)
      if (!worker) throw new Error(`D6 Worker did not launch: ${taskId}`)
      if (worker.exitCode === null && worker.signalCode === null) {
        await once(worker, 'exit', { signal: AbortSignal.timeout(10_000) })
      }
    },
    acknowledgeReplica() {
      holdReplica = false
      for (const frame of pushes) send({ id: frame.id, result: { ok: true } })
    },
    async stop() {
      for (const worker of workers.values()) {
        if (worker.exitCode !== null || worker.signalCode !== null) continue
        const exited = once(worker, 'exit')
        worker.stdin!.end()
        await exited
      }
      fiber.dispose()
      const exited = once(child, 'exit')
      child.stdin.end()
      await exited
      vi.unstubAllEnvs()
    },
  }
}
type StdinHost = Awaited<ReturnType<typeof stdinHost>>

async function deliver(host: StdinHost, trigger: ReturnType<typeof message>) {
  expect(await host.call('source.deliver', { trigger })).toMatchObject({ result: { accepted: true, duplicate: false } })
}
async function accept(h: Host, host: StdinHost, trigger: ReturnType<typeof message>) {
  await deliver(host, trigger)
  await h.runtime.pump()
  // A project dispatch is accepted with a plan for its review (tools/main.ts).
  const plan = 'deliverable' in trigger ? { plan: '1. Do the work\n2. Verify it' } : {}
  const routed = await h.route({ kind: 'accept', trigger_id: trigger.id, title: trigger.text, worktree_name: trigger.id, acknowledgement: 'Accepted', ...plan })
  await h.runtime.idle()
  const id = (routed.ticket as { ticket_id: string }).ticket_id
  // ADR 0008: a project dispatch waits in awaiting_start until the panel starts it;
  // a personal ticket is not gated, and this no-ops on one.
  if (h.runtime.store.tickets.get(id)?.awaitingStart) {
    h.runtime.planUpdate(id, { kind: 'start' } as never)
    await h.runtime.idle()
  }
  return id
}
const waitWorker = (h: Host, id: string) => vi.waitFor(() => expect(h.runtime.store.tickets.get(id)?.assignments.at(-1)?.state).toBe('running'))
const projectActor = (id: string) => ({ source: 'project', id })
const projectEvent = (issue: string, generation: number, kind: 'issue.assigned' | 'issue.comment') =>
  ({ cloisterSource: 'project', project_id: 'project-d6', issue_id: issue, generation, kind })
function projectBatch(issue: string, deliverable: 'file' | 'code') {
  const dispatch = { ...message(`assign-${issue}`, issue), actor: projectActor('dispatcher'), at: '2026-11-30T00:00:00.000Z',
    review: true, deliverable, meta: projectEvent(issue, 2, 'issue.assigned') }
  const comment = { ...message(`comment-${issue}`, issue), actor: projectActor('reviewer'), at: '2026-11-30T00:00:01.000Z',
    meta: { ...projectEvent(issue, 2, 'issue.comment'), expected_trigger_id: dispatch.id } }
  return { dispatch, comment }
}
function pauseRouting(h: Host, paused: boolean) {
  const settings = h.runtime.store.settings()
  h.runtime.store.saveSettings({ ...settings, paused })
}
async function acceptCandidate(h: Host, triggerId: string): Promise<Ticket> {
  const routed = await h.route({ kind: 'accept', trigger_id: triggerId, title: 'Do the work', worktree_name: 'project-batch', acknowledgement: 'Accepted',
    plan: '1. Do the work\n2. Verify it' })
  await h.runtime.idle()
  const id = (routed.ticket as { ticket_id: string }).ticket_id
  if (h.runtime.store.tickets.get(id)?.awaitingStart) {
    h.runtime.planUpdate(id, { kind: 'start' } as never)
    await h.runtime.idle()
  }
  return h.runtime.store.tickets.get(id)!
}
const ready = async (h: Host, id: string, summary: string, deliverable?: object) => {
  const result = await h.runTool(`worker-${id}`, 'orchestrator_report', report(summary, deliverable))
  await h.runtime.idle()
  return result
}
const routeToWorker = async (h: Host, host: StdinHost, id: string, trigger: ReturnType<typeof message>) => {
  await deliver(host, trigger)
  await h.runtime.idle()
  await vi.waitFor(() => expect(h.relays(`worker-${id}`).some(item => item.trigger_id === trigger.id)).toBe(true))
}
function snapshot(h: Host) {
  const db = new DatabaseSync(join(h.directory, 'orchestrator.sqlite'), { readOnly: true })
  try {
    const threads = db.prepare("SELECT key, value FROM thread WHERE key LIKE 'org:issue:%' ORDER BY key").all()
    const tickets = db.prepare('SELECT id, value FROM ticket ORDER BY id').all()
    const replica_log = db.prepare("SELECT n, tbl, pk, op, row, at FROM replica_log WHERE tbl IN ('thread', 'ticket') ORDER BY n").all()
    return { thread: threads, ticket: tickets, replica_log }
  } finally { db.close() }
}

it('V1/V2 baseline: an existing own follow wakes for CI and delivers an unlisted reviewer comment', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h)
  try {
    const id = await accept(h, host, message('assigned-baseline', 'baseline'))
    h.runtime.engine.bindThread(id, thread('baseline'), true)
    await waitWorker(h, id)
    await ready(h, id, 'Baseline ready')
    const worker = h.agents.get(`worker-${id}`)!
    worker.status = 'idle'
    const ciFailure = message('ci-baseline', 'baseline', ci)
    await routeToWorker(h, host, id, ciFailure)
    expect(worker.status).toBe('running')
    const ciDisposition = h.runtime.store.triggers.disposition(ciFailure.id)
    expect(ciDisposition?.fanout).toEqual([id])

    const review = message('review-baseline', 'baseline', reviewer)
    await routeToWorker(h, host, id, review)
    expect(h.runtime.store.triggers.disposition(review.id)).toMatchObject({ fanout: [id] })
    expect(h.runtime.store.triggers.disposition(review.id)?.evalId).toBeUndefined()
    expect(h.runtime.store.threads.get('org:issue:baseline')?.pending).not.toContain(review.id)
  } finally { await host.stop(); await h.stop() }
})

it('D6: project delivery, CI and reviewer follow-ups, merged/closed and scoped stop, SQLite and wire projection', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { replica: true })
  try {
    const before = snapshot(h)
    const trigger = { ...message('assigned-file', 'file'), review: true, deliverable: 'file', futureField: 'ignored' }
    const id = await accept(h, host, trigger)
    await waitWorker(h, id)
    const ticket = () => h.runtime.store.tickets.get(id)!
    const assignment = ticket().assignments.at(-1)!.id
    expect(h.runtime.store.threads.get('org:issue:file')?.subscriptions).toEqual([id])
    expect(ticket().follows).toEqual([{ thread: 'org:issue:file', own: true }])
    expect(h.runtime.store.triggers.get(trigger.id)).not.toHaveProperty('futureField')
    expect(h.relays(`worker-${id}`)[0]).toMatchObject({ review: true, deliverable: 'file' })
    await expect(ready(h, id, 'Missing')).rejects.toThrow(/deliverable/i)
    await expect(ready(h, id, 'Wrong kind', { kind: 'answer', text: 'answer' })).rejects.toThrow(/deliverable/i)
    await expect(h.runTool(`worker-${id}`, 'orchestrator_report', { state: 'progress', summary: 'Premature', deliverable: changedFile })).rejects.toThrow(/deliverable/i)
    expect(ticket().assignments.at(-1)?.report?.state).not.toBe('ready')

    await ready(h, id, 'First delivery', changedFile)
    expect(ticket().ended).toBeUndefined()
    expect(ticketStage(ticket())).toEqual({ stage: 'person', action: 'review' })
    const firstReady = snapshot(h)
    const assessments = h.candidates()
    const agent = h.agents.get(`worker-${id}`)!
    agent.status = 'idle'
    await routeToWorker(h, host, id, message('ci-failed', 'file', ci, 'CI failed'))
    expect(agent.status).toBe('running')
    await routeToWorker(h, host, id, message('review-changes', 'file', reviewer, 'Please fix the heading'))
    expect(h.candidates()).toEqual(assessments)
    for (const triggerId of ['ci-failed', 'review-changes']) {
      expect(h.runtime.store.triggers.disposition(triggerId)).toMatchObject({ fanout: [id] })
      expect(h.runtime.store.triggers.disposition(triggerId)?.evalId).toBeUndefined()
      expect(h.runtime.store.threads.get('org:issue:file')?.pending).not.toContain(triggerId)
    }
    const revised = { ...changedFile, note: 'Heading corrected' }
    await ready(h, id, 'Revised delivery', revised)
    expect(ticket().assignments.at(-1)).toMatchObject({ id: assignment, report: { state: 'ready', deliverable: revised } })
    expect(ticket().ended).toBeUndefined()

    const merged = { thread: thread('file'), outcome: 'merged', at: new Date().toISOString() }
    expect(await host.call('thread.closed', merged)).toMatchObject({ result: { ended: [id] } })
    expect(await host.call('thread.closed', merged)).toMatchObject({ result: { ended: [] } })
    expect(ticket().ended).toMatchObject({ outcome: 'merged', by: 'executor' })

    const stopTrigger = { ...message('assigned-stop', 'stop'), review: true, deliverable: 'code' }
    const stopped = await accept(h, host, stopTrigger)
    await waitWorker(h, stopped)
    const stopping = { thread: thread('stop'), reason: 'Reassigned', ticketId: stopped }
    expect(await host.call('thread.stop', stopping)).toMatchObject({ result: { ended: [stopped] } })
    await h.runtime.idle()
    const previous = h.runtime.store.tickets.get(stopped)!
    expect(previous.ended).toMatchObject({ by: 'human', outcome: 'stopped', reason: 'Reassigned' })
    expect(previous.assignments.at(-1)?.state).toBe('ended')
    expect(h.agents.get(`worker-${stopped}`)?.cancel).toHaveBeenCalled()

    const replacement = await accept(h, host, { ...stopTrigger, id: 'assigned-replacement', at: new Date().toISOString() })
    expect(replacement).not.toBe(stopped)
    await waitWorker(h, replacement)
    expect(await host.call('thread.stop', { ...stopping, thread: thread('file'), ticketId: replacement })).toMatchObject({ result: { ended: [] } })
    expect(await host.call('thread.stop', stopping)).toMatchObject({ result: { ended: [] } })
    expect(h.runtime.store.tickets.get(replacement)?.ended).toBeUndefined()
    expect(await host.call('thread.stop', { thread: thread('stop'), reason: 'Withdrawn' })).toMatchObject({ result: { ended: [replacement] } })
    expect(await host.call('thread.closed', { ...merged, outcome: 'invalid' })).toMatchObject({ error: { code: -32602 } })
    expect(await host.call('thread.stop', { ...stopping, ticketId: '' })).toMatchObject({ error: { code: -32602 } })

    const early = await accept(h, host, { ...message('assigned-answer', 'early'), review: true, deliverable: 'answer' })
    await waitWorker(h, early)
    const close = { thread: thread('early'), outcome: 'closed', at: new Date().toISOString() }
    expect(await host.call('thread.closed', close)).toMatchObject({ result: { ended: [] } })
    expect(h.runtime.store.tickets.get(early)?.ended).toBeUndefined()
    await ready(h, early, 'Answer', { kind: 'answer', text: 'Answer text', sources: ['docs/report.md'] })
    expect(h.runtime.store.tickets.get(early)?.ended).toMatchObject({ outcome: 'closed' })

    const after = snapshot(h)
    const threadRow = after.thread.find(row => row.key === 'org:issue:file')!
    const ticketRow = after.ticket.find(row => row.id === id)!
    expect((JSON.parse(String(threadRow.value)) as Thread).subscriptions).toEqual([id])
    expect((JSON.parse(String(ticketRow.value)) as Ticket).assignments.at(-1)).toMatchObject({ id: assignment, report: { deliverable: revised } })
    const ticketChanges = after.replica_log.filter(change => change.tbl === 'ticket' && JSON.parse(String(change.pk)).id === id)
    expect(ticketChanges.some(change => JSON.parse(JSON.parse(String(change.row)).value).assignments.at(-1)?.report?.deliverable?.note === revised.note)).toBe(true)
    expect(after.replica_log.some(change => change.tbl === 'thread' && JSON.parse(String(change.pk)).key === 'org:issue:file'
      && JSON.parse(JSON.parse(String(change.row)).value).subscriptions.includes(id))).toBe(true)

    await vi.waitFor(() => expect(host.pushes.length).toBeGreaterThan(0))
    expect(host.pushes[0].params.changes.every((change: any) => typeof change.n === 'number' && typeof change.table === 'string')).toBe(true)
    host.acknowledgeReplica()
    await vi.waitFor(() => expect(h.runtime.replica.backlog()).toBe(0))
    const wire = host.pushes.flatMap(frame => frame.params.changes).filter(change => ['thread', 'ticket'].includes(change.table))
    expect(wire.some(change => change.table === 'ticket' && change.pk.id === id &&
      JSON.parse(change.row.value).assignments.at(-1)?.report?.deliverable?.note === revised.note)).toBe(true)
    evidence = { before, firstReady, after, wire,
      project: { thread: 'org:issue:file', ticketId: id, assignmentId: assignment, reviewer: reviewer.id, ci: ci.id },
    }
  } finally { await host.stop(); await h.stop() }
})

it('D6 host worker: rejects invalid ready without consuming the event id, then stores code delivery on its assignment', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { local: true })
  try {
    const id = await accept(h, host, { ...message('assigned-code', 'code'), review: true, deliverable: 'code' })
    await waitWorker(h, id)
    const ticket = () => h.runtime.store.tickets.get(id)!
    const taskId = ticket().assignments.at(-1)!.id
    const launch = host.outbound.find(frame => frame.method === 'task.launch')!.params
    expect(JSON.parse(launch.prompt)).toMatchObject({ review: true, deliverable: 'code' })
    const base = { id: 'report', kind: 'report', final: true, text: 'Code ready' }
    const update = (event: object) => host.call('task.update', { taskId, ticketId: id, event })
    expect(await update(base)).toMatchObject({ error: { message: expect.stringMatching(/deliverable/i) } })
    const code = { kind: 'code', repo: 'team/repo', branch: 'issue-code', pr: 17 }
    const event = { ...base, deliverable: code }
    expect(await update(event)).toMatchObject({ result: { ok: true } })
    expect(await update(event)).toMatchObject({ result: { ok: true } })
    expect(ticket().assignments.at(-1)).toMatchObject({ id: taskId, report: { state: 'ready', deliverable: code } })
    expect(ticketStage(ticket())).toEqual({ stage: 'person', action: 'review' })
    expect(await host.call('thread.stop', { thread: thread('code'), reason: 'Withdrawn', ticketId: id })).toMatchObject({ result: { ended: [id] } })
    await vi.waitFor(() => expect(host.outbound).toContainEqual({ method: 'task.stop', params: { taskId, reason: 'Withdrawn' } }))
  } finally { await host.stop(); await h.stop() }
})

it('D6 project Worker transport: Bothost capability launches file and code, then the subprocess receives review and reports again', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { project: true })
  const results = []
  try {
    for (const kind of ['file', 'code']) {
      const trigger = { ...message(`assigned-project-${kind}`, kind), review: true, deliverable: kind,
        meta: { cloisterSource: 'project', kind: 'issue.assigned' } }
      const ticketId = await accept(h, host, trigger)
      const ticket = () => h.runtime.store.tickets.get(ticketId)!
      const assignmentId = ticket().assignments.at(-1)!.id
      await vi.waitFor(() => expect(host.outbound).toContainEqual({ method: 'task.launch', params: {
        taskId: assignmentId, assignmentId, ticketId, triggerId: trigger.id, origin: 'project', title: trigger.text, prompt: expect.any(String),
        worktree: { name: trigger.id }, attempt: 1,
      } }))
      const launch = host.outbound.find(frame => frame.method === 'task.launch' && frame.params.taskId === assignmentId)!.params
      expect(JSON.parse(launch.prompt)).toMatchObject({ review: true, deliverable: kind, delivery_instructions: expect.any(String) })
      expect(h.agents.has(`worker-${ticketId}`)).toBe(false)
      const latest = () => ticket().assignments.at(-1)!
      await vi.waitFor(() => expect(latest().report).toMatchObject({ state: 'ready', deliverable: { kind } }))
      expect(readFileSync(join(h.directory, `${kind}.txt`), 'utf8')).toBe('Initial work')
      const review = message(`project-review-${kind}`, kind, reviewer, 'Fix after review')
      await deliver(host, review)
      await vi.waitFor(() => expect(latest().report).toMatchObject({ state: 'ready', summary: 'Fix after review' }))
      const input = host.outbound.find(frame => frame.method === 'task.input' && frame.params.taskId === assignmentId)!.params
      expect(JSON.parse(input.text)).toMatchObject({ trigger_id: review.id, from: reviewer.id })
      expect(readFileSync(join(h.directory, `${kind}.txt`), 'utf8')).toBe('Fix after review')
      // A Trigger no person wrote (CI) says so on its card: the host of a code Issue's task takes it as data, not the owner's word.
      expect(JSON.parse(input.text)).not.toHaveProperty('human')
      const failed = message(`project-ci-${kind}`, kind, ci, 'CI failed')
      await deliver(host, failed)
      await vi.waitFor(() => expect(latest().report).toMatchObject({ state: 'ready', summary: 'CI failed' }))
      const machine = host.outbound.find(frame => frame.method === 'task.input' && JSON.parse(frame.params.text).trigger_id === failed.id)!.params
      expect(JSON.parse(machine.text)).toMatchObject({ trigger_id: failed.id, from: ci.id, human: false })
      expect(latest().id).toBe(assignmentId)
      expect(await host.call('thread.stop', { thread: thread(kind), ticketId, reason: 'Stopped after review' })).toMatchObject({ result: { ended: [ticketId] } })
      results.push({ kind, launch, input, machine, assignment: latest() })
    }
    const ordinary = await accept(h, host, message('ordinary', 'ordinary'))
    await waitWorker(h, ordinary)
    expect(h.agents.has(`worker-${ordinary}`)).toBe(true)
    evidence.projectWorker = results
  } finally { await host.stop(); await h.stop() }
})

it('D6 #44: keeps project dispatch requirements when an equally explicit comment is the Eval primary', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { project: true })
  const results = []
  try {
    for (const kind of ['file', 'code'] as const) {
      const issue = `batch-${kind}`
      const { dispatch, comment: referenced } = projectBatch(issue, kind)
      const { expected_trigger_id: _expected, ...olderHostMeta } = referenced.meta
      const comment = kind === 'file' ? referenced : { ...referenced, meta: olderHostMeta }
      // The event time selects the primary even when an older host delivers out of order.
      const order = kind === 'file' ? [dispatch, comment] : [comment, dispatch]
      pauseRouting(h, true)
      for (const trigger of order) await deliver(host, trigger)
      expect(h.runtime.store.threads.get(`org:issue:${issue}`)?.pending).toEqual(order.map(trigger => trigger.id))
      pauseRouting(h, false)
      await h.runtime.pump()
      expect(h.runtime.store.threads.get(`org:issue:${issue}`)?.evaluating).toMatchObject({
        primary: comment.id, actor: comment.actor, strength: 'explicit', triggerIds: order.map(trigger => trigger.id),
      })
      const ticket = await acceptCandidate(h, comment.id)
      expect(ticket.mandate).toMatchObject({ actor: comment.actor, strength: 'explicit', basis: { scope: comment.meta } })
      expect(ticket.origin).toEqual({ triggerId: dispatch.id, triggerIds: order.map(trigger => trigger.id) })
      expect(ticket.follows).toEqual([{ thread: `org:issue:${issue}`, own: true }])
      const assignmentId = ticket.assignments.at(-1)!.id
      const latest = () => h.runtime.store.tickets.get(ticket.id)!
      const launch = host.outbound.find(frame => frame.method === 'task.launch' && frame.params.ticketId === ticket.id)?.params
      expect(launch).toMatchObject({ origin: 'project', triggerId: dispatch.id, taskId: assignmentId, assignmentId })
      expect(JSON.parse(launch!.prompt)).toMatchObject({ review: true, deliverable: kind,
        trigger: { trigger_id: dispatch.id }, batch: [{ trigger_id: comment.id }] })
      expect(h.agents.has(`worker-${ticket.id}`)).toBe(false)
      await vi.waitFor(() => expect(latest().assignments.at(-1)?.report).toMatchObject({ state: 'ready', deliverable: { kind } }),
        { timeout: 5000 })
      const invalid = { id: 'missing-delivery', kind: 'report', state: 'ready', final: true, text: 'Missing deliverable' }
      expect(await host.call('task.update', { taskId: assignmentId, ticketId: ticket.id, event: invalid }))
        .toMatchObject({ error: { message: expect.stringContaining(`requires a ${kind} deliverable`) } })
      expect(latest().ended).toBeUndefined()
      expect(ticketStage(latest())).toEqual({ stage: 'person', action: 'review' })
      expect(await host.call('thread.stop', { thread: thread(issue), reason: 'Stop the batch dispatch',
        expectedTriggerId: dispatch.id, expectedTicketId: ticket.id })).toMatchObject({ result: { ended: [ticket.id] } })
      results.push({ kind, origin: ticket.origin, mandate: ticket.mandate, launch, report: latest().assignments.at(-1)?.report })
    }
    evidence.projectBatch = results
  } finally { await host.stop(); await h.stop() }
})

it('D6 #44: never lends project dispatch identity to a different generation, unrelated message or disallowed peer', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { project: true, trustedSources: [] })
  try {
    const settings = h.runtime.store.settings()
    h.runtime.store.saveSettings({ ...settings, policy: { ...settings.policy,
      sources: { ...settings.policy.sources, project: { allowed: [{ id: 'dispatcher' }, { id: 'reviewer' }] } } } })
    for (const scenario of ['generation', 'project', 'expected-origin', 'ordinary', 'disallowed-dispatch', 'disallowed-comment', 'withdrawn'] as const) {
      const issue = `batch-${scenario}`
      const { dispatch, comment } = projectBatch(issue, 'file')
      if (scenario === 'generation') comment.meta.generation++
      if (scenario === 'project') comment.meta.project_id = 'different-project'
      if (scenario === 'expected-origin') comment.meta.expected_trigger_id = 'different-dispatch'
      if (scenario === 'disallowed-dispatch') dispatch.actor = projectActor('outsider')
      if (scenario === 'disallowed-comment') comment.actor = projectActor('outsider')
      const dispatched = scenario === 'disallowed-comment'
      const late = scenario === 'ordinary' ? { ...comment, meta: {} } : comment
      const primary = dispatched ? dispatch : late
      pauseRouting(h, true)
      const addressed = 'direct' as const
      await deliver(host, { ...dispatch, addressed })
      await deliver(host, { ...late, addressed })
      pauseRouting(h, false)
      await h.runtime.pump()
      if (scenario === 'withdrawn') {
        const earlier = h.runtime.engine.candidate(comment.id)!
        expect(earlier.triggers.map(trigger => trigger.id)).toEqual([dispatch.id, comment.id])
        expect(await host.call('thread.stop', {
          thread: thread(issue), reason: 'Withdraw during evaluation', expectedTriggerId: dispatch.id,
        })).toMatchObject({ result: { ended: [] } })
        await h.runtime.pump()
        expect(() => h.runtime.engine.decide(comment.id, { evalId: earlier.evalId, kind: 'accept',
          title: 'Late', scope: 'Late', reason: 'Late' })).toThrow()
        expect(h.runtime.engine.candidate(dispatch.id)).toBeUndefined()
        expect(h.runtime.engine.candidate(comment.id)?.triggers.map(trigger => trigger.id)).toEqual([comment.id])
      }
      expect(h.runtime.store.threads.get(`org:issue:${issue}`)?.evaluating?.primary).toBe(primary.id)
      const ticket = await acceptCandidate(h, primary.id)
      expect(ticket.mandate).toMatchObject({ actor: primary.actor, strength: 'explicit' })
      expect(ticket.origin.triggerId).toBe(primary.id)
      await waitWorker(h, ticket.id)
      expect(h.agents.has(`worker-${ticket.id}`)).toBe(!dispatched)
      expect(host.outbound.some(frame => frame.method === 'task.launch' && frame.params.ticketId === ticket.id)).toBe(dispatched)
      if (!dispatched) {
        expect(ticket.follows).toBeUndefined()
        await ready(h, ticket.id, 'Ordinary delivery')
        expect(h.runtime.store.tickets.get(ticket.id)?.ended?.outcome).toBe('completed')
      }
    }
  } finally { await host.stop(); await h.stop() }
})

it('D6: withdraws a pending dispatch by origin and leaves same-assignee replacements running', async () => {
  const h = await startRuntime()
  const host = await stdinHost(h, { project: true })
  try {
    const issue = 'withdrawal'
    const assigned = (id: string) => ({ ...message(id, issue), review: true, deliverable: 'code',
      meta: { cloisterSource: 'project', kind: 'issue.assigned' } })
    const first = assigned('pending-withdrawal')
    await deliver(host, first)
    await h.runtime.pump()
    const candidate = h.runtime.engine.candidate(first.id)!
    expect(candidate.triggers.map(t => t.id)).toEqual([first.id])
    const stop = { thread: thread(issue), reason: 'Reassigned before acceptance', expectedTriggerId: first.id, expectedTicketId: null }
    expect(await host.call('thread.stop', stop)).toMatchObject({ result: { ended: [] } })
    expect(h.runtime.engine.candidate(first.id)).toBeUndefined()
    expect(() => h.runtime.engine.decide(first.id, { evalId: candidate.evalId, kind: 'accept', title: 'Late', scope: 'Late',
      reason: 'Late', worktreeName: 'late' })).toThrow()
    await expect(h.route({ kind: 'accept', trigger_id: first.id, title: 'Late', worktree_name: 'late', acknowledgement: 'Late' })).rejects.toThrow()
    expect(h.runtime.store.tickets.list()).toHaveLength(0)

    const unseen = assigned('reordered-withdrawal')
    expect(await host.call('thread.closed', { thread: thread(issue), outcome: 'closed', at: new Date().toISOString(),
      expectedTriggerId: unseen.id, expectedTicketId: null })).toMatchObject({ result: { ended: [] } })
    expect(await host.call('source.deliver', { trigger: unseen })).toMatchObject({ result: { accepted: true, duplicate: true } })
    await h.runtime.idle()
    expect(h.runtime.engine.candidate(unseen.id)).toBeUndefined()

    const next = assigned('accepted-replacement')
    const original = await accept(h, host, next)
    await waitWorker(h, original)
    expect(await host.call('thread.stop', { ...stop, expectedTicketId: original })).toMatchObject({ result: { ended: [] } })
    expect(await host.call('thread.stop', stop)).toMatchObject({ result: { ended: [] } })
    expect(h.runtime.store.tickets.get(original)?.ended).toBeUndefined()

    const liveStop = { ...stop, expectedTriggerId: next.id, expectedTicketId: original, reason: 'Stop running worker' }
    expect(await host.call('thread.stop', liveStop)).toMatchObject({ result: { ended: [original] } })
    await h.runtime.idle()
    expect(h.runtime.store.tickets.get(original)?.ended).toMatchObject({ outcome: 'stopped' })
    await vi.waitFor(() => expect(host.outbound.some(frame => frame.method === 'task.stop'
      && frame.params.taskId === h.runtime.store.tickets.get(original)?.assignments.at(-1)?.id)).toBe(true))

    const replacement = await accept(h, host, assigned('second-replacement'))
    await waitWorker(h, replacement)
    expect(await host.call('thread.stop', liveStop)).toMatchObject({ result: { ended: [] } })
    expect(h.runtime.store.tickets.get(replacement)?.ended).toBeUndefined()
    expect(await host.call('thread.closed', { thread: thread(issue), outcome: 'closed', at: new Date().toISOString(),
      expectedTriggerId: 'second-replacement', expectedTicketId: replacement })).toMatchObject({ result: { ended: [replacement] } })
    expect(h.runtime.store.tickets.get(replacement)?.ended).toMatchObject({ outcome: 'closed' })
  } finally { await host.stop(); await h.stop() }
})

it.skipIf(!process.env.D6_DATABASE_URL)('D6 device SSE: interrupts a running assignment beside an open turn, fences a pending Eval and allows the same assignee', async () => {
  const cloister = process.env.D6_CLOISTER_DIR ?? fileURLToPath(new URL('../../../../precinct-cloister/', import.meta.url))
  const entry = pathToFileURL(join(cloister, 'e2e', 'cloud-env.ts')).href
  const { call, openStream, startCloud } = await import(/* @vite-ignore */ entry)
  vi.stubEnv('DATABASE_URL', process.env.D6_DATABASE_URL)
  vi.stubEnv('CLOISTER_E2E_REAL_BOT', undefined)
  vi.stubEnv('CLOISTER_E2E_WECOM', undefined)
  const cloud = await startCloud('d6-device-stop', { bothost: true, sandbox: false, fakeOrch: true,
    members: [{ userid: 'lisi', name: 'Worker', department: [2] }] })
  try {
    const { token, device } = await cloud.enroll('lisi', 'Worker')
    const http = (method: string, path: string, body?: object) => call(method, cloud.bothost + path, { token, body })
    const register = await http('POST', '/v1/bot/instances', { device_id: device })
    expect(register.status).toBe(201)
    const activate = await http('POST', '/v1/bot/instances/' + register.json.instance_id + '/activate', {})
    expect(activate.status).toBe(200)
    const stream = openStream(cloud.access, token)
    const h = await startRuntime()
    const host = await stdinHost(h, { project: true })
    try {
      const issue = 'device-stop'
      const scope = { issue_id: issue, project_id: 'proj_d6_device', org_user_id: 'lisi', actor: 'creator' }
      const project = async (body: object) => {
        const r = await call('POST', cloud.bothost + '/internal/v1/bot/project', { token: cloud.serviceToken, body: { ...scope, ...body } })
        expect(r.status, JSON.stringify(r.json)).toBe(202)
        return r.json
      }
      const assign = (generation: number) => project({ kind: 'issue.assigned', generation, expected_ticket_id: null,
        event_id: 'evt_device_assign_' + generation, title: 'Device work', text: 'Do the work', deliverable: 'file', review: true })
      const assignTurn = async (id: string) => {
        const frame = await stream.waitFor((e: any) => e.type === 'bot.turn' && e.turn.triggers.some((t: any) => t.id === id))
        expect(frame).toBeTruthy()
        const raw = frame.turn.triggers.find((t: any) => t.id === id)
        const trigger = { ...raw, source: 'org', threads: [thread(issue)],
          meta: { ...raw.meta, cloisterSource: raw.source } }
        await deliver(host, trigger)
        await h.runtime.pump()
        return frame.turn.turn_id as string
      }
      const acceptOnDevice = async (id: string) => {
        const result = await h.route({ kind: 'accept', trigger_id: id, title: 'Device work', worktree_name: 'device-work', acknowledgement: 'Accepted on device' })
        const ticketId = (result.ticket as { ticket_id: string }).ticket_id
        expect(h.runtime.store.tickets.get(ticketId)?.awaitingStart).toBe(true)
        expect(h.runtime.planUpdate(ticketId, { kind: 'start' } as never)).toMatchObject({ applied: true })
        await waitWorker(h, ticketId)
        return ticketId
      }
      const stop = async (generation: number, id: string) => {
        const event_id = 'evt_device_stop_' + generation
        await project({ kind: 'thread.stop', generation, expected_trigger_id: id, expected_ticket_id: null,
          event_id, reason: 'Withdraw on active device' })
        const frame = await stream.waitFor((e: any) => e.project_command?.event_id === event_id, 5000)
        expect(frame).toBeTruthy()
        const command = frame.project_command
        expect(command.params).toMatchObject({ expectedTriggerId: id, expectedTicketId: null, thread: thread(issue) })
        return command
      }
      const ack = async (control: { event_id: string; turn_id: string }) => {
        expect((await http('POST', '/v1/bot/project/commands/' + control.event_id + '/ack', { turn_id: control.turn_id })).status).toBe(204)
      }
      const finishTurn = async (turn_id: string) => expect((await http('POST', '/v1/bot/outbox', { turn_id, messages: [] })).status).toBe(200)

      const first = (await assign(1)).trigger_id
      const firstTurn = await assignTurn(first)
      const running = await acceptOnDevice(first)
      const assignmentId = h.runtime.store.tickets.get(running)!.assignments.at(-1)!.id
      expect(host.workerExited(assignmentId)).toBe(false)
      const oldStop = await stop(1, first)
      expect(await host.call(oldStop.method, oldStop.params)).toMatchObject({ result: { ended: [running] } })
      await vi.waitFor(() => expect(host.outbound.some(frame => frame.method === 'task.stop'
        && frame.params.taskId === assignmentId)).toBe(true))
      await host.waitForWorkerExit(assignmentId)
      expect(h.runtime.store.tickets.get(running)?.ended).toMatchObject({ outcome: 'stopped' })
      await ack(oldStop)
      await finishTurn(firstTurn)

      const pending = (await assign(2)).trigger_id
      const pendingTurn = await assignTurn(pending)
      expect(h.runtime.engine.candidate(pending)).toBeDefined()
      const pendingStop = await stop(2, pending)
      expect(await host.call(pendingStop.method, pendingStop.params)).toMatchObject({ result: { ended: [] } })
      await expect(h.route({ kind: 'accept', trigger_id: pending, title: 'Stale', worktree_name: 'stale', acknowledgement: 'Late' })).rejects.toThrow()
      const replacement = (await assign(3)).trigger_id
      await finishTurn(pendingTurn)
      expect(await stream.waitFor((e: any) => e.type === 'bot.turn' && e.turn.triggers.some((t: any) => t.id === replacement), 250)).toBeUndefined()
      await ack(pendingStop)
      const nextTurn = await assignTurn(replacement)
      const next = await acceptOnDevice(replacement)
      expect(await host.call(oldStop.method, oldStop.params)).toMatchObject({ result: { ended: [] } })
      expect(await host.call(pendingStop.method, pendingStop.params)).toMatchObject({ result: { ended: [] } })
      expect(h.runtime.store.tickets.get(next)?.ended).toBeUndefined()
      await finishTurn(nextTurn)
      if (process.env.D6_DEVICE_STOP_REPORT) writeFileSync(process.env.D6_DEVICE_STOP_REPORT, JSON.stringify({
        running: { trigger: first, ticket: running, outcome: 'stopped', stopWhileTurnOpen: true, workerExitedBeforeTurnAck: true },
        pending: { trigger: pending, candidateWithdrawn: true, lateAcceptanceRejected: true },
        replacement: { trigger: replacement, ticket: next, previousStopReplayAffected: false }
      }, null, 2) + '\n')
    } finally { await host.stop(); await h.stop(); await stream.close() }
  } finally { await cloud.stop(); vi.unstubAllEnvs() }
}, 120_000)
