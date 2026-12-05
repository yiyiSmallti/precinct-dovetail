/**
 * 记忆 tidy 的反例测试转正（原在 memory.invariant-cex.test.ts，CEX-M-1），随 `pnpm test` 运行。清单：invariants/dovetail-daily-tools.md M-4。
 */
import '../../src/app/runtime.ts'
import { DatabaseSync } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import { DailyStore } from '../../src/app/daily.ts'

describe('CEX-M-1 撤销同一个合并两次：第二次仍答 true，并再写一条 forget 记录', () => {
  it('第二次 untidy 应答 false 且不写表（宿主重发 memory.untidy 时）', () => {
    const db = new DatabaseSync(':memory:')
    const store = new DailyStore(db)
    const a = store.remember('a', 'x', 'alice'), b = store.remember('b', 'y', 'alice')
    const [item] = store.tidy([{ ids: [a.id, b.id], label: 'ab', text: 'xy' }], [])
    expect(store.untidy(item!.id, 'host:owner')).toBe(true)
    const rows = Number(db.prepare('SELECT count(*) AS n FROM memory').get()!.n)
    const again = store.untidy(item!.id, 'host:owner')
    expect({ again, rows: Number(db.prepare('SELECT count(*) AS n FROM memory').get()!.n) }).toEqual({ again: false, rows })
  })
  it('产物已被后来的 tidy 合并时，重复撤销同样只写一次', () => {
    const db = new DatabaseSync(':memory:')
    const store = new DailyStore(db)
    const a = store.remember('a', 'x', 'alice'), b = store.remember('b', 'y', 'alice'), c = store.remember('c', 'z', 'alice')
    const [first] = store.tidy([{ ids: [a.id, b.id], label: 'ab', text: 'xy' }], [])
    if (first?.kind !== 'merge') throw new Error('expected a merge')
    store.tidy([{ ids: [first.memory, c.id], label: 'abc', text: 'xyz' }], [])
    expect(store.untidy(first.id, 'host:owner')).toBe(true)
    const rows = Number(db.prepare('SELECT count(*) AS n FROM memory').get()!.n)
    expect(store.untidy(first.id, 'host:owner')).toBe(false)
    expect(Number(db.prepare('SELECT count(*) AS n FROM memory').get()!.n)).toBe(rows)
  })
})
