/**
 * Engine overhead of a daily turn with the model taken out: the in-memory DSH host of tests/fixtures/host.ts runs a real
 * Runtime on SQLite. The numbers are the engine's own time, which a real turn adds to the model's latency.
 */
import { expect, it } from 'vitest'
import { feishu, startRuntime } from '../tests/fixtures/host.ts'
import { measure } from './measure.ts'

it('turn', async () => {
  let n = 0
  const next = () => String(1000 + ++n)
  const startup = await measure('runtime start (open, migrate, attach) + stop', async () => { const h = await startRuntime(); await h.stop() }, 10, 2)
  const h = await startRuntime()
  try {
    // A person's message reaches the engine and its candidate reaches the main Session, which lets it go.
    await measure('receive → candidate relayed → ignored', async () => {
      const trigger = feishu(next(), '@bot 帮我看一下这个问题')
      h.runtime.receive(trigger)
      await h.runtime.idle()
      await h.route({ kind: 'ignore', trigger_id: trigger.id, reason: 'Not a request.' })
      await h.runtime.idle()
    }, 200)
    // The main Session accepts one: a ticket, its worker Session, the acknowledgement sent; the worker reports it ready.
    await measure('receive → accept → worker reports ready', async () => {
      const { sessionId } = await h.acceptedTicket(feishu(next(), '@bot 修一下回归'))
      await h.runTool(sessionId, 'orchestrator_report', { state: 'ready', summary: 'Done.' })
      await h.runtime.idle()
    }, 200)
    // What the main Session reads: the ticket list, once a few hundred tickets exist.
    await measure('main Session reads the ticket list', () => h.runTool(h.runtime.masterId, 'orchestrator_read', { resource: 'tickets' }), 200)
    await measure('pass (evaluateDue + effects), nothing waiting', async () => { h.runtime.passes.request(); await h.runtime.idle() }, 500)
    // A bot some months old: its Decisions are kept for good, and a pass must not slow down as they pile up.
    const store = h.runtime.store, decision = store.read.recentDecisions(0, 1)[0]!
    store.atomic(() => { for (let index = 0; index < 20_000; index++) store.decisions.save({ ...decision, id: `history-${index}`, threadKey: `history-${index % 500}` }) })
    await measure('pass, 20k Decisions in history', async () => { h.runtime.passes.request(); await h.runtime.idle() }, 200)
    // A backlog: candidates the main Session has not decided yet, as while its model is down; each pass walks them.
    for (let index = 0; index < 100; index++) h.runtime.receive(feishu(next(), '@bot 还在吗'))
    await h.runtime.idle()
    await measure('idle pass with 100 Evals waiting', async () => { h.runtime.passes.request(); await h.runtime.idle() }, 200)
    expect(h.runtime.store.tickets.list().length).toBeGreaterThan(200)
  } finally { await h.stop() }
  expect(startup.median).toBeGreaterThan(0)
})
