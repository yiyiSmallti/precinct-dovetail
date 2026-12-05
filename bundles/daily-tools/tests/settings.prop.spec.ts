// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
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
})
