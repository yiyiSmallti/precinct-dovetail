/** Tickets: their lifecycle from an accept to their end, their Subscriptions and their Inputs. */
import { key } from './ids.ts'
import { UserError } from './errors.ts'
import { latestAssignment, liveTicket, openGates, readUntil, runningAssignment, settled, threadKey, waitsForPerson, waitingDelegations } from './model.ts'
import type { Assignment, ChannelRef, Delegation, Evaluation, Follow, Mandate, PolicyEffect, ThreadRef, Ticket, TicketEndBy, TicketInput, TicketOutcome,
  Trigger, TriggerDisposition } from './model.ts'
import type { AssessmentOutcome } from './ports.ts'
import { EnginePart, type EngineOptions } from './part.ts'
import type { Replies } from './replies.ts'
import { canRetry } from './stage.ts'

const sameChannel = (a: ChannelRef, b: ChannelRef): boolean => JSON.stringify(a) === JSON.stringify(b)
/** T19: the engine's key in a card thread's `meta` for the cards its work was delegated to before its Ticket existed. */
const DELEGATIONS = 'delegations'
/** The thread of card `cardId` as the host delivers its Triggers (HOST-INTERFACE 11.3): `chat/card:<id>`. */
const cardThreadKey = (cardId: string): string => threadKey({ source: 'chat', id: `card:${cardId}` })
const cardDelegations = (thread: { meta: Record<string, unknown> } | undefined): Delegation[] | undefined => {
  const held = thread?.meta[DELEGATIONS]
  return Array.isArray(held) ? held as Delegation[] : undefined
}
/** Whether an Input is a message no person wrote, such as CI's, a bot's, or the main Session's note. */
export const automatic = (input: TicketInput | undefined): boolean => input?.kind === 'note' || (input?.kind === 'trigger' && !input.human)
/**
 * T19: the host's Trigger saying that work a card delegated to a peer's card came to an end (the `h-` answer of `onCardAnswer`): only the
 * host's chat Source with human:false can be one, so an external Source cannot forge the marker. It is no person's message and
 * authorizes nothing: it resumes no ended ticket and starts no work.
 */
export const isCardResult = (trigger: Pick<Trigger, 'source' | 'human' | 'meta'>): boolean => trigger.source === 'chat' && !trigger.human && trigger.meta?.cardResult === true
/** Marks the delegations whose card `trigger` says ended: its answer id is `h-<card>`, or `h-<card>-<n>` for a card that was tried again. */
const endDelegations = (delegations: Delegation[] | undefined, trigger: Pick<Trigger, 'meta'>): boolean => {
  const answer = String(trigger.meta?.answer ?? '')
  const ended = (delegations ?? []).filter(item => !item.done
    && (answer === `h-${item.card}` || answer.startsWith(`h-${item.card}-`) && /^\d+$/.test(answer.slice(item.card.length + 3))))
  for (const item of ended) item.done = true
  return ended.length > 0
}
/** Whether Input `input` carries such a Trigger. */
export const cardResult = (input: TicketInput | undefined, trigger?: Pick<Trigger, 'source' | 'human' | 'meta'>): boolean =>
  input?.kind === 'trigger' && !!trigger && isCardResult(trigger)
/**
 * Whether a ticket's worker read a Trigger Input before `until`, its latest report or turn end: its Session took the message
 * into a step before then. One delivered before reads were recorded counts as read once it reached the worker by then.
 */
const readBefore = (input: Extract<TicketInput, { kind: 'trigger' }>, until: string): boolean => input.readAt === undefined
  ? (input.deliveredAt && input.deliveredAt > input.at ? input.deliveredAt : input.at) <= until : !!input.readAt && input.readAt < until
const STATUS_REQUEST = 'Report the current ticket status with orchestrator_report. This is a status-only request: do not resume implementation or perform external actions.'

export interface ThreadTarget {
  expectedTriggerId?: string
  expectedTicketId?: string | null
}

/**
 * Manages each ticket's lifecycle: creates the ticket for an accept decision with its Mandate, Subscriptions, and first
 * Assignment, binds and attaches Threads, adds Inputs, resumes, retries, restarts, and ends tickets, and drops Subscriptions.
 * Coordinates with Replies for the acknowledgement an accept carries and with Executor to start, deliver to, and stop assignments.
 * Intake, Evals, Assignments, and Engine delegate ticket and subscription mutations here.
 */
export class Tickets extends EnginePart {
  constructor(options: EngineOptions, private readonly replies: Replies) { super(options) }

