/**
 * Daily tools of the daily-tools engine (Dovetail SPEC 3, point 4): an append-only memory, a to-do list, and schedules that
 * the host's timers fire without the model (HOST-INTERFACE.md `schedule.*`). All live in the engine's SQLite; the host holds
 * only a copy of the schedules, which the engine keeps in step through `schedule.sync`, `schedule.set` and `schedule.cancel`,
 * and, when it shows them, of the memories and to-dos (`memory.sync`, `todo.sync`).
 */
import type { DatabaseSync } from 'node:sqlite'
import { randomUUID } from 'node:crypto'
import { z } from 'zod'
import { tool, type Tool } from './tools/tool.ts'
import { statement } from './statements.ts'
import { dayBounds, localDay, matchAll, searchTerms, type BackfillProgress, type DayBounds, type DiaryDay, type HostCut, type Recall } from './recall.ts'

export interface ActorRef { source: string; id: string; name?: string }
export interface ChannelRef { source: string; thread: string; address: Record<string, string> }
export type ScheduleAction = { kind: 'notify'; text: string; channel?: ChannelRef } | { kind: 'trigger'; text: string; channel?: ChannelRef }
  /** The engine's own wake-up (a coding task waiting for CI): the host reminds nobody and makes no Trigger, only `schedule.fired`. */
  | { kind: 'wake'; text: string }
/** A schedule as the host interface carries it; `at` is its next occurrence. */
export interface Schedule { id: string; at: string; recurrence?: string; timezone: string; action: ScheduleAction; createdBy: ActorRef; note?: string }
/**
 * What the engine keeps beside the schedule: how many occurrences fired, for a recurrence with COUNT, and its first
 * occurrence `start`, whose time of day and calendar day the recurrence counts from.
 */
interface StoredSchedule extends Schedule { fired?: number; start?: string }
/**
 * A long-term fact (ADR 0010 3.1). `pinned` (常记) ones ride along at every step; `scope` is `global` or `workspace:<id>`, picked
 * only for that workspace's matters. An edit writes a new entry and forgets the old one; only `pinned` and `scope` change in place
 * (`updatedAt`).
 */
export interface MemoryEntry { id: string; at: string; label: string; text: string; by: string; pinned?: boolean; scope?: string; updatedAt?: string }
export interface MemoryOptions { pinned?: boolean; scope?: string }
/** The columns a memory is read with. */
const MEMORY_COLUMNS = 'id, at, label, text, by, pinned, scope, updated_at'
const LIVE = `kind = 'write' AND NOT EXISTS (SELECT 1 FROM memory f WHERE f.kind = 'forget' AND f.target = m.id)`
const memoryOf = (row: Record<string, unknown>): MemoryEntry => ({ id: String(row.id), at: String(row.at), label: String(row.label), text: String(row.text),
  by: String(row.by), pinned: Number(row.pinned) === 1, scope: row.scope ? String(row.scope) : 'global', updatedAt: String(row.updated_at ?? row.at) })
export const validScope = (scope: string) => scope === 'global' || /^workspace:[\w.:-]{1,120}$/.test(scope)
/** One change of a tidy (`memory_tidy`): memories merged into a new one, or one dropped; `from` holds what was there before. */
export type TidyItem = { id: string; kind: 'merge'; label: string; text: string; memory: string; from: Pick<MemoryEntry, 'id' | 'label' | 'text'>[] }
  | { id: string; kind: 'drop'; reason: string; from: Pick<MemoryEntry, 'id' | 'label' | 'text'>[] }
  | { id: string; kind: 'add'; label: string; text: string; memory: string; from: [] }
/** A skill the bot drafted from repeated requests, for the person to take or not (`skill_propose`). */
export interface SkillProposal { name: string; description: string; body: string; why: string }
/**
 * One entry of the person's profile: a standing working preference the bot learned (the host writes the live ones into the
 * personal context every personal workspace reads). `removedAt` is when it was taken out, by the model or the person.
 */
export interface ProfileItem { id: string; at: string; text: string; why: string; removedAt?: string; removedBy?: string }
/** A change of how the bot talks, drafted from the person's corrections, for them to take or not (`persona_propose`). */
export interface PersonaProposal { id: string; change: string; why: string }
/** A timed task drafted from something the person asks for at the same times, for them to take or not (`automation_propose`). */
export interface AutomationProposal { id: string; text: string; at: string; timezone: string; recurrence?: string; why: string }
/** A to-do: `due` is when it should be done by (ISO 8601), `doneAt` when it was done. */
export interface Todo { id: string; at: string; text: string; due?: string; note?: string; doneAt?: string; by: string }

