import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { readFileSync, writeFileSync } from 'node:fs'
import { connect, createServer, type Socket } from 'node:net'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { createInterface } from 'node:readline'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { startRuntime } from '../tests/fixtures/host.ts'

const cloister = process.env.D6_CLOISTER_DIR ?? fileURLToPath(new URL('../../../../precinct-cloister/', import.meta.url))
const cloisterEntry = (entry: string) => pathToFileURL(join(cloister, 'e2e', entry)).href

it.skipIf(!process.env.D6_DATABASE_URL)('real Bothost delivers project launches, worker reports and review inputs', async () => {
  const { startCloud } = await import(/* @vite-ignore */ cloisterEntry('cloud-env.ts'))
  const { hostToken } = await import(/* @vite-ignore */ cloisterEntry('engine.ts'))
  const { Client } = createRequire(cloisterEntry('cloud-env.ts'))('pg')
  vi.stubEnv('DATABASE_URL', process.env.D6_DATABASE_URL)
  vi.stubEnv('CLOISTER_E2E_REAL_BOT', undefined)
  vi.stubEnv('CLOISTER_E2E_WECOM', undefined)
  const cloud = await startCloud('d6-bothost', { bothost: true, sandbox: false, fakeOrch: true, project: false,
    bothostEnv: { CLOISTER_LOCAL_TASKS: 'off' }, members: [{ userid: 'lisi', name: 'Worker', department: [2] }] })
  const sql = new Client({ connectionString: cloud.databaseUrl })
  const h = await startRuntime()
  const workers = new Set<ReturnType<typeof spawn>>()
  const sockets = new Set<Socket>()
  const trace: { direction: string; method: string; params: any }[] = []
  const [hostname, port] = cloud.dailyHost.split(':')
  let holdReportPush = true
  let blockedPush: (() => void) | undefined
  const record = (line: string, direction: string) => {
    const frame = JSON.parse(line)
    if (frame.method && frame.method !== 'host.hello') trace.push({ direction, method: frame.method, params: frame.params })
    return frame
  }
  const bridge = createServer(engine => {
    const host = connect({ host: hostname, port: Number(port) })
    for (const socket of [engine, host]) {
      sockets.add(socket)
      socket.on('error', () => socket.destroy())
    }
    engine.on('close', () => host.destroy())
    host.on('close', () => engine.destroy())
    createInterface({ input: engine }).on('line', line => {
      const frame = record(line, 'engine->host')
      const write = () => host.write(line + '\n')
      if (holdReportPush && frame.method === 'replica.push' && frame.params.changes.some((change: any) =>
        change.table === 'ticket' && String(change.row?.value).includes('Initial work'))) {
        blockedPush = write
        holdReportPush = false
      } else write()
    })
    createInterface({ input: host }).on('line', line => {
      record(line, 'host->engine')
      engine.write(line + '\n')
    })
  })
  const command = async (body: object) => {
    const response = await fetch(cloud.bothost + '/internal/v1/bot/project', { method: 'POST',
      headers: { 'content-type': 'application/json', authorization: 'Bearer ' + cloud.serviceToken }, body: JSON.stringify(body) })
    const result = await response.json()
    expect(response.status, JSON.stringify(result)).toBe(202)
    return result
  }

  try {
    await sql.connect()
    await cloud.enroll('lisi', 'Worker')
    const endpoint = join(h.directory, 'bothost.sock')
    await new Promise<void>(resolve => bridge.listen(endpoint, resolve))
    vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
    vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', hostToken(cloud.serviceToken, 'lisi', 'dr_d6'))
    const exit = vi.spyOn(daily.lifecycle, 'exit').mockImplementation(() => {})
    const fiber = h.ctx.plugin(daily)
    const transport = cloud.fakeOrch!
    const evidence = []
    const retry = { timeout: 15_000, interval: 50 }
    try {
      await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'), retry)
      for (const kind of ['file', 'code']) {
        const issue = { project_id: 'proj_d6', issue_id: `iss_${kind}`, org_user_id: 'lisi', generation: 1 }
        const source = await command({ ...issue, event_id: `evt_d6_assigned_${kind}`, kind: 'issue.assigned', actor: 'd6_creator',
          title: `D6 ${kind}`, text: 'Start the work', deliverable: kind, review: true, expected_ticket_id: null,
          ...(kind === 'code' ? { repo: 'team/repo' } : {}) })
        const triggerId = source.trigger_id
        await vi.waitFor(() => expect(h.runtime.store.triggers.get(triggerId)?.meta).toMatchObject({ cloisterSource: 'project', kind: 'issue.assigned' }), retry)
        const decision = await h.route({ kind: 'accept', trigger_id: triggerId, title: `D6 ${kind}`, worktree_name: `project-${kind}`, acknowledgement: 'Accepted' })
        const ticketId = (decision.ticket as { ticket_id: string }).ticket_id
        // ADR 0008: the dispatch waits in awaiting_start until the panel starts it.
        if (h.runtime.store.tickets.get(ticketId)?.awaitingStart) h.runtime.planUpdate(ticketId, { kind: 'start' } as never)
        const ticket = () => h.runtime.store.tickets.get(ticketId)!
        const assignment = () => ticket().assignments.at(-1)!
        const assignmentId = assignment().id
        await vi.waitFor(() => expect(trace.some(f => f.method === 'task.launch' && f.params.taskId === assignmentId)).toBe(true), retry)
        const launch = trace.find(f => f.method === 'task.launch' && f.params.taskId === assignmentId)!.params
        // Bothost 0.1.0 validates the legacy wire shape before allocating the cloud worker.
        expect(launch).toEqual({ taskId: assignmentId, assignmentId, ticketId, triggerId, origin: 'project', prompt: expect.any(String), title: `D6 ${kind}` })
        const numberOfTasks = evidence.length + 1
        await vi.waitFor(() => expect(transport.created).toHaveLength(numberOfTasks), retry)
        const cloudTask = transport.created.at(-1)!
        const worker = spawn(process.execPath, [fileURLToPath(new URL('../../../e2e/d6-project-worker.mjs', import.meta.url)), h.directory, launch.prompt])
        workers.add(worker)
        const reports: Promise<unknown>[] = []
        createInterface({ input: worker.stdout }).on('line', line => {
          const { state, text, deliverable } = JSON.parse(line)
          reports.push(transport.emit(cloudTask, { type: 'report', run: 1, summary: text, report: { state, summary: text, deliverable } }))
        })

        await vi.waitFor(() => expect(assignment().report).toMatchObject({ state: 'ready', summary: 'Initial work', deliverable: { kind } }), retry)
        const initialReport = assignment().report!.sourceEventId!
        const acknowledged = async () => (await sql.query('SELECT acked FROM bot_project_task_updates WHERE task_id = $1 AND event_id = $2',
          [cloudTask, initialReport])).rows[0]?.acked
        if (kind === 'file') {
          await vi.waitFor(() => expect(blockedPush).toBeTypeOf('function'), retry)
          const delivered = trace.find(f => f.method === 'task.update' && f.params.event.id === initialReport)
          expect(delivered?.params.requireReplica).toBe(true)
          expect(await acknowledged()).toBe(false)
          expect((await sql.query(`SELECT 1 FROM bot_changes WHERE org_user_id = 'lisi' AND change->>'table' = 'ticket'
            AND change #>> '{row,value}' LIKE $1`, ['%' + initialReport + '%'])).rowCount).toBe(0)
          blockedPush!()
        }
        await vi.waitFor(async () => expect(await acknowledged()).toBe(true), retry)
        expect((await sql.query(`SELECT 1 FROM bot_changes WHERE org_user_id = 'lisi' AND change->>'table' = 'ticket'
          AND change #>> '{row,value}' LIKE $1`, ['%' + initialReport + '%'])).rowCount).toBeGreaterThan(0)
        const review = await command({ ...issue, event_id: `evt_d6_review_${kind}`, kind: 'issue.review', actor: 'd6_reviewer',
          text: 'Changes from the reviewer', human: kind === 'file', expected_trigger_id: triggerId, expected_ticket_id: ticketId })
        await vi.waitFor(() => expect(transport.inputs.some((input: { task: string }) => input.task === cloudTask)).toBe(true), retry)
        const input = transport.inputs.find((item: { task: string }) => item.task === cloudTask)!
        expect(JSON.parse(input.text)).toMatchObject({ trigger_id: review.trigger_id, from: 'd6_reviewer' })
        worker.stdin.write(JSON.stringify(input) + '\n')
        await vi.waitFor(() => expect(assignment()).toMatchObject({ id: assignmentId,
          report: { state: 'ready', summary: 'Changes from the reviewer', deliverable: { kind } } }), retry)
        await Promise.all(reports)
        expect(readFileSync(join(h.directory, `${kind}.txt`), 'utf8')).toBe('Changes from the reviewer')
        expect(ticket().ended).toBeUndefined()
        await command({ ...issue, event_id: `evt_d6_stop_${kind}`, kind: 'thread.stop', actor: 'd6_creator',
          reason: 'Verification complete', expected_trigger_id: triggerId, expected_ticket_id: ticketId })
        await vi.waitFor(() => expect(ticket().ended).toMatchObject({ by: 'human', outcome: 'stopped', reason: 'Verification complete' }), retry)
        await vi.waitFor(() => expect(transport.cancelled).toContain(cloudTask), retry)
        expect(h.runtime.store.triggers.disposition(review.trigger_id)?.evalId).toBeUndefined()
        evidence.push({ kind, launch, cloudTask, input, assignment: assignment(), end: ticket().ended,
          updates: trace.filter(f => f.method === 'task.update' && f.params.taskId === assignmentId).map(f => f.params) })
      }
      if (process.env.D6_BOTHOST_REPORT) writeFileSync(process.env.D6_BOTHOST_REPORT, JSON.stringify(evidence, null, 2) + '\n')
    } finally { fiber.dispose(); exit.mockRestore() }
  } finally {
    for (const worker of workers) {
      if (worker.exitCode !== null || worker.signalCode !== null) continue
      const exited = once(worker, 'exit')
      worker.stdin?.end()
      await exited
    }
    for (const socket of sockets) socket.destroy()
    if (bridge.listening) await new Promise<void>(resolve => bridge.close(() => resolve()))
    await h.stop()
    await sql.end()
    await cloud.stop()
    vi.unstubAllEnvs()
  }
}, 120_000)
