/**
 * The 往事 layer of the bot's memory (Charter ADR 0010 设计第 3 节, I4): a full-text index of the main Session's log, the
 * diary of day summaries taken from its checkpoints, and 「忘掉这一天」. All of it is derived from the log, local to this
 * database (never replicated) and can be built again; what the person forgot stays out of a rebuild through
 * `history_forgotten` (each forget's span and cutoff in `forgotten_span`) and the log's own `context/forget` marks.
 *
 * Search is SQLite FTS5 with the trigram tokenizer, so Chinese needs no word list. Terms shorter than three characters (「报价」
 * 「张三」「周三」) match nothing in a trigram index; they are matched as substrings of the same rows instead (`searchTerms`).
 */
import type { DatabaseSync, SQLInputValue } from 'node:sqlite'
import { statement } from './statements.ts'
import type { LogEvent } from './agents.ts'

const pad = (n: number) => String(n).padStart(2, '0')
/** A time's calendar day on this machine, `YYYY-MM-DD`: the day the person means. */
export function localDay(at: string | number | Date): string {
  const d = new Date(at)
  return Number.isNaN(d.getTime()) ? '' : `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}
export const DAY = /^\d{4}-\d{2}-\d{2}$/
const DAY_MS = 86_400_000
/** How far back a search with only short terms looks when no time range is given: a substring scan reads every row. */
const SHORT_TERM_DAYS = 180
/** The longest text one history row keeps; a longer tool result is cut (the log keeps it whole). */
const ROW_MAX = 20_000

/** A query split on white space: terms of three characters or more go to MATCH, the shorter ones to a substring scan. */
export function searchTerms(query: string): { long: string[]; short: string[] } {
  const terms = [...new Set(query.trim().split(/\s+/).filter(Boolean))]
  return { long: terms.filter(term => [...term].length >= 3), short: terms.filter(term => [...term].length < 3) }
}
/** An FTS5 query that needs every term, each as a phrase. */
export const matchAll = (terms: readonly string[]) => terms.map(term => `"${term.replace(/"/g, '""')}"`).join(' AND ')

/** A conversation of a personal workspace, as the host hands it over (`history.personal`). */
export interface PersonalConversation {
  /** `<workspace id>/<task id>`: the conversation's identity; absent from an older Alcove, where workspace and title stand in. */
  id?: string
  /** Only the latest part of a long conversation. */
  cut?: boolean
  workspace: string; title: string; updatedAt: string; messages: { role: string; text: string }[]
}

/** One search result: `ref` is what `history_read` takes. */
export interface HistoryHit { ref: string; at: string; source: string; role: string; text: string }
/** One day of the diary: its summary when a checkpoint covered it, and how many messages the index has of it. */
export interface DiaryDay { day: string; text?: string; messages: number }
/**
 * How far the main Session's 首次整理 (ADR 0010 I5) got, from its `first-run` compaction events: `running` while day
 * `done + 1` of `total` is summarized, `paused` when the summary model kept failing, `done` at the end. `at` is the event's time.
 */
export interface BackfillProgress { day?: string; done: number; total: number; state: 'running' | 'paused' | 'done'; at: string }
/** How long a running first run may go without a new day before the engine stops waiting on it (the runtime may be gone). */
export const BACKFILL_STALE_MS = 15 * 60_000
/** Whether the first run is under way: running, with a day started or finished in the last `BACKFILL_STALE_MS`. */
export function backfillActive(progress: BackfillProgress | undefined, now = Date.now()): boolean {
  return progress?.state === 'running' && now - Date.parse(progress.at) < BACKFILL_STALE_MS
}

const TAG = /^\[([^\]\n·]+?)\s*·[^\]\n]*\]/
/** The text blocks of a message content array. */
const textBlocks = (content: unknown): string => (Array.isArray(content) ? content : [])
  .filter((block: { type?: string; text?: unknown }) => block?.type === 'text' && typeof block.text === 'string')
  .map((block: { text: string }) => block.text).join('\n').trim()

/**
 * The days a summary's 经过 section tells, each with its lines. A heading gives MM-DD (or YYYY-MM-DD); the year is the
 * checkpoint's, or the one before for a day later in the year than the checkpoint.
 */
