// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { describe, expect, it, vi } from 'vitest'
import * as h from './prop-harness.ts'

const settle = () => { for (const agent of h.agents.values()) (agent as { status: string }).status = 'idle' }

describe('engine.idle (quiesce) properties', () => {
  // [N41 fa8c022 #58] Whatever the interleaving of worker completion relays, newly delivered
  // Triggers and turns ending, the engine reports itself quiescent only when nothing is left to
  // reach a Session: never while a stored message waits undecided, and once it said so, draining
  // what is queued delivers nothing more.
  it('is quiescent only when no relay or pending Trigger would still start a Session', async () => {
    await fc.assert(fc.asyncProperty(
      fc.array(fc.constantFrom('relay', 'deliver', 'delivered', 'aside', 'settle', 'idle'), { minLength: 1, maxLength: 6 }),
      async ops => {
        await h.setUp()
        const host = await h.attachedWithTasks()
        try {
          const ticket = await h.accepted(host)
          await vi.waitFor(() => expect(h.runtime.store.tickets.get(ticket.id)!.assignments[0]!.state).toBe('running'))
          await h.runtime.idle()
          settle()
          let n = 0
          for (const op of ops) {
            n++
            if (op === 'relay') h.runtime.sessions.relay(`worker-report:${ticket.id}:${n}`, `finished; revision ${n}`)
            else if (op === 'deliver') void host.call('source.deliver', { trigger: h.chatTrigger(`chat:p${n}`, `还有一件事 ${n}`) })
            else if (op === 'delivered') await host.call('source.deliver', { trigger: h.chatTrigger(`chat:p${n}`, `还有一件事 ${n}`) })
            else if (op === 'aside') {
              // A message on another conversation: not a follow-up of the ticket, so it waits for an Eval.
              const aside = h.chatTrigger(`chat:p${n}`, `另一件事 ${n}`)
              await host.call('source.deliver', { trigger: { ...aside, threads: [{ source: 'chat', id: `side${n}` }], channel: { ...aside.channel, thread: `side${n}` } } })
            } else if (op === 'settle') settle()
            else await h.runtime.idle()
          }
          const before = h.deliveries.mock.calls.length
          // A person's message still queued on its Thread, or in an Eval there, is work still under way (one the engine
          // passed to the ticket as an input is the host task's to read, and does not count).
          const undecided = ops.flatMap((op, i) => op === 'deliver' || op === 'delivered' || op === 'aside' ? [`chat:p${i + 1}`] : [])
            .filter(id => h.runtime.store.threads.active().some(thread => thread.pending.includes(id) || thread.evaluating?.triggerIds.includes(id)))
          const answer = await h.runtime.quiesce(50)
          if (undecided.length) expect(answer.quiescent, `ops ${ops.join(',')}: quiescent with ${undecided.join(', ')} undecided`).toBe(false)
          if (answer.quiescent) {
            await h.runtime.idle()
            expect(h.deliveries.mock.calls.length, `ops ${ops.join(',')}: delivered after reporting quiescent`).toBe(before)
          }
        } finally {
          host.close()
          await h.tearDown()
        }
      }), { numRuns: 25 })
  }, 120_000)

  // [N41 fa8c022 #58] A host task has no local worker Session: whatever way the session
  // controller words "not found", the ticket's transcript reads as empty; any other failure
  // still surfaces.
  it('reads a host task transcript as empty when its worker session is not found', async () => {
    await fc.assert(fc.asyncProperty(
      fc.oneof(
        fc.tuple(fc.constantFrom('not found', 'Not Found', 'NOT FOUND', 'was not found'), fc.string({ maxLength: 8 })).map(([w, s]) => ({ message: `session "${s}" ${w}`, missing: true })),
        fc.constantFrom('connection reset', 'permission denied', 'timeout').map(message => ({ message, missing: false }))),
      async ({ message, missing }) => {
        await h.setUp()
        const host = await h.attachedWithTasks()
        try {
          const ticket = await h.accepted(host)
          await vi.waitFor(() => expect(h.runtime.store.tickets.get(ticket.id)!.assignments[0]!.state).toBe('running'))
          vi.spyOn(h.ctxOf(h.runtime).sessionController, 'inspect').mockRejectedValueOnce(new Error(message))
          const read = h.runTool(h.runtime.masterId, 'orchestrator_read', { resource: `ticket/${ticket.id}/transcript`, offset: 0 })
          if (missing) expect(await read).toMatchObject({ resource: `ticket/${ticket.id}/transcript`, text: '' })
          else await expect(read).rejects.toThrow(message)
        } finally {
          host.close()
          await h.tearDown()
        }
      }), { numRuns: 15 })
  }, 120_000)
})
