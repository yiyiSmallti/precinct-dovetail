/**
 * Host executor: runs a ticket's worker as a local task of the daily-tools host (HOST-INTERFACE.md `task.launch`,
 * `task.input`, `task.stop`, and `task.update` back). The host runs the worker, in the `worker` profile of Alcove's dsh
 * process; this side only queues the calls durably and turns the host's task events into Engine facts.
 */
import { attemptOf, latestAssignment, liveTicket, runningAssignment } from '../core/index.ts'
import type { Assignment, EngineForExecutor, Executor, Ticket, Trigger } from '../core/index.ts'
import type { Deliverable, LaunchWait, ReportState } from '../core/model.ts'
import { DeliverableSchema } from '../app/deliverable.ts'
import { Later, type Effects } from '../app/effects.ts'
import { reportRelay, resultRelay } from '../app/notices.ts'
import type { Store } from '../app/store.ts'
import type { SessionManager as Sessions } from '../app/agents.ts'
import { family } from '../kv.ts'
import { isProjectAssignment, issueOf } from '../sources/project-dispatch.ts'
import { batchOf, deliveryRequirements, inputMessage, mandateInstructions, sourceTrigger, triggerMessage, withoutUserinfo } from '../executor/shared.ts'

/** The host end the executor calls; present while a host that declared `task.local` is attached. */
export interface TaskLink { request(method: string, params: unknown): Promise<any> }
interface TaskCapabilities { local: boolean; resume?: boolean; project: boolean; legacyProjectLaunch?: boolean }
/** What the daily-tools host plugin gives the Runtime: the attached host's task link, and the task events it receives. */
export interface TaskHost {
  /** Use `link` for local tasks until the returned function is called, such as when the host connection ends. */
  attach(link: TaskLink, capabilities?: TaskCapabilities): () => void
  /** Applies a `task.update` from the host; idempotent by `event.id`. */
  update(params: TaskUpdate): { ok: true }
}
export type TaskEvent = { id: string } & (
  | { kind: 'started'; sessionRef?: string }
  | { kind: 'report'; text: string; final: boolean; state?: ReportState; question?: string | null; answers?: string; deliverable?: Deliverable }
  | { kind: 'failed'; reason: string; told?: boolean }
  | { kind: 'ended'; reason: string }
  | { kind: 'handover'; state: 'terminal' | 'returned'; terminal?: string })
export interface TaskUpdate { taskId: string; ticketId: string; event: TaskEvent }

/** Task events already applied, per ticket, so the host's replays after a reconnect apply once. */
const SEEN = family<string[], [ticketId: string]>('host-task-events:')
const SEEN_LIMIT = 200
/** Tickets whose work runs as host tasks; they stay there for every later Assignment, input and stop. */
const ON_HOST = family<true, [ticketId: string]>('host-task-ticket:')
/** Tickets whose first launch went to this process; they stay here even if a host with local tasks attaches later. */
const IN_PROCESS = family<true, [ticketId: string]>('host-task-local:')

export interface HostExecutorHost {
  readonly engine: Pick<EngineForExecutor, 'assignmentStarted' | 'assignmentTaken' | 'inputsDelivered' | 'inputsRead' | 'deliveryFailed' | 'report' | 'staleReport'>
  readonly store: Pick<Store, 'tickets' | 'triggers' | 'get' | 'set' | 'atomic'>
  readonly effects: Pick<Effects, 'enqueue' | 'handle'>
  readonly sessions: Pick<Sessions, 'relay'>
  paused(): boolean
  sourceLink(trigger: Trigger, signal?: AbortSignal): Promise<{ source_url?: string; source_url_read?: string }>
}