export function diaryDays(summary: string, at: string): { day: string; text: string }[] {
  const lines = summary.split('\n')
  const start = lines.findIndex(line => /^##\s*经过\s*$/.test(line))
  if (start < 0) return []
  const out: { day: string; lines: string[] }[] = []
  const now = new Date(at)
  for (const line of lines.slice(start + 1)) {
    if (/^##\s/.test(line)) break
    const heading = /^###\s*(?:(\d{4})-)?(\d{2})-(\d{2})\b/.exec(line)
    if (heading) {
      let year = heading[1] ? Number(heading[1]) : now.getFullYear()
      const md = `${heading[2]}-${heading[3]}`
      if (!heading[1] && md > `${pad(now.getMonth() + 1)}-${pad(now.getDate())}`) year--
      out.push({ day: `${year}-${md}`, lines: [] })
      continue
    }
    out.at(-1)?.lines.push(line)
  }
  return out.map(({ day, lines: body }) => ({ day, text: body.join('\n').trim() })).filter(entry => entry.text && entry.text !== '- 无')
}

export interface RecallDeps {
  /** A Session log's events from `offset` (a line offset) on. */
  read(sessionId: string, offset: number): Promise<readonly LogEvent[]>
  /** The main Session, whose log is the history. */
  masterId(): string
  atomic<T>(work: () => T): T
  /** The diary changed (a checkpoint added days, or a day was forgotten). */
  diaryChanged(): void
  /** The host cutoff recorded for a `/forget` logged as `message` (`DailyStore.forgetCut`). */
  forgetCut?(message: string): HostCut | undefined
  /** The first run's progress changed (`backfill`). */
  backfillChanged?(progress: BackfillProgress): void
}
/** Finds the host cutoff of a logged `/forget` by its message id. */
export type CutLookup = (message: string) => HostCut | undefined
/** A host 「忘掉这一天」 as asked: the day, when, and (from the host) the day's span on its calendar. */
export interface HostCut { day: string; at: string; bounds?: DayBounds }

/** The id of the main Session's `/forget` prompt for a host 「忘掉这一天」: it carries the host's cutoff. */
export function forgetPromptId(day: string, at: string): string { return `forget:${day}@${at}` }
/**
 * The `context/forget` marks of `events` as `{ day, at }`: a mark after a host 「忘掉这一天」's `/forget` keeps the host's
 * cutoff, not when the turn ran (as `Recall` indexes it).
 */
export function forgetMarks(events: readonly LogEvent[], lookup?: CutLookup): { day: string; at: string; bounds: DayBounds }[] {
  const marks: { day: string; at: string; bounds: DayBounds }[] = []
  let cut: HostCut | undefined
  for (const event of events) {
    const data = event.data ?? {}
    if (event.type === 'user/message' && data.command === 'forget') cut = hostCut(data.id, lookup)
    if (event.type !== 'context/forget' || typeof data.day !== 'string' || !DAY.test(data.day)) continue
    const host = cut && cut.day === data.day ? cut : undefined
    const at = host ? host.at : typeof data.at === 'string' ? data.at : new Date(event.time).toISOString()
    marks.push({ day: data.day, at, bounds: host?.bounds ?? markBounds(data) ?? dayBounds(data.day) }); cut = undefined
  }
  return marks
}
function hostCut(id: unknown, lookup?: CutLookup): HostCut | undefined {
  // The runtime may log the prompt under an id of its own (Index: `promptedId`): the cutoff recorded for it.
  const recorded = typeof id === 'string' ? lookup?.(id) : undefined
  if (recorded) return recorded
  const match = typeof id === 'string' ? /^forget:(\d{4}-\d{2}-\d{2})@(.+)$/.exec(id) : null
  if (!match || Number.isNaN(Date.parse(match[2]!))) return undefined
  return { day: match[1]!, at: new Date(match[2]!).toISOString() }
}

/** The history index, the diary, and the days forgotten. */
export class Recall {
  private syncing: Promise<void> = Promise.resolve()
  /** How far the running tidy read the settled facts; `commitSettled` makes it where the next tidy starts. */
  private settledRead?: { at: string; row: number }
  /** Per session, the cutoff of a host 「忘掉这一天」 whose `/forget` was just logged (see `forgetPromptId`). */
  private readonly hostCuts = new Map<string, HostCut>()
  constructor(private readonly db: DatabaseSync, private readonly deps: RecallDeps, private readonly now = () => Date.now()) {
    db.exec(`
      CREATE TABLE IF NOT EXISTS history (id INTEGER PRIMARY KEY AUTOINCREMENT, session TEXT NOT NULL, seq INTEGER NOT NULL, at TEXT NOT NULL,
        day TEXT NOT NULL, source TEXT NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL, UNIQUE(session, seq));
      CREATE INDEX IF NOT EXISTS history_day ON history(day);
      CREATE VIRTUAL TABLE IF NOT EXISTS history_fts USING fts5(text, content='history', content_rowid='id', tokenize='trigram');
      CREATE TRIGGER IF NOT EXISTS history_fts_ai AFTER INSERT ON history BEGIN
        INSERT INTO history_fts(rowid, text) VALUES (new.id, new.text); END;
      CREATE TRIGGER IF NOT EXISTS history_fts_ad AFTER DELETE ON history BEGIN
        INSERT INTO history_fts(history_fts, rowid, text) VALUES ('delete', old.id, old.text); END;
      CREATE TABLE IF NOT EXISTS history_cursor (session TEXT PRIMARY KEY, offset INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS history_forgotten (day TEXT PRIMARY KEY, at TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS forgotten_span (day TEXT NOT NULL, span_start TEXT NOT NULL, span_end TEXT NOT NULL, at TEXT NOT NULL,
        PRIMARY KEY (day, span_start, span_end));
      CREATE TABLE IF NOT EXISTS diary (day TEXT PRIMARY KEY, text TEXT NOT NULL, at TEXT NOT NULL, session TEXT NOT NULL DEFAULT '');
      CREATE TABLE IF NOT EXISTS settled (text TEXT PRIMARY KEY, at TEXT NOT NULL, session TEXT NOT NULL DEFAULT '');
      CREATE TABLE IF NOT EXISTS settled_mark (k INTEGER PRIMARY KEY CHECK (k = 1), at TEXT NOT NULL, row INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS personal_forgotten (session TEXT NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL, PRIMARY KEY (session, role, text));
      CREATE TABLE IF NOT EXISTS backfill (k INTEGER PRIMARY KEY CHECK (k = 1), day TEXT NOT NULL, done INTEGER NOT NULL, total INTEGER NOT NULL,
        state TEXT NOT NULL, at TEXT NOT NULL);
    `)
    // A database from before the diary and settled facts said which Session's checkpoint they came from.
    for (const table of ['diary', 'settled']) {
      if (!statement(db, `SELECT 1 FROM pragma_table_info('${table}') WHERE name = 'session'`).get()) db.exec(`ALTER TABLE ${table} ADD COLUMN session TEXT NOT NULL DEFAULT ''`)
    }
    // A forgotten day's bounds as times, where it was forgotten: an engine in another timezone reads the same span.
    if (!statement(db, "SELECT 1 FROM pragma_table_info('history_forgotten') WHERE name = 'span_start'").get()) {
      db.exec("ALTER TABLE history_forgotten ADD COLUMN span_start TEXT NOT NULL DEFAULT ''; ALTER TABLE history_forgotten ADD COLUMN span_end TEXT NOT NULL DEFAULT ''")
      for (const row of statement(db, 'SELECT day FROM history_forgotten').all()) {
        const { start, end } = dayBounds(String(row.day))
        statement(db, 'UPDATE history_forgotten SET span_start = ?, span_end = ? WHERE day = ?').run(start, end, String(row.day))
      }
    }
    // Each forget's own span and cutoff (`forgetDay`); a day forgotten before there were spans keeps the one filled in above.
    db.exec(`INSERT OR IGNORE INTO forgotten_span (day, span_start, span_end, at)
      SELECT day, span_start, span_end, at FROM history_forgotten WHERE span_start != ''`)
    // The person's rows were filed as 「主人」 before: a personal conversation read again is matched by role and text, so an old
    // role would let its forgotten messages back in.
    for (const table of ['history', 'personal_forgotten']) db.exec(`UPDATE OR REPLACE ${table} SET role = '原话' WHERE role = '主人'`)
  }

  /** Reads what the main Session's log added since last time into the index; one at a time. */
  sync(sessionId = this.deps.masterId()): Promise<void> {
    const run = this.syncing.then(() => this.syncNow(sessionId))
    this.syncing = run.catch(() => {})
    return run
  }
  private async syncNow(sessionId: string): Promise<void> {
    const offset = Number(statement(this.db, 'SELECT offset FROM history_cursor WHERE session = ?').get(sessionId)?.offset ?? 0)
    const events = await this.deps.read(sessionId, offset)
    if (!events.length) return
    let diary = false
    let backfill = false
    this.deps.atomic(() => {
      for (const [index, event] of events.entries()) {
        diary = this.take(sessionId, event, offset + index + 1) || diary
        if (sessionId === this.deps.masterId()) backfill = this.takeBackfill(event) || backfill
      }
      statement(this.db, 'INSERT INTO history_cursor (session, offset) VALUES (?, ?) ON CONFLICT(session) DO UPDATE SET offset = excluded.offset')
        .run(sessionId, offset + events.length)
    })
    if (diary) this.deps.diaryChanged()
    const progress = backfill ? this.backfill() : undefined
    if (progress) this.deps.backfillChanged?.(progress)
  }
  /** Follows the first run (ADR 0010 I5) on the main Session's `first-run` compaction events; true when its progress moved. */
  private takeBackfill(event: LogEvent): boolean {
    const data = event.data ?? {}
    const b = data.backfill as { day?: unknown; index?: unknown; done?: unknown; total?: unknown } | undefined
    if (!b || typeof b !== 'object' || !Number.isInteger(b.total) || (b.total as number) < 1) return false
    const total = b.total as number
    const day = typeof b.day === 'string' ? b.day : ''
    const at = new Date(event.time).toISOString()
    let done: number, state: BackfillProgress['state']
    if (event.type === 'compaction/start' && data.reason === 'first-run' && Number.isInteger(b.index)) {
      done = (b.index as number) - 1; state = 'running'
    } else if (event.type === 'compaction/end' && Number.isInteger(b.done)) {
      done = b.done as number
      state = data.outcome === 'failed' ? 'paused' : done >= total ? 'done' : 'running'
    } else return false
    statement(this.db, `INSERT INTO backfill (k, day, done, total, state, at) VALUES (1, ?, ?, ?, ?, ?)
      ON CONFLICT(k) DO UPDATE SET day = excluded.day, done = excluded.done, total = excluded.total, state = excluded.state, at = excluded.at`)
      .run(day, Math.min(done, total), total, state, at)
    return true
  }
  /** The first run's progress as the index last read it; undefined when the log never had one. */
  backfill(): BackfillProgress | undefined {
    const row = statement(this.db, 'SELECT day, done, total, state, at FROM backfill WHERE k = 1').get()
    if (!row) return undefined
    return { ...row.day ? { day: String(row.day) } : {}, done: Number(row.done), total: Number(row.total),
      state: String(row.state) as BackfillProgress['state'], at: String(row.at) }
  }
  /** Indexes one log event; true when it changed the diary (a summary, a forgotten day or a day's message count). */
  private take(sessionId: string, event: LogEvent, line: number): boolean {
    const at = new Date(event.time).toISOString()
    const seq = Number.isInteger(event.seq) ? event.seq : line
    const data = event.data ?? {}
    // The host's 「忘掉这一天」 reaches the main Session as `/forget` some time later: its mark keeps the host's cutoff, so
    // what was said after the person asked (and delivered since) is not forgotten with it.
    if (event.type === 'user/message' && data.command === 'forget') {
      const cut = hostCut(data.id, this.deps.forgetCut && (message => this.deps.forgetCut!(message)))
      if (cut) this.hostCuts.set(sessionId, cut); else this.hostCuts.delete(sessionId)
    }
    if (event.type === 'context/forget' && typeof data.day === 'string' && DAY.test(data.day)) {
      const cut = this.hostCuts.get(sessionId), host = cut && cut.day === data.day ? cut : undefined
      this.hostCuts.delete(sessionId)
      // The host's span of the day, when it gave one: the main Session's runtime may keep another calendar.
      this.forgetDay(data.day, host ? host.at : typeof data.at === 'string' ? data.at : at, host?.bounds ?? markBounds(data))
      this.forgetReach(sessionId, data)
      return true
    }
    if (event.type === 'context/checkpoint' && typeof data.summary === 'string') return this.takeSummary(sessionId, data.summary, at)
    const day = localDay(at)
    if (this.forgottenTime(at)) return false
    const { role, text, source } = entryOf(event)
    if (!text) return false
    // A new row changes the diary too: its day's message count.
    return Number(statement(this.db, 'INSERT OR IGNORE INTO history (session, seq, at, day, source, role, text) VALUES (?, ?, ?, ?, ?, ?, ?)')
      .run(sessionId, seq, at, day, source, role, text.slice(0, ROW_MAX)).changes) > 0
  }
  /** Files a checkpoint's day summaries in the diary. A day a week older than the checkpoint keeps what was filed first. */
  private takeSummary(sessionId: string, summary: string, at: string): boolean {
    // A checkpoint from the forgotten day on, written before the forget, may hold the day's facts (a rebuild reads it again).
    if (!this.settledForgotten(at)) for (const text of settledOf(summary)) statement(this.db, 'INSERT OR IGNORE INTO settled (text, at, session) VALUES (?, ?, ?)').run(text, at, sessionId)
    let changed = false
    const keepBefore = localDay(Date.parse(at) - 7 * DAY_MS)
    for (const { day, text } of diaryDays(summary, at)) {
      if (this.forgotten(day, at) || this.over(day)) continue
      const existing = statement(this.db, 'SELECT text FROM diary WHERE day = ?').get(day)
      if (existing && (day < keepBefore || existing.text === text)) continue
      statement(this.db, `INSERT INTO diary (day, text, at, session) VALUES (?, ?, ?, ?)
        ON CONFLICT(day) DO UPDATE SET text = excluded.text, at = excluded.at, session = excluded.session`).run(day, text, at, sessionId)
      changed = true
    }
    return changed
  }
  /** Whether what was said at `at` was forgotten (`forgetDay` of its local day, after it). */
  forgottenAt(at: string): boolean {
    const time = Date.parse(at)
    if (Number.isNaN(time)) return false
    return this.forgottenTime(new Date(time).toISOString())
  }
  /** Whether a message at ISO time `at` falls in a forgotten day's span, up to when it was forgotten. */
  private forgottenTime(at: string): boolean {
    return statement(this.db, 'SELECT 1 FROM forgotten_span WHERE span_start <= ? AND ? < span_end AND ? <= at').get(at, at, at) !== undefined
  }
  /** Whether the diary's `day`, as a checkpoint written at `at` named it, was forgotten after then. */
  private forgotten(day: string, at: string): boolean {
    const row = statement(this.db, 'SELECT at FROM history_forgotten WHERE day = ?').get(day)
    return row !== undefined && at <= String(row.at)
  }
  /**
   * Whether `day` was already over when it was forgotten: nothing new can be said on it, so a later checkpoint's section for
   * it is what was forgotten (a runtime that did not rewrite its summary), not new.
   */
  private over(day: string): boolean {
    return statement(this.db, 'SELECT 1 FROM forgotten_span WHERE day = ? AND span_end <= at').get(day) !== undefined
  }
  /**
   * Forgets a day as of `at`: its rows leave the index, its diary entry goes, and a rebuild skips what was said that day up
   * to then. `bounds` is the day's span where it was forgotten (by default this machine's). Idempotent; a later mark of the
   * same span moves its `at` forward; one with another span (another calendar) is kept beside it, each with its own cutoff.
   */
  forgetDay(day: string, at = new Date(this.now()).toISOString(), bounds: DayBounds = dayBounds(day)): void {
    statement(this.db, `INSERT INTO history_forgotten (day, at, span_start, span_end) VALUES (?, ?, ?, ?)
      ON CONFLICT(day) DO UPDATE SET at = max(at, excluded.at)`).run(day, at, bounds.start, bounds.end)
    statement(this.db, `INSERT INTO forgotten_span (day, span_start, span_end, at) VALUES (?, ?, ?, ?)
      ON CONFLICT(day, span_start, span_end) DO UPDATE SET at = max(at, excluded.at)`).run(day, bounds.start, bounds.end, at)
    const { start, end } = bounds
    // Personal workspace conversations come again whole with a newer time; their forgotten messages are kept out by content.
    statement(this.db, `INSERT OR IGNORE INTO personal_forgotten (session, role, text)
      SELECT session, role, text FROM history WHERE at >= ? AND at < ? AND at <= ? AND session LIKE 'personal:%'`).run(start, end, at)
    statement(this.db, 'DELETE FROM history WHERE at >= ? AND at < ? AND at <= ?').run(start, end, at)
    statement(this.db, 'DELETE FROM diary WHERE day = ?').run(day)
    // What checkpoints settled from that day on, up to the forget, may come from it: it goes too, so the idle tidy cannot
    // bring the day's facts back as memories (it may lose facts of later days, which the next checkpoints list again).
    statement(this.db, 'DELETE FROM settled WHERE at >= ? AND at <= ?').run(start, at)
  }
  /**
   * A forgotten day with a tool call and its result across midnight takes the other half too (the Index runtime marks it as
   * `reach: {fromSeq, toSeq, days}`): those rows leave the index, and those days' diary entries go until the next checkpoint
   * (the runtime's rewrite without the call) files them again.
   */
  private forgetReach(sessionId: string, data: Record<string, unknown>): void {
    const reach = data.reach as { fromSeq?: unknown; toSeq?: unknown; days?: unknown } | undefined
    if (!reach || !Number.isInteger(data.fromSeq) || !Number.isInteger(data.toSeq)) return
    const remove = statement(this.db, 'DELETE FROM history WHERE session = ? AND seq >= ? AND seq <= ?')
    if (Number.isInteger(reach.fromSeq)) remove.run(sessionId, reach.fromSeq as number, (data.fromSeq as number) - 1)
    if (Number.isInteger(reach.toSeq)) remove.run(sessionId, (data.toSeq as number) + 1, reach.toSeq as number)
    for (const day of Array.isArray(reach.days) ? reach.days : []) {
      if (typeof day === 'string' && DAY.test(day)) statement(this.db, 'DELETE FROM diary WHERE day = ?').run(day)
    }
  }
  /** Whether a checkpoint written at `at` came on or after a day forgotten later. */
  private settledForgotten(at: string): boolean {
    return statement(this.db, 'SELECT 1 FROM forgotten_span WHERE span_start <= ? AND ? <= at').get(at, at) !== undefined
  }

  /**
   * Indexes conversations the person had in their personal workspaces (ADR 0010 3.1, when 「也读个人工作区里的对话」 is on), as
   * the host read them from Alcove's personal.history: each is a session `personal:<workspace>/<title>`, its messages in order.
   * A conversation read again with more messages adds those; a day forgotten stays out.
   */
  takePersonal(conversations: readonly PersonalConversation[]): number {
    let added = 0
    this.deps.atomic(() => {
      for (const c of conversations) {
        const at = new Date(Date.parse(c.updatedAt) || this.now()).toISOString()
        const day = localDay(at)
        if (this.forgottenTime(at)) continue
        const session = `personal:${c.id || `${c.workspace}/${c.title}`}`.slice(0, 300)
        const messages = c.messages.map(m => ({ role: m.role === 'assistant' ? '编程助手' : '原话', text: m.text.trim().slice(0, ROW_MAX) }))
        const start = this.alignPersonal(session, messages, c.cut === true)
        const gone = statement(this.db, 'SELECT 1 FROM personal_forgotten WHERE session = ? AND role = ? AND text = ?')
        messages.forEach((m, i) => {
          // A message of a forgotten day comes again in each later snapshot, under the conversation's newer time: it stays out.
          if (!m.text || gone.get(session, m.role, m.text)) return
          added += Number(statement(this.db, 'INSERT OR IGNORE INTO history (session, seq, at, day, source, role, text) VALUES (?, ?, ?, ?, ?, ?, ?)')
            .run(session, start + i, at, day, `个人工作区 ${c.workspace}`.slice(0, 120), m.role, m.text).changes)
        })
      }
    })
    if (added) this.deps.diaryChanged()
    return added
  }

  /**
   * The seq of a snapshot's first message. A whole conversation starts at 1. Only its latest part (`cut`) is placed where it
   * overlaps what is indexed: after the indexed message its first one repeats (the last such, with the messages after it
   * matching too); without an overlap it goes after everything indexed, leaving the gap as a gap.
   */
  private alignPersonal(session: string, messages: readonly { role: string; text: string }[], cut: boolean): number {
    if (!cut || !messages.length) return 1
    const rows = statement(this.db, 'SELECT seq, role, text FROM history WHERE session = ? ORDER BY seq').all(session)
      .map(row => ({ seq: Number(row.seq), role: String(row.role), text: String(row.text) }))
    for (let i = rows.length - 1; i >= 0; i--) {
      const overlap = rows.slice(i, i + messages.length)
      if (overlap.every((row, j) => row.role === messages[j]!.role && row.text === messages[j]!.text)) return rows[i]!.seq
    }
    return (rows.at(-1)?.seq ?? 0) + 1
  }

  /**
   * Drops what was indexed from a main Session another replaced (`SessionLog.catchUp`), the diary days and settled facts its
   * checkpoints gave too: the replacement is indexed from its own log, which has the shared part again and not the dropped
   * branch.
   */
  retire(sessionId: string): void {
    this.deps.atomic(() => {
      statement(this.db, 'DELETE FROM history WHERE session = ?').run(sessionId)
      statement(this.db, 'DELETE FROM history_cursor WHERE session = ?').run(sessionId)
      statement(this.db, 'DELETE FROM diary WHERE session = ?').run(sessionId)
      statement(this.db, 'DELETE FROM settled WHERE session = ?').run(sessionId)
      // How far the tidies read was over facts that may be gone now, and the replacement's may come before it: the next tidy
      // reads them all again (what is already a memory is not written twice).
      statement(this.db, 'DELETE FROM settled_mark').run()
      // The replaced Session's first run is not the new one's: its log tells its own.
      statement(this.db, 'DELETE FROM backfill').run()
    })
    this.deps.diaryChanged()
  }

  /** Searches the history, best match first. Short terms only, without `since`, look at the last 180 days and say so. */
  async search(args: { query: string; since?: string; until?: string; source?: string; limit?: number }): Promise<{ hits: HistoryHit[]; note?: string }> {
    await this.sync()
    const { long, short } = searchTerms(args.query)
    if (!long.length && !short.length) return { hits: [] }
    let since = iso(args.since, 'since')
    const until = iso(args.until, 'until')
    let note: string | undefined
    if (!long.length && since === undefined) {
      since = new Date(this.now() - SHORT_TERM_DAYS * DAY_MS).toISOString()
      note = `Only the last ${SHORT_TERM_DAYS} days were searched (every term is shorter than three characters); give since to look further back.`
    }
    const where: string[] = []
    const params: SQLInputValue[] = []
    if (long.length) { where.push('history_fts MATCH ?'); params.push(matchAll(long)) }
    for (const term of short) { where.push('instr(lower(h.text), lower(?)) > 0'); params.push(term) }
    if (since) { where.push('h.at >= ?'); params.push(since) }
    if (until) { where.push('h.at <= ?'); params.push(until) }
    if (args.source) { where.push('h.source = ?'); params.push(args.source) }
    const limit = Math.min(Math.max(args.limit ?? 10, 1), 50)
    const sql = long.length
      ? `SELECT h.session, h.seq, h.at, h.source, h.role, h.text FROM history_fts JOIN history h ON h.id = history_fts.rowid
         WHERE ${where.join(' AND ')} ORDER BY bm25(history_fts), h.at DESC LIMIT ?`
      : `SELECT h.session, h.seq, h.at, h.source, h.role, h.text FROM history h WHERE ${where.join(' AND ')} ORDER BY h.at DESC LIMIT ?`
    const rows = statement(this.db, sql).all(...params, limit)
    const terms = [...long, ...short]
    const hits = rows.map(row => ({ ref: `${row.session}#${row.seq}`, at: String(row.at), source: String(row.source), role: String(row.role),
      text: snippet(String(row.text), terms) }))
    return { hits, ...note ? { note } : {} }
  }

  /** A history entry with `around` entries before and after it. `ref` is a search hit's, or `seq:<n>` of the main Session. */
  async read(ref: string, around = 5): Promise<{ entries: (HistoryHit & { seq: number })[] }> {
    await this.sync()
    const match = /^(?:seq:(\d+)|(.+)#(\d+))$/.exec(ref.trim())
    if (!match) throw new Error('ref must be a history_search ref (session#seq) or seq:<n>')
    const session = match[1] ? this.deps.masterId() : match[2]!
    const seq = Number(match[1] ?? match[3])
    const centre = statement(this.db, 'SELECT seq FROM history WHERE session = ? AND seq = ?').get(session, seq)
    if (!centre) throw new Error(`No history entry ${ref}: it was forgotten, or is not in the history`)
    const n = Math.min(Math.max(around, 0), 20)
    const rows = [
      ...statement(this.db, 'SELECT seq, at, source, role, text FROM history WHERE session = ? AND seq < ? ORDER BY seq DESC LIMIT ?').all(session, seq, n).reverse(),
      ...statement(this.db, 'SELECT seq, at, source, role, text FROM history WHERE session = ? AND seq >= ? ORDER BY seq LIMIT ?').all(session, seq, n + 1),
    ]
    // The index keeps ROW_MAX characters of a message; the one asked for comes whole from the log.
    const full = async (text: string) => {
      if (text.length < ROW_MAX) return text
      const events = await this.deps.read(session, 0)
      const event = events.find((e, i) => (Number.isInteger(e.seq) ? e.seq : i + 1) === seq)
      return event ? entryOf(event).text || text : text
    }
    return { entries: await Promise.all(rows.map(async row => {
      const text = String(row.text)
      return { ref: `${session}#${row.seq}`, seq: Number(row.seq), at: String(row.at), source: String(row.source), role: String(row.role),
        text: Number(row.seq) === seq ? await full(text) : text.length <= 2000 ? text : `${text.slice(0, 2000)}…` }
    })) }
  }

  /** What checkpoints listed under 已定 first after `since`, oldest first: for the idle tidy to keep as memories (ADR 0010 3.2). */
  /**
   * What the conversation settled, oldest first, `limit` at a time. Without `after` it starts where the last finished tidy
   * stopped reading (`commitSettled`); `after` is the `next` of the page before. `since` only narrows it.
   */
  async settled(since?: string, limit = 100, after?: string): Promise<{ items: { text: string; at: string }[]; next?: string }> {
    await this.sync()
    const match = after === undefined ? undefined : /^(.+)\|(\d+)$/.exec(after)
    if (after !== undefined && !match) throw new Error('after must be the next of a history_settled result')
    const mark = statement(this.db, 'SELECT at, row FROM settled_mark WHERE k = 1').get()
    const cursor = match ? { at: match[1]!, row: Number(match[2]) } : mark ? { at: String(mark.at), row: Number(mark.row) } : undefined
    const from = since ? iso(since, 'since') ?? '' : ''
    const rows = cursor
      ? statement(this.db, 'SELECT rowid, text, at FROM settled WHERE at > ? AND (at > ? OR (at = ? AND rowid > ?)) ORDER BY at, rowid LIMIT ?')
        .all(from, cursor.at, cursor.at, cursor.row, limit + 1)
      : statement(this.db, 'SELECT rowid, text, at FROM settled WHERE at > ? ORDER BY at, rowid LIMIT ?').all(from, limit + 1)
    const page = rows.slice(0, limit), last = page.at(-1)
    if (last) {
      const read = { at: String(last.at), row: Number(last.rowid) }
      const before = this.settledRead
      if (!before || read.at > before.at || (read.at === before.at && read.row > before.row)) this.settledRead = read
    }
    return { items: page.map(row => ({ text: String(row.text), at: String(row.at) })),
      ...rows.length > limit && last ? { next: `${String(last.at)}|${Number(last.rowid)}` } : {} }
  }
  /** A tidy starts: nothing of the settled facts read by it yet. */
  startSettled(): void { this.settledRead = undefined }
  /** A tidy ended: the next starts after what this one read; what it did not read comes again. */
  commitSettled(): void {
    const read = this.settledRead
    this.settledRead = undefined
    if (read) statement(this.db, 'INSERT INTO settled_mark (k, at, row) VALUES (1, ?, ?) ON CONFLICT(k) DO UPDATE SET at = excluded.at, row = excluded.row').run(read.at, read.row)
  }


  /** The diary, newest day first: days with a summary or with messages in the index, `days` of them at most. */
  diary(days = 60): DiaryDay[] {
    const byDay = new Map<string, DiaryDay>()
    for (const row of statement(this.db, 'SELECT day, count(*) AS n FROM history GROUP BY day ORDER BY day DESC LIMIT ?').all(days)) {
      byDay.set(String(row.day), { day: String(row.day), messages: Number(row.n) })
    }
    for (const row of statement(this.db, 'SELECT day, text FROM diary ORDER BY day DESC LIMIT ?').all(days)) {
      const day = String(row.day)
      byDay.set(day, { day, text: String(row.text), messages: byDay.get(day)?.messages ?? 0 })
    }
    return [...byDay.values()].sort((a, b) => b.day.localeCompare(a.day)).slice(0, days)
  }
}

/** A calendar day's span as ISO times: from its midnight to the next, where it was forgotten. */
export interface DayBounds { start: string; end: string }
/** `day`'s span on this machine's calendar. */
export function dayBounds(day: string): DayBounds {
  const [y, m, d] = day.split('-').map(Number)
  return { start: new Date(y!, m! - 1, d!).toISOString(), end: new Date(y!, m! - 1, d! + 1).toISOString() }
}
/** The span a forget mark or request carried (`start`, `end`), or undefined for this machine's. */
export function markBounds(data: { start?: unknown; end?: unknown }): DayBounds | undefined {
  if (typeof data.start !== 'string' || typeof data.end !== 'string') return undefined
  const start = Date.parse(data.start), end = Date.parse(data.end)
  if (Number.isNaN(start) || Number.isNaN(end) || end <= start) return undefined
  return { start: new Date(start).toISOString(), end: new Date(end).toISOString() }
}

/** A time the tools were given, as an ISO string; undefined stays undefined. */
function iso(value: string | undefined, name: string): string | undefined {
  if (value === undefined) return undefined
  const ms = Date.parse(value)
  if (Number.isNaN(ms)) throw new Error(`${name} must be an ISO 8601 time or date`)
  return new Date(ms).toISOString()
}

/** The entries of a summary's 已定 section, without their bullets; 「无」 is none. */
export function settledOf(summary: string): string[] {
  const section = /^##\s*已定\s*$([\s\S]*?)(?=^##\s|(?![\s\S]))/m.exec(summary)?.[1] ?? ''
  return section.split('\n').map(line => line.replace(/^\s*[-*]\s*/, '').trim()).filter(line => line && line !== '无')
}

/** What a log event says, for the index: who said it, its text and, for the person's messages, the channel. */
function entryOf(event: LogEvent): { role: string; text: string; source: string } {
  const data = event.data ?? {}
  if (event.type === 'user/message' && !data.command) {
    const text = textBlocks(data.content)
    return { role: '原话', text, source: TAG.exec(text)?.[1]?.trim() ?? 'main' }
  }
  if (event.type === 'assistant/message') return { role: '助手', text: textBlocks(data.message?.content), source: 'main' }
  if (event.type === 'tool/result') {
    const message = data.message ?? {}
    return { role: `工具 ${message.toolName ?? ''}`.trim(), text: textBlocks(message.modelContent ?? message.content), source: 'main' }
  }
  return { role: '', text: '', source: 'main' }
}

/** Up to 240 characters around the first term found, whole when short. */
function snippet(text: string, terms: readonly string[]): string {
  if (text.length <= 240) return text
  const lower = text.toLowerCase()
  const found = terms.map(term => lower.indexOf(term.toLowerCase())).filter(i => i >= 0)
  const at = found.length ? Math.min(...found) : 0
  const start = Math.max(0, Math.min(at - 80, text.length - 240))
  return `${start > 0 ? '…' : ''}${text.slice(start, start + 240)}${start + 240 < text.length ? '…' : ''}`
}
