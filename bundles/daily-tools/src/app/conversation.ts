/**
 * The main Session talks with the person it works for (Charter ADR 0010 决定 4, I3): their own messages in the host's
 * conversation view and their private Feishu, QQ and WeChat chats reach it as plain messages, not candidate cards, and the
 * text its turn ends with goes back to the conversation each one came from. Other people's messages, organisation turns and
 * rules keep the candidate cards and the routing protocol.
 *
 * The same holds for the work they give it: when a worker's ready report on a ticket they started here reaches the main
 * Session, the text that ends that turn is the result they get, unless the turn sent one itself (`orchestrator_reply
 * purpose=result`) or answered them in that conversation. Only a turn that says nothing leaves it to the host's fallback,
 * the worker's own summary.
 *
 * Only a host that says so (`host.hello` result `conversation: true`, the personal Alcove host) turns this on: an older host,
 * Cloister's bot host and the organisation's bot see no change.
 */
import { key, type ChannelRef, type Trigger } from '../core/index.ts'
import type { LogEvent } from './agents.ts'
import type { HostOwner } from '../sources/host-link.ts'

/** The Sources a person's own conversation with the bot comes from, and the tag their messages carry. */
const TAGS: Readonly<Record<string, string>> = { chat: 'Alcove', lark: '飞书', qq: 'QQ', wechat: '微信' }

/** How long a message may wait for a turn to take it in. */
const STALE_MS = 30 * 60_000

/** What the host said about whom it serves, from `host.hello`. */
export interface ConversationHost { owner?: HostOwner; trusted: ReadonlySet<string> }

/**
 * One of the person's messages the main Session was given, waiting for the turn that answers it. `messageIds` are the
 * Session messages it went in under: a replacement assessment of the same message delivers it under a new request id, and
 * whichever of them a turn takes in answers it.
 */
interface Waiting { triggerId: string; messageIds: string[]; channel: ChannelRef; tag: string; at: string; since: number; explicit: boolean }

/** What `Conversation` needs: the main Session's log, how a request id becomes its message id, and where answers go. */
export interface ConversationDeps {
  /** The main Session's log events from `offset` on. */
  read(sessionId: string, offset: number): Promise<readonly LogEvent[]>
  promptedId(requestId: string): string
  send(message: { id: string; channel: ChannelRef; text: string }): void
  /** Tickets whose ready report has no result sent yet (`results.pending`), and how theirs goes out. */
  results: ConversationResults
  warn(message: string): void
}

/** The results a turn's text may carry: tickets the person started in their own conversation, ready and not yet answered. */
export interface ConversationResults {
  /** Whether any ticket waits for its result, so a settle reads the log even when no message of theirs waits. */
  waiting(): boolean
  /** The conversation `ticketId`'s result goes to, while it waits for it and the person started it there; else undefined. */
  pending(ticketId: string): ChannelRef | undefined
  /** Send `text`, the turn's own words, as its result. */
  said(ticketId: string, text: string): void
  /** The turn answered them in that conversation already: nothing more goes out for it. */
  told(ticketId: string): void
}

/** The ticket a worker's ready report relay (`resultRelay`) is about, as the main Session was given it; else undefined. */
function readyReport(event: LogEvent): string | undefined {
  const text = ((event.data?.content ?? []) as { type?: string; text?: string }[])
    .filter(block => block?.type === 'text' && typeof block.text === 'string').map(block => block.text).join('\n').trim()
  if (!text.startsWith('{')) return undefined
  try {
    const relay = JSON.parse(text) as { kind?: unknown; state?: unknown; ticket?: { ticket_id?: unknown } }
    const ticket = relay.ticket?.ticket_id
    return relay.kind === 'worker_report' && relay.state === 'ready' && typeof ticket === 'string' && ticket ? ticket : undefined
  } catch { return undefined }
}

/** Whether two Channels are one conversation. */
const sameChannel = (a: ChannelRef, b: ChannelRef): boolean => a.source === b.source && a.thread === b.thread

/** Formats a time as the header shows it, in this machine's time zone: `12-07 21:03`. */
function clock(at: string): string {
  const parts = Object.fromEntries(new Intl.DateTimeFormat('en-US', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
    hourCycle: 'h23' }).formatToParts(new Date(at)).map(part => [part.type, part.value]))
  return `${parts.month}-${parts.day} ${parts.hour}:${parts.minute}`
}

/** The text of the assistant message an Index log event carries. */
const textOf = (event: LogEvent): string => ((event.data?.message?.content ?? []) as { type?: string; text?: string }[])
  .filter(block => block?.type === 'text' && typeof block.text === 'string').map(block => block.text).join('\n').trim()

/**
 * Splits a turn's answer among the conversations it answers: a line that is only a conversation's tag (`[飞书]`), or starts
 * with it, begins that conversation's part. Text before the first tag goes to `fallback`, the latest message's conversation.
 */
