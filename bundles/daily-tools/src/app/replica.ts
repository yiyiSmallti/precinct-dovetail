/**
 * Replication of the bot workspace between the places that run it (HOST-INTERFACE.md, `replica`): an organisation member's
 * bot runs in the cloud or on one of their devices, and its state follows whichever runs it. The engine logs every row
 * change of its tables (SQLite triggers into `replica_log`), the host forwards them to the organisation's change stream,
 * and the engine that takes over replays what it has not seen (`replica.apply`) before it does anything else.
 *
 * Changes are whole rows keyed by primary key, so replaying one twice, or replaying a row this engine already has, is
 * harmless. The log is written only while replication is on (`replica_ctl.logging`); replaying turns it off for the
 * replayed rows, so nothing comes back to where it came from.
 */
import type { DatabaseSync, SQLInputValue } from 'node:sqlite'
import { KV } from '../kv.ts'
import { statement } from './statements.ts'

/** The replicated tables and their key columns. Columns not listed in `LOCAL_COLUMNS` travel as they are. */
export const REPLICATED: Readonly<Record<string, readonly string[]>> = {
  kv: ['key'], trigger: ['id'], trigger_thread: ['thread', 'id'], disposition: ['id'], thread: ['key'], ticket: ['id'],
  decision: ['id'], outbox: ['id'], effect: ['kind', 'key'], memory: ['id'], schedule: ['id'], todo: ['id'],
  // Which memory a host's queued edit wrote (`DailyStore.setOp`): an engine that takes over answers its retry the same way.
  memory_op: ['op'],
  // The cutoff of a host 「忘掉这一天」 by the id its `/forget` was logged under: an engine adopting that log keeps it.
  forget_cut: ['message'],
}
/** Columns that are this database's own: the memory's insertion counter, assigned again where a row arrives. */
const LOCAL_COLUMNS: Readonly<Record<string, readonly string[]>> = { memory: ['seq'] }
/**
 * KV records that belong to this database and not to the bot: the schema version, and the main Session's id, how much of
 * its conversation is the shared log's (`SessionLog`) and the prompt revisions of each Session, which name dsh sessions that
 * exist only where they were made.
 */
const LOCAL_KEYS: readonly string[] = [KV.store.schema, KV.runtime.masterId, KV.runtime.masterLog]
const LOCAL_PREFIX = KV.sessions.prompts.prefix
const LOCAL_KV = `key NOT IN (${LOCAL_KEYS.map(k => `'${k}'`).join(', ')}) AND key NOT LIKE '${LOCAL_PREFIX}%'`
const isLocalKey = (key: string) => LOCAL_KEYS.includes(key) || key.startsWith(LOCAL_PREFIX)

/** A row change as this engine logged it; `n` orders the log. */
export interface LoggedChange { n: number; table: string; pk: Record<string, unknown>; op: 'insert' | 'update' | 'delete'; row: Record<string, unknown> | null; at: string }
/** A change from the stream: what some engine pushed, numbered by the stream (`seq`) and tagged with where it came from. */
export interface StreamChange { seq: number; table: string; pk: Record<string, unknown>; op: 'insert' | 'update' | 'delete'; row?: Record<string, unknown> | null; origin_instance?: string }
/** A record the stream did not take from this engine, with its version there (`current`; null when the stream has none). */
export interface ReplicaRestore { table: string; pk: Record<string, unknown>; current: { op: 'insert' | 'update' | 'delete'; row?: Record<string, unknown> | null } | null }

const quote = (name: string) => `"${name.replace(/"/g, '""')}"`
/**
 * A column value from the stream as SQLite takes it. Every column is TEXT or INTEGER, so an object is JSON text that was
 * logged nested (by an engine from before `json` made text plain) and goes back as text.
 */
const bindable = (value: unknown): SQLInputValue =>
  value !== null && typeof value === 'object' ? JSON.stringify(value) : typeof value === 'boolean' ? Number(value) : value as SQLInputValue

/**
 * The bot workspace's change log and replay over the engine's SQLite database. The Runtime owns one; the host plugin turns it on
 * when the host names this engine (`host.hello` result `replica`), pushes `pending` changes and replays the host's with `apply`.
 */
export class Replica {
  constructor(private readonly db: DatabaseSync, private readonly atomic: <T>(work: () => T) => T) {}

  /** Whether replication was ever turned on for this database. */
  get enabled(): boolean {
    return this.exists() && statement(this.db, 'SELECT 1 FROM replica_ctl').get() !== undefined
  }
  /** The stream position replayed so far (0 before anything was). Engines send it in `host.hello`. */
  get applied(): number {
    if (!this.exists()) return 0
    return Number(statement(this.db, 'SELECT applied FROM replica_ctl').get()?.applied ?? 0)
  }
  /** Where this engine's own changes are tagged as coming from, once the host named it. */
  get origin(): string | undefined {
    if (!this.exists()) return undefined
    const row = statement(this.db, 'SELECT origin FROM replica_ctl').get()
    return row ? String(row.origin) : undefined
  }
  private exists(): boolean {
    return statement(this.db, "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'replica_ctl'").get() !== undefined
  }