/** The memory and schedule tables. */
export class DailyStore {
  constructor(private readonly db: DatabaseSync, private readonly now = () => new Date().toISOString()) {
    db.exec(`
      CREATE TABLE IF NOT EXISTS memory (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at TEXT NOT NULL,
        kind TEXT NOT NULL, label TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '', by TEXT NOT NULL, target TEXT);
      CREATE TABLE IF NOT EXISTS schedule (id TEXT PRIMARY KEY, value TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS todo (id TEXT PRIMARY KEY, value TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS profile (id TEXT PRIMARY KEY, value TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS memory_op (op TEXT PRIMARY KEY, id TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS forget_cut (message TEXT PRIMARY KEY, day TEXT NOT NULL, at TEXT NOT NULL);
    `)
    // The host's span of a forgotten day (`setForgetCut`): a table from before it had none.
    if (!statement(db, "SELECT 1 FROM pragma_table_info('forget_cut') WHERE name = 'span_start'").get()) {
      db.exec("ALTER TABLE forget_cut ADD COLUMN span_start TEXT NOT NULL DEFAULT ''; ALTER TABLE forget_cut ADD COLUMN span_end TEXT NOT NULL DEFAULT ''")
    }
    // ADR 0010 3.4: columns added, old rows read as not pinned, global, updated when written.
    const columns = new Set(statement(db, 'PRAGMA table_info(memory)').all().map(row => String(row.name)))
    if (!columns.has('pinned')) db.exec('ALTER TABLE memory ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0')
    if (!columns.has('scope')) db.exec("ALTER TABLE memory ADD COLUMN scope TEXT NOT NULL DEFAULT 'global'")
    if (!columns.has('updated_at')) db.exec('ALTER TABLE memory ADD COLUMN updated_at TEXT')
    // The full-text index of memories, kept by triggers whatever writes the table (the tools, a replay of the change stream).
    const indexed = statement(db, "SELECT 1 FROM sqlite_master WHERE name = 'memory_fts'").get() !== undefined
    db.exec(`
      CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(label, text, content='memory', content_rowid='seq', tokenize='trigram');
      CREATE TRIGGER IF NOT EXISTS memory_fts_ai AFTER INSERT ON memory BEGIN
        INSERT INTO memory_fts(rowid, label, text) VALUES (new.seq, new.label, new.text); END;
      CREATE TRIGGER IF NOT EXISTS memory_fts_ad AFTER DELETE ON memory BEGIN
        INSERT INTO memory_fts(memory_fts, rowid, label, text) VALUES ('delete', old.seq, old.label, old.text); END;
      CREATE TRIGGER IF NOT EXISTS memory_fts_au AFTER UPDATE OF label, text, seq ON memory BEGIN
        INSERT INTO memory_fts(memory_fts, rowid, label, text) VALUES ('delete', old.seq, old.label, old.text);
        INSERT INTO memory_fts(rowid, label, text) VALUES (new.seq, new.label, new.text); END;
    `)
    if (!indexed) db.exec("INSERT INTO memory_fts(memory_fts) VALUES ('rebuild')")
  }
  /** Appends a memory and returns it. */
  remember(label: string, text: string, by: string, options: MemoryOptions = {}): MemoryEntry {
    const at = this.now()
    const entry = { id: `mem-${randomUUID()}`, at, label, text, by, pinned: options.pinned === true, scope: options.scope ?? 'global', updatedAt: at }
    statement(this.db, "INSERT INTO memory (id, at, kind, label, text, by, pinned, scope, updated_at) VALUES (?, ?, 'write', ?, ?, ?, ?, ?, ?)")
      .run(entry.id, at, label, text, by, entry.pinned ? 1 : 0, entry.scope, at)
    return entry
  }
  /** The memory a host's creation `op` made, if it was made. */
  opMemory(op: string): string | undefined {
    const row = statement(this.db, 'SELECT id FROM memory_op WHERE op = ?').get(op)
    return row ? String(row.id) : undefined
  }
  /** Records the memory a host's creation `op` made (or what superseded it), so a retry finds it. */
  setOp(op: string, id: string): void {
    statement(this.db, 'INSERT INTO memory_op (op, id) VALUES (?, ?) ON CONFLICT(op) DO UPDATE SET id = excluded.id').run(op, id)
  }
  /** The cutoff of the host 「忘掉这一天」 whose `/forget` prompt the main Session logged as `message`. */
  forgetCut(message: string): HostCut | undefined {
    const row = statement(this.db, 'SELECT day, at, span_start, span_end FROM forget_cut WHERE message = ?').get(message)
    if (!row) return undefined
    const bounds = row.span_start && row.span_end ? { start: String(row.span_start), end: String(row.span_end) } : undefined
    return { day: String(row.day), at: String(row.at), ...bounds ? { bounds } : {} }
  }
  /** Records it, under the id the Session logs (a runtime may rewrite the prompt's id). */
  setForgetCut(message: string, day: string, at: string, bounds?: DayBounds): void {
    statement(this.db, `INSERT INTO forget_cut (message, day, at, span_start, span_end) VALUES (?, ?, ?, ?, ?) ON CONFLICT(message)
      DO UPDATE SET day = excluded.day, at = excluded.at, span_start = excluded.span_start, span_end = excluded.span_end`)
      .run(message, day, at, bounds?.start ?? '', bounds?.end ?? '')
  }
  /** Changes a live memory's `pinned` or `scope` in place; false when there is none. */
  setFlags(id: string, options: MemoryOptions): boolean {
    const memory = this.live(id)
    if (!memory) return false
    statement(this.db, 'UPDATE memory SET pinned = ?, scope = ?, updated_at = ? WHERE id = ?')
      .run((options.pinned ?? memory.pinned) ? 1 : 0, options.scope ?? memory.scope ?? 'global', this.now(), id)
    return true
  }
  /** Appends a forget record for `id`; returns false when no live memory has that id. */
  forget(id: string, reason: string, by: string): boolean {
    const live = statement(this.db, `SELECT 1 FROM memory m WHERE id = ? AND kind = 'write'
      AND NOT EXISTS (SELECT 1 FROM memory f WHERE f.kind = 'forget' AND f.target = m.id)`).get(id)
    if (!live) return false
    statement(this.db, "INSERT INTO memory (id, at, kind, text, by, target) VALUES (?, ?, 'forget', ?, ?, ?)").run(`forget-${randomUUID()}`, this.now(), reason, by, id)
    return true
  }
  /**
   * Live memories. Without `query`, newest first. With it, every term must match: terms of three characters or more through
   * the full-text index, best match first, shorter ones (「周三」「张三」) as substrings of the label or text. `offset` skips that many.
   */
  memories(query?: string, limit = 50, offset = 0): MemoryEntry[] {
    const { long, short } = searchTerms(query ?? '')
    const where = [LIVE.replace(/kind =/, 'm.kind =')]
    const params: (string | number)[] = []
    for (const term of short) { where.push("instr(lower(m.label || ' ' || m.text), lower(?)) > 0"); params.push(term) }
    const rows = long.length
      ? statement(this.db, `SELECT ${MEMORY_COLUMNS.split(', ').map(c => `m.${c}`).join(', ')} FROM memory_fts JOIN memory m ON m.seq = memory_fts.rowid
          WHERE memory_fts MATCH ? AND ${where.join(' AND ')} ORDER BY bm25(memory_fts), m.seq DESC LIMIT ? OFFSET ?`).all(matchAll(long), ...params, limit, offset)
      : statement(this.db, `SELECT ${MEMORY_COLUMNS} FROM memory m WHERE ${where.join(' AND ')} ORDER BY seq DESC LIMIT ? OFFSET ?`).all(...params, limit, offset)
    return rows.map(memoryOf)
  }
  /** Live pinned memories, oldest first. */
  pinned(): MemoryEntry[] {
    return statement(this.db, `SELECT ${MEMORY_COLUMNS} FROM memory m WHERE ${LIVE} AND pinned = 1 ORDER BY seq`).all().map(memoryOf)
  }
  live(id: string): MemoryEntry | undefined {
    const row = statement(this.db, `SELECT ${MEMORY_COLUMNS} FROM memory m WHERE id = ? AND ${LIVE}`).get(id)
    return row ? memoryOf(row) : undefined
  }
  /**
   * Merges and drops memories as one tidy; each item's writes and forgets are recorded by `tidy:<item id>`, so `untidy` can undo
   * it. Every id must be a live memory named once, or nothing changes.
   */
  tidy(merges: { ids: string[]; label: string; text: string }[], drops: { id: string; reason: string }[], adds: { label: string; text: string }[] = []): TidyItem[] {
    const named = [...merges.flatMap(merge => merge.ids), ...drops.map(drop => drop.id)]
    const twice = named.find((id, index) => named.indexOf(id) !== index)
    if (twice) throw new Error(`${twice} is named twice`)
    const before = new Map(named.map(id => [id, this.live(id)]))
    const gone = named.filter(id => !before.get(id))
    if (gone.length) throw new Error(`No live memory ${gone.join(', ')}; read the memories again`)
    // A merge keeps 常记 when any of its memories had it, and only merges memories of one scope: a workspace fact must not
    // become global by being tidied.
    const scopes = merges.map(merge => [...new Set(merge.ids.map(id => before.get(id)!.scope ?? 'global'))])
    const mixed = scopes.findIndex(list => list.length > 1)
    if (mixed >= 0) throw new Error(`${merges[mixed]!.ids.join(', ')} are of different scopes (${scopes[mixed]!.join(', ')}); merge only memories of one scope`)
    const from = (ids: string[]) => ids.map(id => { const { label, text } = before.get(id)!; return { id, label, text } })
    const items: TidyItem[] = []
    for (const [index, merge] of merges.entries()) {
      const id = `tidy-${randomUUID()}`
      const memory = this.remember(merge.label, merge.text, `tidy:${id}`,
        { pinned: merge.ids.some(old => before.get(old)!.pinned), scope: scopes[index]![0] })
      for (const old of merge.ids) this.forget(old, `Merged into ${memory.id}`, `tidy:${id}`)
      items.push({ id, kind: 'merge', label: merge.label, text: merge.text, memory: memory.id, from: from(merge.ids) })
    }
    for (const drop of drops) {
      const id = `tidy-${randomUUID()}`
      this.forget(drop.id, drop.reason, `tidy:${id}`)
      items.push({ id, kind: 'drop', reason: drop.reason, from: from([drop.id]) })
    }
    // A fact settled in the conversation (a checkpoint's 已定) becomes a memory the person can undo like any tidy change.
    for (const add of adds) {
      const id = `tidy-${randomUUID()}`
      const memory = this.remember(add.label, add.text, `tidy:${id}`)
      items.push({ id, kind: 'add', label: add.label, text: add.text, memory: memory.id, from: [] })
    }
    return items
  }
  /** Undoes one tidy item: what it forgot is back, what it wrote is forgotten. Returns false when there was nothing to undo. */
  untidy(item: string, by: string): boolean {
    const by_ = `tidy:${item}`
    const restored = Number(statement(this.db, "DELETE FROM memory WHERE kind = 'forget' AND by = ?").run(by_).changes)
    const written = statement(this.db, "SELECT id FROM memory WHERE kind = 'write' AND by = ?").all(by_).map(row => String(row.id))
    let forgotten = 0
    const reason = `Undid tidy ${item}`
    for (const id of written) {
      if (this.forget(id, reason, by)) { forgotten++; continue }
      // Already forgotten, by a later tidy that merged it again: a forget of this undo's own keeps it gone once that tidy is
      // undone too. An undo of this item that came before, either way, wrote its forget already: a repeated undo writes none.
      const own = `untidy:${item}`
      if (statement(this.db, "SELECT 1 FROM memory WHERE kind = 'forget' AND target = ? AND (by = ? OR text = ?)").get(id, own, reason)) continue
      statement(this.db, "INSERT INTO memory (id, at, kind, text, by, target) VALUES (?, ?, 'forget', ?, ?, ?)").run(`forget-${randomUUID()}`, this.now(), reason, own, id)
      forgotten++
    }
    return restored + forgotten > 0
  }
  schedule(id: string): StoredSchedule | undefined {
    const row = statement(this.db, 'SELECT value FROM schedule WHERE id = ?').get(id)
    return row ? JSON.parse(String(row.value)) as StoredSchedule : undefined
  }
  schedules(): StoredSchedule[] {
    return statement(this.db, 'SELECT value FROM schedule ORDER BY value ->> \'$.at\', id').all().map(row => JSON.parse(String(row.value)) as StoredSchedule)
  }
  saveSchedule(schedule: StoredSchedule): void {
    statement(this.db, 'INSERT INTO schedule (id, value) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET value = excluded.value').run(schedule.id, JSON.stringify(schedule))
  }
  deleteSchedule(id: string): boolean { return Number(statement(this.db, 'DELETE FROM schedule WHERE id = ?').run(id).changes) > 0 }
  todo(id: string): Todo | undefined {
    const row = statement(this.db, 'SELECT value FROM todo WHERE id = ?').get(id)
    return row ? JSON.parse(String(row.value)) as Todo : undefined
  }
  /** Open to-dos by due time (those without one last, oldest first), then, with `doneSince`, those done since then, newest first. */
  todos(doneSince?: string): Todo[] {
    const all = statement(this.db, 'SELECT value FROM todo').all().map(row => JSON.parse(String(row.value)) as Todo)
    const open = all.filter(todo => !todo.doneAt).sort((a, b) => (a.due ?? '\uffff').localeCompare(b.due ?? '\uffff') || a.at.localeCompare(b.at))
    const done = doneSince === undefined ? [] : all.filter(todo => todo.doneAt && todo.doneAt >= doneSince).sort((a, b) => b.doneAt!.localeCompare(a.doneAt!))
    return [...open, ...done]
  }
  saveTodo(todo: Todo): void {
    statement(this.db, 'INSERT INTO todo (id, value) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET value = excluded.value').run(todo.id, JSON.stringify(todo))
  }
  deleteTodo(id: string): boolean { return Number(statement(this.db, 'DELETE FROM todo WHERE id = ?').run(id).changes) > 0 }
  /** Profile entries, oldest first; those removed before `removedSince` are left out (and those removed at all without it). */
  profile(removedSince?: string): ProfileItem[] {
    return statement(this.db, "SELECT value FROM profile ORDER BY value ->> '$.at', id").all()
      .map(row => JSON.parse(String(row.value)) as ProfileItem)
      .filter(item => !item.removedAt || (removedSince !== undefined && item.removedAt >= removedSince))
  }
  profileItem(id: string): ProfileItem | undefined {
    const row = statement(this.db, 'SELECT value FROM profile WHERE id = ?').get(id)
    return row ? JSON.parse(String(row.value)) as ProfileItem : undefined
  }
  saveProfileItem(item: ProfileItem): void {
    statement(this.db, 'INSERT INTO profile (id, value) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET value = excluded.value').run(item.id, JSON.stringify(item))
  }
  /** Forgets entries removed before `before`: past the time the person can still bring them back. */
  pruneProfile(before: string): void {
    statement(this.db, "DELETE FROM profile WHERE value ->> '$.removedAt' IS NOT NULL AND value ->> '$.removedAt' < ?").run(before)
  }
}
/** The host interface without the fields the engine keeps for itself. */
export const wire = ({ fired: _fired, start: _start, ...schedule }: StoredSchedule): Schedule => schedule

