/**
 * What a board card comes to when the main Session starts no work for it. A ticket or a coding task reports on its card; a card
 * that was answered, attached to other work, taken for a stop or left alone has nobody to speak for it, so it would stay
 * queued on the board and hold its bot's place for good (found 2026-12-19, TestBotsB6).
 */
import { key } from '../core/ids.ts'
import { reasonText } from '../core/reasons.ts'
import type { Decision, Trigger } from '../core/index.ts'
import type { CodeTask } from './code-tasks.ts'
import type { Store } from './store.ts'

/** The card a Trigger hands over or carries a person's word on (HOST-INTERFACE.md 11.3), if it is one of a card's. */
export const cardOf = (trigger: Trigger | undefined): string | undefined =>
  trigger?.human && typeof trigger.meta?.card === 'string' && trigger.meta.card ? trigger.meta.card : undefined

export interface CardOutcome { cardId: string; state: 'done' | 'waiting'; question: string; deliverable?: { kind: 'answer'; text: string } }

/**
 * The card's end after `decision` on `triggerId`, read once the turn that decided it is over: `done` with the answer the main
 * Session sent, or `waiting` with why nothing was started. Undefined while something else speaks for the card: a ticket, a
 * coding task, or a later Decision on the same Trigger.
 */
export function cardOutcome(store: Store, codeTasks: readonly CodeTask[], triggerId: string, decision: Decision | undefined): CardOutcome | undefined {
  const trigger = store.triggers.get(triggerId)
  const cardId = cardOf(trigger)
  if (!trigger || !cardId || !decision || decision.kind === 'accept' || decision.requeued?.includes(triggerId)) return undefined
  if (store.triggers.disposition(triggerId)?.decisionId !== decision.id) return undefined
  // A card that came back to its bot is a new Trigger: what an earlier round started is over. A person's word comes within a round.
  const word = trigger.meta.answer !== undefined
  if (codeTasks.some(task => task.cardId === cardId && (word || !task.ended || task.startedAt >= trigger.at))) return undefined
  if (store.tickets.list().some(ticket => word ? cardOf(store.triggers.get(ticket.origin.triggerId)) === cardId
    : ticket.origin.triggerId === triggerId)) return undefined
  const done = (text: string): CardOutcome => ({ cardId, state: 'done', question: '', deliverable: { kind: 'answer', text } })
  const waiting = (question: string): CardOutcome => ({ cardId, state: 'waiting', question })
  const answer = store.receipts.answer(text => key('reply', triggerId, text))
  // An answer that ends by asking wants the person's word first.
  if (answer) return /[?？]\s*$/.test(answer) ? waiting(answer) : done(answer)
  const ticketId = decision.ticketId ?? decision.reason.find(reason => reason.code === 'routed')?.values?.ticket
  const ticket = ticketId ? store.tickets.get(ticketId) : undefined
  if (ticket) return done(decision.kind === 'stop' ? `已停下任务「${ticket.title}」（${ticket.id}）。` : `已并入任务「${ticket.title}」（${ticket.id}），进展和结果看那里。`)
  const why = reasonText(decision.reason)
  if (decision.kind === 'unavailable') return waiting(`还没定下来怎么处理这张卡片：${why}。回一句话，我接着看。`)
  // A timed card that found nothing to do is done: nobody asked just now, and the next one comes by itself.
  return trigger.meta.origin === 'schedule' ? done(`这次没有要做的：${why}`) : waiting(`没有为这张卡片开工：${why}。要做的话回一句，我接着办。`)
}