/** Executor that hands each Assignment to the host as a local task; the task id is the Assignment id. */
export class HostExecutor implements Executor, TaskHost {
  private attached?: { link: TaskLink; capabilities: TaskCapabilities }
  constructor(private readonly host: HostExecutorHost, private readonly hostOnly = false) {
    const limit = () => host.paused() ? 0 : 4
    host.effects.handle('taskLaunch', payload => this.launch(payload.ticketId, payload.assignmentId), { limit, retry: [5000, 300_000] })
    // Failed deliveries show on the ticket itself, as with the dsh executor.
    host.effects.handle('taskInput', payload => this.deliverQueued(payload.ticketId), { limit, quiet: true })
    host.effects.handle('taskStop', payload => this.stopQueued(payload), { limit: () => 4, retry: [5000, 300_000] })
  }
  /** Whether a host that runs local tasks is attached now. */
  available(): boolean { return this.attached?.capabilities.local === true }
  /** Index has no in-process worker. Its organization bot must send answers through task.project too. */
  projectTrigger(ticket: Ticket): Trigger | undefined {
    const source = sourceTrigger(this.host, ticket)
    return isProjectAssignment(source) && (this.hostOnly || source.deliverable === 'file' || source.deliverable === 'code') ? source : undefined
  }
  /** Whether `ticketId`'s work runs on the host. */
  owns(ticketId: string): boolean { return this.host.store.get(ON_HOST(ticketId)) === true }
  /** Whether `ticketId` was already given to an Executor, here or in this process. */
  routed(ticketId: string): boolean { return this.owns(ticketId) || this.host.store.get(IN_PROCESS(ticketId)) === true }
  /** Records that `ticketId`'s work runs in this process. */
  keepLocal(ticketId: string): void { this.host.store.set(IN_PROCESS(ticketId), true) }
  attach(link: TaskLink, capabilities: TaskCapabilities = { local: true, project: false }): () => void {
    const attached = this.attached = { link, capabilities }
    return () => { if (this.attached === attached) this.attached = undefined }
  }

  start(ticket: Ticket, assignment: Assignment): void {
    this.host.store.set(ON_HOST(ticket.id), true)
    this.host.effects.enqueue('taskLaunch', assignment.id, { ticketId: ticket.id, assignmentId: assignment.id })
  }
  deliver(ticket: Ticket, _assignment: Assignment): void { this.host.effects.enqueue('taskInput', ticket.id, { ticketId: ticket.id }) }
  stop(ticket: Ticket, assignment: Assignment, reason: string): void {
    // A local worker whose own last word ended the Assignment has stopped already. Project workers stay up for review.
    const report = assignment.report
    const own = (report?.state === 'ready' || report?.state === 'dropped') && !(assignment.deliveredAt && assignment.deliveredAt >= report.at)
    if (!own || ticket.ended?.by === 'human' || this.projectTrigger(ticket)) {
      this.host.effects.enqueue('taskStop', assignment.id, { ticketId: ticket.id, assignmentId: assignment.id, reason })
    }
  }

