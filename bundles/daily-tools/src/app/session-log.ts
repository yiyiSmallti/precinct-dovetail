/**
 * Replication of the main Session's conversation between the places that run an organisation member's bot (HOST-INTERFACE.md
 * 4.3, `replica.log.push` / `replica.log.pull`). The workspace rows follow the bot through the change stream (`Replica`); the
 * main Session's dsh log follows it as one logical log per bot, which the host's side keeps (Cloister sync) and only ever
 * extends at its current length.
 *
 * Here the logical log is the main Session itself: its event `seq` n is position n of the log. `known` is how many leading
 * events this place has in common with the log, pushed from here or taken from it. When the engine starts, after the rows
 * caught up, a log that grew elsewhere is adopted: a new local Session, made of the common part and the log's tail, becomes
 * the main Session. dsh appends to a Session only through its single writer and never rewrites one, and a stored log names
 * its own id and working directory, so neither the old Session nor a copy of the other side's file can take the tail. After
 * each turn the events this place added go to the log at offset `known`; when the log moved on elsewhere meanwhile, the
 * place that runs the bot wins (the cloud, after a forced switch) and nothing more is pushed from here until the next start,
 * which adopts the log as it is.
 */
import { randomBytes } from 'node:crypto'
import { rm } from 'node:fs/promises'
import { dirname } from 'node:path'
import type { Context } from '@deepseek-ai/cordis'
import type { SessionEvent, SessionHeader, SessionId } from '@deepseek-ai/dsh-session'
import type {} from '@deepseek-ai/dsh-session-persistence'
import type {} from '@deepseek-ai/dsh-agent'
import { KV } from '../kv.ts'
import type { Store } from './store.ts'

/** A page of the logical log (`replica.log.pull` result): events from the asked offset on, and the log's length now. */
export interface LogPage { events: readonly unknown[]; length: number }
/** The result of `replica.log.push`: taken (the log is now `length` long), or not, because the log moved on elsewhere. */
export interface LogPushed { ok: boolean; length?: number }
export type LogPull = (offset: number, limit: number) => Promise<LogPage>
export type LogSend = (offset: number, events: readonly unknown[]) => Promise<LogPushed>

/** At most this much JSON goes in one push, so a segment stays well inside a host's frame limit (4 MiB at the Cloister bot host). */
const SEGMENT_BYTES = 1 << 20
/** An event larger than this cannot travel in any frame: the log stops at it. */
const EVENT_BYTES = 3 << 20
/** How many events one pull asks for; the host may return fewer (it bounds a page by size too). */
const PULL_LIMIT = 200

/** What this place knows of the logical log, kept in the engine's kv and never replicated (`KV.runtime.masterLog`). */
export interface MasterLogState {
  /** The main Session `known` counts in; another Session id means nothing of it is known yet. */
  session: string
  /** Leading events of that Session that are the log's. */
  known: number
  /** Main Sessions replaced by an adopted one, whose files go once nothing has them open (the next start). */
  stale?: string[]
}

/** What the log replication needs of the Runtime. */
export interface SessionLogHost {
  readonly context: Context
  readonly store: Pick<Store, 'get' | 'set' | 'delete'>
  /** The main Session's id now. */
  readonly masterId: string
  /** Makes `id`, whose stored log is complete, the main Session and loads it. */
  switchMaster(id: string): Promise<void>
  /** The model route the main Session sends its next request on here (DSH's `model/selection` data). */
  route(): unknown
  warn(message: string): void
}

const bytes = (value: unknown) => Buffer.byteLength(JSON.stringify(value))

/** dsh's marker of input a Session took in; it names that Session, and a stored log whose marker names another is corrupt. */
const DELIVERY_ACCEPTED = 'session-log-deepseek/delivery-accepted'
/**
 * An event of the log as `session`'s own. The log holds the events of every main Session that extended it, here and
 * elsewhere, so its delivery markers name those; the Session made of them must be named in each instead.
 */
function own(event: SessionEvent, session: string): SessionEvent {
  // A plugin's event type, outside SessionEvent's own vocabulary.
  const { type, data } = event as { type: string; data: unknown }
  if (type !== DELIVERY_ACCEPTED || typeof data !== 'object' || data === null) return event
  const marker = data as { sessionId?: unknown }
  if (typeof marker.sessionId !== 'string' || marker.sessionId === session) return event
  return { ...event, data: { ...marker, sessionId: session } } as unknown as SessionEvent
}

/** The main Session's conversation as one logical log shared through the host; see the module comment. */
export class SessionLog {
  /** Set once the log moved on elsewhere or could not be adopted: nothing more is pushed in this run. */
  stopped = false
  constructor(private readonly host: SessionLogHost) {}

