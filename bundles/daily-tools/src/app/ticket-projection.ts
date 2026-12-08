/** Projects a Ticket onto the host panel shape of `ticket.changed` (ADR 0008); the sidecar adds `workspace` from its own state. */
import { latestAssignment, runningAssignment, type Ticket } from '../core/index.ts'
import type { TicketChanged } from '../../protocol/types.ts'

/**
 * Engine state to the panel's enum. Outcomes: `closed` is failed (it closed unfinished), `dropped`/`stopped` cancelled,
 * the rest done. Live: the start gate is `awaiting_start`; a pending assignment `queued`; a worker waiting on a person,
 * or whose latest report waits or is blocked, `waiting`; anything else live is `running` — an idle turn still has work going.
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
  const running = runningAssignment(ticket)
  const latest = latestAssignment(ticket)
  if (!running && latest?.state === 'pending') return 'queued'
  const report = running?.report ?? latest?.report
  if (ticket.attention || report?.state === 'waiting' || report?.state === 'blocked') return 'waiting'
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
    ...(ticket.executor ? { executor: ticket.executor } : {}),
    ...(ticket.worktree ? { worktree: ticket.worktree } : {}),
    ...(assignment ? { assignment: { id: assignment.id, state: assignment.state === 'ended' ? 'ended' : report?.state ?? assignment.state } } : {}),
    ...(report?.deliverable ? { deliverable: report.deliverable } : {}),
    at: ticket.updatedAt,
    // ADR 0012: a host that keeps a board maps the Ticket back to the card it was started from.
    trigger: ticket.origin.triggerId,
    ...(ticket.attention ? { question: ticket.attention.question } : {}),
  }
}