  private connected(project: boolean): TaskLink {
    const attached = this.attached
    if (!attached?.capabilities[project ? 'project' : 'local']) {
      throw new Later(project ? 'No host that runs project tasks is attached' : 'No host that runs local tasks is attached')
    }
    return attached.link
  }
  private async launch(ticketId: string, assignmentId: string): Promise<void> {
    const current = () => {
      const stored = this.host.store.tickets.get(ticketId)
      const assignment = stored && latestAssignment(stored)
      return stored && liveTicket(stored) && assignment?.id === assignmentId && assignment.state === 'pending' ? stored : undefined
    }
    const ticket = current()
    if (!ticket) return
    const project = this.projectTrigger(ticket)
    const link = this.connected(project !== undefined)
    // The old Bothost gives each ordinary project assignment its own cloud worker.
    // Its strict schema rejects even the default name generated by the router.
    // Explicit executor choices and child worktree requirements must reach the host.
    const legacyDefault = project && this.attached?.capabilities.legacyProjectLaunch &&
      !ticket.executor && !ticket.parent && !ticket.worktree?.reuse
    // A retry, executor change or a child reusing its parent's checkout
    // still needs a new worker. A normal thread follow-up does not.
    const assignment = latestAssignment(ticket)!
    const previous = ticket.assignments.at(-2)
    const resumeOf = !project && this.attached?.capabilities.resume && assignment.resumeOf &&
      assignment.resumeOf === previous?.id && previous.executor === assignment.executor ? previous.id : undefined
    const prompt = await this.prompt(ticket)
    if (!current()) return
    const origin = project ? 'project' : sourceTrigger(this.host, ticket)?.source === 'schedule' ? 'schedule' : 'daily'
    const result = await link.request('task.launch', { taskId: assignmentId, ticketId, assignmentId, prompt, title: ticket.title, origin,
      ...(resumeOf ? { resumeOf } : {}),
      ...(ticket.executor ? { executor: ticket.executor } : {}),
      ...(ticket.parent ? { parent: ticket.parent } : {}),
      // The legacy Bothost validates the old shape strictly: no attempt fields for it.
      ...(this.attached?.capabilities.legacyProjectLaunch ? {} : attemptFields(ticket, assignmentId)),
      ...(ticket.worktree && !legacyDefault ? { worktree: ticket.worktree } : {}),
      ...(project ? { triggerId: project.id } : {}),
      // A local executor runs on the member's device (ADR 0008): the device host needs the Issue to place the
      // worktree and push its branch. Cloud launches keep the old shape.
      ...(project && ticket.executor && ticket.executor !== 'cloud-sandbox' ? { project: localProject(project) } : {}) }) as
      { accepted: true; awaits?: LaunchWait } | { accepted: false; reason: string }
    const stored = this.host.store.tickets.get(ticketId)
    const latest = stored && latestAssignment(stored)
    // A `started` event may have come first and marked it running already; that is the same task, not a stale one.
    const live = stored && liveTicket(stored) && latest?.id === assignmentId && latest.state !== 'ended'
    // The Assignment ended while the host decided, such as on a stop; a task it started anyway is stopped again.
    if (!live) {
      // A split keeps the host's question: its answer is the folder of the whole ticket tree.
      const split = stored?.assignments.find(item => item.id === assignmentId)?.endedReason === 'split'
      if (result.accepted) this.host.effects.enqueue('taskStop', `${assignmentId}:late`, { ticketId, assignmentId, reason: split ? 'split' : 'The assignment ended before the task started' })
      return
    }
    if (latest.state !== 'pending') return
    // Taken is not started: the host may still ask the person where to run it, and its `started` event says when it runs.
    if (result.accepted && result.awaits) this.host.engine.assignmentTaken(ticketId, assignmentId, result.awaits)
    else if (result.accepted) this.host.engine.assignmentStarted(ticketId, assignmentId)
    // An Issue's task the host did not start never got going (no workspace for its repository, a bot that may not take it,
    // a fetch without credentials): blocked on a person with the host's reason, so the Issue keeps its assignee (a failed
    // report hands it back unassigned, Cloister SPEC 3.7) and can be retried. A split's child stays failed for its parent.
    else this.failed(ticketId, `The host did not start the task: ${withoutUserinfo(String(result.reason))}`, false,
      project && !ticket.parent ? 'blocked' : 'failed')
  }
  /**
   * The worker's first message: the assignment, its source message and batch, and any limit of its mandate. A host worker cannot
   * read this engine's resources, so every text goes whole rather than as a preview with a `read` path.
   */
  private async prompt(ticket: Ticket): Promise<string> {
    const source = sourceTrigger(this.host, ticket)
    const brief = ticket.execution?.assignment ?? ''
    const card = source ? triggerMessage(source, await this.host.sourceLink(source), undefined, undefined, Infinity) : undefined
    const batch = batchOf(this.host, ticket).map(trigger => ({ trigger_id: trigger.id, from: trigger.actor.id, at: trigger.at, text: trigger.text }))
    const mandate = mandateInstructions(ticket.mandate)
    return JSON.stringify({ ticket_id: ticket.id, title: ticket.title, ...deliveryRequirements(source), ...(brief ? { assignment: brief } : {}),
      ...(card ? { trigger: card } : {}), ...(batch.length ? { batch } : {}), ...(mandate ? { mandate } : {}) })
  }
  private async deliverQueued(ticketId: string): Promise<void> {
    for (;;) {
      const ticket = this.host.store.tickets.get(ticketId)
      const assignment = ticket && liveTicket(ticket) ? runningAssignment(ticket) : undefined
      const inputId = ticket?.undelivered[0]
      if (!ticket || !assignment || inputId === undefined) return
      const first = ticket.inputs.find(item => item.id === inputId)
      const local = this.attached?.capabilities.resume && !this.projectTrigger(ticket)
      // The resume marker and its triggering message constitute ONE turn.
      // A replay uses the same input id and acknowledges both queue entries.
      // Leave any older queued inputs (including policy changes) in order.
      const marker = local && first?.kind === 'resumed' ? first : undefined
      const input = marker ? ticket.inputs.find(item => item.id === ticket.undelivered[1]) : first
      const followup = marker && input?.kind === 'trigger' && input.triggerId === marker.triggerId
      const ids = followup ? [inputId, input.id] : [input?.id ?? inputId]
      const trigger = input?.kind === 'trigger' ? this.host.store.triggers.get(input.triggerId) : undefined
      // A project task's host tells a machine's input from a person's by the card (the daily sidecar's coding task of a code
      // Issue takes the review bot's findings and a failed CI as data): a Trigger no person wrote says so.
      const card = trigger && input?.kind === 'trigger' ? { ...triggerMessage(trigger, await this.host.sourceLink(trigger), input.note, undefined, Infinity),
        ...!trigger.human && this.projectTrigger(ticket) ? { human: false } : {} } : undefined
      const source = local && trigger?.source === 'chat' ? sourceTrigger(this.host, ticket) : undefined
      const direct = source?.source === 'chat' && trigger?.human && trigger.addressed === 'direct' &&
        source.actor.id === trigger.actor.id && input?.kind === 'trigger' && !input.context &&
        !card?.source_url && !card?.source_url_read && trigger.text.trim() !== ''
      // The initial worker prompt defines how to handle direct replies.
      // Preserve attribution, routing and scope for all other sources.
      let text = direct
        ? trigger.text + (input.note ? `\n\n助手转交备注（仅供参考）\n${input.note}` : '')
        : input && inputMessage(input, card)
      if (followup && !direct) text = inputMessage(marker) + '\n\n' + text
      if (text !== undefined) {
        let delivered: boolean
        try { ({ delivered } = await this.connected(this.projectTrigger(ticket) !== undefined).request('task.input', { taskId: assignment.id, inputId: ids[0], text }) as { delivered: boolean }) }
        catch (error) {
          if (error instanceof Later) throw error
          this.host.engine.deliveryFailed(ticketId, assignment.id, String(error))
          throw error
        }
        if (!delivered) { this.host.engine.deliveryFailed(ticketId, assignment.id, 'The host task is not running'); return }
      }
      this.host.engine.inputsDelivered(ticketId, assignment.id, ids)
      // The host reports no step boundaries: an input it took for a running task counts as read by the worker from then on.
      if (text !== undefined) this.host.engine.inputsRead(ticketId, ids)
    }
  }
  private async stopQueued(payload: { ticketId: string; assignmentId: string; reason: string }): Promise<void> {
    const ticket = this.host.store.tickets.get(payload.ticketId)
    if (!ticket) return
    await this.connected(this.projectTrigger(ticket) !== undefined).request('task.stop', { taskId: payload.assignmentId, reason: payload.reason })
  }

