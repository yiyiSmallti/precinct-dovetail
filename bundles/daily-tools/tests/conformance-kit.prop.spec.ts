// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
// The conformance kit (conformance/*.mjs) is a test tool, the reference host the engine is
// checked against; these properties drive its FakeHost over its own RPC, as an engine would.
import fc from 'fast-check'
import { mkdtempSync, rmSync } from 'node:fs'
import { connect, createServer, type Socket } from 'node:net'
import { spawn } from 'node:child_process'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { describe, expect, it } from 'vitest'

// Untyped .mjs modules: loaded by URL so the type checker does not look for declarations.
type Kit = { FakeHost: new (opts: Record<string, unknown>) => any; Peer: new (socket: Socket, side: string, handlers: Record<string, (p: any) => unknown>) => any }
const kit = async (): Promise<Kit> => {
  const url = (name: string) => pathToFileURL(join(import.meta.dirname, '..', 'conformance', name)).href
  const [{ FakeHost }, { Peer }] = await Promise.all([import(url('fake-host.mjs')), import(url('rpc.mjs'))])
  return { FakeHost, Peer }
}
const sleep = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))

async function withHost(work: (host: any, attach: (handlers: Record<string, (p: any) => unknown>) => Promise<{ peer: any; socket: Socket }>) => Promise<void>) {
  const { FakeHost, Peer } = await kit()
  const dir = mkdtempSync(join(tmpdir(), 'kit-prop-'))
  const host = new FakeHost({ endpoint: join(dir, 'host.sock'), botDir: dir, engineCmd: [] })
  host.token = 'tok'
  host.launch = () => {} // no engine process here: the property plays the engine
  await host.start()
  const sockets: Socket[] = []
  const attach = async (handlers: Record<string, (p: any) => unknown>) => {
    const socket = connect(host.endpoint)
    sockets.push(socket)
    socket.on('error', () => {})
    await new Promise<void>(resolve => socket.once('connect', () => resolve()))
    const peer = new Peer(socket, 'engine', handlers)
    await peer.request('host.hello', { protocol: 'daily-tools-host/1', token: 'tok', engine: { version: '0', schemaVersion: 1 } })
    return { peer, socket }
  }
  try { await work(host, attach) } finally {
    for (const socket of sockets) socket.destroy()
    await host.stop()
    rmSync(dir, { recursive: true, force: true })
  }
}