export function splitAnswer(text: string, tags: readonly string[], fallback: string): Map<string, string> {
  const parts = new Map<string, string[]>()
  const known = new Set(tags)
  let current = fallback
  for (const line of text.split('\n')) {
    const match = /^\s*\[([^\]\n·]+?)(?:\s*·[^\]\n]*)?\]\s*(.*)$/.exec(line)
    if (match && known.has(match[1]!.trim())) {
      current = match[1]!.trim()
      if (match[2]) (parts.get(current) ?? parts.set(current, []).get(current)!).push(match[2])
      else if (!parts.has(current)) parts.set(current, [])
      continue
    }
    (parts.get(current) ?? parts.set(current, []).get(current)!).push(line)
  }
  return new Map([...parts].map(([tag, lines]) => [tag, lines.join('\n').trim()] as const).filter(([, part]) => part))
}

/**
 * Tells the person's own messages from others', formats them for the main Session, and sends what its turn answers back to
 * where each came from. What waits for an answer lives in memory: the engine leaves only once its main Session is idle and
 * this is settled (`busy`).
 */
export class Conversation {
  private host?: ConversationHost
  private readonly waiting = new Map<string, Waiting>()
  private settling?: Promise<void>
  private again = false
  /** How far the log was read through the end of a turn, by the Session it is of: what comes later is read next time. */
  private cursor = { sessionId: '', offset: 0 }
  constructor(private readonly deps: ConversationDeps) {}
  /** The host's answer to the handshake; undefined turns conversations off (an older host, or none attached). */
  configure(host: ConversationHost | undefined): void { this.host = host }
  get on(): boolean { return this.host !== undefined }
  /**
   * Whether a Trigger is the person talking to the bot themselves: a person's message, not a button they clicked, in their
   * conversation view (as its owner) or in a private chat of theirs the host admitted (a trusted Source).
   */
  owns(trigger: Trigger): boolean {
    const host = this.host
    if (!host || !trigger.human || !Object.hasOwn(TAGS, trigger.source) || !trigger.channel) return false
    // A button, or a board card's assignment or answer: those keep their Ticket's routing.
    if (trigger.meta?.action !== undefined || trigger.meta?.card !== undefined) return false
    const owner = host.owner
    if (owner && owner.source === trigger.source) return trigger.actor.id === owner.id
    return host.trusted.has(trigger.source)
  }
  /** The person's messages as the main Session reads them: each under a header naming where it came from, when and its trigger id. */
  message(triggers: readonly Trigger[]): string {
    return triggers.map(trigger => `[${TAGS[trigger.source]} · ${clock(trigger.at)} · trigger_id ${trigger.id}]\n${trigger.text}`).join('\n\n')
  }
  /**
   * The main Session is about to be given `triggers` under `requestId`: the turn that takes them answers them. Called before
   * the prompt, so a turn that ends before the prompt call returns is still read for them. A retry under the same request
   * changes nothing; a message already waiting that is delivered under another request (its Eval was replaced) is also
   * answered by the turn that takes that one in.
   */
  delivering(requestId: string, triggers: readonly Trigger[], explicit: (trigger: Trigger) => boolean): void {
    const messageId = this.deps.promptedId(requestId), since = Date.now()
    for (const trigger of triggers) {
      if (!trigger.channel) continue
      const waiting = this.waiting.get(trigger.id)
      if (waiting) {
        if (!waiting.messageIds.includes(messageId)) { waiting.messageIds.push(messageId); waiting.since = since }
        continue
      }
      this.waiting.set(trigger.id, { triggerId: trigger.id, messageIds: [messageId], channel: trigger.channel, tag: TAGS[trigger.source]!, at: trigger.at,
        since, explicit: explicit(trigger) })
    }
  }
  /**
   * Whether a message still waits for the turn that answers it and is handled for the first time: what it asks is being
   * handled now, as the person's explicit request. A message replayed (requeued, or answered before) is not.
   */
  open(triggerId: string): boolean { return this.waiting.get(triggerId)?.explicit === true }
  /**
   * Whether answers are still being read, or a message given to the main Session in the last two minutes waits for its turn;
   * the engine does not leave meanwhile. One that waits longer than that while the Session is idle never reached it.
   */
  get busy(): boolean {
    return this.settling !== undefined || [...this.waiting.values()].some(item => Date.now() - item.since < 120_000)
  }
  /**
   * The main Session went idle: read what its turns answered and send it, a ticket's result included. Calls that come while
   * one reads run after it, so a settle asked for once a turn ended reads that turn.
   */
  settle(sessionId: string): Promise<void> {
    if (!this.waiting.size && !this.deps.results.waiting()) return this.settling ?? Promise.resolve()
    if (this.settling) { this.again = true; return this.settling }
    const run = (async () => {
      do {
        this.again = false
        try { await this.answer(sessionId) }
        catch (error) { this.deps.warn(`could not send the conversation's answer: ${error instanceof Error ? error.message : String(error)}`) }
      } while (this.again && (this.waiting.size || this.deps.results.waiting()))
    })()
    this.settling = run.finally(() => { this.settling = undefined })
    return this.settling
  }
  /**
   * Each waiting message's answer is the text that ends the turn that took it in: the turn its message started, or the one it
   * was steered into. A message whose turn has not ended (or not begun) keeps waiting; one whose turn failed gets a short note.
   * A ready report a turn took in, of a ticket still waiting for its result, gets that turn's text as its result, or none
   * when the turn answered its conversation.
   */
  private async answer(sessionId: string): Promise<void> {
    if (this.cursor.sessionId !== sessionId) this.cursor = { sessionId, offset: 0 }
    const from = this.cursor.offset
    const events = await this.deps.read(sessionId, from)
    const byMessage = new Map<string, Waiting[]>()
    for (const item of this.waiting.values()) {
      for (const id of item.messageIds) (byMessage.get(id) ?? byMessage.set(id, []).get(id)!).push(item)
    }
    // Messages and ready reports taken into one turn, by that turn: its answer and how it ended.
    const turns: { items: Waiting[]; reports: string[]; text: string; end: { kind?: string; message?: string } }[] = []
    let open: Waiting[] = [], reports: string[] = [], last = '', through = 0
    for (const [index, event] of events.entries()) {
      if (event.type === 'user/message') {
        // A message delivered under two requests that both reached the Session is answered by the first turn only.
        const items = byMessage.get(event.data?.id)?.filter(item => !open.includes(item) && !turns.some(turn => turn.items.includes(item)))
        if (items) open.push(...items)
        const report = readyReport(event)
        if (report && !reports.includes(report)) reports.push(report)
      } else if (event.type === 'assistant/message') {
        last = textOf(event)
      } else if (event.type === 'turn/end') {
        if (open.length || reports.length) turns.push({ items: open, reports, text: last, end: event.data?.reason ?? {} })
        open = []; reports = []; last = ''; through = index + 1
      }
    }
    // A message no turn took in for this long never reached the main Session (its prompt kept failing): stop waiting for it.
    const seen = new Set(turns.flatMap(turn => turn.items).concat(open).map(item => item.triggerId))
    for (const item of [...this.waiting.values()]) if (!seen.has(item.triggerId) && Date.now() - item.since > STALE_MS) this.waiting.delete(item.triggerId)
    const replies: { item: Waiting; text: string }[] = []
    for (const turn of turns) {
      if (turn.end.kind === 'aborted') continue
      if (turn.end.kind !== 'error') this.results(turn)
      if (!turn.items.length) continue
      const latest = turn.items.reduce((a, b) => b.at >= a.at ? b : a)
      // One answer per conversation: the latest message of each.
      const each = new Map<string, Waiting>()
      for (const item of turn.items) if (!each.has(item.tag) || item.at >= each.get(item.tag)!.at) each.set(item.tag, item)
      if (turn.end.kind === 'error') {
        const why = (turn.end.message ?? '').slice(0, 200)
        for (const item of each.values()) replies.push({ item, text: `这句没能答上${why ? `（${why}）` : ''}，可以再说一次。` })
        continue
      }
      if (!turn.text) continue
      const parts = each.size > 1 ? splitAnswer(turn.text, [...each.keys()], latest.tag) : splitAnswer(turn.text, [latest.tag], latest.tag)
      for (const [tag, text] of parts) replies.push({ item: each.get(tag) ?? latest, text })
    }
    // Only once every answer is in the Outbox are these turns done with: one that could not be stored is read again next time
    // (the Outbox takes an answer it already has once, by its id).
    for (const { item, text } of replies) this.reply(item, text)
    if (this.cursor.sessionId === sessionId) this.cursor.offset = from + through
    for (const turn of turns) for (const item of turn.items) this.waiting.delete(item.triggerId)
  }
  /**
   * The results a turn carries: each ready report it took in whose ticket still waits gets the turn's text for its
   * conversation, or none when the turn answers that conversation anyway. Its result went out first when the turn sent it.
   */
  private results(turn: { items: Waiting[]; reports: string[]; text: string }): void {
    if (!turn.text) return
    for (const ticketId of turn.reports) {
      const channel = this.deps.results.pending(ticketId)
      if (!channel) continue
      if (turn.items.some(item => sameChannel(item.channel, channel))) { this.deps.results.told(ticketId); continue }
      // The part for its conversation: what the turn says before any tag, or under that conversation's own.
      const tag = TAGS[channel.source]
      const text = tag ? splitAnswer(turn.text, Object.values(TAGS), tag).get(tag) : turn.text
      if (text) this.deps.results.said(ticketId, text)
    }
  }
  /** Answers a message of theirs that never went to the main Session (a coding task took it), under the id a turn's answer would have. */
  answered(trigger: Trigger, text: string): void {
    if (trigger.channel) this.deps.send({ id: key('conversation-answer', trigger.id), channel: trigger.channel, text })
  }
  private reply(item: Waiting, text: string): void {
    this.deps.send({ id: key('conversation-answer', item.triggerId), channel: item.channel, text })
  }
}
