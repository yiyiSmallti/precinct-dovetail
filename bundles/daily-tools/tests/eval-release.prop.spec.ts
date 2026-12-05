// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import * as h from './prop-harness.ts'

describe('eval release properties', () => {
  // [N39 02dae08] A Thread put back to an older copy that still holds an Eval whose Decision is
  // recorded (a replay of the replicated row) does not hold up the messages queued after it:
  // they reach an Eval or go further, without waiting for the old Eval's deadline.
  it('lets go of an Eval whose Decision is already recorded', async () => {
    await fc.assert(fc.asyncProperty(fc.constantFrom('ignore', 'accept'), fc.integer({ min: 1, max: 3 }), fc.boolean(),
      async (decision, later, beforeRestore) => {
        await h.setUp()
        try {
          const first = h.feishu('1', '@bot 看一下这个')
          await h.receive(first)
          const thread = () => h.runtime.store.threads.active().find(t => t.evaluating?.triggerIds.includes(first.id) || t.pending.includes(first.id))
          const held = thread()
          expect(held?.evaluating?.triggerIds).toContain(first.id)
          const older = structuredClone(held!)
          if (decision === 'ignore') await h.route({ kind: 'ignore', trigger_id: first.id, reason: '不用处理' })
          else await h.route({ kind: 'accept', trigger_id: first.id, title: '看一下', worktree_name: 'look', acknowledgement: '好的。' })
          await h.runtime.idle()
          const next = Array.from({ length: later }, (_, i) => h.feishu(String(i + 2), `@bot 还有一件事 ${i}`))
          if (beforeRestore) for (const trigger of next) await h.receive(trigger)
          // The replicated row comes back as it was before the Decision.
          const current = h.runtime.store.threads.get(older.key)!
          h.runtime.store.threads.save({ ...older, pending: [...new Set([...older.pending, ...current.pending])] })
          if (!beforeRestore) for (const trigger of next) await h.receive(trigger)
          await h.runtime.pump()
          await h.runtime.idle()
          const now = h.runtime.store.threads.get(older.key)!
          // The old Eval is let go, and nothing queued after it still waits in the queue: each later
          // message is in the Eval now running or was taken further (decided, or passed to the ticket).
          expect(now.evaluating?.id).not.toBe(older.evaluating!.id)
          expect(now.pending.filter(id => next.some(t => t.id === id)), JSON.stringify(now.evaluating?.triggerIds)).toEqual([])
        } finally {
          await h.tearDown()
        }
      }), { numRuns: 10 })
  }, 300_000)
})