describe('conformance kit FakeHost properties', () => {
  // [N47 9867175] task.launch is idempotent per taskId, and a worker's events are kept until the
  // engine acknowledged them and replayed (same event ids) to the next engine: however often a
  // launch is repeated and whenever engines come and go, each task's started and report reach an
  // engine, and no task has more than those two events.
  it('delivers each task\'s two events once launched, across repeated launches and reconnects', async () => {
    await fc.assert(fc.asyncProperty(
      fc.array(fc.record({ task: fc.constantFrom('T1', 'T2', 'T3'), gap: fc.integer({ min: 0, max: 40 }), drop: fc.boolean() }), { minLength: 1, maxLength: 6 }),
      async steps => withHost(async (host, attach) => {
        const seen = new Map<string, Set<string>>()
        const handlers = {
          'task.update': ({ taskId, event }: { taskId: string; event: { id: string } }) => {
            if (!seen.has(taskId)) seen.set(taskId, new Set())
            seen.get(taskId)!.add(event.id)
            return { ok: true }
          },
          'schedule.fired': () => ({ ok: true }),
        }
        let engine = await attach(handlers)
        const launched = new Set<string>()
        for (const step of steps) {
          const answer = await engine.peer.request('task.launch', { taskId: step.task, ticketId: `K-${step.task}`, prompt: `do ${step.task}`, title: step.task })
          expect(answer).toMatchObject({ accepted: true })
          launched.add(step.task)
          await sleep(step.gap)
          if (step.drop) {
            engine.socket.destroy()
            await sleep(5)
            engine = await attach(handlers)
          }
        }
        await sleep(400)
        for (const task of launched) expect(seen.get(task)?.size ?? 0, `${task}: events ${[...seen.get(task) ?? []]}`).toBe(2)
      })), { numRuns: 30 })
  }, 120_000)

  // [N47 9867175] A schedule further away than Node's timer limit (about 24.8 days) does not fire
  // at once; one due within milliseconds does.
  it('fires a schedule when it is due, however far away it was set', async () => {
    await fc.assert(fc.asyncProperty(
      fc.oneof(fc.integer({ min: 25 * 86_400_000, max: 400 * 86_400_000 }), fc.integer({ min: 0, max: 30 })),
      async offset => withHost(async (host, attach) => {
        const fired: string[] = []
        const engine = await attach({ 'schedule.fired': ({ id }: { id: string }) => { fired.push(id); return { ok: true } }, 'task.update': () => ({ ok: true }) })
        const at = new Date(Date.now() + offset).toISOString()
        await engine.peer.request('schedule.set', { schedule: { id: 's1', at, timezone: 'UTC', action: { kind: 'notify', text: 'hi' }, createdBy: { source: 'chat', id: 'me' } } })
        await sleep(150)
        expect(fired.length, `offset ${offset}ms`).toBe(offset < 1000 ? 1 : 0)
      })), { numRuns: 30 })
  }, 120_000)

  // [N47 9867175] An engine connection that ends with a transport error (reset) at any point does
  // not take the host down: it detaches the engine and takes the next one.
  it('survives engine connections reset at any point', async () => {
    await fc.assert(fc.asyncProperty(
      fc.array(fc.integer({ min: 0, max: 20 }), { minLength: 1, maxLength: 5 }),
      async gaps => withHost(async (host, attach) => {
        const handlers = { 'task.update': () => ({ ok: true }), 'schedule.fired': () => ({ ok: true }) }
        for (const gap of gaps) {
          const engine = await attach(handlers)
          void engine.peer.request('task.launch', { taskId: `T${gap}`, ticketId: 'K', prompt: 'p', title: 't' }).catch(() => {})
          await sleep(gap)
          engine.socket.destroy()
          await sleep(20)
          expect(host.peer).toBeNull()
        }
        const last = await attach(handlers)
        expect(await last.peer.request('task.stop', { taskId: 'T0', reason: 'done' })).toMatchObject({ ok: true })
      })), { numRuns: 20 })
  }, 120_000)
  // [N48 f1d2f8d] A click on a card whose answer the engine asked to hear reaches an engine
  // whenever it falls: before the engine's connection ends, while the engine is exiting (it
  // takes the request and dies without answering), or after; the host starts a new engine for
  // it and replays it there.
  it('gets every reported click to an engine, however it falls around the engine exiting', async () => {
    await fc.assert(fc.asyncProperty(
      fc.constantFrom<'clickThenClose' | 'closeThenClick' | 'clickWhileExiting'>('clickThenClose', 'closeThenClick', 'clickWhileExiting'),
      fc.integer({ min: 0, max: 20 }),
      async (order, gap) => withHost(async (host, attach) => {
        const heard: string[] = []
        const healthy = { 'action.settled': ({ messageId }: { messageId: string }) => { heard.push(messageId); return { ok: true } },
          'task.update': () => ({ ok: true }), 'schedule.fired': () => ({ ok: true }) }
        let launches = 0
        host.launch = () => { launches++; attach(healthy).catch(() => {}) } // a launch while one is still attached is refused: "already attached"
        let first!: { peer: any; socket: Socket }
        first = await attach({ ...healthy, 'action.settled': (params: { messageId: string }) => {
          if (order !== 'clickWhileExiting') return healthy['action.settled'](params)
          first.socket.destroy() // the engine took the request and exited without answering
          return new Promise(() => {})
        } })
        await first.peer.request('channel.send', { message: { id: 'm1', text: '确认？', kind: 'notice', at: new Date().toISOString(),
          channel: { source: 'chat', thread: 'main' }, actions: [{ id: 'confirm', kind: 'confirm', label: '好' }], settlement: 'report' } })
        if (order === 'closeThenClick') { first.socket.destroy(); await sleep(gap); host.click('m1', 'confirm') }
        else { host.click('m1', 'confirm'); await sleep(gap); if (order === 'clickThenClose') first.socket.destroy() }
        for (let end = Date.now() + 2000; !heard.includes('m1') && Date.now() < end;) await sleep(20)
        expect(heard, `${order} after ${gap}ms; launches ${launches}`).toContain('m1')
      })), { numRuns: 30 })
  }, 120_000)
  // [N47 9867175, fake-engine] A host may send requests right behind the hello result, so that
  // the engine reads them in the same chunk: the kit's fake engine answers each of them once the
  // handshake is done, rather than "not ready".
  it('fake engine answers requests that arrive with the hello result', async () => {
    await fc.assert(fc.asyncProperty(fc.integer({ min: 1, max: 4 }), fc.boolean(), async (count, sameWrite) => {
      const dir = mkdtempSync(join(tmpdir(), 'kit-engine-'))
      const endpoint = join(dir, 'host.sock')
      const answers = new Map<number, Record<string, unknown>>()
      let engineSocket: Socket | undefined
      const server = createServer(socket => {
        engineSocket = socket
        let buffer = ''
        socket.on('error', () => {})
        socket.on('data', chunk => {
          buffer += chunk
          for (let i; (i = buffer.indexOf('\n')) >= 0;) {
            const frame = JSON.parse(buffer.slice(0, i)); buffer = buffer.slice(i + 1)
            if (frame.method === 'host.hello') {
              const hello = JSON.stringify({ jsonrpc: '2.0', id: frame.id, result: { host: { name: 'prop-host', version: '0' }, mode: 'personal',
                capabilities: [], now: new Date().toISOString(), confirmSources: [] } }) + '\n'
              const requests = Array.from({ length: count }, (_, n) => JSON.stringify({ jsonrpc: '2.0', id: 1000 + n, method: 'source.deliver',
                params: { trigger: { id: `t${n}`, source: 'other', threads: [{ source: 'other', id: 'x' }], actor: { source: 'other', id: 'a' },
                  human: true, addressed: 'direct', at: new Date().toISOString(), text: 'hi', meta: {} } } }) + '\n').join('')
              if (sameWrite) socket.write(hello + requests)
              else { socket.write(hello); setImmediate(() => socket.write(requests)) }
            } else if (frame.id !== undefined && frame.method === undefined) answers.set(frame.id, frame)
            else if (frame.id !== undefined) socket.write(JSON.stringify({ jsonrpc: '2.0', id: frame.id, result: { ok: true } }) + '\n')
          }
        })
      })
      await new Promise<void>(resolve => server.listen(endpoint, resolve))
      const engine = spawn(process.execPath, [join(import.meta.dirname, '..', 'conformance', 'fake-engine.mjs')], { cwd: dir,
        env: { ...process.env, DAILY_TOOLS_HOST: endpoint, DAILY_TOOLS_HOST_TOKEN: 'tok' }, stdio: 'ignore' })
      try {
        for (let end = Date.now() + 15000; answers.size < count && Date.now() < end;) await sleep(20)
        for (let n = 0; n < count; n++) {
          const answer = answers.get(1000 + n)
          expect(answer?.error, `request ${n} of ${count} (same write ${sameWrite}): ${JSON.stringify(answer)} answered ${[...answers.keys()]}`).toBeUndefined()
          expect(answer?.result, `request ${n} of ${count} (same write ${sameWrite}) answered ${[...answers.keys()]}`).toBeDefined()
        }
      } finally {
        engine.kill()
        engineSocket?.destroy()
        await new Promise(resolve => server.close(resolve))
        rmSync(dir, { recursive: true, force: true })
      }
    }), { numRuns: 8 })
  }, 120_000)
})