const WEEKDAYS = ['SU', 'MO', 'TU', 'WE', 'TH', 'FR', 'SA'] as const
/**
 * The RFC 5545 RRULE subset of the host interface: FREQ=DAILY|WEEKLY|MONTHLY, INTERVAL, BYDAY, UNTIL, COUNT. An UNTIL with a
 * time is the instant `until`; one with only a date is `untilDay` (YYYYMMDD), that day in the schedule's time zone, included.
 */
export interface Rule { freq: 'DAILY' | 'WEEKLY' | 'MONTHLY'; interval: number; byDay?: number[]; until?: number; untilDay?: number; count?: number }
export function parseRule(text: string): Rule {
  const parts = new Map(text.replace(/^RRULE:/i, '').split(';').filter(Boolean).map(part => {
    const [name, value = ''] = part.split('=')
    return [name!.toUpperCase(), value.toUpperCase()] as const
  }))
  const unknown = [...parts.keys()].filter(name => !['FREQ', 'INTERVAL', 'BYDAY', 'UNTIL', 'COUNT'].includes(name))
  if (unknown.length) throw new Error(`Unsupported recurrence part ${unknown.join(', ')}; use FREQ, INTERVAL, BYDAY, UNTIL and COUNT`)
  const freq = parts.get('FREQ')
  if (freq !== 'DAILY' && freq !== 'WEEKLY' && freq !== 'MONTHLY') throw new Error('Recurrence FREQ must be DAILY, WEEKLY or MONTHLY')
  const interval = Number(parts.get('INTERVAL') ?? 1)
  if (!Number.isInteger(interval) || interval < 1) throw new Error('Recurrence INTERVAL must be a positive integer')
  const rule: Rule = { freq, interval }
  const byDay = parts.get('BYDAY')
  if (byDay) {
    if (freq !== 'WEEKLY') throw new Error('Recurrence BYDAY is supported with FREQ=WEEKLY only')
    rule.byDay = byDay.split(',').map(day => {
      const index = WEEKDAYS.indexOf(day as typeof WEEKDAYS[number])
      if (index < 0) throw new Error(`Recurrence BYDAY has an unknown day ${day}`)
      return index
    })
  }
  const until = parts.get('UNTIL')
  if (until) {
    const error = 'Recurrence UNTIL must be a date such as 20261231 or 20261231T235959Z'
    // Only a date: the schedule has a time zone, so the day is a day of its calendar (RFC 5545 counts a DATE UNTIL inclusively).
    const date = /^(\d{4})-?(\d{2})-?(\d{2})$/.exec(until)
    if (date) {
      const day = new Date(Date.UTC(+date[1]!, +date[2]! - 1, +date[3]!))
      if (Number.isNaN(day.getTime())) throw new Error(error)
      rule.untilDay = dayNumber(day.getUTCFullYear(), day.getUTCMonth() + 1, day.getUTCDate())
    } else {
      const match = /^(\d{4})(\d{2})(\d{2})T(\d{2})(\d{2})(\d{2})Z?$/.exec(until)
      const at = match ? Date.UTC(+match[1]!, +match[2]! - 1, +match[3]!, +match[4]!, +match[5]!, +match[6]!) : Date.parse(until)
      if (Number.isNaN(at)) throw new Error(error)
      rule.until = at
    }
  }
  const count = parts.get('COUNT')
  if (count !== undefined) {
    rule.count = Number(count)
    if (!Number.isInteger(rule.count) || rule.count < 1) throw new Error('Recurrence COUNT must be a positive integer')
  }
  return rule
}

