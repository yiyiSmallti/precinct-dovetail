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
export interface MemoryEntry { id: string; at: string; label: string; text: string; by: string }
/** One change of a tidy (`memory_tidy`): memories merged into a new one, or one dropped; `from` holds what was there before. */
export type TidyItem = { id: string; kind: 'merge'; label: string; text: string; memory: string; from: Pick<MemoryEntry, 'id' | 'label' | 'text'>[] }
  | { id: string; kind: 'drop'; reason: string; from: Pick<MemoryEntry, 'id' | 'label' | 'text'>[] }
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
    `)
  }
  /** Appends a memory and returns it. */
  remember(label: string, text: string, by: string): MemoryEntry {
    const entry = { id: `mem-${randomUUID()}`, at: this.now(), label, text, by }
    statement(this.db, "INSERT INTO memory (id, at, kind, label, text, by) VALUES (?, ?, 'write', ?, ?, ?)").run(entry.id, entry.at, label, text, by)
    return entry
  }
  /** Appends a forget record for `id`; returns false when no live memory has that id. */
  forget(id: string, reason: string, by: string): boolean {
    const live = statement(this.db, `SELECT 1 FROM memory m WHERE id = ? AND kind = 'write'
      AND NOT EXISTS (SELECT 1 FROM memory f WHERE f.kind = 'forget' AND f.target = m.id)`).get(id)
    if (!live) return false
    statement(this.db, "INSERT INTO memory (id, at, kind, text, by, target) VALUES (?, ?, 'forget', ?, ?, ?)").run(`forget-${randomUUID()}`, this.now(), reason, by, id)
    return true
  }
  /** Live memories, newest first, whose label or text contains `query` (case-insensitively) when given; `offset` skips that many. */
  memories(query?: string, limit = 50, offset = 0): MemoryEntry[] {
    const like = query ? `%${query.replace(/[\\%_]/g, char => `\\${char}`)}%` : '%'
    return statement(this.db, `SELECT id, at, label, text, by FROM memory m WHERE kind = 'write'
      AND NOT EXISTS (SELECT 1 FROM memory f WHERE f.kind = 'forget' AND f.target = m.id)
      AND (label LIKE ? ESCAPE '\\' OR text LIKE ? ESCAPE '\\') ORDER BY seq DESC LIMIT ? OFFSET ?`).all(like, like, limit, offset).map(row => ({ ...row }) as unknown as MemoryEntry)
  }
  private live(id: string): MemoryEntry | undefined {
    const row = statement(this.db, `SELECT id, at, label, text, by FROM memory m WHERE id = ? AND kind = 'write'
      AND NOT EXISTS (SELECT 1 FROM memory f WHERE f.kind = 'forget' AND f.target = m.id)`).get(id)
    return row ? { ...row } as unknown as MemoryEntry : undefined
  }
  /**
   * Merges and drops memories as one tidy; each item's writes and forgets are recorded by `tidy:<item id>`, so `untidy` can undo
   * it. Every id must be a live memory named once, or nothing changes.
   */
  tidy(merges: { ids: string[]; label: string; text: string }[], drops: { id: string; reason: string }[]): TidyItem[] {
    const named = [...merges.flatMap(merge => merge.ids), ...drops.map(drop => drop.id)]
    const twice = named.find((id, index) => named.indexOf(id) !== index)
    if (twice) throw new Error(`${twice} is named twice`)
    const before = new Map(named.map(id => [id, this.live(id)]))
    const gone = named.filter(id => !before.get(id))
    if (gone.length) throw new Error(`No live memory ${gone.join(', ')}; read the memories again`)
    const from = (ids: string[]) => ids.map(id => { const { label, text } = before.get(id)!; return { id, label, text } })
    const items: TidyItem[] = []
    for (const merge of merges) {
      const id = `tidy-${randomUUID()}`
      const memory = this.remember(merge.label, merge.text, `tidy:${id}`)
      for (const old of merge.ids) this.forget(old, `Merged into ${memory.id}`, `tidy:${id}`)
      items.push({ id, kind: 'merge', label: merge.label, text: merge.text, memory: memory.id, from: from(merge.ids) })
    }
    for (const drop of drops) {
      const id = `tidy-${randomUUID()}`
      this.forget(drop.id, drop.reason, `tidy:${id}`)
      items.push({ id, kind: 'drop', reason: drop.reason, from: from([drop.id]) })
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

/** How many memories `memory.sync` carries, newest first. */
export const MEMORY_SYNC_LIMIT = 200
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
    return () => { if (this.memoryLink === link) this.memoryLink = undefined }
  }
  /** Sends the host the live memories, when it shows them. */
  memoryChanged(): void {
    const memories = this.store.memories(undefined, MEMORY_SYNC_LIMIT).map(({ id, at, label, text }) => ({ id, at, label, text }))
    this.memoryLink?.notify('memory.sync', { memories })
  }
  remember(label: string, text: string, by: string): MemoryEntry {
    const entry = this.store.remember(label, text, by)
    this.memoryChanged()
    return entry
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
  tidy(merges: { ids: string[]; label: string; text: string }[], drops: { id: string; reason: string }[]): TidyItem[] {
    const items = this.atomic(() => this.store.tidy(merges, drops))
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

/** The main Session's memory and schedule tools; `actor` names who asked, by the Trigger the Session names. */
export function dailyTools(daily: Daily, actor: (triggerId?: string) => { actor: ActorRef; channel?: ChannelRef }): Tool[] {
  const by = (triggerId?: string) => { const { actor: who } = actor(triggerId); return `${who.source}:${who.id}` }
  return [
    tool({
      name: 'memory_write',
      description: 'Remember one fact the person wants kept, such as a preference, until forgotten.',
      schema: z.object({
        label: z.string().trim().min(1).max(80).describe('Short label, such as "周报格式".'),
        text: z.string().trim().min(1).max(2000),
        trigger_id: z.string().optional(),
      }).strict(),
      execute: async args => ({ memory: daily.remember(args.label, args.text, by(args.trigger_id)) }),
    }),
    tool({
      name: 'memory_read',
      description: 'Read remembered facts, newest first, optionally only those containing query.',
      schema: z.object({ query: z.string().trim().min(1).optional(), limit: z.number().int().min(1).max(50).default(20), offset: z.number().int().min(0).optional() }).strict(),
      execute: async args => {
        // One more than asked tells whether there is a next page.
        const offset = args.offset ?? 0, page = daily.store.memories(args.query, args.limit + 1, offset)
        return { memories: page.slice(0, args.limit), ...(page.length > args.limit ? { next_offset: offset + args.limit } : {}) }
      },
    }),
    tool({
      name: 'memory_forget',
      description: 'Forget a remembered fact by id when the person asks or it no longer holds.',
      schema: z.object({ id: z.string().min(1), reason: z.string().trim().min(1).max(300), trigger_id: z.string().optional() }).strict(),
      execute: async args => ({ forgotten: daily.forget(args.id, args.reason, by(args.trigger_id)) }),
    }),
    tool({
      name: 'memory_tidy',
      description: 'Tidy memories in one call: merge duplicates or a newer fact with the one it replaces, drop ones past their time. The person can undo each change.',
      schema: z.object({
        merges: z.array(z.object({ ids: z.array(z.string().min(1)).min(2).max(20), label: z.string().trim().min(1).max(80), text: z.string().trim().min(1).max(2000) }).strict()).max(20).default([]),
        drops: z.array(z.object({ id: z.string().min(1), reason: z.string().trim().min(1).max(300) }).strict()).max(50).default([]),
      }).strict(),
      execute: async args => ({ tidied: daily.tidy(args.merges, args.drops).map(item => ({ id: item.id, kind: item.kind, ...item.kind === 'merge' ? { memory: item.memory } : {} })) }),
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
