/** What the Executor and its workers report about the Assignments that run tickets. */
import { key } from './ids.ts'
import { UserError } from './errors.ts'
import { currentAssignment, latestAssignment, liveTicket, runningAssignment, waitingDelegations } from './model.ts'
import type { Deliverable, LaunchWait, ReportState, StaleReport, Ticket } from './model.ts'
import { EnginePart, type EngineOptions } from './part.ts'
import type { Replies } from './replies.ts'
import { automatic, type Tickets } from './tickets.ts'

/** What an Assignment reports: a worker's report, or the Executor's own (`waiting` after an idle turn, `failed` after an error). */
export interface WorkerReport {
  /**
   * The Assignment the worker reports for, as its launch told it (ADR 0016): a report for one that no longer runs the ticket
   * is refused (`staleAssignment`). The engine's own reports, and those of workers before it was told, name none.
   */
  assignmentId?: string
  state: ReportState
  summary: string
  deliverable?: Deliverable
  /** Source event on a hosted project assignment, so the host can recover its immutable checkpoint. */
  sourceEventId?: string
  /** Open question for a person: a string asks it, `null` clears an open one, and `undefined` keeps the current one. */
  question?: string | null
  /** The person's message whose request raised the question; routes the question to the channel where it was written. */
  askedBy?: string
  /** The person's question this report answers, which the worker thereby takes up; authorizes the main Session to send an answer reply. */
  answers?: string
}
const RECOVERY_NOTE = 'The host restarted during this ticket. Inspect the current worktree, git history and GitHub state before continuing. Do not repeat an already completed external operation. Finish the original assignment and report its status.'

/**
 * Assignments records what the Executor and its workers report about the Assignments that run tickets: one started, Inputs
 * reached it or failed to, its worker's Session took Inputs into a step, a turn of its worker ended, a host restart
 * interrupted it, and a worker's report with its question for a person. It depends on
 * Tickets to restart or end a ticket and on Replies to withdraw a question a report replaced; the Engine routes the
 * Executor's lifecycle callbacks and its workers' reports here.
 */
export class Assignments extends EnginePart {
  constructor(options: EngineOptions, private readonly tickets: Tickets, private readonly replies: Replies) { super(options) }