/** Wall-clock fields of `ms` in `timezone`. */
function wall(ms: number, timezone: string) {
  const parts = Object.fromEntries(new Intl.DateTimeFormat('en-US', { timeZone: timezone, hourCycle: 'h23', year: 'numeric', month: 'numeric',
    day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' }).formatToParts(ms).map(part => [part.type, Number(part.value)]))
  return { year: parts.year!, month: parts.month!, day: parts.day!, hour: parts.hour!, minute: parts.minute!, second: parts.second! }
}
/**
 * The instant whose wall clock in `timezone` reads the given fields. A time skipped by a clock change moves forward (by the
 * offset in force before it); a time that occurs twice is its earlier instant.
 */
function instant(fields: { year: number; month: number; day: number; hour: number; minute: number; second: number }, timezone: string): number {
  const target = Date.UTC(fields.year, fields.month - 1, fields.day, fields.hour, fields.minute, fields.second)
  const offsetAt = (ms: number) => { const seen = wall(ms, timezone); return Date.UTC(seen.year, seen.month - 1, seen.day, seen.hour, seen.minute, seen.second) - ms }
  const before = target - offsetAt(target - 86_400_000), after = target - offsetAt(target + 86_400_000)
  const reads = (ms: number) => { const seen = wall(ms, timezone); return (Object.keys(fields) as (keyof typeof fields)[]).every(name => seen[name] === fields[name]) }
  const valid = [before, after].filter(reads)
  return valid.length ? Math.min(...valid) : before
}
const daysIn = (year: number, month: number) => new Date(Date.UTC(year, month, 0)).getUTCDate()
/** A calendar day as a number that orders as the days do: 20261231. */
const dayNumber = (year: number, month: number, day: number) => year * 10_000 + month * 100 + day
const DAY_MS = 86_400_000
/** The last day an occurrence may fall on: RFC 5545 dates have four-digit years, and a later one never comes. */
const LAST_DAY = Date.UTC(9999, 11, 31)

/**
 * The occurrence after `from` (an occurrence of the schedule) under its recurrence, at the same wall-clock time in its
 * time zone, or undefined when the recurrence ends (UNTIL passed, or COUNT occurrences fired including this one).
 */
export function nextOccurrence(schedule: Pick<StoredSchedule, 'at' | 'recurrence' | 'timezone' | 'fired'>, from: string, start = schedule.at): string | undefined {
  if (!schedule.recurrence) return undefined
  const rule = parseRule(schedule.recurrence)
  if (rule.count !== undefined && (schedule.fired ?? 0) + 1 >= rule.count) return undefined
  const after = Date.parse(from)
  const base = wall(after, schedule.timezone)
  // The time of day is the first occurrence's, so one moved forward by a clock change does not move the rest.
  const first = wall(Date.parse(start), schedule.timezone)
  const time = { hour: first.hour, minute: first.minute, second: first.second }
  /** The calendar day `ms` (UTC midnight of a day of the schedule's calendar) at the time of day; undefined past the last day. */
  const at = (ms: number) => {
    if (!(ms <= LAST_DAY)) return undefined
    const day = new Date(ms)
    const fields = { year: day.getUTCFullYear(), month: day.getUTCMonth() + 1, day: day.getUTCDate() }
    return { ms: instant({ ...fields, ...time }, schedule.timezone), day: dayNumber(fields.year, fields.month, fields.day) }
  }
  const baseDay = Date.UTC(base.year, base.month - 1, base.day), firstDay = Date.UTC(first.year, first.month - 1, first.day)
  let next: { ms: number; day: number } | undefined
  if (rule.freq === 'DAILY') {
    // Every INTERVAL days counted from the first occurrence's day, so a day a clock change skips whole does not move the rest:
    // the first such day whose occurrence comes after `from`.
    const k0 = Math.floor((baseDay - firstDay) / DAY_MS / rule.interval)
    for (let k = k0; k <= k0 + 3 && next === undefined; k++) {
      const candidate = at(firstDay + k * rule.interval * DAY_MS)
      if (!candidate) break
      if (candidate.ms > after) next = candidate
    }
  } else if (rule.freq === 'WEEKLY') {
    // Weeks start on Monday and count from the week of the first occurrence, so INTERVAL skips whole weeks.
    const weekday = (ms: number) => (new Date(ms).getUTCDay() + 6) % 7
    const days = [...new Set(rule.byDay ?? [new Date(baseDay).getUTCDay()])].map(day => (day + 6) % 7).sort((a, b) => a - b)
    const monday = baseDay - weekday(baseDay) * DAY_MS
    const week = Math.round((monday - (firstDay - weekday(firstDay) * DAY_MS)) / (7 * DAY_MS))
    // The rest of this week when it is one of the schedule's, else the first of its days in its next week.
    const later = ((week % rule.interval) + rule.interval) % rule.interval === 0 ? days.find(day => day > weekday(baseDay)) : undefined
    next = later !== undefined ? at(monday + later * DAY_MS)
      : at(monday + ((Math.floor(week / rule.interval) + 1) * rule.interval - week) * 7 * DAY_MS + days[0]! * DAY_MS)
  } else {
    // A month without the day (such as the 31st) is skipped, as RFC 5545 does.
    const day = first.day
    for (let step = 1; step <= 48 && next === undefined; step++) {
      const month = base.month - 1 + rule.interval * step
      const year = base.year + Math.floor(month / 12), m = (month % 12) + 1
      if (!(Date.UTC(year, m - 1, 1) <= LAST_DAY)) break
      if (day <= daysIn(year, m)) next = at(Date.UTC(year, m - 1, day))
    }
  }
  if (next === undefined || (rule.until !== undefined && next.ms > rule.until) || (rule.untilDay !== undefined && next.day > rule.untilDay)) return undefined
  return new Date(next.ms).toISOString()
}

/** The host end the schedule tools need: present while a host that declared `schedule` is attached. */
export interface ScheduleLink { request(method: string, params: unknown): Promise<any>; notify(method: string, params: unknown): void }

/**
 * How many memories `memory.sync` carries, newest first: all of them in practice, so the host's page can search and export
 * every memory; the page itself shows the newest few unless searched.
 */
/** At most this many characters of one memory go into the runtime context. */
const LINE_CHARS = 300
export const MEMORY_SYNC_LIMIT = 5000
/** How many days of the diary `diary.sync` carries: a year, for the page and its export. */
export const DIARY_SYNC_DAYS = 366
/** How many to-dos `todo.sync` carries: the open ones first, then those done in the last week. */
export const TODO_SYNC_LIMIT = 200
/** At most this many profile entries are live: the profile is read in every personal session and must stay short. */
export const PROFILE_LIMIT = 60
const WEEK_MS = 7 * 86_400_000

/** Memory and schedules of the engine, and their part of the host interface. */
export class Daily {
  private link?: ScheduleLink
  /** The host that shows memories (capability `memory`): it gets the live set again after every change. */
  private memoryLink?: ScheduleLink
  /** The host that shows to-dos (capability `todo`): it gets them again after every change. */
  private todoLink?: ScheduleLink
  /** The host that keeps a record of tidies and shows skill proposals (capability `tidy`). */
  private tidyLink?: ScheduleLink
  /** The host that writes the profile into the personal context and shows persona and automation proposals (capability `learn`). */
  private learnLink?: ScheduleLink
  /**
   * How the person wants the bot to come across (its name, tone, length of answers), in their words; the host keeps it and
   * sends it at the handshake (`persona`) and on every change (`persona.set`). The main Session's prompt ends with it.
   */
  persona = ''
  /** Schedule changes run one at a time, so a firing never interleaves with a cancel or create waiting on the host. */
  private queue: Promise<unknown> = Promise.resolve()
  constructor(readonly store: DailyStore, private readonly atomic: <T>(work: () => T) => T) {}
  private serial<T>(work: () => Promise<T>): Promise<T> {
    const run = this.queue.then(work, work)
    this.queue = run.catch(() => {})
    return run
  }
  /** Use `link` for schedules until the returned function is called; sends the host the full set first (`schedule.sync`). */
  attach(link: ScheduleLink): () => void {
    this.link = link
    link.notify('schedule.sync', { schedules: this.store.schedules().map(wire) })
    return () => { if (this.link === link) this.link = undefined }
  }
  /** Sends the host its copies again after replicated rows of `tables` arrived (they changed without the tools). */
  resync(tables: ReadonlySet<string>): void {
    if (tables.has('schedule')) this.link?.notify('schedule.sync', { schedules: this.store.schedules().map(wire) })
    if (tables.has('memory')) this.memoryChanged()
    if (tables.has('todo')) this.todoChanged()
  }
  /** Shows memories through `link` until the returned function is called; sends the live set first (`memory.sync`). */
  attachMemory(link: ScheduleLink): () => void {
    this.memoryLink = link
    this.memoryChanged()
    // The diary from the index as it is, then again once the index has read what the log gained while the engine was away.
    this.diaryChanged()
    void this.recall?.sync().then(() => { if (this.memoryLink === link) this.diaryChanged() }, () => {})
    return () => { if (this.memoryLink === link) this.memoryLink = undefined }
  }
  /** Sends the host the live memories, when it shows them: every pinned one, then the newest up to `MEMORY_SYNC_LIMIT`. */
  memoryChanged(): void {
    const pinned = this.store.pinned()
    const rest = this.store.memories(undefined, MEMORY_SYNC_LIMIT + pinned.length).filter(memory => !memory.pinned).slice(0, MEMORY_SYNC_LIMIT)
    const memories = [...pinned.toReversed(), ...rest].map(({ id, at, label, text, pinned: p, scope, by }) => ({ id, at, label, text, pinned: p === true, scope, by }))
    this.memoryLink?.notify('memory.sync', { memories })
  }
  /**
   * Everything the host's 「导出」 writes, uncapped (the syncs stop at `MEMORY_SYNC_LIMIT` and `DIARY_SYNC_DAYS`): every live
   * memory, pinned first, then newest first, and every diary day.
   */
  exportAll(): { memories: { id: string; at: string; label: string; text: string; pinned: boolean; scope?: string; by: string }[]; days: DiaryDay[] } {
    const all = this.store.memories(undefined, Number.MAX_SAFE_INTEGER)
    const memories = [...all.filter(m => m.pinned), ...all.filter(m => !m.pinned)]
      .map(({ id, at, label, text, pinned, scope, by }) => ({ id, at, label, text, pinned: pinned === true, scope, by }))
    return { memories, days: this.recall?.diary(Number.MAX_SAFE_INTEGER) ?? [] }
  }
  /** The 往事 layer: the history index and diary (`Recall`); absent where the engine reads no Session logs. */
  recall?: Recall
  /** Sends the host the diary (`diary.sync`), when it shows memories. */
  diaryChanged(): void {
    if (this.recall) this.memoryLink?.notify('diary.sync', { days: this.recall.diary(DIARY_SYNC_DAYS) })
  }
  /** Tells the host how far the main Session's first run got (`backfill.progress`, ADR 0010 I5), when it shows memories. */
  backfillChanged(progress: BackfillProgress): void {
    this.memoryLink?.notify('backfill.progress', progress)
  }
  remember(label: string, text: string, by: string, options: MemoryOptions = {}): MemoryEntry {
    if (options.scope !== undefined && !validScope(options.scope)) throw new Error('scope must be global or workspace:<id>')
    const entry = this.store.remember(label, text, by, options)
    this.memoryChanged()
    return entry
  }
  /**
   * Writes `entry` over memory `supersedes`, which is then forgotten; both or neither. Without `supersedes` it only writes.
   * Returns undefined when `supersedes` names no live memory.
   */
  supersede(supersedes: string, label: string, text: string, by: string, options: MemoryOptions = {}): MemoryEntry | undefined {
    if (options.scope !== undefined && !validScope(options.scope)) throw new Error('scope must be global or workspace:<id>')
    const entry = this.atomic(() => {
      const old = this.store.live(supersedes)
      if (!old) return undefined
      // An update keeps what the caller does not change: 常记 and scope.
      const written = this.store.remember(label, text, by, { pinned: options.pinned ?? old.pinned, scope: options.scope ?? old.scope })
      this.store.forget(supersedes, `Superseded by ${written.id}`, by)
      return written
    })
    if (entry) this.memoryChanged()
    return entry
  }
  /**
   * The person changed a memory on the host's page (`memory.edit`): without `id` a new one; with it, a new label or text is a
   * new entry that supersedes the old (as a tidy's merge), and only `pinned` or `scope` change in place. A new one may carry the
   * host's `op`, an edit too: sent again (the answer was lost, or the person changed it while queued), it changes what that op
   * wrote last instead of adding another or missing the memory it superseded.
   */
  edit(change: { id?: string; op?: string; label?: string; text?: string; pinned?: boolean; scope?: string }, by: string): MemoryEntry | undefined {
    if (change.scope !== undefined && !validScope(change.scope)) throw new Error('scope must be global or workspace:<id>')
    // One transaction with the op's mapping: a stop between them would leave a retry pointing at the superseded memory.
    return this.atomic(() => this.editNow(change, by))
  }
  private editNow(change: { id?: string; op?: string; label?: string; text?: string; pinned?: boolean; scope?: string }, by: string): MemoryEntry | undefined {
    const op = change.op
    const made = op === undefined ? undefined : this.store.opMemory(op)
    if (op !== undefined && made !== undefined) {
      // Sent again (the answer was lost, or it changed while queued): it applies to what this op wrote last.
      const entry = this.editNow({ ...change, op: undefined, id: made }, by)
      if (entry && entry.id !== made) this.store.setOp(op, entry.id)
      return entry
    }
    if (change.id === undefined) {
      if (!change.label?.trim() || !change.text?.trim()) throw new Error('A new memory needs label and text')
      const label = change.label.trim().slice(0, 80), text = change.text.trim().slice(0, 2000)
      const entry = this.atomic(() => {
        const written = this.store.remember(label, text, by, { pinned: change.pinned, scope: change.scope })
        if (op !== undefined) this.store.setOp(op, written.id)
        return written
      })
      this.memoryChanged()
      return entry
    }
    const old = this.store.live(change.id)
    if (!old) return undefined
    const label = change.label?.trim() || old.label, text = change.text?.trim() || old.text
    const options = { pinned: change.pinned ?? old.pinned, scope: change.scope ?? old.scope }
    let entry: MemoryEntry | undefined
    if (label !== old.label || text !== old.text) entry = this.supersede(old.id, label.slice(0, 80), text.slice(0, 2000), by, options)
    else {
      this.store.setFlags(old.id, options)
      this.memoryChanged()
      entry = this.store.live(old.id)
    }
    if (op !== undefined && entry) this.store.setOp(op, entry.id)
    return entry
  }
  /**
   * 「忘掉这一天」(ADR 0010 3.3): memories written that day are forgotten, the day leaves the history index and the diary. The
   * main Session's own context is the caller's to clear (`/forget`). `at` is when the person asked. Returns how many memories
   * were forgotten.
   */
  forgetDay(day: string, by: string, at = new Date().toISOString(), bounds: DayBounds = dayBounds(day)): number {
    const forgotten = this.atomic(() => {
      let n = 0
      // As of `at`, when the person asked: one written that day after it (the host was offline meanwhile) stays.
      for (const memory of this.store.memories(undefined, 100_000)) {
        const time = new Date(memory.at).toISOString()
        if (time >= bounds.start && time < bounds.end && time <= at && this.store.forget(memory.id, `Forgot the day ${day}`, by)) n++
      }
      this.recall?.forgetDay(day, at, bounds)
      return n
    })
    this.memoryChanged()
    this.diaryChanged()
    return forgotten
  }
  /**
   * What the main Session sees beside its history at every step (ADR 0010 3.1): every pinned memory, the live ones most related
   * to `text` (within about 2K tokens together), and 今天 — today's and tomorrow's schedules, to-dos overdue or due today
   * (within about 1K tokens). Empty only when there is none of it.
   */
  context(text: string, now = new Date()): string {
    const tokens = (s: string) => Math.ceil(Buffer.byteLength(s, 'utf8') / 3)
    // A long memory is cut, so one of them cannot take the whole budget; memory_read has it whole.
    const clipped = (text: string) => { const flat = text.replace(/\s+/g, ' '); return flat.length > LINE_CHARS ? `${flat.slice(0, LINE_CHARS)}…` : flat }
    const line = (memory: MemoryEntry) => `- ${memory.label}：${clipped(memory.text)}（记于 ${localDay(memory.at).slice(5)}）`
    const sections: string[] = []
    let budget = 2000
    const pinned: string[] = []
    const inScope = (memory: MemoryEntry) => !memory.scope || memory.scope === 'global' || text.includes(memory.scope.slice('workspace:'.length))
    for (const memory of this.store.pinned().filter(inScope)) {
      const l = line(memory)
      // One that does not fit is skipped, not the end: shorter ones after it may.
      if (tokens(l) > budget) continue
      budget -= tokens(l); pinned.push(l)
    }
    if (pinned.length) sections.push(`## 常记\n${pinned.join('\n')}`)
    const related: string[] = []
    for (const memory of relatedMemories(this.store.memories(undefined, 2000).filter(m => !m.pinned && inScope(m)), text)) {
      const l = line(memory)
      // One that does not fit is skipped, not the end: shorter ones after it may.
      if (tokens(l) > budget) continue
      budget -= tokens(l); related.push(l)
    }
    if (related.length) sections.push(`## 可能相关的记忆\n${related.join('\n')}`)
    // Tomorrow by the calendar, not 24 hours on: a daylight saving change makes a day 23 or 25 hours.
    const today = localDay(now), tomorrow = localDay(new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 12).getTime())
    const clock = (at: string) => { const d = new Date(at); return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}` }
    const items: string[] = []
    for (const schedule of this.store.schedules()) {
      const day = localDay(schedule.at)
      if (schedule.action.kind === 'wake' || (day !== today && day !== tomorrow)) continue
      items.push(`- ${day === today ? '今天' : '明天'} ${clock(schedule.at)} ${schedule.action.kind === 'notify' ? '提醒' : '定时任务'}：${(schedule.note || schedule.action.text).replace(/\s+/g, ' ').slice(0, 120)}`)
    }
    for (const todo of this.store.todos()) {
      if (!todo.due) continue
      const overdue = Date.parse(todo.due) < now.getTime()
      if (!overdue && localDay(todo.due) !== today) continue
      items.push(`- 待办${overdue ? '（已过期）' : ''}：${todo.text.replace(/\s+/g, ' ').slice(0, 120)}（${overdue ? `${localDay(todo.due).slice(5)} ` : ''}${clock(todo.due)} 前）`)
    }
    const weekday = '日一二三四五六'[now.getDay()]
    const head = `## 今天 ${today} 周${weekday} ${clock(now.toISOString())}`
    let room = 1000 - tokens(head)
    const shown = items.filter(item => (room -= tokens(item)) >= 0)
    sections.push([head, ...shown, ...shown.length < items.length ? [`- 还有 ${items.length - shown.length} 项，用 schedule_list / todo_list 看`] : []].join('\n'))
    return ['# 你记得的事和今天的安排', '（来自你的记忆库，每一步都会更新；更早的对话用 history_search 查，更多记忆用 memory_read 查）', ...sections].join('\n\n')
  }
  forget(id: string, reason: string, by: string): boolean {
    const forgotten = this.store.forget(id, reason, by)
    if (forgotten) this.memoryChanged()
    return forgotten
  }
  /** Tells `link` of tidies and skill proposals until the returned function is called. */
  attachTidy(link: ScheduleLink): () => void {
    this.tidyLink = link
    return () => { if (this.tidyLink === link) this.tidyLink = undefined }
  }
  /** Merges and drops memories in one go; the host gets the record (`memory.tidied`) to show and undo. */
  tidy(merges: { ids: string[]; label: string; text: string }[], drops: { id: string; reason: string }[], adds: { label: string; text: string }[] = []): TidyItem[] {
    const items = this.atomic(() => this.store.tidy(merges, drops, adds))
    if (items.length) {
      this.memoryChanged()
      this.tidyLink?.notify('memory.tidied', { items })
    }
    return items
  }
  untidy(item: string, by: string): boolean {
    const undone = this.atomic(() => this.store.untidy(item, by))
    if (undone) this.memoryChanged()
    return undone
  }
  /** Shows the person a drafted skill (`skill.proposed`); they take it or not in the host. */
  proposeSkill(proposal: SkillProposal): void {
    if (!this.tidyLink) throw new Error('Skill proposals need a host that shows them (capability tidy), and none is attached')
    this.tidyLink.notify('skill.proposed', proposal)
  }
  /** Learns through `link` until the returned function is called; sends the profile first (`profile.sync`). */
  attachLearn(link: ScheduleLink): () => void {
    this.learnLink = link
    this.profileChanged()
    return () => { if (this.learnLink === link) this.learnLink = undefined }
  }
  private learning(what: string): ScheduleLink {
    if (!this.learnLink) throw new Error(`${what} needs a host that learns (capability learn), and none is attached`)
    return this.learnLink
  }
  /** The live entries and those removed in the last week, which the person can still bring back. */
  profile(): ProfileItem[] {
    const since = new Date(Date.now() - WEEK_MS).toISOString()
    this.store.pruneProfile(since)
    return this.store.profile(since)
  }
  profileChanged(): void { this.learnLink?.notify('profile.sync', { items: this.profile() }) }
  /**
   * Adds and removes profile entries in one go; they apply at once (the person sees and can undo each on the host's page).
   * Every removed id must be live and named once, and the live entries stay within `PROFILE_LIMIT`, or nothing changes.
   */
  noteProfile(add: { text: string; why: string }[], remove: { id: string; reason: string }[], by: string): { added: ProfileItem[]; removed: string[] } {
    this.learning('The profile')
    const now = new Date().toISOString()
    const result = this.atomic(() => {
      const live = this.store.profile()
      const repeated = remove.filter(({ id }, i) => remove.findIndex(r => r.id === id) !== i)
      if (repeated.length) throw new Error(`remove names ${[...new Set(repeated.map(r => r.id))].join(', ')} more than once; name each entry once`)
      const missing = remove.filter(({ id }) => !live.some(item => item.id === id))
      if (missing.length) throw new Error(`No live profile entry ${missing.map(r => r.id).join(', ')}; the live ones are in profile.sync, read them again`)
      if (live.length - remove.length + add.length > PROFILE_LIMIT) {
        throw new Error(`The profile would have more than ${PROFILE_LIMIT} entries; merge or remove some first`)
      }
      for (const { id, reason } of remove) {
        this.store.saveProfileItem({ ...this.store.profileItem(id)!, removedAt: now, removedBy: `${by}: ${reason}` })
      }
      const added = add.map(({ text, why }) => ({ id: `prof-${randomUUID()}`, at: now, text, why }))
      for (const item of added) this.store.saveProfileItem(item)
      return { added, removed: remove.map(r => r.id) }
    })
    this.profileChanged()
    return result
  }
  /** The person took an entry out (`active: false`) or brought it back; false when there is no such entry or nothing changes. */
  setProfileItem(id: string, active: boolean): boolean {
    const updated = this.atomic(() => {
      const item = this.store.profileItem(id)
      if (!item || active === !item.removedAt) return false
      if (active && this.store.profile().length >= PROFILE_LIMIT) throw new Error(`The profile already has ${PROFILE_LIMIT} entries`)
      const { removedAt: _at, removedBy: _by, ...kept } = item
      this.store.saveProfileItem(active ? kept : { ...item, removedAt: new Date().toISOString(), removedBy: 'host:owner' })
      return true
    })
    if (updated) this.profileChanged()
    return updated
  }
  /** Shows the person a drafted change of how the bot talks (`persona.proposed`). */
  proposePersona(change: string, why: string): PersonaProposal {
    const proposal = { id: `persona-${randomUUID()}`, change, why }
    this.learning('Persona proposals').notify('persona.proposed', proposal)
    return proposal
  }
  /** Shows the person a drafted timed task (`automation.proposed`); its time and recurrence are checked first. */
  proposeAutomation(draft: Omit<AutomationProposal, 'id'>): AutomationProposal {
    const link = this.learning('Automation proposals')
    if (Number.isNaN(Date.parse(draft.at))) throw new Error('at must be an ISO 8601 time with offset')
    new Intl.DateTimeFormat('en-US', { timeZone: draft.timezone })
    if (draft.recurrence) parseRule(draft.recurrence)
    const proposal = { id: `auto-${randomUUID()}`, ...draft }
    link.notify('automation.proposed', proposal)
    return proposal
  }
  /** The person took an automation proposal: a `trigger` schedule acting for `actor` in `channel`, made once per proposal. */
  async acceptAutomation(proposal: Omit<AutomationProposal, 'why'>, actor: ActorRef, channel: ChannelRef): Promise<Schedule> {
    const id = `sch-auto-${proposal.id}`
    const stored = this.store.schedule(id)
    if (stored) return wire(stored)
    return this.create({ id, at: proposal.at, timezone: proposal.timezone, ...proposal.recurrence ? { recurrence: proposal.recurrence } : {},
      action: { kind: 'trigger', text: proposal.text, channel }, createdBy: actor, note: '从使用习惯里学到、经你确认的定时任务' })
  }
  /** Shows to-dos through `link` until the returned function is called; sends them first (`todo.sync`). */
  attachTodos(link: ScheduleLink): () => void {
    this.todoLink = link
    this.todoChanged()
    return () => { if (this.todoLink === link) this.todoLink = undefined }
  }
  /** The to-dos the host shows: open ones, then those done in the last week. */
  todos(): Todo[] { return this.store.todos(new Date(Date.now() - WEEK_MS).toISOString()).slice(0, TODO_SYNC_LIMIT) }
  todoChanged(): void { this.todoLink?.notify('todo.sync', { todos: this.todos().map(({ by: _by, ...todo }) => todo) }) }
  /** Adds a to-do; `id` (the host's, for one added in its view) makes a repeated add return the first. */
  addTodo(text: string, by: string, due?: string, note?: string, id = `todo-${randomUUID()}`): Todo {
    const known = this.store.todo(id)
    if (known) return known
    if (due !== undefined && Number.isNaN(Date.parse(due))) throw new Error('due must be an ISO 8601 time')
    const todo: Todo = { id, at: new Date().toISOString(), text, by,
      ...due ? { due: new Date(due).toISOString() } : {}, ...note ? { note } : {} }
    this.store.saveTodo(todo)
    this.todoChanged()
    return todo
  }
  /** Marks a to-do done or open again; returns false when there is no such to-do. */
  setDone(id: string, done: boolean): boolean {
    const todo = this.store.todo(id)
    if (!todo) return false
    const { doneAt: _doneAt, ...open } = todo
    this.store.saveTodo(done ? { ...open, doneAt: todo.doneAt ?? new Date().toISOString() } : open)
    this.todoChanged()
    return true
  }
  removeTodo(id: string): boolean {
    const removed = this.store.deleteTodo(id)
    if (removed) this.todoChanged()
    return removed
  }
  private connected(): ScheduleLink {
    if (!this.link) throw new Error('Schedules need a host with timers (capability schedule), and none is attached')
    return this.link
  }
  /** Writes the schedule, then tells the host; the write is undone when the host refuses or cannot be reached. */
  create(schedule: Schedule): Promise<Schedule> { return this.serial(() => this.createNow(schedule)) }
  private async createNow(schedule: Schedule): Promise<Schedule> {
    const link = this.connected()
    if (Number.isNaN(Date.parse(schedule.at))) throw new Error('at must be an ISO 8601 time')
    try { new Intl.DateTimeFormat('en-US', { timeZone: schedule.timezone }) } catch { throw new Error(`Unknown time zone ${schedule.timezone}`) }
    if (schedule.recurrence) parseRule(schedule.recurrence)
    const stored = { ...schedule, at: new Date(schedule.at).toISOString() }
    // A create under an id that exists replaces it; undone, the one there before comes back, as the host still has it.
    const previous = this.store.schedule(stored.id)
    this.store.saveSchedule(stored)
    try { await link.request('schedule.set', { schedule: wire(stored) }) }
    catch (error) { if (previous) this.store.saveSchedule(previous); else this.store.deleteSchedule(stored.id); throw error }
    return stored
  }
  /**
   * Keeps the engine's own one-shot wake-up `id` (action `wake`) at `at`, or none when `at` is undefined, telling the host
   * only of a change. False when no host with timers is attached: nothing would start the engine at that time.
   */
  async keepWake(id: string, at: number | undefined, text: string, by: string): Promise<boolean> {
    if (!this.link) return false
    const current = this.store.schedule(id)
    if (at === undefined) { if (current) await this.cancel(id); return true }
    const iso = new Date(at).toISOString()
    if (current?.at !== iso) await this.create({ id, at: iso, timezone: 'UTC', action: { kind: 'wake', text }, createdBy: { source: 'engine', id: by } })
    return true
  }
  cancel(id: string): Promise<boolean> { return this.serial(() => this.cancelNow(id)) }
  private async cancelNow(id: string): Promise<boolean> {
    const link = this.connected()
    const stored = this.store.schedule(id)
    if (!stored) return false
    this.store.deleteSchedule(id)
    try { await link.request('schedule.cancel', { id }) }
    catch (error) { this.store.saveSchedule(stored); throw error }
    return true
  }
  /**
   * The host fired the occurrence `at` of schedule `id`: a one-time schedule is deleted, a recurring one moves to its next
   * occurrence and goes back to the host. Idempotent by `(id, at)`: an occurrence that is not the schedule's current one is
   * already handled.
   */
  fired(id: string, at: string): Promise<{ ok: true }> { return this.serial(() => this.firedNow(id, at)) }
  private async firedNow(id: string, at: string): Promise<{ ok: true }> {
    const next = this.atomic(() => {
      const stored = this.store.schedule(id)
      // A replay of an occurrence already moved past: the host may not have taken the move, so it gets it again.
      if (stored && Date.parse(stored.at) > Date.parse(at)) return stored
      if (!stored || Date.parse(stored.at) !== Date.parse(at)) return undefined
      const following = nextOccurrence(stored, stored.at, stored.start ?? stored.at)
      if (!following) { this.store.deleteSchedule(id); return undefined }
      const moved = { ...stored, at: following, fired: (stored.fired ?? 0) + 1, start: stored.start ?? stored.at }
      this.store.saveSchedule(moved)
      return moved
    })
    if (next && this.link) await this.link.request('schedule.set', { schedule: wire(next) })
    return { ok: true }
  }
}

/** Two-character pieces of `text` that carry meaning: CJK bigrams and ASCII words of three letters or more. */
function pieces(text: string): Set<string> {
  const out = new Set<string>()
  for (const run of text.toLowerCase().match(/[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]+/gu) ?? []) {
    const chars = [...run]
    for (let i = 0; i + 1 < chars.length; i++) out.add(chars[i]! + chars[i + 1]!)
  }
  for (const word of text.toLowerCase().match(/[a-z0-9][a-z0-9_.-]{2,}/g) ?? []) out.add(word)
  return out
}
/**
 * The memories most related to `text`, best first: by how many of its pieces (CJK bigrams, longer ASCII words) a memory's label
 * and text share, newer first among equals. One shared bigram alone is too weak (「我们」「一下」); a shared word is enough.
 */
export function relatedMemories(memories: readonly MemoryEntry[], text: string, limit = 8): MemoryEntry[] {
  // The conversation header (`[Alcove · 12-08 10:00 · trigger_id …]`) says nothing about the topic.
  const query = pieces(text.replace(/^\[[^\]\n]*\]\s*$/gm, ''))
  if (!query.size) return []
  return memories.map((memory, index) => {
    const own = pieces(`${memory.label} ${memory.text}`)
    let score = 0
    for (const piece of query) if (own.has(piece)) score += /^[\p{Script=Han}]/u.test(piece) || [...piece].length < 3 ? 1 : 2
    return { memory, score, index }
  }).filter(item => item.score >= 2).sort((a, b) => b.score - a.score || a.index - b.index).slice(0, limit).map(item => item.memory)
}

/** `history_settled`, for the idle tidy only: what the conversation settled (a checkpoint's 已定) since the last tidy. */
export function settledTool(recall: Recall): Tool {
  return tool({
    name: 'history_settled',
    description: 'List what the conversation settled (the 已定 of its rolling summaries) since a time, oldest first, to keep the long-lasting ones as memories. '
      + 'Starts where the last tidy stopped; a result with next has more (pass it as after).',
    schema: z.object({ since: z.string().optional().describe('ISO 8601 date or time.'), after: z.string().optional(),
      limit: z.number().int().min(1).max(200).default(100) }).strict(),
    execute: async args => recall.settled(args.since, args.limit, args.after),
  })
}

/** `history_search` and `history_read` over the main Session's past conversation (ADR 0010 3.2). */
function historyTools(recall: Recall): Tool[] {
  return [
    tool({
      name: 'history_search',
      description: 'Search the full past conversation, including what was compacted away: every word of query must match. Use a few key words '
        + '(「报价」, not a whole sentence) and since/until for "last month". Returns snippets with a ref for history_read.',
      schema: z.object({
        query: z.string().trim().min(1).max(200),
        since: z.string().optional().describe('ISO 8601 date or time.'),
        until: z.string().optional().describe('ISO 8601 date or time.'),
        source: z.string().optional().describe('Only messages from this channel tag, such as 飞书 or Alcove.'),
        limit: z.number().int().min(1).max(50).default(10),
      }).strict(),
      execute: async args => recall.search(args),
    }),
    tool({
      name: 'history_read',
      description: 'Read a past message in full with the messages around it, by a history_search ref (or seq:<n> from an omitted tool result).',
      schema: z.object({ ref: z.string().min(1), around: z.number().int().min(0).max(20).default(5) }).strict(),
      execute: async args => recall.read(args.ref, args.around),
    }),
  ]
}

/** The main Session's memory and schedule tools; `actor` names who asked, by the Trigger the Session names. */
export function dailyTools(daily: Daily, actor: (triggerId?: string) => { actor: ActorRef; channel?: ChannelRef }): Tool[] {
  const by = (triggerId?: string) => { const { actor: who } = actor(triggerId); return `${who.source}:${who.id}` }
  return [
    tool({
      name: 'memory_write',
      description: 'Remember one long-lasting fact about the person or their world (people, preferences, accounts, plans, agreements) until forgotten. '
        + 'pinned keeps it in view at every step; supersedes replaces an older memory this one updates.',
      schema: z.object({
        label: z.string().trim().min(1).max(80).describe('Short label, such as "周报格式".'),
        text: z.string().trim().min(1).max(2000),
        pinned: z.boolean().optional().describe('常记: shown at every step. Only for what matters to most conversations.'),
        scope: z.string().regex(/^(global|workspace:[\w.:-]{1,120})$/).optional().describe('global (default) or workspace:<id>.'),
        supersedes: z.string().min(1).optional().describe('Id of the memory this one updates; it is forgotten.'),
        trigger_id: z.string().optional(),
      }).strict(),
      execute: async args => {
        const options = { ...args.pinned !== undefined ? { pinned: args.pinned } : {}, ...args.scope ? { scope: args.scope } : {} }
        if (!args.supersedes) return { memory: daily.remember(args.label, args.text, by(args.trigger_id), options) }
        const memory = daily.supersede(args.supersedes, args.label, args.text, by(args.trigger_id), options)
        if (!memory) throw new Error(`No live memory ${args.supersedes}; read the memories again`)
        return { memory, superseded: args.supersedes }
      },
    }),
    tool({
      name: 'memory_read',
      description: 'Read remembered facts: with query, every word of it must match, best match first; without, newest first.',
      schema: z.object({ query: z.string().trim().min(1).optional(), limit: z.number().int().min(1).max(50).default(20), offset: z.number().int().min(0).optional() }).strict(),
      execute: async args => {
        // One more than asked tells whether there is a next page.
        const offset = args.offset ?? 0, page = daily.store.memories(args.query, args.limit + 1, offset)
        return { memories: page.slice(0, args.limit), ...(page.length > args.limit ? { next_offset: offset + args.limit } : {}) }
      },
    }),
    ...daily.recall ? historyTools(daily.recall) : [],
    tool({
      name: 'memory_forget',
      description: 'Forget a remembered fact by id when the person asks or it no longer holds.',
      schema: z.object({ id: z.string().min(1), reason: z.string().trim().min(1).max(300), trigger_id: z.string().optional() }).strict(),
      execute: async args => ({ forgotten: daily.forget(args.id, args.reason, by(args.trigger_id)) }),
    }),
    tool({
      name: 'memory_tidy',
      description: 'Tidy memories in one call: merge duplicates or a newer fact with the one it replaces, drop ones past their time, add settled facts. The person can undo each change.',
      schema: z.object({
        merges: z.array(z.object({ ids: z.array(z.string().min(1)).min(2).max(20), label: z.string().trim().min(1).max(80), text: z.string().trim().min(1).max(2000) }).strict()).max(20).default([]),
        drops: z.array(z.object({ id: z.string().min(1), reason: z.string().trim().min(1).max(300) }).strict()).max(50).default([]),
        adds: z.array(z.object({ label: z.string().trim().min(1).max(80), text: z.string().trim().min(1).max(2000) }).strict()).max(20).default([]),
      }).strict(),
      execute: async args => ({ tidied: daily.tidy(args.merges, args.drops, args.adds).map(item => ({ id: item.id, kind: item.kind, ...item.kind !== 'drop' ? { memory: item.memory } : {} })) }),
    }),
    tool({
      name: 'skill_propose',
      description: 'Offer the person a skill drafted from a task they asked for several times the same way; it is added only if they take it.',
      schema: z.object({
        name: z.string().regex(/^[a-z0-9][a-z0-9-]{0,63}$/).describe('lowercase-with-hyphens'),
        description: z.string().trim().min(1).max(300).describe('When to use it, in the person\'s language.'),
        body: z.string().trim().min(1).max(8000).describe('How to do it: the steps and format they settled on.'),
        why: z.string().trim().min(1).max(300).describe('The requests it comes from, briefly.'),
      }).strict(),
      execute: async args => { daily.proposeSkill(args); return { proposed: true } },
    }),
    tool({
      name: 'profile_note',
      description: 'Keep the person\'s standing work preferences that agents in their personal workspaces follow (language, format, tools, conventions, what to avoid). Applies at once; they can undo it.',
      schema: z.object({
        add: z.array(z.object({ text: z.string().trim().min(1).max(300), why: z.string().trim().min(1).max(300) }).strict()).max(10).default([]),
        remove: z.array(z.object({ id: z.string().min(1), reason: z.string().trim().min(1).max(300) }).strict()).max(20).default([]),
      }).strict(),
      execute: async args => daily.noteProfile(args.add, args.remove, 'bot:learn'),
    }),
    tool({
      name: 'persona_propose',
      description: 'Offer a change of how you talk to the person, from corrections they repeated; applies only if they take it.',
      schema: z.object({ change: z.string().trim().min(1).max(500), why: z.string().trim().min(1).max(300) }).strict(),
      execute: async args => ({ proposed: daily.proposePersona(args.change, args.why).id }),
    }),
    tool({
      name: 'automation_propose',
      description: 'Offer a timed task for what the person asks for at regular times; made only if they take it, then it wakes you with text.',
      schema: z.object({
        text: z.string().trim().min(1).max(2000), at: z.string(), timezone: z.string().min(1),
        recurrence: z.string().optional(), why: z.string().trim().min(1).max(300),
      }).strict(),
      execute: async args => ({ proposed: daily.proposeAutomation(args).id }),
    }),
    tool({
      name: 'todo_add',
      description: 'Add a to-do for the person; a notice at a time is schedule_create instead.',
      schema: z.object({
        text: z.string().trim().min(1).max(500),
        due: z.string().optional().describe('Deadline, ISO 8601 with offset.'),
        note: z.string().trim().max(1000).optional(),
        trigger_id: z.string().optional(),
      }).strict(),
      execute: async args => ({ todo: daily.addTodo(args.text, by(args.trigger_id), args.due, args.note) }),
    }),
    tool({
      name: 'todo_list',
      description: 'List open to-dos by deadline; include_done adds those done this week.',
      schema: z.object({ include_done: z.boolean().default(false) }).strict(),
      execute: async args => ({ todos: args.include_done ? daily.todos() : daily.store.todos() }),
    }),
    tool({
      name: 'todo_set',
      description: 'Mark a to-do done or open again, or remove it.',
      schema: z.object({ id: z.string().min(1), state: z.enum(['done', 'open', 'removed']) }).strict(),
      execute: async args => args.state === 'removed' ? { removed: daily.removeTodo(args.id) } : { updated: daily.setDone(args.id, args.state === 'done') },
    }),
    tool({
      name: 'schedule_create',
      description: 'Create a reminder (notify: the text goes to the person, without waking you) or a timed task (trigger: wakes you with the text as a message).',
      schema: z.object({
        at: z.string().describe('First time, ISO 8601 with offset.'),
        timezone: z.string().min(1).describe('IANA zone, such as Asia/Shanghai.'),
        recurrence: z.string().optional().describe('RRULE: FREQ=DAILY|WEEKLY|MONTHLY, INTERVAL, BYDAY (weekly), UNTIL, COUNT.'),
        kind: z.enum(['notify', 'trigger']),
        text: z.string().trim().min(1).max(2000),
        note: z.string().max(300).optional(),
        trigger_id: z.string().describe('The asking message; a notify answers there.'),
      }).strict(),
      execute: async args => {
        const { actor: createdBy, channel } = actor(args.trigger_id)
        // Both kinds act for the person who asked: a reminder answers in their conversation, a timed task runs with their standing
        // and answers in that conversation too.
        if (!args.trigger_id || !channel) throw new Error('A schedule needs trigger_id of the person\'s message that asked for it')
        const action: ScheduleAction = args.kind === 'notify' ? { kind: 'notify', text: args.text, ...channel ? { channel } : {} } : { kind: 'trigger', text: args.text, ...channel ? { channel } : {} }
        const schedule = await daily.create({ id: `sch-${randomUUID()}`, at: args.at, timezone: args.timezone,
          ...args.recurrence ? { recurrence: args.recurrence } : {}, action, createdBy, ...args.note ? { note: args.note } : {} })
        return { schedule }
      },
    }),
    tool({
      name: 'schedule_list',
      description: 'List reminders and timed tasks, soonest first.',
      schema: z.object({}).strict(),
      execute: async () => ({ schedules: daily.store.schedules().filter(schedule => schedule.action.kind !== 'wake').map(wire) }),
    }),
    tool({
      name: 'schedule_cancel',
      description: 'Cancel a reminder or timed task by id.',
      schema: z.object({ id: z.string().min(1) }).strict(),
      execute: async args => ({ cancelled: await daily.cancel(args.id) }),
    }),
  ]
}
