/**
 * 记忆表（DailyStore.remember/forget/tidy/untidy）对照一个集合语义的模型：
 *   live = (人写的 ∪ 所有 tidy 合并出的) − 人忘掉的 − 仍生效的 tidy 的输入 − 已撤销的 tidy 的输出
 * 运行：npx vitest run --config vitest.invariants.config.ts tests/invariants/memory.invariant.test.ts
 */
import '../../src/app/runtime.ts'
import { DatabaseSync } from 'node:sqlite'
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import { DailyStore } from '../../src/app/daily.ts'

const RUNS = Number(process.env.INVARIANT_RUNS ?? 300)

type Op =
  | { kind: 'remember' }
  | { kind: 'forget'; pick: number }
  | { kind: 'tidy'; picks: number[]; split: number; drops: number; stale: boolean }
  | { kind: 'untidy'; pick: number }

const opArb: fc.Arbitrary<Op> = fc.oneof(
  { weight: 3, arbitrary: fc.record({ kind: fc.constant('remember' as const) }) },
  fc.record({ kind: fc.constant('forget' as const), pick: fc.nat(50) }),
  { weight: 3, arbitrary: fc.record({ kind: fc.constant('tidy' as const), picks: fc.array(fc.nat(50), { maxLength: 6 }), split: fc.nat(6), drops: fc.nat(3), stale: fc.boolean() }) },
  { weight: 2, arbitrary: fc.record({ kind: fc.constant('untidy' as const), pick: fc.nat(50) }) },
)

interface Item { inputs: string[]; output?: string; undone: boolean }

function run(ops: Op[]) {
  const store = new DailyStore(new DatabaseSync(':memory:'))
  const written: string[] = []
  const forgotten = new Set<string>()
  const items = new Map<string, Item>()
  const everWritten: string[] = []
  const model = () => {
    const out = new Set<string>([...written, ...[...items.values()].flatMap(i => i.output ? [i.output] : [])])
    for (const id of forgotten) out.delete(id)
    for (const item of items.values()) {
      if (!item.undone) for (const id of item.inputs) out.delete(id)
      else if (item.output) out.delete(item.output)
    }
    return out
  }
  const live = () => new Set(store.memories(undefined, 10_000).map(m => m.id))
  for (const op of ops) {
    const current = [...model()].sort()
    if (op.kind === 'remember') {
      const m = store.remember('l', 't', 'alice'); written.push(m.id); everWritten.push(m.id)
    } else if (op.kind === 'forget') {
      if (!current.length) continue
      const id = current[op.pick % current.length]!
      expect(store.forget(id, 'r', 'alice')).toBe(true)
      forgotten.add(id)
    } else if (op.kind === 'tidy') {
      const chosen = [...new Set(op.picks.map(p => current[p % Math.max(1, current.length)]).filter((id): id is string => !!id))]
      if (op.stale && everWritten.length) {
        const dead = everWritten.find(id => !current.includes(id))
        if (dead) { expect(() => store.tidy([{ ids: [dead], label: 'x', text: 'x' }], [])).toThrow(); expect(live()).toEqual(model()); continue }
      }
      const drops = chosen.slice(0, Math.min(op.drops, chosen.length))
      const rest = chosen.slice(drops.length)
      const cut = rest.length ? op.split % (rest.length + 1) : 0
      const merges = [rest.slice(0, cut), rest.slice(cut)].filter(g => g.length).map(ids => ({ ids, label: 'm', text: 'm' }))
      const result = store.tidy(merges, drops.map(id => ({ id, reason: 'dup' })))
      for (const item of result) {
        items.set(item.id, { inputs: item.from.map(f => f.id), ...item.kind === 'merge' ? { output: item.memory } : {}, undone: false })
        if (item.kind === 'merge') everWritten.push(item.memory!)
      }
    } else {
      const ids = [...items.keys()]
      if (!ids.length) continue
      const id = ids[op.pick % ids.length]!
      store.untidy(id, 'host:owner')
      items.get(id)!.undone = true
    }
    // M-1 活记忆集合与模型一致。
    expect(live()).toEqual(model())
    // M-2 memories() 里 id 唯一。
    const list = store.memories(undefined, 10_000).map(m => m.id)
    expect(new Set(list).size).toBe(list.length)
  }
}

describe('M-1/M-2 记忆 tidy/untidy 与集合模型一致', () => {
  it('任意 remember/forget/tidy/untidy 序列', () => {
    fc.assert(fc.property(fc.array(opArb, { minLength: 1, maxLength: 40 }), run), { numRuns: RUNS })
  })
})

describe('M-3 todo 以 id 去重：同 id 的重复 add 返回第一条', () => {
  it('宿主重发同一个 todo.add', async () => {
    const { Daily } = await import('../../src/app/daily.ts')
    const d = new Daily(new DailyStore(new DatabaseSync(':memory:')), work => work())
    const a = d.addTodo('a', 'alice', undefined, undefined, 'todo-host-1')
    const b = d.addTodo('b', 'alice', undefined, undefined, 'todo-host-1')
    expect(b).toEqual(a)
    expect(d.store.todos().length).toBe(1)
  })
})
