/** Decision gates (ADR 0016): a worker asks a person and the ticket waits for the answer; the first answer counts. */
import { key } from './ids.ts'
import { UserError } from './errors.ts'
import { attemptOf, currentAssignment, liveTicket, openGates } from './model.ts'
import type { Gate } from './model.ts'
import { EnginePart, type EngineOptions } from './part.ts'
import type { Tickets } from './tickets.ts'

/** What answering a gate did: taken, the same answer again, or a different one after the first. */
export type GateAnswer = { accepted: true; duplicate?: true } | { accepted: false; reason: string; conflict?: { answer: string; by: string; at: string } }

/**
 * Gates records the questions workers ask a person on their ticket and the answers people give. A worker opens one for the
 * Assignment that runs the ticket; the answer goes to the worker as an Input, to the Assignment that runs the ticket then,
 * which `Tickets.addInput` launches when one waits. It depends on Tickets for that Input.
 */
export class Gates extends EnginePart {
  constructor(options: EngineOptions, private readonly tickets: Tickets) { super(options) }

  /**
   * Opens a gate on the ticket that `assignmentId` runs and returns it at once; the answer arrives later as an Input.
   * @throws UserError for an unknown or ended ticket, or an Assignment that no longer runs it.
   */
  ask(ticketId: string, assignmentId: string, question: string, options?: string[]): Gate {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket)) throw new UserError('ticketEnded')
    if (currentAssignment(ticket)?.id !== assignmentId) throw new UserError('staleAssignment')
    const same = openGates(ticket).find(gate => gate.question === question)
    if (same) return same
    const gate: Gate = { id: key('gate', ticketId, String(ticket.gates?.length ?? 0)), question, ...options?.length ? { options } : {},
      askedBy: assignmentId, state: 'open', at: this.now() }
    ticket.gates = [...ticket.gates ?? [], gate]
    ticket.updatedAt = gate.at
    this.repo.tickets.save(ticket)
    this.emit('ticket.changed', { ticketId })
    return gate
  }
  /**
   * A person's answer to a gate: the first one closes it and reaches the ticket's worker; the same answer again changes
   * nothing, and a different one is a conflict that says who answered first.
   * @throws UserError for an unknown ticket or gate.
   */
  answer(ticketId: string, gateId: string, answer: string, by: string): GateAnswer {
    const ticket = this.require(ticketId)
    const gate = ticket.gates?.find(item => item.id === gateId)
    if (!gate) throw new UserError('unknownGate')
    if (gate.state === 'answered') {
      return gate.answer === answer ? { accepted: true, duplicate: true }
        : { accepted: false, reason: 'answerConflict', conflict: { answer: gate.answer!, by: gate.answeredBy ?? '', at: gate.answeredAt ?? '' } }
    }
    if (gate.state === 'withdrawn' || !liveTicket(ticket)) return { accepted: false, reason: 'gateWithdrawn' }
    if (gate.options && !gate.options.includes(answer)) return { accepted: false, reason: 'notAnOption' }
    const at = this.now()
    Object.assign(gate, { state: 'answered', answer, answeredBy: by, answeredAt: at })
    ticket.updatedAt = at
    const asked = ticket.assignments.find(item => item.id === gate.askedBy)
    const current = currentAssignment(ticket)
    // An answer to a question an earlier run asked says which run asked it.
    const earlier = asked && current && asked !== current ? ` (asked during attempt ${attemptOf(ticket, asked)})` : ''
    this.tickets.addInput(ticket, { id: key('input', ticketId, 'gate', gateId), kind: 'text', at,
      text: `${by === 'orchestrator' ? 'The orchestrator (no new user permission)' : 'A person'} answered your question${earlier} "${gate.question}": ${answer}` })
    this.emit('ticket.changed', { ticketId })
    return { accepted: true }
  }
}