  update({ taskId, ticketId, event }: TaskUpdate): { ok: true } {
    const { store, engine } = this.host
    store.atomic(() => {
      const seen = store.get(SEEN(ticketId)) ?? []
      if (seen.includes(event.id)) return
      store.set(SEEN(ticketId), [...seen, event.id].slice(-SEEN_LIMIT))
      const ticket = store.tickets.get(ticketId)
      const assignment = ticket && latestAssignment(ticket)
      // Events of a task whose Assignment ended, or of an ended ticket, change nothing; one of a replaced run of an open ticket
      // is recorded on it (ADR 0016).
      if (ticket && liveTicket(ticket) && ticket.assignments.some(item => item.id === taskId)) engine.staleReport(ticketId, taskId, 'host', event.kind)
      if (!ticket || !liveTicket(ticket) || assignment?.id !== taskId || assignment.state === 'ended') return
      if (event.kind === 'started') { engine.assignmentStarted(ticketId, taskId); return }
      if (event.kind === 'failed') { this.failed(ticketId, event.reason, event.told); return }
      if (event.kind === 'ended') { this.failed(ticketId, `The task was stopped on the host: ${event.reason}`); return }
      // Only a coding task's lead is taken over in a terminal; a ticket's worker has nothing to pause.
      if (event.kind === 'handover') return
      const report = { state: event.state ?? (event.final ? 'ready' : 'progress'), summary: event.text,
        ...(this.projectTrigger(ticket) ? { sourceEventId: event.id } : {}),
        ...(event.deliverable !== undefined ? { deliverable: DeliverableSchema.parse(event.deliverable) } : {}),
        ...(event.question !== undefined ? { question: event.question } : {}), ...(event.answers ? { answers: event.answers } : {}) } as const
      const updated = engine.report(ticketId, report)
      const relay = reportRelay(updated, report)
      if (relay) this.host.sessions.relay(relay.id, relay.text)
    })
    return { ok: true }
  }
  /**
   * Records a `failed` report (or `blocked`, for an Issue's task that never started) and tells the main Session, in one
   * transaction; `told` when the host told the person already.
   */
  private failed(ticketId: string, summary: string, told = false, state: 'failed' | 'blocked' = 'failed'): void {
    this.host.store.atomic(() => {
      const updated = this.host.engine.report(ticketId, { state, summary })
      const relay = resultRelay(updated, state, summary, undefined, told)
      this.host.sessions.relay(relay.id, relay.text)
    })
  }
}