  /** Marks a non-ended assignment running, queues delivery of waiting undelivered inputs on an open ticket, and emits `assignment.started`. */
  started(ticketId: string, assignmentId: string): void {
    const ticket = this.require(ticketId)
    const assignment = ticket.assignments.find(item => item.id === assignmentId)
    if (!assignment || assignment.state === 'ended') return
    assignment.state = 'running'; assignment.startedAt ??= this.now()
    delete assignment.awaits
    ticket.updatedAt = this.now()
    this.repo.tickets.save(ticket)
    if (liveTicket(ticket) && ticket.undelivered.length) this.options.executor.deliver(ticket, assignment)
    this.emit('assignment.started', { ticketId, assignmentId })
  }
  /** Records that the Executor took a pending assignment that has not started: it runs only from `started` on. */
  taken(ticketId: string, assignmentId: string, awaits: LaunchWait): void {
    const ticket = this.require(ticketId)
    const assignment = latestAssignment(ticket)
    if (!liveTicket(ticket) || assignment?.id !== assignmentId || assignment.state !== 'pending') return
    assignment.awaits = awaits; ticket.updatedAt = this.now()
    this.repo.tickets.save(ticket)
  }
  /**
   * Marks `inputIds` delivered on the ticket's running assignment and clears any prior `delivery` failure; ignored if no
   * longer running. Its worker reads each once its Session takes it into a step (see `read`).
   */
  delivered(ticketId: string, assignmentId: string, inputIds: string[]): void {
    const ticket = this.running(ticketId, assignmentId)
    if (!ticket) return
    ticket.undelivered = ticket.undelivered.filter(id => !inputIds.includes(id)); ticket.updatedAt = this.now()
    runningAssignment(ticket)!.deliveredAt = ticket.updatedAt
    for (const input of ticket.inputs) {
      if (input.kind === 'trigger' && inputIds.includes(input.id)) { input.readAt ??= null; input.deliveredTo = assignmentId }
    }
    delete ticket.delivery
    this.repo.tickets.save(ticket)
  }
  /** Records when the worker's Session of an open ticket took `inputIds` into a step, from which its model reads them. */
  read(ticketId: string, inputIds: string[]): void {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket)) return
    for (const input of ticket.inputs) if (input.kind === 'trigger' && inputIds.includes(input.id)) input.readAt ||= this.now()
    this.repo.tickets.save(ticket)
  }
  // Only the current worker can receive a decision. A later human input, retry,
  // or escalation to the owner takes precedence over a delayed model reply.
  answerWorker(ticketId: string, assignmentId: string, requestId: string, answer: string): boolean {
    const ticket = this.running(ticketId, assignmentId)
    const asked = ticket?.attention
    if (!ticket || !asked || asked.id !== requestId || asked.triggerId || ticket.awaitingStart ||
      this.options.outbox.status(key('attention-reply', asked.id)) !== undefined) return false
    const report = runningAssignment(ticket)?.report
    if (!report || ticket.inputs.some(input => input.kind === 'trigger' && input.human && !input.context && input.at >= report.at)) return false
    delete ticket.attention
    this.tickets.addInput(ticket, { id: key('input', ticketId, 'decision', requestId), kind: 'text', at: this.now(),
      text: `Orchestrator decision within the existing scope, without new user permission. Question: ${asked.question}\nDecision: ${answer}` })
    this.emit('ticket.changed', { ticketId })
    return true
  }

  turnEnded(ticketId: string, assignmentId: string): void {
    const ticket = this.running(ticketId, assignmentId)
    if (!ticket) return
    runningAssignment(ticket)!.idleAt = this.now()
    this.repo.tickets.save(ticket)
  }
  deliveryFailed(ticketId: string, assignmentId: string, error: string): void {
    const ticket = this.running(ticketId, assignmentId)
    if (!ticket) return
    ticket.delivery = { error: error.slice(0, 300), at: this.now() }
    this.repo.tickets.save(ticket)
  }
  /**
   * Handles a running assignment interrupted by a host restart: restarts it with a recovery note unless its latest report is
   * `waiting`, `ready`, `blocked`, or `failed` and no input was delivered after that report, in which case it keeps its
   * session and flushes any waiting undelivered inputs.
   */
  interrupted(ticketId: string, assignmentId: string): void {
    const ticket = this.running(ticketId, assignmentId)
    const running = ticket && runningAssignment(ticket)
    if (!ticket || !running) return
    const report = running.report
    const busy = !!running.deliveredAt && !!report && running.deliveredAt >= report.at
    const settled = !!report && ['waiting', 'ready', 'blocked', 'failed'].includes(report.state) && !busy
    if (!settled) this.tickets.restart(ticket, running, 'hostRestarted', RECOVERY_NOTE)
    else if (ticket.undelivered.length) this.options.executor.deliver(ticket, running)
  }
  /**
   * Records a worker status report on an open ticket's current assignment, updating `attention`, `answers`, held automated
   * inputs, and ending the ticket when `dropped` or when `ready` and not waiting on followed threads (`followsDone`).
   * @throws UserError for an unknown or ended ticket, an ended assignment, a question combined with a ready result or answer,
   * or a question/answer referencing a non-human or unreached trigger.
   */
  report(ticketId: string, report: WorkerReport): Ticket {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket)) throw new UserError('ticketEnded')
    if (report.deliverable !== undefined && report.state !== 'ready') throw new UserError('deliverableRequiresReady')
    if (report.state === 'ready') {
      const required = this.source(ticket)?.deliverable
      if (required !== undefined && report.deliverable?.kind !== required) throw new UserError('deliverableRequired', { kind: required })
    }
    if (report.question && (report.state === 'ready' || report.answers)) throw new UserError('questionWithResult')
    // The integrator's ready settles the whole split: not while a child it has to merge still works (ADR 0016).
    if (report.state === 'ready' && ticket.split && ticket.integrating && this.tickets.childrenOf(ticket.id).some(liveTicket)) throw new UserError('subtasksRunning')
    if (report.askedBy && !report.question) throw new UserError('askerWithoutQuestion')
    const person = (id: string, channel: boolean) => {
      const trigger = this.repo.triggers.get(id)
      return !!trigger?.human && (!channel || !!trigger.channel) && this.reaches(ticket, trigger, false)
    }
    if (report.askedBy && !person(report.askedBy, true)) throw new UserError('notAsker')
    if (report.answers && !person(report.answers, false)) throw new UserError('notAnswerable')
    if (report.assignmentId !== undefined && currentAssignment(ticket)?.id !== report.assignmentId) throw new UserError('staleAssignment')
    const assignment = runningAssignment(ticket) ?? latestAssignment(ticket)
    if (!assignment) throw new UserError('unknownAssignment')
    if (assignment.state === 'ended') throw new UserError('assignmentEnded')
    const at = this.now()
    const previous = ticket.attention
    const ask = (question: string) => ({ id: key('attention', ticketId, question, at), question, ...(report.askedBy ? { triggerId: report.askedBy } : {}) })
    const asked = report.question && report.question !== previous?.question ? ask(report.question) : previous
    const attention = report.question === null || report.state === 'ready' ? undefined : asked
    if (attention) ticket.attention = attention
    else delete ticket.attention
    // A replaced or cleared attention question withdraws any pending unsent reply for the previous question from the outbox.
    if (previous && previous.id !== attention?.id) this.replies.withdrawAttention(previous.id)
    // This transaction follows all previously acknowledged inputs, even if
    // delivery and report have the same millisecond timestamp. A subsequent
    // delivery sets the marker again, including within that same millisecond.
    delete assignment.deliveredAt
    assignment.report = { state: report.state, summary: report.summary, at,
      ...(report.sourceEventId ? { sourceEventId: report.sourceEventId } : {}),
      ...(report.deliverable !== undefined ? { deliverable: report.deliverable } : {}) }
    if (report.state === 'ready') assignment.resultPending = true
    else delete assignment.resultPending
    ticket.updatedAt = at
    if (report.answers && !ticket.answers?.includes(report.answers)) ticket.answers = [...ticket.answers ?? [], report.answers]
    if (report.answers) this.takeUp(ticketId, report.answers)
    if (report.state === 'blocked' || report.state === 'failed') ticket.undelivered = ticket.undelivered.filter(id => !automatic(ticket.inputs.find(input => input.id === id)))
    this.repo.tickets.save(ticket)
    // A ticket that follows Threads ends with them: a ready report ends it only once followsDone holds, with that outcome.
    const ready = !this.tickets.followedThreads(ticket).length ? 'completed' : this.tickets.followsDone(ticket)?.outcome
    // One that waits for work it delegated to a peer's card (T19) is not done on a ready report either: the host's word that the delegated
    // card ended reaches the worker as an Input, and its next ready report, with nothing waited on, ends the ticket.
    if (report.state === 'ready' && waitingDelegations(ticket).length) return this.require(ticketId)
    // A dropped report after a close the ticket deferred ends it as the close did, which its final notice tells.
    const outcome = report.state === 'dropped' ? this.tickets.followsDone(ticket)?.outcome ?? 'dropped' : report.state === 'ready' ? ready : undefined
    if (outcome) this.tickets.end(ticketId, 'executor', outcome, at)
    return this.require(ticketId)
  }
  /**
   * Whether a report for `assignmentId` comes from an Assignment that no longer runs the open ticket: then it is recorded on
   * the ticket (the latest 20) and the panel hears of it, so a late report of a replaced run is refused in the open, not lost.
   */
  stale(ticketId: string, assignmentId: string, via: StaleReport['via'], state: string): boolean {
    const ticket = this.repo.tickets.get(ticketId)
    if (!ticket || !liveTicket(ticket) || currentAssignment(ticket)?.id === assignmentId) return false
    ticket.staleReports = [...ticket.staleReports ?? [], { assignmentId, via, state, at: this.now() }].slice(-20)
    this.repo.tickets.save(ticket)
    this.emit('ticket.changed', { ticketId })
    return true
  }
  /** The ticket, while it is open and `assignmentId` runs it. */
  private running(ticketId: string, assignmentId: string): Ticket | undefined {
    const ticket = this.require(ticketId)
    return liveTicket(ticket) && runningAssignment(ticket)?.id === assignmentId ? ticket : undefined
  }
}
