import { createServer, type Socket } from 'node:net'
import { once } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import type { LoggedChange } from '../src/app/replica.ts'
import { startRuntime } from '../tests/fixtures/host.ts'

it('replicates a project report with its receipt before acknowledging the delivery', async () => {
  const h = await startRuntime()
  const server = createServer()
  let socket: Socket | undefined
  const pending = new Map<number, (result: any) => void>()
  const shared = new Map<string, LoggedChange>()
  const keyOf = (change: LoggedChange) => JSON.stringify([change.table, change.pk])
  const deferred: { id: number; changes: LoggedChange[] }[] = []
  let block = false
  let sequence = 0
  const send = (frame: object) => socket!.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const call = (method: string, params: object) => new Promise<any>(resolve => {
    const id = ++sequence
    pending.set(id, resolve)
    send({ id, method, params })
  })
  const commit = (id: number, changes: LoggedChange[]) => {
    for (const change of changes) shared.set(keyOf(change), change)
    send({ id, result: { ok: true } })
  }
  server.on('connection', connection => {
    socket = connection
    createInterface({ input: connection }).on('line', line => {
      const frame = JSON.parse(line)
      if (!frame.method) {
        pending.get(frame.id)?.(frame)
        pending.delete(frame.id)
        return
      }
      const respond = (result: object) => send({ id: frame.id, result })
      switch (frame.method) {
        case 'host.hello':
          respond({ host: { name: 'alcove-daily', version: 'test' }, mode: 'org', capabilities: ['task.project'],
            trustedSources: ['org'], now: new Date().toISOString(), replica: { origin: 'device' } })
          break
        case 'replica.push':
          if (block) deferred.push({ id: frame.id, changes: frame.params.changes })
          else commit(frame.id, frame.params.changes)
          break
        case 'replica.log.pull': respond({ events: [], length: 0 }); break
        case 'channel.send': respond({ status: 'sent' }); break
        case 'task.launch': respond({ accepted: true }); break
        default: respond({ ok: true })
      }
    })
  })
  const dir = mkdtempSync('/tmp/m7-replica-')
  const endpoint = join(dir, 'host.sock')
  server.listen(endpoint)
  await once(server, 'listening')
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'd6-local')
  const source = h.ctx.plugin(daily)
  try {
    await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
    expect(await call('replica.apply', { changes: [], done: true })).toMatchObject({ result: { applied: 0 } })
    const trigger = { id: 'project-assignment', source: 'org', threads: [{ source: 'org', id: 'issue:report' }],
      actor: { source: 'project', id: 'reviewer' }, human: true, addressed: 'direct', text: 'Prepare the report',
      at: new Date().toISOString(), review: true, deliverable: 'file',
      meta: { cloisterSource: 'project', kind: 'issue.assigned', project_id: 'project', issue_id: 'report', generation: 1 } }
    expect(await call('source.deliver', { trigger })).toMatchObject({ result: { accepted: true } })
    await h.runtime.pump()
    const accepted = await h.route({ kind: 'accept', trigger_id: trigger.id, title: trigger.text,
      worktree_name: 'report', acknowledgement: 'I will prepare the report' })
    const ticketId = (accepted.ticket as { ticket_id: string }).ticket_id
    // ADR 0008: the dispatch waits in awaiting_start until the panel starts it.
    // A host with neither a panel (`tickets`) nor the cloud start card cannot start a gated dispatch, so it is not gated.
    expect(h.runtime.store.tickets.get(ticketId)?.awaitingStart).toBeUndefined()
    const ticket = () => h.runtime.store.tickets.get(ticketId)!
    await vi.waitFor(() => expect(ticket().assignments.at(-1)?.state).toBe('running'))
    await vi.waitFor(() => expect(h.runtime.replica.backlog()).toBe(0))

    block = true
    // The normal batch limit would split the receipt from the report.
    h.runtime.store.atomic(() => {
      for (let i = 0; i < 199; i++) h.runtime.store.set(`d6-unrelated:${i}`, i)
    })
    const event = { id: 'report-ready', kind: 'report', state: 'ready', text: 'Ready for review',
      deliverable: { kind: 'file', paths: ['report.md'] } }
    const update = { taskId: ticket().assignments.at(-1)!.id, ticketId, event, requireReplica: true }
    let answered = false
    const response = call('task.update', update).then(frame => { answered = true; return frame })
    await vi.waitFor(() => expect(deferred).toHaveLength(1))
    const prefix = deferred.shift()!
    expect(prefix.changes).toHaveLength(199)
    expect(prefix.changes.every(change => String(change.pk.key).startsWith('d6-unrelated:'))).toBe(true)
    commit(prefix.id, prefix.changes)
    await vi.waitFor(() => expect(deferred).toHaveLength(1))
    await new Promise(resolve => setTimeout(resolve, 100))
    expect(answered).toBe(false)
    const rejected = deferred.shift()!
    expect(rejected.changes.some(change => change.table === 'ticket' && JSON.stringify(change.row).includes(event.id))).toBe(true)
    expect(rejected.changes.some(change => change.table === 'kv' && JSON.stringify(change.row).includes(event.id))).toBe(true)
    send({ id: rejected.id, result: { ok: true, restore: rejected.changes.map(change => ({
      table: change.table, pk: change.pk, current: shared.get(keyOf(change)) ?? null,
    })) } })
    expect(await response).toMatchObject({ error: { code: -32020 } })
    expect(ticket().assignments.at(-1)?.report).toBeUndefined()

    const replayed = call('task.update', update)
    // Restoring the task can wake other effects. Those older rows can go
    // first, but the retried report and its receipt must travel together.
    await vi.waitFor(() => {
      const push = deferred.shift()
      if (push) {
        const report = push.changes.some(change => change.table === 'ticket' && JSON.stringify(change.row).includes(event.id))
        if (report) {
          expect(push.changes.some(change => change.table === 'kv' && JSON.stringify(change.row).includes(event.id))).toBe(true)
          block = false
        }
        commit(push.id, push.changes)
      }
      expect(block).toBe(false)
    })
    expect(await replayed).toMatchObject({ result: { ok: true, replicated: true } })
    expect(await call('task.update', update)).toMatchObject({ result: { ok: true, replicated: true } })
    expect(ticket().assignments.at(-1)?.report).toMatchObject({ state: 'ready', sourceEventId: event.id })
  } finally {
    source.dispose()
    socket?.destroy()
    server.close()
    rmSync(dir, { recursive: true, force: true })
    await h.stop()
    vi.unstubAllEnvs()
  }
})
