/** The Engine's messages to Channels, each by the rule that allows it. */
import { key } from './ids.ts'
import { UserError } from './errors.ts'
import { latestAssignment, liveTicket, ticketOutcome } from './model.ts'
import type { ChannelRef, Ticket, Trigger } from './model.ts'
import type { ReplyStatus } from './ports.ts'
import { EnginePart } from './part.ts'

/**
 * A message for a Channel, by purpose: an Executor's acknowledgement of a person's request it works on, the answer to a
 * person's question once the worker reported it, the result of a ticket that is `ready`, `completed`, `merged`, or `dropped`,
 * or the ticket's current `question` for a person (`attention`). When `ticketId` is omitted, the ticket that `triggerId` reached is used.
 */
export type ReplyRequest =
  | { purpose: 'acknowledgement'; ticketId: string; triggerId: string; text: string }
  | { purpose: 'answer' | 'result' | 'attention'; ticketId?: string; triggerId?: string; question?: string; text: string }
/** A queued message: its id, whether it went out, and whether an earlier request had queued it already. */
export interface Reply { id: string; status: ReplyStatus; reused: boolean }

/**
 * Replies writes the Engine's messages to Channels through the Outbox port: an acknowledgement, the answer to a person's
 * question, a ticket's result, and its question for a person, each only when its rule allows it, under a deterministic id
 * that keeps it from going out twice (idempotent). The Engine routes `reply` here; Tickets asks it for the acknowledgement
 * an accept carries, and Assignments asks it to withdraw a question a report replaced.
 */
