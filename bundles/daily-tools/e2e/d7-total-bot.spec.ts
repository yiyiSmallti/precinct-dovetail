/** D7 section 3: total-bot tools — capability gating of project_read / knowledge_write / notify (ADR 0008 决定 7). */
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import { startRuntime, type Host } from '../tests/fixtures/host.ts'

const evidence: Record<string, unknown> = {}
afterAll(() => {
  if (process.env.D7_REPORT3) writeFileSync(process.env.D7_REPORT3, JSON.stringify(evidence, null, 2) + '\n')
})

/** A minimal scripted host speaking the engine side of the wire, with the given capabilities. */
async function capHost(h: Host, capabilities: string[]) {
  const endpoint = join(h.directory, 'd7.sock')
  const child = spawn(process.execPath, [fileURLToPath(new URL('../../../e2e/d6-stdin.mjs', import.meta.url)), endpoint])
  const lines = createInterface({ input: child.stdout })
  const outbound: { method: string; params: any; respond: (result: object) => void }[] = []
  const send = (frame: object) => child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  const [ready] = await once(lines, 'line')
  expect(ready).toBe('listening')
  lines.on('line', line => {
    const frame = JSON.parse(line)
    if (!frame.method) return
    const respond = (result: object) => send({ id: frame.id, result })
    if (frame.method === 'host.hello') {
      respond({ host: { name: 'd7-total', version: '1' }, mode: 'org', now: new Date().toISOString(), trustedSources: ['org'], capabilities })
    } else if (frame.method === 'project.read') {
      outbound.push({ method: frame.method, params: frame.params, respond })
      respond({ view: frame.params.view, content: 'project knowledge content' })
    } else if (frame.method === 'knowledge.write') {
      outbound.push({ method: frame.method, params: frame.params, respond })
      respond({ ok: true })
    } else {
      respond({ ok: true })
    }
  })
  vi.stubEnv('DAILY_TOOLS_HOST', endpoint)
  vi.stubEnv('DAILY_TOOLS_HOST_TOKEN', 'd7-total')
  const fiber = h.ctx.plugin(daily)
  await vi.waitFor(() => expect(h.runtime.health.host?.state).toBe('ready'))
  return { outbound, async stop() {
    fiber.dispose()
    const exited = once(child, 'exit')
    child.stdin.end()
    await exited
    vi.unstubAllEnvs()
  } }
}

it('without the capabilities the total-bot tools are not registered', async () => {
  const h = await startRuntime()
  const host = await capHost(h, [])
  try {
    await wake(h)
    await vi.waitFor(() => expect(h.tools.get(h.runtime.masterId)?.size ?? 0).toBeGreaterThan(0))
    // Registered but refusing: the model reads the missing-capability error (ADR 0008 决定 7).
    for (const name of ['project_read', 'knowledge_write', 'notify']) {
      expect(h.tools.get(h.runtime.masterId)?.has(name) ?? false, `${name} must be registered`).toBe(true)
    }
    const refused = await h.runTool(h.runtime.masterId, 'project_read', { view: 'issues' }) as Record<string, unknown>
    expect(String(refused.error)).toContain('project.read')
    const refusedNotify = await h.runTool(h.runtime.masterId, 'notify', { person: 'ou_bob', text: 'x' }) as Record<string, unknown>
    expect(String(refusedNotify.error)).toContain('notify')
    evidence.noCaps = { refused: refused.error }
  } finally { await host.stop(); await h.stop() }
})

const wake = async (h: Host) => {
  // The main Session is created for the first trigger; deliver one and let it pass.
  h.runtime.receive({ id: 'wake-1', source: 'chat', threads: [{ source: 'chat', id: 't1' }], actor: { source: 'chat', id: 'alice' },
    human: true, at: new Date().toISOString(), text: '醒来', channel: { source: 'chat', thread: 't1', address: {} }, meta: {} } as never)
  await h.runtime.idle()
}

it('with the capabilities project_read, knowledge_write and notify behave over the wire', async () => {
  const h = await startRuntime()
  const host = await capHost(h, ['project.read', 'knowledge.write', 'notify'])
  try {
    await wake(h)
    await vi.waitFor(() => expect(h.tools.get(h.runtime.masterId)?.size ?? 0).toBeGreaterThan(0))
    for (const name of ['project_read', 'knowledge_write', 'notify']) {
      expect(h.tools.get(h.runtime.masterId)?.has(name) ?? false, `${name} must be registered`).toBe(true)
    }
    // project_read forwards to the host's project.read and returns its content.
    const read = await h.runTool(h.runtime.masterId, 'project_read', { view: 'issues' }) as Record<string, unknown>
    const readCall = host.outbound.find(f => f.method === 'project.read')
    expect(readCall?.params).toMatchObject({ view: 'issues' })
    expect(read).toMatchObject({ content: 'project knowledge content' })
    // knowledge.write forwards id/target/content/reason (9.6 shape).
    await h.runTool(h.runtime.masterId, 'knowledge_write', { id: 'kb-1', target: 'notes/x.md', content: 'full new content', reason: 'correction' })
    const writeCall = host.outbound.find(f => f.method === 'knowledge.write')
    expect(writeCall?.params).toEqual({ id: 'kb-1', target: 'notes/x.md', content: 'full new content', reason: 'correction' })
    // ADR 0013 S4: sources written as "session#from-to[@suggestion]" reach the host as session ranges.
    await h.runTool(h.runtime.masterId, 'knowledge_write', { id: 'kb-2', target: 'faq/报价', content: '报价单周五前发。', reason: 'Issue 完成',
      sources: ['ses_1#1-5', 'ses_1#2-3@sg_1'] })
    const sourced = host.outbound.filter(f => f.method === 'knowledge.write').at(-1)
    expect(sourced?.params).toEqual({ id: 'kb-2', target: 'faq/报价', content: '报价单周五前发。', reason: 'Issue 完成',
      sources: [{ session: 'ses_1', from_seq: 1, to_seq: 5 }, { session: 'ses_1', from_seq: 2, to_seq: 3, suggestion: 'sg_1' }] })
    // notify queues a person-directed message in the outbox.
    const sent = await h.runTool(h.runtime.masterId, 'notify', { person: 'ou_bob', text: '你的评审决定交付' }) as Record<string, unknown>
    expect(sent).toMatchObject({ sent: true })
    // no dispatch tools on the main session: worker launches are the engine's, not the model's.
    for (const name of ['task_dispatch', 'orchestrator_task_dispatch', 'orchestrator_dispatch']) {
      expect(h.tools.get(h.runtime.masterId)?.has(name) ?? false).toBe(false)
    }
    evidence.withCaps = { read: readCall?.params, write: writeCall?.params, sourced: sourced?.params, notify: sent }
  } finally { await host.stop(); await h.stop() }
})

it('a schedule trigger with human:false is admissible for the org bot (trustedSources)', async () => {
  const h = await startRuntime()
  const host = await capHost(h, ['project.read'])
  try {
    // A non-human schedule trigger from a trusted source reaches Eval instead of being filtered.
    const trigger = { id: 'sched-1', source: 'org', threads: [{ source: 'org', id: 'schedule:daily' }],
      actor: { source: 'schedule', id: 'system' }, human: false, at: new Date().toISOString(), text: '日检',
      channel: { source: 'org', thread: 'schedule:daily', address: {} }, meta: {} }
    const result = h.runtime.receive(trigger as never)
    expect(result).toBe('stored')
    expect(h.runtime.store.triggers.disposition('sched-1')?.filtered).toBeUndefined()
    evidence.scheduleTrigger = { stored: result }
  } finally { await host.stop(); await h.stop() }
})
