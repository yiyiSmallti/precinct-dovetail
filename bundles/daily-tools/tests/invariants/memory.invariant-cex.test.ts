/**
 * 记忆 tidy 的反例（预期失败）。运行：INVARIANTS_CEX=1 npx vitest run --config vitest.invariants.config.ts tests/invariants/memory.invariant-cex.test.ts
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
    expect({ again, rows: Number(db.prepare('SELECT count(*) AS n FROM memory').get()!.n) }).toEqual({ again: false, rows }) // 实际：{ again: true, rows: rows + 1 }
  })
})