  private state(): MasterLogState {
    const saved = this.host.store.get(KV.runtime.masterLog)
    return saved?.session === this.host.masterId ? saved : { session: this.host.masterId, known: 0, ...saved?.stale?.length ? { stale: saved.stale } : {} }
  }
  private save(state: MasterLogState): void { this.host.store.set(KV.runtime.masterLog, state) }
  /** Leading events of the main Session that are the log's. */
  get known(): number { return this.state().known }
  /** Calls `changed` whenever the main Session gains an event; returns the release. */
  watch(changed: () => void): () => void {
    return this.host.context.on('session/event', session => { if (session.id === this.host.masterId) changed() })
  }
  /** Whether the main Session is between turns (a turn's events go to the log together, once it ended). */
  idle(): boolean { return this.host.context.agents.get(this.host.masterId as SessionId)?.status !== 'running' }

  /** The main Session's stored events from `offset` on, after the live ones reached storage. */
  private async local(id: string, offset: number, length?: number): Promise<{ header: SessionHeader; events: readonly SessionEvent[] }> {
    const persistence = this.host.context.sessionPersistence
    await persistence.flush()
    const reader = await persistence.open(id as SessionId, 'read')
    try { return { header: reader.header, events: (await reader.read(offset, length)).events } }
    finally { await reader.close() }
  }

  /** Whether Session `id` has at least `count` events stored (from the store's count when it keeps one). */
  private async holds(id: string, count: number): Promise<boolean> {
    if (!count) return true
    const persistence = this.host.context.sessionPersistence
    await persistence.flush()
    const snapshot = await persistence.stat(id as SessionId)
    if (!snapshot) return false
    if (typeof snapshot.eventCount === 'number') return snapshot.eventCount >= count
    return (await this.local(id, 0, count)).events.length >= count
  }

  /**
   * Removes the files of main Sessions an adopted one replaced (privacy: they hold the conversation as this place had it,
   * including what the log did not take). Runs at start, before the main Session loads, while nothing has them open; a
   * Session still open waits for the next start. dsh has no deletion API: the JSONL backend says where a Session's log is
   * (`locate`), and its directory goes. Without such a backend the files stay.
   */
  async removeStale(): Promise<void> {
    const saved = this.host.store.get(KV.runtime.masterLog)
    if (!saved?.stale?.length) return
    const ctx = this.host.context
    const persistence = ctx.sessionPersistence as typeof ctx.sessionPersistence & { locate?(header: SessionHeader): { kind: string; path: string } }
    const left: string[] = []
    for (const id of saved.stale) {
      if (id === this.host.masterId || ctx.agents.get(id as SessionId)) { if (id !== this.host.masterId) left.push(id); continue }
      try {
        const snapshot = await persistence.stat(id as SessionId)
        const where = snapshot && persistence.locate?.(snapshot.header)
        if (where?.kind === 'jsonl') await rm(dirname(where.path), { recursive: true, force: true })
        this.host.store.delete(KV.sessions.prompts(id))
      } catch (error) {
        this.host.warn(`could not remove the replaced main Session ${id}: ${error instanceof Error ? error.message : String(error)}`)
        left.push(id)
      }
    }
    this.save({ ...saved, stale: left })
  }