  /**
   * Turns replication on, tagging this engine's changes with `origin`. The first time, every row already in the tables is
   * logged as inserted, so a bot that ran before replication existed hands over all it has. The triggers are made again on
   * every start: a table that gained a column since logs it from now on.
   */
  enable(origin: string): void {
    this.atomic(() => {
      const first = !this.exists()
      this.db.exec(`CREATE TABLE IF NOT EXISTS replica_ctl (id INTEGER PRIMARY KEY CHECK (id = 1), origin TEXT NOT NULL,
          applied INTEGER NOT NULL DEFAULT 0, logging INTEGER NOT NULL DEFAULT 1);
        CREATE TABLE IF NOT EXISTS replica_log (n INTEGER PRIMARY KEY AUTOINCREMENT, tbl TEXT NOT NULL, pk TEXT NOT NULL,
          op TEXT NOT NULL, row TEXT, at TEXT NOT NULL)`)
      statement(this.db, 'INSERT INTO replica_ctl (id, origin) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET origin = excluded.origin, logging = 1').run(origin)
      for (const table of Object.keys(REPLICATED)) {
        if (!this.columns(table).length) continue
        this.triggers(table)
        if (first) {
          const { pk, row } = this.json(table, '')
          const where = table === 'kv' ? ` WHERE ${LOCAL_KV}` : ''
          this.db.exec(`INSERT INTO replica_log (tbl, pk, op, row, at) SELECT '${table}', ${pk}, 'insert', ${row},
            strftime('%Y-%m-%dT%H:%M:%fZ', 'now') FROM ${quote(table)}${where}`)
        }
      }
    })
  }
  /** The stored columns of `table` that travel: not generated, not local. */
  private columns(table: string): string[] {
    const local = new Set(LOCAL_COLUMNS[table] ?? [])
    return statement(this.db, 'SELECT name FROM pragma_table_xinfo(?) WHERE hidden = 0').all(table)
      .map(row => String(row.name)).filter(name => !local.has(name))
  }
  /**
   * SQL for a row's key and content as JSON, reading columns from `prefix` (`NEW.`, `OLD.` or a bare table). Text goes as
   * text: a value just written with a JSON function (`json_patch`, `json_set`) still carries SQLite's JSON subtype in a
   * trigger, and `json_object` would nest it as an object; `|| ''` makes it plain text again.
   */
  private json(table: string, prefix: string): { pk: string; row: string } {
    const value = (c: string) => `CASE typeof(${prefix}${quote(c)}) WHEN 'text' THEN ${prefix}${quote(c)} || '' ELSE ${prefix}${quote(c)} END`
    const pk = `json_object(${REPLICATED[table]!.map(c => `'${c}', ${value(c)}`).join(', ')})`
    const row = `json_object(${this.columns(table).map(c => `'${c}', ${value(c)}`).join(', ')})`
    return { pk, row }
  }
  private triggers(table: string): void {
    const logging = '(SELECT logging FROM replica_ctl) = 1'
    const local = (alias: string) => table === 'kv' ? ` AND ${LOCAL_KV.replace(/key/g, `${alias}.key`)}` : ''
    const at = "strftime('%Y-%m-%dT%H:%M:%fZ', 'now')"
    const neu = this.json(table, 'NEW.'), old = this.json(table, 'OLD.')
    this.db.exec(`
      DROP TRIGGER IF EXISTS replica_${table}_insert; DROP TRIGGER IF EXISTS replica_${table}_update; DROP TRIGGER IF EXISTS replica_${table}_delete;
      CREATE TRIGGER replica_${table}_insert AFTER INSERT ON ${quote(table)} WHEN ${logging}${local('NEW')} BEGIN
        INSERT INTO replica_log (tbl, pk, op, row, at) VALUES ('${table}', ${neu.pk}, 'insert', ${neu.row}, ${at}); END;
      CREATE TRIGGER replica_${table}_update AFTER UPDATE ON ${quote(table)} WHEN ${logging}${local('NEW')} BEGIN
        INSERT INTO replica_log (tbl, pk, op, row, at) VALUES ('${table}', ${neu.pk}, 'update', ${neu.row}, ${at}); END;
      CREATE TRIGGER replica_${table}_delete AFTER DELETE ON ${quote(table)} WHEN ${logging}${local('OLD')} BEGIN
        INSERT INTO replica_log (tbl, pk, op, row, at) VALUES ('${table}', ${old.pk}, 'delete', NULL, ${at}); END;`)
  }

