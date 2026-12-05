/** Prepared-statement reuse for the engine's SQLite connection. */
import type { DatabaseSync, StatementSync } from 'node:sqlite'

/** Distinct SQL texts kept per connection; past this the cache starts over, which only costs the next prepares. */
const LIMIT = 512
const caches = new WeakMap<DatabaseSync, Map<string, StatementSync>>()

/**
 * The prepared statement for `sql` on `db`, compiled once per connection and reused: compiling a statement costs more than
 * running a small one, and the engine runs the same few hundred texts on every pass. A statement is reset by each `run`,
 * `get` and `all`, so a cached one behaves as a fresh one; SQLite recompiles it by itself after a schema change.
 */
export function statement(db: DatabaseSync, sql: string): StatementSync {
  let cache = caches.get(db)
  if (!cache) caches.set(db, cache = new Map())
  let prepared = cache.get(sql)
  if (!prepared) {
    prepared = db.prepare(sql)
    if (cache.size >= LIMIT) cache.clear()
    cache.set(sql, prepared)
  }
  return prepared
}