  /**
   * Create the ticket an accept decided, under `mandate`, with the Channels and Threads of the Eval's Triggers, its first
   * Assignment, and the acknowledgement the accept carries, and queue its launch. A matched dispatch supplies the origin
   * and review requirements. Otherwise use the primary, or the last Trigger for an Eval recorded before `primary` existed.
   */
  create(id: string, decisionId: string, mandate: Mandate, evaluation: Pick<Evaluation, 'triggerIds' | 'primary'>,
    outcome: Extract<AssessmentOutcome, { kind: 'accept' }>, at: string, dispatch?: Trigger): void {
    const { triggerIds } = evaluation
    // Fall back to the last trigger for Evals recorded before `primary` existed.
    const primary = this.repo.triggers.get(evaluation.primary ?? triggerIds.at(-1)!)
    const source = dispatch ?? primary
    const origin = { triggerId: source?.id ?? triggerIds[0]!, triggerIds }
    let ticket: Ticket = { id, title: outcome.title, decisionId, mandate, channels: [], assignments: [], inputs: [], undelivered: [],
      createdAt: at, updatedAt: at, origin }
    const reviewThread = source?.review ? source.threads[0] : undefined
    if (reviewThread) ticket.follows = [{ thread: threadKey(reviewThread), own: true }]
    for (const triggerId of triggerIds) {
      const channel = this.repo.triggers.get(triggerId)?.channel
      if (channel && !ticket.channels.some(item => sameChannel(item, channel))) ticket.channels.push(channel)
    }
    if (outcome.executor) ticket.executor = outcome.executor
    if (outcome.worktree) ticket.worktree = outcome.worktree
    if (outcome.doneMeans) ticket.doneMeans = outcome.doneMeans
    if (outcome.userWords) ticket.userWords = outcome.userWords
    // Work of this card delegated before its Ticket existed (delegate) waits on the Ticket from its start.
    const delegated = source && cardDelegations(this.repo.threads.get(threadKey(source.threads[0]!)))
    if (delegated?.length) ticket.delegations = delegated
    // A project-Issue dispatch waits for the person's start confirmation (ADR 0008 决定 3): the first
    // assignment is created but not dispatched until plan.update start; personal requests dispatch at once.
    if (source && this.options.isProjectDispatch?.(source)) {
      ticket.awaitingStart = true
      if (outcome.plan) ticket.startPlan = outcome.plan
    }
    ticket = this.options.prepareTicket?.(ticket, outcome) ?? ticket
    const assignment = this.newAssignment(ticket)
    this.repo.tickets.save(ticket)
    for (const triggerId of triggerIds) for (const ref of this.repo.triggers.get(triggerId)?.threads ?? []) this.subscribe(id, ref)
    if (outcome.acknowledgement && primary) this.replies.acknowledgeAccepted(id, primary, outcome.acknowledgement)
    if (!ticket.awaitingStart) this.options.executor.start(this.require(id), assignment)
    this.emit('ticket.created', { ticketId: id, decisionId, strength: mandate.strength })
  }
  /**
   * Subscribes an open ticket to `thread` and records it in `ticket.follows` (`own` when opened by the ticket).
   * @throws UserError when the ticket is unknown or has ended.
   */
  bind(ticketId: string, thread: ThreadRef, own: boolean): Ticket {
    if (!liveTicket(this.require(ticketId))) throw new UserError('ticketEnded')
    this.subscribe(ticketId, thread)
    const ticket = this.require(ticketId)
    const followed = threadKey(thread)
    const follow = ticket.follows?.find(item => item.thread === followed)
    // Re-binding a thread reopens it if previously closed; `own` remains true once set.
    if (follow) { follow.own ||= own; delete follow.closed } else ticket.follows = [...ticket.follows ?? [], { thread: followed, own }]
    ticket.updatedAt = this.now()
    this.repo.tickets.save(ticket)
    return ticket
  }
  /**
   * Record that a Thread open tickets follow closed, and end each one done with its Threads (see `followsDone`), unless its
   * work has not finished (see `unfinished`); such work ends the ticket once it reports ready.
   */
  threadClosed(thread: ThreadRef, outcome: 'merged' | 'closed', at: string, target?: ThreadTarget): string[] {
    const closed = threadKey(thread)
    const ended: string[] = []
    if (target?.expectedTriggerId) {
      for (const ticket of this.threadTargets(thread, target)) {
        this.end(ticket.id, 'executor', outcome, at)
        ended.push(ticket.id)
      }
      return ended
    }
    for (const ticket of this.repo.tickets.open()) {
      if (target?.expectedTicketId && ticket.id !== target.expectedTicketId) continue
      const follow = this.followedThreads(ticket).find(item => item.thread === closed && !item.closed)
      if (!follow) continue
      follow.closed = { at, outcome }
      this.repo.tickets.save(ticket)
      const done = this.followsDone(ticket)
      if (!done || this.unfinished(ticket, at) || this.awaitingReviewResult(ticket, closed)) continue
      // Work resumed after the close and finished ends now.
      const resumed = Date.parse(latestAssignment(ticket)?.createdAt ?? '') > Date.parse(at)
      this.end(ticket.id, 'executor', done.outcome, resumed ? this.now() : done.at)
      ended.push(ticket.id)
    }
    return ended
  }
  /** Withdraw the mandate of each open subscriber, or only the named subscriber after a reassignment. */
  threadStop(thread: ThreadRef, reason: string, target?: ThreadTarget): string[] {
    const tickets = this.threadTargets(thread, target)
    for (const ticket of tickets) this.stop(ticket.id, reason)
    return tickets.map(ticket => ticket.id)
  }
  private threadTargets(thread: ThreadRef, target?: ThreadTarget): Ticket[] {
    return (this.repo.threads.get(threadKey(thread))?.subscriptions ?? []).flatMap(id => {
      if (target?.expectedTicketId && id !== target.expectedTicketId) return []
      const ticket = this.repo.tickets.get(id)
      if (!ticket || !liveTicket(ticket) || (target?.expectedTriggerId && ticket.origin.triggerId !== target.expectedTriggerId)) return []
      return [ticket]
    })
  }
  /** A review close waits for the current round's result if the worker still has work on the primary thread. */
  private awaitingReviewResult(ticket: Ticket, thread: string): boolean {
    const origin = this.source(ticket)
    if (!origin?.review || threadKey(origin.threads[0]!) !== thread) return false
    const latest = latestAssignment(ticket)
    const report = latest?.report
    return report?.state !== 'ready' || !!ticket.undelivered.length || (latest?.deliveredAt ?? '') > report.at
  }
  /** Older splits also copied follows that the child never subscribed to. */
  followedThreads(ticket: Ticket): Follow[] {
    const follows = ticket.follows ?? []
    return ticket.parent
      ? follows.filter(follow => this.repo.threads.get(follow.thread)?.subscriptions.includes(ticket.id))
      : follows
  }
  /**
   * How a ticket that follows Threads is done with them: once no Thread it opened (`own`) is still open, or, when it opened none,
   * once every one it follows closed. It ends as the latest close among those Threads did; undefined while it is not done.
   */
  followsDone(ticket: Ticket): Follow['closed'] {
    const follows = this.followedThreads(ticket)
    const own = follows.filter(item => item.own)
    const counted = own.length ? own : follows
    if (!counted.length || counted.some(item => !item.closed)) return undefined
    return counted.map(item => item.closed!).sort((a, b) => a.at.localeCompare(b.at)).at(-1)
  }
  /**
   * The Trigger to attach to a ticket, once the ticket may take it.
   * @throws UserError when the trigger or ticket is unknown, a ticket's worker still decides the trigger, a person stopped the ticket, or an ended ticket's Mandate no longer revalidates.
   */
  attachable(ticketId: string, triggerId: string): Trigger {
    const trigger = this.repo.triggers.get(triggerId)
    if (!trigger) throw new UserError('unknownTrigger')
    // A follow-up that reached a ticket goes elsewhere only once the workers that decide it hand it back.
    this.leftToWorkers(trigger)
    const current = this.require(ticketId)
    if (current.ended?.by === 'human' || this.ancestorStopped(current)) throw new UserError('ticketStopped')
    if (!liveTicket(current) && !this.policy().revalidate(current.mandate)) throw new UserError('mandateRevoked')
    return trigger
  }
  /**
   * Subscribe a ticket to an attached Trigger's Threads and add the Trigger as an Input, with its note. The ticket's worker
   * then decides it, as it decides a message that reached the ticket on its own Thread; a worker that does not hold the
   * message as its ticket's takes it as a new Input, which wakes an ended ticket as any attached message does.
   */
  attach(ticketId: string, trigger: Trigger, note?: string): void {
    for (const ref of trigger.threads) this.subscribe(ticketId, ref)
    // A person's sending it to Eval, which routed it here, is over, and so is the ticket's reading it for context only.
    const current: TriggerDisposition = this.repo.triggers.disposition(trigger.id) ?? { fanout: [], at: this.now() }
    const { context, requeued, ...disposition } = current
    const followed = context?.filter(id => id !== ticketId)
    this.repo.triggers.saveDisposition(trigger.id, { ...disposition, fanout: [...new Set([...disposition.fanout, ticketId])],
      ...followed?.length ? { context: followed } : {} })
    const ticket = this.require(ticketId)
    const id = key('input', ticketId, 'trigger', trigger.id)
    const existing = ticket.inputs.find(input => input.id === id)
    const at = this.now()
    const input = (inputId: string): TicketInput => ({ id: inputId, kind: 'trigger', triggerId: trigger.id, at, ...(note ? { note } : {}),
      ...trigger.human ? { human: true } : {} })
    if (existing?.kind !== 'trigger') this.addInput(ticket, input(id))
    else if (note && ticket.undelivered.includes(id)) { existing.note = note; ticket.updatedAt = at; this.repo.tickets.save(ticket) }
    // A person sent it to Eval, or the ticket let it go before its worker took it up, read it for context only, or ended after
    // its worker had it, so the worker gets it again.
    else if (requeued || !current.fanout.includes(ticketId) || context?.includes(ticketId) || !liveTicket(ticket)) {
      this.addInput(ticket, input(key('input', ticketId, 'trigger', trigger.id, 'attached', at)))
    }
    // The worker has the message already, so the note comes with it again.
    else if (note) this.addInput(ticket, input(key('input', ticketId, 'trigger', trigger.id, 'note', note)))
  }
  /**
   * Ask a running worker whose latest report is `waiting` for a status report; leaves any other ticket alone.
   * @returns whether the status request input was queued.
   * @throws UserError when the ticket is unknown.
   */
  requestStatus(ticketId: string): boolean {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket) || runningAssignment(ticket)?.report?.state !== 'waiting') return false
    this.addInput(ticket, { id: `status:${ticketId}:${ticket.updatedAt}`, kind: 'text', text: STATUS_REQUEST, at: this.now() })
    return true
  }
  /**
   * Stops a ticket on behalf of a human, ending any active assignments.
   * @throws UserError when the ticket is unknown.
   */
  stop(ticketId: string, reason?: string): Ticket {
    this.end(ticketId, 'human', 'stopped', this.now(), reason)
    return this.require(ticketId)
  }
  /**
   * Ends the stalled assignment of a retryable open ticket (`failed`, `blocked`, or failed input delivery) and starts a new
   * one, on `executor` when given, which the ticket keeps.
   * @throws UserError when the ticket is unknown or not retryable.
   */
  retry(ticketId: string, executor?: string): Ticket {
    const ticket = this.require(ticketId)
    const latest = latestAssignment(ticket)
    if (!canRetry(ticket) || !latest) throw new UserError('notRetryable')
    // The start gate and the split hold: a gated ticket waits for plan.update start, and a split
    // ticket's work lives in its children (ADR 0008); neither gets a Worker of its own.
    if (ticket.awaitingStart) throw new UserError('awaitingStart')
    if (ticket.split && !ticket.integrating) throw new UserError('splitHasChildren')
    if (!this.afterMet(ticket)) throw new UserError('afterUnmet')
    // A question a person has not answered holds the ticket (ADR 0016).
    if (openGates(ticket).length) throw new UserError('gateOpen')
    if (executor) ticket.executor = executor
    this.replace(ticket, latest)
    return ticket
  }
  /**
   * Drops a ticket's Subscription to a Thread its worker found unrelated, and hands back, with `reason`, the person's messages there that the ticket decides.
   * @throws UserError when the ticket is unknown, or `thread` is an origin thread, a bound `follows` thread, or not subscribed.
   */
  markUnrelated(ticketId: string, thread: string, reason: string): void {
    const ticket = this.require(ticketId)
    if (this.source(ticket)?.threads.some(ref => threadKey(ref) === thread)) throw new UserError('sourceThread')
    if (ticket.follows?.some(item => item.thread === thread)) throw new UserError('followedThread')
    if (!this.repo.threads.get(thread)?.subscriptions.includes(ticketId)) throw new UserError('notFollowing')
    this.dropSubscriptions(thread, 'executor', ticketId, reason)
    // Its worker found the Thread is not its ticket's: it hands back, with its reason, the person's messages there it decides.
    for (const trigger of this.triggersOf(ticket)) {
      if (trigger.threads.some(ref => threadKey(ref) === thread) && this.owners(trigger).includes(ticketId)) this.handBack(ticketId, trigger, reason)
    }
  }
  /**
   * Tell each open ticket a Policy change bears on how it does, oldest first, so their deliveries queue in the order they
   * were accepted; the others are left alone.
   */
  policyChanged(from: string, to: string, effects: ReadonlyMap<string, PolicyEffect>): void {
    const at = this.now()
    // Iterate tickets oldest first so deliveries queue in acceptance order.
    for (const ticket of this.repo.tickets.open().sort((a, b) => a.createdAt.localeCompare(b.createdAt))) {
      const effect = effects.get(ticket.id)
      // Include `at` in the input key so repeated transitions between the same policy versions still record a new input.
      if (effect) this.addInput(ticket, { id: key('input', ticket.id, 'policy', from, to, at), kind: 'policy-changed', from, to, at, effect })
    }
  }
  /**
   * Split a ticket into 2-8 child tickets (ADR 0008): the parent keeps no worker of its own; each child inherits the
   * parent's mandate, channels and origin, with its own executor/worktree. `after` (an earlier child's index) makes a
   * child wait for that sibling and reuse its worktree. Children without `after` dispatch at once unless the parent
   * still awaits its start confirmation.
   * @throws UserError when the ticket has ended, has a running assignment, or was split already.
   */
  split(ticketId: string, children: { title: string; scope: string; executor?: string; worktreeName?: string; after?: number }[], ids: string[],
    integrator?: 'parent' | 'person'): Ticket[] {
    const parent = this.require(ticketId)
    if (!liveTicket(parent)) throw new UserError('ticketEnded')
    if (parent.split) throw new UserError('alreadySplit')
    // A held child is released by its parent's gate or dependency, which does not reach grandchildren: split it once it runs.
    if (parent.parent) {
      if (parent.awaitingStart || this.ancestorAwaiting(parent)) throw new UserError('awaitingStart')
      if (!this.afterMet(parent)) throw new UserError('afterUnmet')
    }
    // A personal ticket's first Worker starts as soon as it is accepted, before the Router's next step can split
    // it: a first Worker that has not reported yet, or that the Executor is about to start, is stopped and its work goes to the children. Once a Worker has
    // reported, the ticket is under way and is not split.
    const running = runningAssignment(parent)
    if (running && (parent.assignments.length > 1 || running.report)) throw new UserError('ticketRunning')
    if (children.length < 2 || children.length > 8) throw new UserError('splitChildrenCount')
    if (children.some(({ after }, index) => after !== undefined && (!Number.isInteger(after) || after < 0 || after >= index))) {
      throw new UserError('afterUnmet')
    }
    // Children that work in worktrees of their own need someone to merge them (ADR 0016); one that continues another's
    // worktree (`after`) builds on it.
    const parallel = children.filter(child => child.worktreeName && child.after === undefined).length
    if (parallel >= 2 && !integrator) throw new UserError('integratorRequired')
    const at = this.now()
    // The parent's pending first assignment ends with the split; it carries no report.
    const first = latestAssignment(parent)
    if (first && first.state !== 'ended') {
      // One the Executor took and has not started, such as while the person chooses its folder, would start all the same.
      const held = first === running || first.awaits !== undefined
      this.endAssignment(parent, first, 'split')
      if (held) this.options.executor.stop(parent, first, 'split')
    }
    parent.split = true
    if (integrator) parent.integrator = integrator
    parent.updatedAt = at
    this.repo.tickets.save(parent)
    const review = this.source(parent)?.review
    const made: Ticket[] = []
    children.forEach((child, index) => {
      const id = ids[index]!
      const predecessor = child.after === undefined ? undefined : made[child.after]!
      let ticket: Ticket = { id, title: child.title, scope: child.scope, decisionId: parent.decisionId, mandate: parent.mandate,
        channels: [...parent.channels], assignments: [], inputs: [], undelivered: [],
        createdAt: at, updatedAt: at, origin: parent.origin, parent: ticketId, order: index }
      if (child.executor) ticket.executor = child.executor
      if (child.worktreeName) ticket.worktree = { name: child.worktreeName }
      if (predecessor) {
        ticket.after = predecessor.id
        ticket.worktree = this.dependentWorktree(ticket, predecessor)
      } else if (parent.awaitingStart) ticket.awaitingStart = true
      // The local prepare hook expects a short path component. The original worktree name still goes to the host.
      const name = child.worktreeName
      const localName = name && name.length <= 32 && /^[a-z]+(?:-[a-z0-9]+){0,3}$/.test(name) ? name : 'child'
      const outcome: Extract<AssessmentOutcome, { kind: 'accept' }> = {
        kind: 'accept', title: child.title, scope: child.scope, reason: 'Split from parent ticket', name: localName,
        executor: ticket.executor, worktree: ticket.worktree,
      }
      ticket = this.options.prepareTicket?.(ticket, outcome) ?? ticket
      if (ticket.execution) {
        const { execution } = ticket
        const workspace = predecessor?.execution ?? execution
        const assignment = [`Subtask scope: ${child.scope}`, 'Use the original request as context for this subtask.', execution.assignment]
        // The integrator's handoff holds for every source, not only Issue review (ADR 0016).
        if (integrator === 'parent') assignment.push(`Report this subtask when ready with its branch; do not open a pull request. The integrator merges the subtasks${review ? ' and handles Issue review' : ''}.`)
        else if (integrator === 'person') assignment.push(`Report this subtask when ready. The person integrates the subtasks${review ? ' and handles Issue review' : ''}.`)
        else if (review) assignment.push('Report this subtask when ready. The parent ticket handles Issue review.')
        ticket.execution = { name: workspace.name, directory: workspace.directory, assignment: assignment.filter(Boolean).join('\n') }
      }
      this.newAssignment(ticket)
      this.repo.tickets.save(ticket)
      made.push(ticket)
      this.emit('ticket.created', { ticketId: id, decisionId: parent.decisionId, strength: parent.mandate.strength })
    })
    if (!parent.awaitingStart) for (const child of made) if (!child.after) this.dispatchChild(child)
    this.emit('ticket.changed', { ticketId })
    return made
  }
  /**
   * A user's plan edit from the task panel (ADR 0008 `plan.update`): start/return the start gate, reassign the executor,
   * cancel a child, reorder siblings. Returns false with a reason when it cannot apply.
   */
  planUpdate(ticketId: string, change:
    | { kind: 'start' } | { kind: 'return'; reason?: string } | { kind: 'executor'; executor: string }
    | { kind: 'retry'; assignmentId: string } | { kind: 'cancel' } | { kind: 'order'; index: number } | { kind: 'review'; text: string }
    | { kind: 'acceptance-return'; text: string; returnKey?: string }): { applied: boolean; reason?: string } {
    const ticket = this.require(ticketId)
    switch (change.kind) {
      case 'start': {
        if (!liveTicket(ticket) || !ticket.awaitingStart) return { applied: false, reason: 'ticket is not awaiting start' }
        const parent = ticket
        delete parent.awaitingStart; delete parent.startGate
        parent.updatedAt = this.now()
        this.repo.tickets.save(parent)
        const children = this.childrenOf(ticketId)
        if (parent.split && children.length) {
          for (const child of children) {
            if (!liveTicket(child) || !this.afterMet(child)) continue
            delete child.awaitingStart; child.updatedAt = this.now(); this.repo.tickets.save(child)
            this.dispatchChild(child)
          }
        } else {
          const latest = latestAssignment(parent)
          if (latest?.state === 'pending') this.options.executor.start(parent, latest)
        }
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
      case 'return': {
        if (!liveTicket(ticket) || !ticket.awaitingStart) return { applied: false, reason: 'ticket is not awaiting start' }
        const at = this.now()
        this.end(ticketId, 'human', 'stopped', at, change.reason)
        // The synthesized ignore Decision (evalId `return-<ticketId>`, ADR 0008 F-2): replication carries it to Cloister,
        // which reads it as the instruction to return the Issue to 待分派.
        const origin = this.repo.triggers.get(ticket.origin.triggerId)
        if (origin) {
          const decision: import('./model.ts').Decision = {
            id: key('decision', 'return', ticketId),
            evalId: `return-${ticketId}`,
            threadKey: origin.threads[0] ? `${origin.threads[0].source}:${origin.threads[0].id}` : '',
            triggerIds: [origin.id],
            policyVersion: ticket.mandate.policyVersion,
            at,
            kind: 'ignore',
            reason: [{ code: 'returnedByPerson', ...(change.reason ? { detail: change.reason } : {}) } as never],
            strength: ticket.mandate.strength,
            ticketId,
          }
          this.repo.decisions.save(decision)
          this.emit('decision.recorded', { decisionId: decision.id, kind: decision.kind, threadKey: decision.threadKey })
        }
        return { applied: true }
      }
      case 'executor': {
        if (!liveTicket(ticket)) return { applied: false, reason: 'ticket ended' }
        // A launch the Executor holds already names the old one: it is replaced like a running one.
        const pending = latestAssignment(ticket)
        const running = runningAssignment(ticket) ?? (pending?.awaits ? pending : undefined)
        ticket.executor = change.executor
        // A run not started yet starts on the new executor.
        if (!running && pending?.state === 'pending') pending.executor = change.executor
        ticket.updatedAt = this.now()
        this.repo.tickets.save(ticket)
        if (running) {
          // Stop the running assignment and relaunch with the new executor (ADR 0008 验收 1).
          this.endAssignment(ticket, running, 'reassigned')
          this.requeueUntaken(ticket, running)
          const assignment = this.newAssignment(ticket)
          this.repo.tickets.save(ticket)
          this.options.executor.stop(ticket, running, 'reassigned')
          if (this.afterMet(ticket) && !ticket.awaitingStart && !openGates(ticket).length) this.options.executor.start(ticket, assignment)
        }
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
      case 'retry': {
        if (latestAssignment(ticket)?.id !== change.assignmentId || !liveTicket(ticket) || !waitsForPerson(ticket)
          || ticket.attention || ticket.awaitingStart || openGates(ticket).length || ticket.split && !ticket.integrating || !this.afterMet(ticket)) {
          return { applied: false, reason: 'The task has changed or is not ready to retry' }
        }
        this.retry(ticketId)
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
      case 'cancel': {
        if (!liveTicket(ticket)) return { applied: false, reason: 'ticket already ended' }
        this.end(ticketId, 'human', 'stopped', this.now(), 'cancelled from the task panel')
        return { applied: true }
      }
      case 'review': {
        // The person's comments on the ticket's diff (ADR 0018 决定 4): an Input to its current run, as a message of theirs.
        if (!liveTicket(ticket)) return { applied: false, reason: 'ticket ended' }
        if (ticket.split && !ticket.integrating) return { applied: false, reason: 'a split ticket has no worker of its own' }
        this.addInput(ticket, { id: key('input', ticketId, 'review', this.now()), kind: 'text', text: change.text.slice(0, 20_000), at: this.now() })
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
      case 'acceptance-return': {
        // Index's acceptance return reopens an ended Ticket for the same executor/worktree with concrete defects. It is
        // feedback, not a person's words and no new authorization: a person-stopped Ticket stays stopped. Repeating the
        // same returnKey is idempotent (the host retries while the engine is offline or its answer was lost).
        const text = change.text.trim()
        if (!text) return { applied: false, reason: 'acceptance return needs text' }
        const inputId = key('input', ticketId, 'acceptance-return', change.returnKey ?? key('acceptance-return', text))
        if (ticket.inputs.some(input => input.id === inputId)) return { applied: true }
        if (ticket.ended?.by === 'human' || this.ancestorStopped(ticket)) {
          return { applied: false, reason: 'the ticket was stopped by the person and cannot resume' }
        }
        if (liveTicket(ticket)) return { applied: false, reason: 'the ticket is still running' }
        if (ticket.awaitingStart || ticket.split && !ticket.integrating || !this.afterMet(ticket) || this.dependentLive(ticket)) {
          return { applied: false, reason: 'the ticket cannot resume into a worker of its own' }
        }
        if (!this.policy().revalidate(ticket.mandate)) return { applied: false, reason: 'the ticket mandate is no longer valid' }
        const at = this.now()
        delete ticket.ended
        delete ticket.attention
        ticket.updatedAt = at
        this.reopenAncestors(ticket, at)
        const assignment = this.newAssignment(ticket)
        const input: TicketInput = { id: inputId, kind: 'acceptance-return', text, at }
        ticket.inputs.push(input)
        ticket.undelivered.push(input.id)
        this.repo.tickets.save(ticket)
        this.options.executor.start(ticket, assignment)
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
      case 'order': {
        if (!liveTicket(ticket)) return { applied: false, reason: 'ticket ended' }
        if (!ticket.parent) return { applied: false, reason: 'not a child ticket' }
        const started = ticket.assignments.some(item => item.state !== 'pending')
        if (started) return { applied: false, reason: 'ticket already started' }
        // `after` dependencies must stay satisfied: cannot move ahead of the sibling it waits for.
        if (ticket.after) {
          const dep = this.repo.tickets.get(ticket.after)
          if (dep && (dep.order ?? 0) >= change.index) return { applied: false, reason: 'order would break the after dependency' }
        }
        ticket.order = change.index
        ticket.updatedAt = this.now()
        this.repo.tickets.save(ticket)
        this.emit('ticket.changed', { ticketId })
        return { applied: true }
      }
    }
  }
  /** Child tickets of a parent, in order. */
  childrenOf(ticketId: string): Ticket[] {
    return this.repo.tickets.list().filter(item => item.parent === ticketId).sort((a, b) => (a.order ?? 0) - (b.order ?? 0))
  }
  private dependentWorktree(ticket: Ticket, predecessor: Ticket): NonNullable<Ticket['worktree']> {
    return { name: predecessor.worktree?.name ?? ticket.worktree?.name ?? predecessor.execution?.name ?? '', reuse: predecessor.id }
  }
  private dispatchChild(child: Ticket): void {
    const assignment = latestAssignment(child)
    if (assignment?.state !== 'pending') return
    // Older splits omitted worktree reuse when the dependent had no name of its own.
    if (child.after && child.worktree?.reuse !== child.after) {
      child.worktree = this.dependentWorktree(child, this.require(child.after))
      this.repo.tickets.save(child)
    }
    this.options.executor.start(child, assignment)
  }
  /**
   * When a child ticket ends: release dependents waiting on it, and once every child is terminal settle the parent
   * deterministically (no model call): aggregated summary, deliverables, and per-executor summaries (ADR 0008).
   */
  private afterChildEnded(parentId: string, childId: string): void {
    const parent = this.repo.tickets.get(parentId)
    if (!parent || !liveTicket(parent)) return
    let children = this.childrenOf(parentId)
    // Release children whose `after` just ended, unless the start gate still holds.
    if (!parent.awaitingStart) {
      for (const child of children) {
        if (child.after === childId && liveTicket(child) && !child.awaitingStart) this.dispatchChild(child)
      }
    }
    // A sibling whose person's message waited for its dependents to leave its worktree resumes now (see `wake`).
    for (const child of children) if (!liveTicket(child) && child.undelivered.length) this.wake(child.id)
    children = this.childrenOf(parentId)
    if (children.some(child => liveTicket(child))) return
    // Every child terminal: settle the parent deterministically.
    const active = children.map(child => {
      const report = latestAssignment(child)?.report
      const failed = child.ended!.outcome === 'closed' || report?.state === 'failed'
      return { child, report, failed }
    }).filter(({ child, failed }) => child.ended!.outcome !== 'stopped' || failed)
    if (!active.length) {
      // All children cancelled: the parent is cancelled too, without a report.
      this.end(parent.id, 'executor', 'stopped', this.now())
      return
    }
    const summaries = active.flatMap(({ child, report }) => report ? [`${child.title}: ${report.summary}`] : [])
    const executors = active.flatMap(({ child, report }) => child.executor ? [{ executor: child.executor, summary: report?.summary ?? '' }] : [])
    const deliverables = active.flatMap(({ report }) => report?.deliverable ? [report.deliverable] : [])
    const anyFailed = active.some(item => item.failed)
    // The parent integrates its children's code itself (ADR 0016): an Assignment of its own merges their branches, and its
    // report, with the one deliverable, settles the parent.
    if (parent.integrator === 'parent' && !anyFailed) {
      const integrating = parent.integrating ? runningAssignment(parent) ?? (latestAssignment(parent)?.state === 'pending' ? latestAssignment(parent) : undefined) : undefined
      // A child revised while its integrator works: the integrator merges it too; the integrator's report settles the parent.
      if (integrating) {
        this.addInput(parent, { id: key('input', parent.id, 'revised', childId, this.now()), kind: 'text', at: this.now(),
          text: `Subtask ${this.repo.tickets.get(childId)?.title ?? childId} (${childId}) finished a revision: merge it as well before you report.` })
        return
      }
      if (!parent.integrating) { this.integrate(parent, active.map(item => item.child)); return }
    }
    const at = this.now()
    // A parent a resumed child reopened settles again, under an id of its own.
    const settledBefore = parent.assignments.some(item => item.id === key('assignment', parent.id, 'settlement'))
    const assignment: Assignment = {
      id: settledBefore ? key('assignment', parent.id, 'settlement', String(parent.assignments.length)) : key('assignment', parent.id, 'settlement'),
      state: 'ended', createdAt: at, endedAt: at,
      report: { state: anyFailed ? 'failed' : 'ready', at,
        summary: [summaries.join('\n') || 'child tickets ended without reports',
          ...parent.integrator === 'person' && !anyFailed ? ['The person integrates the subtasks.'] : []].join('\n'),
        ...(deliverables.length === 1 ? { deliverable: deliverables[0] } : {}),
        ...(executors.length ? { executors } : {}) },
    }
    parent.assignments.push(assignment)
    parent.updatedAt = this.now()
    this.repo.tickets.save(parent)
    // With followed Threads still open, the parent waits for review as a worker with a ready report would.
    const outcome = anyFailed ? 'closed' : this.followedThreads(parent).length ? this.followsDone(parent)?.outcome : 'completed'
    if (outcome) this.end(parent.id, 'executor', outcome, at)
  }
  /**
   * Start the integration Assignment of a split parent whose children all ended (ADR 0016): its worker merges their branches
   * in the parent's worktree, resolves conflicts, runs the checks and reports the one deliverable, which settles the parent.
   */
  private integrate(parent: Ticket, children: Ticket[]): void {
    const at = this.now()
    parent.integrating = at
    const lines = children.map(child => {
      const report = latestAssignment(child)?.report
      const deliverable = report?.deliverable ? ` deliverable: ${JSON.stringify(report.deliverable)}` : ''
      const worktree = child.execution?.directory ? ` worktree: ${child.execution.directory}` : child.worktree ? ` worktree: ${child.worktree.name}` : ''
      return `- ${child.title} (${child.id})${worktree}${deliverable}: ${report?.summary.slice(0, 400) ?? 'no report'}`
    })
    const assignment = this.newAssignment(parent)
    const input: TicketInput = { id: key('input', parent.id, 'integrate', assignment.id), kind: 'text', at,
      text: ['Every subtask of this ticket ended. You are its integrator: merge their branches into this worktree one by one, resolve conflicts, run the project checks, and report ready with the one deliverable for the whole ticket.', ...lines].join('\n') }
    parent.inputs.push(input); parent.undelivered.push(input.id); parent.updatedAt = at
    this.repo.tickets.save(parent)
    this.emit('ticket.changed', { ticketId: parent.id })
    this.options.executor.start(parent, assignment)
  }
  /**
   * Drop a Thread's Subscriptions, every ticket's or only `ticketId`'s, and say so; false when none dropped. A ticket that
   * followed the Thread follows it no more, so its close no longer ends the ticket. Each ticket keeps deciding the messages
   * it received from the Thread.
   */
  dropSubscriptions(thread: string, by: 'person' | 'executor', ticketId?: string, reason?: string): boolean {
    const current = this.repo.threads.get(thread)
    const tickets = current?.subscriptions.filter(id => ticketId === undefined || id === ticketId) ?? []
    if (!current || !tickets.length) return false
    current.subscriptions = current.subscriptions.filter(id => !tickets.includes(id))
    this.repo.threads.save(current)
    for (const id of tickets) {
      const ticket = this.repo.tickets.get(id)
      if (!ticket?.follows?.some(item => item.thread === thread)) continue
      const { follows: before, ...rest } = ticket
      const follows = before.filter(item => item.thread !== thread)
      this.repo.tickets.save(follows.length ? { ...rest, follows } : rest)
    }
    for (const id of tickets) this.emit('thread.unsubscribed', { threadKey: current.key, ticketId: id, by, ...(reason ? { reason } : {}) })
    return true
  }
  /**
   * Add an Input once (idempotently) and ask the Executor to deliver it, or to launch again a pending Assignment whose launch
   * failed once no person is waited for: a Policy change alone does not launch it again.
   */
  addInput(ticket: Ticket, input: TicketInput): void {
    if (ticket.inputs.some(existing => existing.id === input.id)) return
    ticket.inputs.push(input); ticket.updatedAt = this.now()
    // The host's word that one delegated card ended (T19) ends the wait for that card alone: others handed out are still waited on.
    const word = input.kind === 'trigger' ? this.repo.triggers.get(input.triggerId) : undefined
    const result = cardResult(input, word)
    if (result && endDelegations(ticket.delegations, word!)) this.emit('ticket.changed', { ticketId: ticket.id })
    // Hold back automated inputs while the worker is waiting on a person, except the delegated work's outcome.
    const held = liveTicket(ticket) && !result && automatic(input) && waitsForPerson(ticket)
    if (!held) ticket.undelivered.push(input.id)
    this.repo.tickets.save(ticket)
    if (!liveTicket(ticket) || held) return
    const running = runningAssignment(ticket), latest = latestAssignment(ticket)
    if (running) this.options.executor.deliver(ticket, running)
    // The Executor holds this launch: the Input goes out once it starts. A launch that failed there is spent, so the
    // person's message that lifts the failure needs a run of its own.
    else if (latest?.awaits) { if (latest.report?.state === 'failed' && !waitsForPerson(ticket)) this.replace(ticket, latest) }
    // A dependent child launches again once its dependency ended, as any other ticket does, unless a start gate up its split chain holds.
    else if (latest?.state === 'pending' && !waitsForPerson(ticket) && !ticket.awaitingStart && !openGates(ticket).length && this.afterMet(ticket)
      && !this.ancestorAwaiting(ticket)) this.options.executor.start(ticket, latest)
  }
  /**
   * T19: the main Session handed part of a card's work to a peer's card (`card_create { for_card, wait }`): the Ticket of card `cardId`,
   * live or not yet started, waits for the host's word that `delegated` ended before a ready report may end it (`waiting`), or only
   * hears of it. A card whose Ticket does not exist yet keeps it on its card thread (`DELEGATIONS`), for `create` to take over.
   * @returns the ticket, when its Trigger was accepted already.
   */
  delegate(cardId: string, delegated: Omit<Delegation, 'at'>): Ticket | undefined {
    const delegation: Delegation = { ...delegated, at: this.now() }
    const ticket = this.cardTicket(cardId)
    if (ticket) {
      ticket.delegations = [...ticket.delegations ?? [], delegation]
      ticket.updatedAt = this.now()
      this.repo.tickets.save(ticket)
      this.emit('ticket.changed', { ticketId: ticket.id })
      return ticket
    }
    const thread = this.repo.threads.get(cardThreadKey(cardId))
    if (thread) {
      thread.meta = { ...thread.meta, [DELEGATIONS]: [...cardDelegations(thread) ?? [], delegation] }
      this.repo.threads.save(thread)
    }
    return undefined
  }
  /** The host's word came before card `trigger.meta.card` had its Ticket: what `create` takes over from the thread is no longer waited on. */
  delegationEnded(trigger: Trigger): void {
    const thread = this.repo.threads.get(threadKey(trigger.threads[0]!))
    const held = cardDelegations(thread)?.map(item => ({ ...item }))
    if (!thread || !endDelegations(held, trigger)) return
    thread.meta = { ...thread.meta, [DELEGATIONS]: held }
    this.repo.threads.save(thread)
  }
  /** The live Ticket started from card `cardId` (its origin Trigger's `meta.card`), if any. */
  cardTicket(cardId: string): Ticket | undefined {
    return this.repo.tickets.open().find(ticket => {
      const origin = this.repo.triggers.get(ticket.origin.triggerId)
      return origin?.source === 'chat' && origin.meta?.card === cardId
    })
  }
  /**
   * Resume an ended ticket under its unchanged Mandate when a person's message on one of its Threads waits for it: no Eval
   * and no Decision, since nothing new is authorized. One whose Mandate the current Policy no longer holds stays ended and
   * takes nothing (see `refuse`). While processing is paused the message waits, and the first pass after the pause resumes
   * the ticket under the Policy then. Reads the ticket afresh, so it is idempotent and leaves an already-resumed ticket alone.
   */
  wake(ticketId: string): void {
    const ticket = this.repo.tickets.get(ticketId)
    if (!ticket || liveTicket(ticket) || ticket.ended?.by === 'human' || !ticket.undelivered.length) return
    // A gated, split or dependency-held ticket does not resume into a Worker of its own (ADR 0008). Nor does one whose
    // dependents still work in the worktree they took over from it: its message waits until they end (see `afterChildEnded`).
    // A parent that integrated its children (ADR 0016) has a Worker of its own: the integrator takes the follow-up.
    if (ticket.awaitingStart || ticket.split && !ticket.integrating || !this.afterMet(ticket) || this.dependentLive(ticket)) return
    const policy = this.policy()
    if (policy.paused) return
    // A person who stopped the parent withdrew the Mandate of the whole split.
    if (!policy.revalidate(ticket.mandate) || this.ancestorStopped(ticket)) { this.refuse(ticket); return }
    // Only a human's message resumes an ended ticket; bot/CI triggers wait alongside inputs from before the ticket ended.
    const first = ticket.undelivered.map(id => ticket.inputs.find(input => input.id === id)).find(input => input?.kind === 'trigger' && input.human)
    if (first?.kind !== 'trigger') return
    const at = this.now()
    delete ticket.ended; ticket.updatedAt = at
    // A live child keeps its parent live, so the parent settles again, with the child's new result, once its children end.
    this.reopenAncestors(ticket, at)
    const assignment = this.newAssignment(ticket)
    if (assignment.retryOf) assignment.resumeOf = assignment.retryOf
    // Prepend the resumed marker so it is delivered ahead of the waiting messages.
    const resumed: TicketInput = { id: key('input', ticket.id, 'resumed', first.triggerId), kind: 'resumed', triggerId: first.triggerId, at }
    ticket.inputs.push(resumed); ticket.undelivered.unshift(resumed.id)
    this.repo.tickets.save(ticket)
    this.options.executor.start(ticket, assignment)
    this.emit('ticket.resumed', { ticketId, triggerId: first.triggerId })
  }
  /** Whether a parent up the split chain still waits for its start. */
  private ancestorAwaiting(ticket: Ticket): boolean {
    for (let id = ticket.parent; id;) {
      const parent = this.repo.tickets.get(id)
      if (parent?.awaitingStart) return true
      id = parent?.parent
    }
    return false
  }
  /** Whether a person stopped a parent up the split chain. */
  private ancestorStopped(ticket: Ticket): boolean {
    for (let id = ticket.parent; id;) {
      const parent = this.repo.tickets.get(id)
      if (parent?.ended?.by === 'human') return true
      id = parent?.parent
    }
    return false
  }
  /** Reopen the ended parents up a resuming child's split chain; a split parent has no Worker of its own to start. */
  private reopenAncestors(ticket: Ticket, at: string): void {
    for (let id = ticket.parent; id;) {
      const parent = this.repo.tickets.get(id)
      if (!parent) return
      if (!liveTicket(parent)) {
        // A resumed child's revision is integrated again (ADR 0016).
        delete parent.ended; delete parent.integrating; parent.updatedAt = at
        this.repo.tickets.save(parent)
        this.emit('ticket.changed', { ticketId: parent.id })
      }
      id = parent.parent
    }
  }
  /**
   * Whether a live sibling depends on a ticket, directly or down its `after` chain: such a sibling took over the ticket's
   * worktree, so the ticket gets no Worker while it lives.
   */
  private dependentLive(ticket: Ticket): boolean {
    if (!ticket.parent) return false
    const siblings = this.childrenOf(ticket.parent)
    const dependsOn = (child: Ticket): boolean => {
      for (let seen = 0, id = child.after; id && seen <= siblings.length; seen++) {
        if (id === ticket.id) return true
        id = siblings.find(item => item.id === id)?.after
      }
      return false
    }
    return siblings.some(child => liveTicket(child) && dependsOn(child))
  }
  /** Whether a child ticket's `after` dependency has ended (no dependency counts as met). */
  private afterMet(ticket: Ticket): boolean {
    if (!ticket.after) return true
    const dep = this.repo.tickets.get(ticket.after)
    return !!dep && !liveTicket(dep)
  }
  /** The Triggers of a ticket's trigger Inputs, or of those of them whose Input ids are `ids`. */
  private triggersOf(ticket: Ticket, ids?: readonly string[]): Trigger[] {
    return ticket.inputs.flatMap(input => input.kind === 'trigger' && (!ids || ids.includes(input.id))
      ? this.repo.triggers.get(input.triggerId) ?? [] : [])
  }
  /**
   * Whether a ticket's worker took a person's message up, by acknowledging or answering it. A message acknowledged before
   * acknowledgements were recorded on it has only the acknowledgement's message in the outbox.
   */
  private takenUp(ticket: Ticket, trigger: Trigger): boolean {
    const acked = this.repo.triggers.disposition(trigger.id)?.acked
    return acked ? acked.includes(ticket.id) : this.options.outbox.status(key('ack', trigger.id)) !== undefined
  }
  /** The person's messages among a ticket's Inputs `ids` that it decides and its worker did not take up. */
  private untaken(ticket: Ticket, ids: readonly string[]): Trigger[] {
    return this.triggersOf(ticket, ids).filter(trigger => this.owners(trigger).includes(ticket.id) && !this.takenUp(ticket, trigger))
  }
  /**
   * A ticket that ended, or cannot resume, lets go of the messages its worker never received, `waiting`, and of the person's
   * messages it decided but may not have taken up, `left`: it no longer counts as having reached them, and each of `left`
   * that no other ticket decides goes to Eval, as a person's message that reached no ticket does, unless a ticket took it
   * up, a Decision settled it, or it is the message a stop ended this ticket on.
   */
  private letGo(ticketId: string, waiting: readonly Trigger[], left: readonly Trigger[]): void {
    for (const trigger of [...waiting, ...left]) {
      const disposition = this.repo.triggers.disposition(trigger.id)
      if (disposition?.fanout.includes(ticketId)) {
        this.repo.triggers.saveDisposition(trigger.id, { ...disposition, fanout: disposition.fanout.filter(id => id !== ticketId) })
      }
    }
    for (const trigger of left) {
      const disposition = this.repo.triggers.disposition(trigger.id)
      const decision = disposition?.decisionId ? this.repo.decisions.get(disposition.decisionId) : undefined
      // The main Session that stopped this ticket on the message decides the rest of it itself, unless a ticket handed it back.
      const stopped = decision?.kind === 'stop' && decision.ticketId === ticketId && !disposition?.handbacks?.length
      const decided = !!decision && (settled(decision) || stopped)
      if (!this.owners(trigger).length && !disposition?.acked?.length && !decided) this.queueForEval(trigger)
    }
  }
  /** An ended ticket that cannot resume takes none of the messages that waited for it (see `letGo`). */
  private refuse(ticket: Ticket): void {
    const waiting = this.triggersOf(ticket, ticket.undelivered), left = this.untaken(ticket, ticket.undelivered)
    ticket.undelivered = []
    this.repo.tickets.save(ticket)
    this.letGo(ticket.id, waiting, left)
  }
  /** End a ticket's stalled Assignment as retried and start a new one, which receives what still waits. */
  private replace(ticket: Ticket, stalled: Assignment): void {
    this.endAssignment(ticket, stalled, 'retried')
    this.requeueUntaken(ticket, stalled)
    const assignment = this.newAssignment(ticket)
    ticket.updatedAt = this.now()
    this.repo.tickets.save(ticket)
    this.options.executor.stop(ticket, stalled, 'retried')
    this.options.executor.start(ticket, assignment)
  }
  /** Replace a ticket's running Assignment with a new one that receives `note` first, and queue it for launch. */
  restart(ticket: Ticket, running: Assignment, reason: string, note: string): void {
    // While the start gate holds there is nothing to restart: the executor change is already
    // recorded on the ticket, and the launch happens when the gate lifts (ADR 0008).
    if (ticket.awaitingStart) return
    this.endAssignment(ticket, running, reason)
    this.requeueUntaken(ticket, running)
    const assignment = this.newAssignment(ticket)
    const at = this.now()
    const input: TicketInput = { id: key('input', ticket.id, 'restart', assignment.id), kind: 'text', text: note, at }
    ticket.inputs.push(input); ticket.undelivered.push(input.id); ticket.updatedAt = at
    this.repo.tickets.save(ticket)
    // An open decision gate holds the new run too: the answer starts it (addInput).
    if (!openGates(ticket).length) this.options.executor.start(ticket, assignment)
  }
  /**
   * Put back, ahead of what waits, the Trigger Inputs delivered to `replaced` that no step of its worker took: a cancel may
   * have dropped them, or a step that claimed them was cut off, and the new Assignment's launch takes a copy still waiting
   * in the Session out, so its delivery is the only one. An earlier end let go of what earlier Assignments left.
   */
  private requeueUntaken(ticket: Ticket, replaced: Assignment): void {
    const untaken = ticket.inputs.filter(input => input.kind === 'trigger' && input.readAt === null && input.deliveredTo === replaced.id
      && !ticket.undelivered.includes(input.id))
    ticket.undelivered.unshift(...untaken.map(input => input.id))
  }
  /**
   * End a ticket with its outcome. `at` records when the ending fact happened, such as a PR merge, and `reason` says
   * why in words, by default the outcome. The ticket lets go (see `letGo`) of the messages its worker never received, and of
   * the person's messages it decides that its worker did not read before its latest report or turn end, the report that
   * ends the ticket included (see `readBefore`), and neither acknowledged, answered nor handed back: one may have come while
   * the worker wrote the report that ends the ticket, or after its turn ended, and either way it can no longer hand it back.
   */
  end(ticketId: string, by: TicketEndBy, outcome: TicketOutcome, at = this.now(), reason?: string): void {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket)) return
    const stopping = ticket.assignments.filter(assignment => assignment.state !== 'ended')
    const why = reason && reason !== outcome ? { reason } : {}
    const until = readUntil(ticket)
    const waiting = this.triggersOf(ticket, ticket.undelivered)
    const left = this.untaken(ticket, ticket.inputs.flatMap(input => input.kind === 'trigger'
      && (!readBefore(input, until) || ticket.undelivered.includes(input.id)) ? [input.id] : []))
    // An end dated earlier, such as a PR's merge, does not move the ticket's last change back.
    ticket.ended = { at, by, outcome, ...why }; ticket.undelivered = []; ticket.updatedAt = this.now()
    // A question for a person that has not gone out yet would ask about work that ended.
    if (ticket.attention) this.replies.withdrawAttention(ticket.attention.id)
    delete ticket.attention; delete ticket.delivery
    // So does a question nobody answered: its answer can no longer reach the work.
    for (const gate of openGates(ticket)) gate.state = 'withdrawn'
    // The Assignments the end stops end with it; the ticket's end says why.
    for (const assignment of stopping) { assignment.state = 'ended'; assignment.endedAt = at }
    this.repo.tickets.save(ticket)
    this.letGo(ticketId, waiting, left)
    this.emit('ticket.ended', { ticketId, by, outcome, ...why })
    this.emit('ticket.changed', { ticketId })
    for (const assignment of stopping) this.options.executor.stop(ticket, assignment, reason ?? outcome)
    // Persist the parent's end first so its children's ends cannot release a dependent during the cascade.
    if (ticket.split) for (const child of this.childrenOf(ticketId)) this.end(child.id, by, outcome, at, reason)
    if (ticket.parent) this.afterChildEnded(ticket.parent, ticketId)
  }
  /**
   * Whether a ticket's work has not finished at a close at `at`: its worker took up a person's message the ticket decides and
   * has not reported other than progress, or ended a turn, since its Session took that message into a step, or work resumed
   * after the close, whose Assignment started after it, has no ready report or Input arrived after that report; a Policy
   * change asks for no work.
   */
  private unfinished(ticket: Ticket, at: string): boolean {
    const until = readUntil(ticket, false)
    const taken = this.triggersOf(ticket, ticket.inputs.flatMap(input => input.kind === 'trigger' && !readBefore(input, until) ? [input.id] : []))
      .some(trigger => this.owners(trigger).includes(ticket.id) && this.takenUp(ticket, trigger))
    const latest = latestAssignment(ticket)
    if (taken || !(Date.parse(latest?.createdAt ?? '') > Date.parse(at))) return taken
    const report = latest?.report
    const later = ticket.inputs.some(input => input.kind !== 'policy-changed' && Date.parse(input.at) > Date.parse(report?.at ?? ''))
    return report?.state !== 'ready' || ticket.undelivered.length > 0 || later
  }
  /** Add a pending Assignment; a failed delivery to the one before it no longer concerns the ticket. */
  private newAssignment(ticket: Ticket): Assignment {
    const previous = latestAssignment(ticket)
    const assignment: Assignment = { id: key('assignment', ticket.id, String(ticket.assignments.length)), attempt: ticket.assignments.length + 1,
      ...previous ? { retryOf: previous.id } : {}, executor: ticket.executor ?? '', state: 'pending', createdAt: this.now() }
    ticket.assignments.push(assignment)
    delete ticket.delivery
    return assignment
  }
  private endAssignment(ticket: Ticket, assignment: Assignment, reason: string): void {
    assignment.state = 'ended'; assignment.endedAt = this.now(); assignment.endedReason = reason
    delete assignment.awaits
    this.emit('assignment.ended', { ticketId: ticket.id, assignmentId: assignment.id, reason })
  }
  /**
   * Give an open ticket's Executor a fact as a note Input, such as what another ticket found; it grants nothing (see `TicketInput`).
   * @throws UserError when the ticket is unknown or has ended.
   */
  note(ticketId: string, text: string): Ticket {
    const ticket = this.require(ticketId)
    if (!liveTicket(ticket)) throw new UserError('ticketEnded')
    const at = this.now()
    this.addInput(ticket, { id: key('input', ticketId, 'note', at, text), kind: 'note', text, at })
    return this.require(ticketId)
  }
  /**
   * Subscribe an open ticket to a Thread its Executor found related, for context: see `Thread.context`.
   * @returns false when the ticket follows the Thread already.
   * @throws UserError when the ticket is unknown or has ended.
   */
  followForContext(ticketId: string, ref: ThreadRef): boolean {
    if (!liveTicket(this.require(ticketId))) throw new UserError('ticketEnded')
    if (this.thread(ref).subscriptions.includes(ticketId)) return false
    this.subscribe(ticketId, ref)
    const thread = this.thread(ref)
    thread.context = [...thread.context ?? [], ticketId]
    this.repo.threads.save(thread)
    return true
  }
  /** Subscribe a ticket to a Thread; later Triggers on it reach the ticket as Inputs, as the ticket's own once it was for context. */
  private subscribe(ticketId: string, ref: ThreadRef): void {
    const thread = this.thread(ref)
    if (!thread.subscriptions.includes(ticketId)) { thread.subscriptions.push(ticketId); this.emit('thread.subscribed', { threadKey: thread.key, ticketId }) }
    if (thread.context?.includes(ticketId)) thread.context = thread.context.filter(id => id !== ticketId)
    this.repo.threads.save(thread)
  }
}