  /** Logged changes not pushed yet, oldest first. */
  pending(limit = 200): LoggedChange[] {
    if (!this.exists()) return []
    return statement(this.db, 'SELECT n, tbl, pk, op, row, at FROM replica_log ORDER BY n LIMIT ?').all(limit).map(r => ({
      n: Number(r.n), table: String(r.tbl), pk: JSON.parse(String(r.pk)) as Record<string, unknown>, op: String(r.op) as LoggedChange['op'],
      row: r.row === null ? null : JSON.parse(String(r.row)) as Record<string, unknown>, at: String(r.at),
    }))
  }
  /** How many logged changes are waiting to be pushed. */
  backlog(): number {
    return this.exists() ? Number(statement(this.db, 'SELECT count(*) AS n FROM replica_log').get()?.n ?? 0) : 0
  }
  /** The host took the changes up to `n`; they leave the log. */
  pushed(n: number): void { statement(this.db, 'DELETE FROM replica_log WHERE n <= ?').run(n) }

  /**
   * Replays stream changes past `applied`, in order, in one transaction, without logging them, and drops what this engine
   * logged for the same rows and has not pushed. Changes this engine made itself (same origin) only move the position. Tables or columns this engine does not have are skipped, so an older
   * engine can follow a newer one. Returns the new position and the tables that changed.
   */
  apply(changes: readonly StreamChange[]): { applied: number; tables: Set<string> } {
    const tables = new Set<string>()
    const applied = this.atomic(() => {
      const origin = this.origin
      let position = this.applied
      this.db.exec('UPDATE replica_ctl SET logging = 0')
      try {
        for (const change of [...changes].sort((a, b) => a.seq - b.seq)) {
          if (!(change.seq > position)) continue
          position = change.seq
          if (change.origin_instance === origin) continue
          const key = this.key(change.table, change.pk)
          if (!key || !this.write(change.table, key.values, change.op === 'delete' ? null : change.row ?? {})) continue
          // The stream's row wins over a change made here and not pushed yet: that one was made before this engine caught
          // up (at startup, on old state), and pushing it now would undo what happened elsewhere.
          statement(this.db, 'DELETE FROM replica_log WHERE tbl = ? AND pk = ?').run(change.table, key.logged)
          tables.add(change.table)
        }
        statement(this.db, 'UPDATE replica_ctl SET applied = ?').run(position)
      } finally {
        this.db.exec('UPDATE replica_ctl SET logging = 1')
      }
      return position
    })
    return { applied, tables }
  }

  /**
   * Puts records back to the stream's version (`replica.push` result `restore`): the stream did not take what this engine
   * changed in them, because the bot ran elsewhere meanwhile (this device was offline when the bot was moved, say). A
   * record changed here again since, and not pushed yet, is left: that newer change is pushed next and judged on its own.
   * Nothing is logged and the position does not move. Returns the tables that changed.
   */
  restore(records: readonly ReplicaRestore[]): Set<string> {
    const tables = new Set<string>()
    this.atomic(() => {
      this.db.exec('UPDATE replica_ctl SET logging = 0')
      try {
        for (const record of records) {
          const key = this.key(record.table, record.pk)
          if (!key || statement(this.db, 'SELECT 1 FROM replica_log WHERE tbl = ? AND pk = ?').get(record.table, key.logged)) continue
          const current = record.current
          if (this.write(record.table, key.values, !current || current.op === 'delete' ? null : current.row ?? {})) tables.add(record.table)
        }
      } finally {
        this.db.exec('UPDATE replica_ctl SET logging = 1')
      }
    })
    return tables
  }

  /** A replicated record's key values, and its key as the log writes it; undefined for what does not replicate here. */
  private key(table: string, pk: Record<string, unknown> | undefined): { values: unknown[]; logged: string } | undefined {
    const keys = REPLICATED[table]
    const values = keys && pk && typeof pk === 'object' ? keys.map(k => pk[k]) : undefined
    if (!keys || !values || values.some(v => v === undefined)) return undefined
    if (table === 'kv' && isLocalKey(String(values[0]))) return undefined
    return { values, logged: JSON.stringify(Object.fromEntries(keys.map((k, i) => [k, values[i]]))) }
  }
  /** Writes a whole row by key (`row` null deletes it); false when nothing of it is a column here. */
  private write(table: string, pk: readonly unknown[], row: Record<string, unknown> | null): boolean {
    const keys = REPLICATED[table]!
    if (row === null) {
      statement(this.db, `DELETE FROM ${quote(table)} WHERE ${keys.map(k => `${quote(k)} = ?`).join(' AND ')}`).run(...pk as SQLInputValue[])
      return true
    }
    const known = new Set(this.columns(table))
    const entries = Object.entries(row).filter(([column]) => known.has(column))
    if (!entries.length) return false
    const columns = entries.map(([column]) => quote(column))
    const update = entries.filter(([column]) => !keys.includes(column)).map(([column]) => `${quote(column)} = excluded.${quote(column)}`)
    statement(this.db, `INSERT INTO ${quote(table)} (${columns.join(', ')}) VALUES (${entries.map(() => '?').join(', ')})
      ON CONFLICT (${keys.map(quote).join(', ')}) DO ${update.length ? `UPDATE SET ${update.join(', ')}` : 'NOTHING'}`)
      .run(...entries.map(([, value]) => bindable(value)))
    return true
  }
}
