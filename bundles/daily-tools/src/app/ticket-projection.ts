/** Projects a Ticket onto the host panel shape of `ticket.changed` (ADR 0008); the sidecar adds `workspace` from its own state. */
import { attemptOf, latestAssignment, openGates, runningAssignment, waitsForPerson, waitingDelegations, type Ticket } from '../core/index.ts'
import type { TicketChanged } from '../../protocol/types.ts'

/**
 * Engine state to the panel's enum. Outcomes: `closed` is failed (it closed unfinished), `dropped`/`stopped` cancelled,
 * the rest done. Live: the start gate is `awaiting_start`; a launch a person must choose the workspace of, an open decision gate, a worker
 * waiting on a person, or one whose latest report waits, is blocked or failed, `waiting`; any other pending assignment `queued`; anything else live is `running` — an idle turn still has work going.
 * A ticket that waits for work it delegated to a peer's card (T19) is `waiting` too, whatever its worker last said,
 * and carries no question: a question is what the host asks the person, and here only the peer's result is waited for.
 */
export function ticketPanelState(ticket: Ticket): TicketChanged['state'] {
  if (ticket.ended) {
    switch (ticket.ended.outcome) {
      case 'closed': return 'failed'
      case 'dropped': case 'stopped': return 'cancelled'
      default: return 'done'
    }
  }
  if (ticket.awaitingStart) return 'awaiting_start'
  if (waitingDelegations(ticket).length) return 'waiting'
  const running = runningAssignment(ticket)
  const latest = latestAssignment(ticket)
  const report = running?.report ?? latest?.report
  // A launch the host refused leaves the Assignment pending: blocked or failed, it waits on the person, not in the queue.
  if (!running && latest?.awaits === 'workspace' || (report?.state === 'failed' || report?.state === 'blocked') && waitsForPerson(ticket)) return 'waiting'
  if (!running && latest?.state === 'pending') return 'queued'
  if (ticket.attention || openGates(ticket).length || report?.state === 'waiting' || report?.state === 'blocked') return 'waiting'
  return 'running'
}

/** The `ticket.changed` payload; `at` is the ticket's last change. */
export function ticketChanged(ticket: Ticket): TicketChanged {
  const assignment = runningAssignment(ticket) ?? latestAssignment(ticket)
  const report = assignment?.report
  return {
    id: ticket.id,
    ...(ticket.parent ? { parent: ticket.parent } : {}),
    ...(ticket.order !== undefined ? { order: ticket.order } : {}),
    title: ticket.title,
    state: ticketPanelState(ticket),
    ...(ticket.doneMeans ? { doneMeans: ticket.doneMeans } : {}),
    ...(ticket.userWords ? { userWords: ticket.userWords } : {}),
    ...(ticket.startPlan ? { startPlan: ticket.startPlan } : {}),
    ...(ticket.executor ? { executor: ticket.executor } : {}),
    ...(ticket.worktree ? { worktree: ticket.worktree } : {}),
    ...(assignment ? { assignment: { id: assignment.id, state: assignment.state === 'ended' ? 'ended' : report?.state ?? assignment.awaits ?? assignment.state } } : {}),
    ...(report?.deliverable ? { deliverable: report.deliverable } : {}),
    at: ticket.updatedAt,
    // ADR 0012: a host that keeps a board maps the Ticket back to the card it was started from.
    trigger: ticket.origin.triggerId,
    ...(ticket.attention ? { question: ticket.attention.question } : {}),
    ...(ticket.assignments.length ? { attempts: ticket.assignments.map(item => ({ id: item.id, attempt: attemptOf(ticket, item),
      ...(item.retryOf ? { retryOf: item.retryOf } : {}), state: item.state, ...((item.executor ?? ticket.executor) ? { executor: item.executor ?? ticket.executor } : {}),
      ...(item.startedAt ? { startedAt: item.startedAt } : {}), ...(item.endedAt ? { endedAt: item.endedAt } : {}),
      // An Assignment a person's stop ended has no reason of its own: the ticket's end says it.
      ...(item.endedReason ? { endedReason: item.endedReason } : item.state === 'ended' && ticket.ended?.outcome === 'stopped' ? { endedReason: 'cancelled' } : {}),
      ...(item.report ? { report: { state: item.report.state, summary: item.report.summary.slice(0, 500), at: item.report.at } } : {}) })) } : {}),
    ...(ticket.gates?.length ? { gates: ticket.gates.map(({ card: _card, ...gate }) => {
      const asked = ticket.assignments.find(item => item.id === gate.askedBy)
      return { ...gate, ...asked ? { attempt: attemptOf(ticket, asked) } : {} }
    }) } : {}),
  }
}
