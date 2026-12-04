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

it.skipIf(!process.env.D6_DATABASE_URL)('real Project and Bothost deliver project launches behind the start gate, worker reports and review inputs', async () => {
  const { call, startCloud } = await import(/* @vite-ignore */ cloisterEntry('cloud-env.ts'))
  const { hostToken } = await import(/* @vite-ignore */ cloisterEntry('engine.ts'))
  const { chooseCloud } = await import(/* @vite-ignore */ cloisterEntry('project-cloud-consent.ts'))
  const projectSource = (file: string) => pathToFileURL(join(cloister, 'services', file)).href
  const { connect: connectDb } = await import(/* @vite-ignore */ projectSource('access/src/db.ts'))
  const { EventHub } = await import(/* @vite-ignore */ projectSource('access/src/events.ts'))
  const { Flow, lockIssue } = await import(/* @vite-ignore */ projectSource('project/src/flow.ts'))
  const { applyGiteaEvent } = await import(/* @vite-ignore */ projectSource('project/src/code-deliveries.ts'))
  const { Client } = createRequire(cloisterEntry('cloud-env.ts'))('pg')
  vi.stubEnv('DATABASE_URL', process.env.D6_DATABASE_URL)
  vi.stubEnv('CLOISTER_E2E_REAL_BOT', undefined)
  vi.stubEnv('CLOISTER_E2E_WECOM', undefined)
  // Bothost answers a project command only for an Issue the real Project holds (its issues, offers and outbox rows):
  // without Project the first command fails on the missing tables.
  const cloud = await startCloud('d6-bothost', { bothost: true, sandbox: false, fakeOrch: true, project: true,
    bothostEnv: { CLOISTER_LOCAL_TASKS: 'off' }, projectEnv: { GITEA_URL: '' },
    members: [{ userid: 'lisi', name: 'Worker', department: [2] }, { userid: 'd6_creator', name: 'Creator', department: [2] },
      { userid: 'd6_reviewer', name: 'Reviewer', department: [2] }] })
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
  const api = async (method: string, path: string, token: string, body?: unknown, status = 200) => {
    const response = await call(method, cloud.project + '/v1/projects' + path, { token, body })
    expect(response.status, method + ' ' + path + ' ' + JSON.stringify(response.json)).toBe(status)
    return response.json
  }
  // Runs Project's own review handling in a transaction, as its HTTP and webhook routes do.
  const inProject = async (apply: (client: unknown, flow: unknown) => Promise<void>) => {
    const db = connectDb(cloud.databaseUrl)
    const client = await db.connect()
    try {
      await client.query('BEGIN')
      await apply(client, new Flow(new EventHub(db, cloud.databaseUrl)))
      await client.query('COMMIT')
    } catch (error) {
      await client.query('ROLLBACK')
      throw error
    } finally {
      client.release()
      await db.end()
    }
  }

  try {
    await sql.connect()
    const worker = await cloud.enroll('lisi', 'Worker')
    const creator = await cloud.enroll('d6_creator', 'Creator')
    const reviewer = await cloud.enroll('d6_reviewer', 'Reviewer')
    const project = await api('POST', '', creator.token, { name: 'D6 Bothost' }, 201)
    for (const user_id of ['lisi', 'd6_reviewer']) await api('POST', `/${project.id}/members`, creator.token, { user_id })
    await sql.query('INSERT INTO project_repos(project_id,repo,upstream_id) VALUES ($1,$2,$3)', [project.id, 'team/repo', 17])
    const board = () => api('GET', `/${project.id}/board`, reviewer.token)
    const issueState = async (id: string) => (await board()).issues.find((item: { id: string }) => item.id === id)?.state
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
        const issue = await api('POST', `/${project.id}/issues`, creator.token, { title: `D6 ${kind}`, body: 'Start the work',
          assignee: 'lisi', kind, review: true, ...(kind === 'code' ? { repo: 'team/repo' } : {}) }, 201)
        const issuePath = `/${project.id}/issues/${issue.id}`
        const triggerId = await chooseCloud(cloud.databaseUrl, issue.id, 'lisi')
        await vi.waitFor(() => expect(h.runtime.store.triggers.get(triggerId)?.meta).toMatchObject({ cloisterSource: 'project', kind: 'issue.assigned' }), retry)
        const decision = await h.route({ kind: 'accept', trigger_id: triggerId, title: `D6 ${kind}`, worktree_name: `project-${kind}`, acknowledgement: 'Accepted' })
        const ticketId = (decision.ticket as { ticket_id: string }).ticket_id
        // ADR 0008 决定 3: the member's cloud engine holds every project dispatch until its assignee starts it.
        expect(h.runtime.store.tickets.get(ticketId)?.awaitingStart).toBe(true)
        await vi.waitFor(async () => expect(await issueState(issue.id)).toBe('awaiting'), retry)
        expect(trace.some(f => f.method === 'task.launch' && f.params.ticketId === ticketId)).toBe(false)
        expect(transport.created).toHaveLength(evidence.length)
        await api('POST', issuePath + '/start', creator.token, {}, 403)
        await api('POST', issuePath + '/start', worker.token, {})
        await vi.waitFor(() => expect(trace.find(f => f.method === 'plan.update' && f.params.id === ticketId)?.params)
          .toEqual({ id: ticketId, change: { kind: 'start' } }), retry)
        await vi.waitFor(() => expect(h.runtime.store.tickets.get(ticketId)?.awaitingStart).toBeUndefined(), retry)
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
        const workerProcess = spawn(process.execPath, [fileURLToPath(new URL('../../../e2e/d6-project-worker.mjs', import.meta.url)), h.directory, launch.prompt])
        workers.add(workerProcess)
        const reports: Promise<unknown>[] = []
        createInterface({ input: workerProcess.stdout }).on('line', line => {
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
        if (kind === 'file') {
          // A cloud file delivery reaches 待评审 only with the sandbox's revision proposal, which the fake orchestrator
          // does not make: the reviewer's change request is applied as the reviews route applies it.
          await inProject(async (client, flow: any) =>
            flow.rework(client, await lockIssue(client, project.id, issue.id), 'd6_reviewer', 'Changes from the reviewer', true))
        } else {
          // Gitea owns a code Issue's review: its CI failure is applied as Project's webhook handler applies it.
          await inProject((client, flow) => applyGiteaEvent(client, flow, { id: 'gitea_d6_ci', type: 'ci', ci: 'failure', body: 'Changes from the reviewer', project_id: project.id,
            issue_id: issue.id, generation: issue.generation, ticket_id: ticketId, repo: 'team/repo', branch: 'issue-code', pr: 17,
            sha: 'd6c0de', actor: 'gitea', url: '' }))
        }
        await vi.waitFor(() => expect(transport.inputs.some((input: { task: string }) => input.task === cloudTask)).toBe(true), retry)
        const input = transport.inputs.find((item: { task: string }) => item.task === cloudTask)!
        const review = JSON.parse(input.text)
        expect(review).toMatchObject({ text: 'Changes from the reviewer', from: kind === 'file' ? 'd6_reviewer' : 'project' })
        expect(h.runtime.store.triggers.get(review.trigger_id)).toMatchObject({ human: kind === 'file' })
        workerProcess.stdin.write(JSON.stringify(input) + '\n')
        await vi.waitFor(() => expect(assignment()).toMatchObject({ id: assignmentId,
          report: { state: 'ready', summary: 'Changes from the reviewer', deliverable: { kind } } }), retry)
        await Promise.all(reports)
        expect(readFileSync(join(h.directory, `${kind}.txt`), 'utf8')).toBe('Changes from the reviewer')
        expect(ticket().ended).toBeUndefined()
        await api('POST', issuePath + '/close', creator.token, { reason: 'Verification complete' })
        await vi.waitFor(() => expect(ticket().ended).toMatchObject({ by: 'human', outcome: 'stopped', reason: 'Verification complete' }), retry)
        await vi.waitFor(() => expect(transport.cancelled).toContain(cloudTask), retry)
        expect(h.runtime.store.triggers.disposition(review.trigger_id)?.evalId).toBeUndefined()
        evidence.push({ kind, issue: issue.id, start: trace.find(f => f.method === 'plan.update' && f.params.id === ticketId)!.params, launch, cloudTask, input, assignment: assignment(), end: ticket().ended,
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