export class Replies extends EnginePart {
  /**
   * Queue a message for the Channel its purpose names: an acknowledgement or an answer goes where that person's message was
   * written, attention where the message that raised the question was (or to the ticket's starting conversation), and a
   * result to the conversation where the ticket started (`result` is allowed only for a ticket in `ready`, `completed`,
   * `merged`, or `dropped`). Each message is queued at most once (idempotent). An acknowledgement, even one already queued,
   * records that the ticket's worker took the message up.
   * @throws UserError when the ticket or trigger is unknown or the purpose's rule refuses it, such as a result of a ticket
   * that is not ready, completed, merged, or dropped.
   */
  reply(request: ReplyRequest): Reply {
    return request.purpose === 'acknowledgement' ? this.acknowledge(request) : this.answer(request)
  }
  /**
   * Queue the acknowledgement an accept carries where the message that started the ticket was written, if it has a Channel
   * and a person wrote it.
   */
  acknowledgeAccepted(ticketId: string, trigger: Trigger, text: string): void {
    if (trigger.channel && trigger.human) this.options.outbox.send({ id: key('ack', trigger.id), channel: trigger.channel, text, kind: 'acknowledgement', ticketId })
  }
  /** Withdraw a ticket's question for a person from the outbox, unless it went out already. */
  withdrawAttention(attentionId: string): void { this.options.outbox.withdraw(key('attention-reply', attentionId)) }
  /**
   * Queue a host-side fallback result reply for an IM-origin ticket whose latest assignment has a `ready` report and no
   * `result` reply yet (e.g. when the orchestrator ended its turn without calling `orchestrator_reply purpose=result`).
   * `format` shapes the worker's summary for the Channel it goes to. Uses the same deterministic receipt ID as
   * `reply({ purpose: 'result' })`, so neither path can ever duplicate the other.
   */
  resultFallback(ticketId: string, format?: (text: string, channel: ChannelRef) => string): Reply | undefined {
    return this.handOver(ticketId, (summary, channel) => format ? format(summary, channel) : summary, 'result-handoff')
  }
  /**
   * Queue the main Session's own words as such a ticket's result: the text that ended the turn it read the ready report
   * in, when that turn sent no result itself. Same receipt as `resultFallback`, so the worker's summary never follows it.
   */
  resultSaid(ticketId: string, text: string): Reply | undefined {
    return this.handOver(ticketId, () => text, 'turn-text')
  }
  /** The main Session told the person of a ticket's ready result in its answer to them: nothing more is sent for it. */
  resultTold(ticketId: string): void {
    const ticket = this.repo.tickets.get(ticketId)
    const assignment = ticket && latestAssignment(ticket)
    if (!ticket || !assignment?.resultPending || assignment.report?.state !== 'ready') return
    delete assignment.resultPending
    this.repo.tickets.save(ticket)
  }
  private handOver(ticketId: string, compose: (summary: string, channel: ChannelRef) => string, fallback: string): Reply | undefined {
    const ticket = this.repo.tickets.get(ticketId)
    if (!ticket || ticket.attention) return undefined
    if (ticket.ended && ticket.ended.outcome !== 'completed') return undefined
    const assignment = latestAssignment(ticket)
    if (!assignment || assignment.report?.state !== 'ready' || !assignment.resultPending) return undefined
    const raw = assignment.report.summary.trim()
    const channel = this.sourceChannel(ticket)
    if (!channel || channel.source === 'github') return undefined
    const text = raw ? compose(raw, channel).trim() : ''
    if (!text) return undefined
    const id = key('result-fallback', ticket.id, assignment.id)
    if (this.options.outbox.status(id) !== undefined) return undefined
    this.options.outbox.send({ id, channel, text, kind: 'reply', ticketId: ticket.id, meta: { fallback } })
    delete assignment.resultPending
    this.repo.tickets.save(ticket)
    return { id, status: this.options.outbox.status(id) ?? 'pending', reused: false }
  }
  private acknowledge(request: Extract<ReplyRequest, { purpose: 'acknowledgement' }>): Reply {
    const ticket = this.require(request.ticketId)
    if (!liveTicket(ticket)) throw new UserError('ackEnded')
    const trigger = this.repo.triggers.get(request.triggerId)
    if (!trigger) throw new UserError('unknownTrigger')
    // Context-only threads are read-only and cannot receive acknowledgements.
    if (!this.reaches(ticket, trigger, false)) throw new UserError('notReached')
    if (!trigger.channel) throw new UserError('ackNoChannel')
    const id = key('ack', trigger.id)
    const existing = this.options.outbox.status(id)
    if (!existing && !trigger.human) throw new UserError('ackNotPerson')
    // Preserve the automatic or first queued acknowledgement.
    if (!existing) this.options.outbox.send({ id, channel: trigger.channel, text: request.text, kind: 'acknowledgement', ticketId: ticket.id })
    this.takeUp(ticket.id, trigger.id)
    return { id, status: this.options.outbox.status(id) ?? 'pending', reused: existing !== undefined }
  }
  private answer(request: Exclude<ReplyRequest, { purpose: 'acknowledgement' }>): Reply {
    const trigger = request.triggerId ? this.repo.triggers.get(request.triggerId) : undefined
    if (request.triggerId && !trigger) throw new UserError('unknownTrigger')
    const ticket = request.ticketId ? this.require(request.ticketId)
      : trigger ? this.repo.tickets.list().find(item => this.reaches(item, trigger)) : undefined
    if (request.purpose === 'result') {
      const outcome = ticket && ticketOutcome(ticket)
      const reported = !!ticket && liveTicket(ticket) && latestAssignment(ticket)?.report?.state === 'ready'
      const ready = outcome === 'merged' || outcome === 'completed' || outcome === 'dropped' || reported
      if (!ticket || !ready) throw new UserError('notReady')
    }
    const attention = request.purpose === 'attention' ? ticket?.attention : undefined
    // Attention replies must match the ticket's currently open question text.
    if (request.purpose === 'attention' && (!attention || attention.question !== request.question)) throw new UserError('notAttention')
    if (request.purpose === 'answer' && !trigger?.human) throw new UserError('notQuestion')
    if (request.purpose === 'result' && ticket) {
      const assignment = latestAssignment(ticket)
      if (assignment) {
        const fallbackId = key('result-fallback', ticket.id, assignment.id)
        const fallbackStatus = this.options.outbox.status(fallbackId)
        if (fallbackStatus !== undefined) return { id: fallbackId, status: fallbackStatus, reused: true }
      }
    }
    const id = attention ? key('attention-reply', attention.id) : key('reply', trigger?.id ?? ticket?.id ?? '', request.text)
    const existing = this.options.outbox.status(id)
    const ready = !ticket || !trigger || ticket.answers?.includes(trigger.id)
    if (request.purpose === 'answer' && !ready && !existing) throw new UserError('noAnswer')
    const asker = attention?.triggerId ? this.repo.triggers.get(attention.triggerId) : undefined
    const channel = request.purpose === 'answer' ? trigger!.channel : asker?.channel ?? (ticket ? this.sourceChannel(ticket) : undefined)
    if (!channel) throw new UserError('noChannel')
    this.options.outbox.send({ id, channel, text: request.text, kind: 'reply', ...ticket ? { ticketId: ticket.id } : {} })
    if (request.purpose === 'answer' && ticket && trigger && ticket.answers?.includes(trigger.id)) {
      ticket.answers = ticket.answers.filter(item => item !== trigger.id)
      this.repo.tickets.save(ticket)
    }
    if (request.purpose === 'result' && ticket) {
      const assignment = latestAssignment(ticket)
      if (assignment?.resultPending) {
        delete assignment.resultPending
        this.repo.tickets.save(ticket)
      }
    }
    return { id, status: this.options.outbox.status(id) ?? 'pending', reused: existing !== undefined }
  }
  /** The conversation a ticket started in: its origin Trigger's Channel, else its first Channel. */
  private sourceChannel(ticket: Ticket): ChannelRef | undefined { return this.source(ticket)?.channel ?? ticket.channels[0] }
}
