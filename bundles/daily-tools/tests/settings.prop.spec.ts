// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/dsh/runtime.ts'
import fc from 'fast-check'
import { join } from 'node:path'
import { describe, expect, it, vi } from 'vitest'
import * as daily from '../src/sources/daily.ts'
import * as h from './prop-harness.ts'

describe('settings endorsement properties', () => {
  // [N36 2b301bd 5dfa0e5 eca5e82] A settings change can be proposed only on behalf of a person's
  // explicit request that is being handled for the first time: not for someone the policy does
  // not admit, not once the request was answered, and not after it was queued again (a requeue
  // needs nobody's say, so a replayed request endorses nothing), whatever the order of answers,
  // requeues and proposals.
  it('proposes settings only for an explicit request handled for the first time', async () => {
    await fc.assert(fc.asyncProperty(
      fc.boolean(),
      fc.array(fc.constantFrom('propose', 'answer', 'requeue'), { minLength: 1, maxLength: 6 }),
      async (fromMe, ops) => {
        await h.setUp()
        const sock = join(h.directory, 'host.sock')
        const host = await h.fakeHost(sock, { hello: { confirmSources: ['chat'] } })
        try {
          h.allowMe()
          await h.withHostEnv(sock, async () => { h.ctxOf(h.runtime).plugin(daily); await host.ready })
          const trigger = { ...h.chatTrigger('chat:cfg', '把接受模式改成自动'), ...fromMe ? {} : { actor: { source: 'chat', id: 'stranger' } } }
          await host.call('source.deliver', { trigger })
          await h.runtime.idle()
          let phase: 'held' | 'answered' | 'requeued' = 'held'
          const log: string[] = []
          for (const op of ops) {
            if (op === 'propose') {
              const evaluation = h.runtime.store.storedSettings().eval
              const ok = await h.runTool(h.runtime.masterId, 'orchestrator_settings_save', { trigger_id: 'chat:cfg', block: 'eval',
                value: { ...evaluation, mode: 'auto' }, revision: h.runtime.store.blockRevision('eval') }).then(() => true, () => false)
              log.push(`propose:${ok}`)
              expect(ok, `${fromMe ? 'me' : 'stranger'} ${log.join(' ')} (phase ${phase})`).toBe(fromMe && phase === 'held')
            } else if (op === 'answer') {
              const ok = await h.route({ kind: 'ignore', trigger_id: 'chat:cfg', reason: '已处理' }).then(() => true, () => false)
              log.push(`answer:${ok}`)
              if (ok) phase = 'answered'
            } else {
              const ok = await h.runTool(h.runtime.masterId, 'orchestrator_trigger_requeue', { trigger_id: 'chat:cfg' }).then(r => Boolean(r.queued), () => false)
              log.push(`requeue:${ok}`)
              if (ok) phase = 'requeued'
            }
          }
        } finally {
          host.close()
          await h.tearDown()
        }
      }), { numRuns: 30 })
  }, 180_000)
  // [N36 eca5e82] Each half of "handled for the first time" on its own: a request queued again
  // while it waited behind another (requeued, never answered), and one a worker handed back after
  // it was accepted (answered, no requeue), are held by an Eval again but endorse nothing; the
  // first handling of a request does.
  it('refuses a request held again after a requeue or a hand-back', async () => {
    await fc.assert(fc.asyncProperty(
      fc.constantFrom<'first' | 'requeuedWhileWaiting' | 'handedBack'>('first', 'requeuedWhileWaiting', 'handedBack'),
      async scenario => {
        await h.setUp()
        const sock = join(h.directory, 'host.sock')
        const host = await h.fakeHost(sock, { hello: { confirmSources: ['chat'] } })
        try {
          h.allowMe()
          await h.withHostEnv(sock, async () => { h.ctxOf(h.runtime).plugin(daily); await host.ready })
          await host.call('source.deliver', { trigger: h.chatTrigger('chat:a', '先帮我看看日程') })
          await h.runtime.idle()
          let target = 'chat:a'
          if (scenario === 'requeuedWhileWaiting') {
            // chat:b waits behind chat:a's Eval; queued again meanwhile, it was never answered.
            await host.call('source.deliver', { trigger: h.chatTrigger('chat:b', '把接受模式改成自动') })
            await h.runtime.idle()
            const { queued } = await h.runTool(h.runtime.masterId, 'orchestrator_trigger_requeue', { trigger_id: 'chat:b' }) as { queued: boolean }
            expect(queued).toBe(true)
            await h.route({ kind: 'ignore', trigger_id: 'chat:a', reason: '已处理' })
            await h.runtime.idle()
            target = 'chat:b'
          } else if (scenario === 'handedBack') {
            const routed = await h.route({ kind: 'accept', trigger_id: 'chat:a', title: '看日程', worktree_name: 'agenda', acknowledgement: '好的。' })
            const ticketId = (routed.ticket as { ticket_id: string }).ticket_id
            const worker = `worker-${ticketId}`
            // chat:b, on another conversation, is routed to the ticket (answered); its worker hands it back as beyond the ticket.
            const side = h.chatTrigger('chat:b', '顺便把接受模式改成自动')
            await host.call('source.deliver', { trigger: { ...side, threads: [{ source: 'chat', id: 'side' }], channel: { ...side.channel, thread: 'side' } } })
            await h.runtime.idle()
            await h.route({ kind: 'attach', ticket_id: ticketId, trigger_id: 'chat:b' })
            await vi.waitFor(() => expect(h.tools.get(worker)?.has('orchestrator_trigger_handback')).toBe(true))
            const { queued } = await h.runTool(worker, 'orchestrator_trigger_handback', { trigger_id: 'chat:b', reason: '是改设置的请求' }) as { queued: boolean }
            expect(queued).toBe(true)
            await h.runtime.pump()
            await h.runtime.idle()
            expect(h.runtime.store.threads.active().find(thread => thread.key === 'chat:side')?.evaluating?.triggerIds).toContain('chat:b')
            target = 'chat:b'
          }
          const evaluation = h.runtime.store.storedSettings().eval
          const ok = await h.runTool(h.runtime.masterId, 'orchestrator_settings_save', { trigger_id: target, block: 'eval',
            value: { ...evaluation, mode: 'auto' }, revision: h.runtime.store.blockRevision('eval') }).then(() => true, () => false)
          expect(ok, scenario).toBe(scenario === 'first')
        } finally {
          host.close()
          await h.tearDown()
        }
      }), { numRuns: 9 })
  }, 180_000)
})