  /**
   * Takes what the log has and this place does not, once the rows caught up and before any work runs. Nothing to take
   * when the log is as long as `known`. When it is longer, the main Session becomes a new one made of its first `known`
   * events and the log's tail; when it is shorter (the log was started again), one made of the log alone. What this place
   * added past `known` and did not push is dropped then: the log is what the place that ran the bot meanwhile did.
   */
  async catchUp(pull: LogPull): Promise<void> {
    const state = this.state()
    let page = await pull(state.known, PULL_LIMIT)
    const old = this.host.masterId
    // A main Session shorter than what it is said to share (its files were lost, or restored from an older copy) is no
    // prefix of the log, even where the log did not move: it takes the whole log, and its pushes start from there.
    const whole = await this.holds(old, state.known)
    if (page.length === state.known && whole) return
    const keep = page.length > state.known && whole ? state.known : 0
    const local = await this.local(old, 0, keep)
    if (keep !== state.known) page = await pull(keep, PULL_LIMIT)
    const tail: unknown[] = []
    for (let offset = keep; ;) {
      const events = page.events
      events.forEach((event, i) => {
        if ((event as { seq?: unknown } | null)?.seq !== offset + i) throw new Error(`the log's event at ${offset + i} carries seq ${String((event as { seq?: unknown } | null)?.seq)}`)
      })
      tail.push(...events)
      offset += events.length
      if (offset >= page.length || !events.length) break
      page = await pull(offset, PULL_LIMIT)
    }
    const length = keep + tail.length
    const id = `${old.replace(/-r[0-9a-f]{8}$/, '')}-r${randomBytes(4).toString('hex')}`
    // The header of the Session it replaces: same working directory, format and preset, a new id and no fork lineage.
    const { parentSession: _parent, origin: _origin, delegationDepth: _depth, ...header } = local.header
    const persistence = this.host.context.sessionPersistence
    // DSH sends a Session's next request on the route chosen or used last in it, here the other place's, through a
    // provider this place may not have: the Session ends with this place's own choice, as a selection not yet used.
    const route = this.host.route()
    const chosen = route ? [{ type: 'model/selection', seq: length, time: Date.now(), data: route } as unknown as SessionEvent] : []
    const writer = await persistence.create({ ...header, id: id as SessionId, createdAt: Date.now(), isSeeded: false })
    try {
      await writer.append([...[...local.events.slice(0, keep), ...tail].map(event => own(event as SessionEvent, id)), ...chosen])
      await writer.flush()
    } catch (error) {
      // Refused (an event this dsh cannot take, say): the half-made Session goes with the next start's stale ones.
      await writer.close().catch(() => {})
      this.save({ ...state, stale: [...state.stale ?? [], id] })
      throw error
    }
    await writer.close()
    this.save({ session: id, known: length, stale: [...state.stale ?? [], old] })
    try { await this.host.switchMaster(id) } catch (error) {
      // dsh would not resume it: the main Session stays the one it was, and the new one goes at the next start.
      await this.host.switchMaster(old).catch(() => {})
      this.save({ ...state, stale: [...state.stale ?? [], id] })
      throw error
    }
  }

  /**
   * Pushes the main Session's events past `known`, in segments, each at the offset the log should be at. True when nothing
   * is left (or nothing more will be pushed in this run); a failure to reach the log throws and is tried again later.
   */
  async push(send: LogSend, pull?: LogPull): Promise<boolean> {
    if (this.stopped) return true
    const id = this.host.masterId
    const state = this.state()
    const { events } = await this.local(id, state.known)
    let known = state.known
    for (let i = 0; i < events.length;) {
      const segment: unknown[] = []
      let size = 0
      for (; i < events.length; i++) {
        const n = bytes(events[i])
        if (n > EVENT_BYTES) {
          // Met again when the loop goes on after a push it recognised as its own: warned once.
          if (!this.stopped) this.host.warn(`main Session event ${known + segment.length} is ${n} bytes, too large to travel: the conversation is not replicated past it`)
          this.stopped = true
          break
        }
        if (segment.length && size + n > SEGMENT_BYTES) break
        segment.push(events[i]); size += n
      }
      if (!segment.length) return true
      const pushed = await send(known, segment)
      // The main Session may have changed meanwhile (an adoption); then this push belongs to none.
      if (this.host.masterId !== id) return false
      if (!pushed.ok) {
        // An earlier push may have been taken with its answer lost (the host or sync timed out after the commit): the
        // log then runs ahead by events of this very Session. Those are not someone else's; the push goes on after them.
        const taken = pull && pushed.length !== undefined ? await this.ours(pull, known, pushed.length, events.slice(known - state.known)) : 0
        if (this.host.masterId !== id) return false
        if (taken) {
          known += taken
          this.save({ ...this.state(), known })
          i = known - state.known
          continue
        }
        this.stopped = true
        this.host.warn(`the conversation log is ${pushed.length ?? '?'} events long elsewhere, ${known} here: the bot ran elsewhere; this place takes the log at its next start`)
        return true
      }
      known += segment.length
      this.save({ ...this.state(), known })
      if (this.stopped) return true
    }
    return true
  }

  /**
   * How many events the log has past `from`, up to its `length`, when every one of them is this Session's own next event
   * (`local`, from `from` on), as an earlier push that was taken but not answered leaves it; 0 when any is not.
   */
  private async ours(pull: LogPull, from: number, length: number, local: readonly unknown[]): Promise<number> {
    if (length <= from || length - from > local.length) return 0
    for (let offset = from; offset < length;) {
      const page = await pull(offset, PULL_LIMIT)
      const events = page.events.slice(0, length - offset)
      if (!events.length) return 0
      for (const [k, event] of events.entries()) if (JSON.stringify(event) !== JSON.stringify(local[offset - from + k])) return 0
      offset += events.length
    }
    return length - from
  }
}
