// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import { key } from '../src/core/index.ts'
import { accepted, harness } from './core-harness.ts'

type Step = 'ask' | 'clear' | 'progress'

describe('ticket end properties', () => {
  // [N31 d345935] Whether a ticket is stopped or its worker reports it dropped or ready, a question for a person it still had open is withdrawn
  // from the outbox (it would ask about work that ended), and the ticket keeps no open question.
  it('withdraws the open question when the ticket ends', () => {
    fc.assert(fc.property(fc.array(fc.constantFrom<Step>('ask', 'clear', 'progress'), { maxLength: 6 }),
      fc.constantFrom('stop', 'dropped', 'ready'), (steps, end) => {
        const h = harness()
        const ticketId = accepted(h).ticketId!
        for (const [n, step] of steps.entries()) {
          h.engine.report(ticketId, { state: 'progress', summary: `step ${n}`,
            ...step === 'ask' ? { question: `question ${n}?`, askedBy: '1' } : step === 'clear' ? { question: null } : {} })
        }
        const open = h.repo.tickets.get(ticketId)!.attention?.id
        const before = h.withdrawn.length
        if (end === 'stop') h.engine.stopTicket(ticketId)
        else h.engine.report(ticketId, { state: end, summary: 'end' })
        const ticket = h.repo.tickets.get(ticketId)!
        expect(ticket.ended).toBeDefined()
        expect(ticket.attention).toBeUndefined()
        if (open) expect(h.withdrawn.slice(before)).toContain(key('attention-reply', open))
      }), { numRuns: 300 })
  })
})