/**
 * The Engine's Executor: work of a ticket that runs on the host stays there; a new ticket goes to the host while one that
 * runs local tasks is attached, and to the in-process dsh executor otherwise.
 */
export class RoutedExecutor implements Executor {
  constructor(private readonly local: Executor, private readonly remote: HostExecutor, private readonly hostOnly = false) {}
  private target(ticket: Ticket): Executor { return this.remote.owns(ticket.id) ? this.remote : this.local }
  start(ticket: Ticket, assignment: Assignment): void {
    // The first start chooses, and the choice holds for every later start of the ticket, such as one an input queues again.
    if (this.hostOnly || this.remote.projectTrigger(ticket)) { this.remote.start(ticket, assignment); return }
    if (!this.remote.routed(ticket.id) && !this.remote.available()) this.remote.keepLocal(ticket.id)
    ;(this.remote.routed(ticket.id) ? this.target(ticket) : this.remote).start(ticket, assignment)
  }
  deliver(ticket: Ticket, assignment: Assignment): void { this.target(ticket).deliver(ticket, assignment) }
  stop(ticket: Ticket, assignment: Assignment, reason: string): void { this.target(ticket).stop(ticket, assignment, reason) }
}

/** The Issue a device-run project launch is for: identity from the dispatch Trigger, and its deliverable kind. */
function localProject(trigger: Trigger) {
  const issue = issueOf(trigger)
  return issue ? { projectId: issue.project_id, issueId: issue.issue_id, generation: issue.generation, deliverable: trigger.deliverable } : undefined
}

/** ADR 0016: which run of its ticket a launch is, and the one it replaced, for the host to show. */
function attemptFields(ticket: Ticket, assignmentId: string): { attempt?: number; retryOf?: string } {
  const assignment = ticket.assignments.find(item => item.id === assignmentId)
  return assignment ? { attempt: attemptOf(ticket, assignment), ...assignment.retryOf ? { retryOf: assignment.retryOf } : {} } : {}
}
