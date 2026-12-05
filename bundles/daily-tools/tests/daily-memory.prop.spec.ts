// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { DatabaseSync } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import { DailyStore } from '../src/app/daily.ts'

type Op = { kind: 'remember' } | { kind: 'forget'; pick: number } | { kind: 'merge'; picks: number[] } | { kind: 'drop'; pick: number } | { kind: 'untidy'; pick: number }

describe('daily memory tidy properties', () => {
  // [N08 c31eaef] Tidies and their undos in any order: a memory is live exactly when it was
  // written by hand or by a tidy that stands (done, not undone), and no standing tidy and no
  // forget by hand took it away. In particular, undoing two tidies that merged the same memory
  // in turn does not bring back the one in between.
  it('keeps the live memories that the standing tidies leave', () => {
    const op = fc.oneof(
      fc.constant<Op>({ kind: 'remember' }),
      fc.nat(3).map<Op>(pick => ({ kind: 'forget', pick })),
      fc.array(fc.nat(3), { minLength: 1, maxLength: 3 }).map<Op>(picks => ({ kind: 'merge', picks })),
      fc.array(fc.nat(3), { minLength: 2, maxLength: 3 }).map<Op>(picks => ({ kind: 'merge', picks })),
      fc.nat(3).map<Op>(pick => ({ kind: 'drop', pick })),
      fc.nat(3).map<Op>(pick => ({ kind: 'untidy', pick })),
      fc.nat(3).map<Op>(pick => ({ kind: 'untidy', pick })))
    fc.assert(fc.property(fc.array(op, { minLength: 1, maxLength: 25 }), ops => {
      const store = new DailyStore(new DatabaseSync(':memory:'))
      // The model: who wrote each memory, which forgets stand, and which tidies stand.
      const writtenBy = new Map<string, string | undefined>() // memory → tidy item that wrote it
      const forgetsOf = new Map<string, string[]>() // tidy item → memories it forgot
      const byHand = new Set<string>()
      const standing = new Set<string>()
      const items: string[] = []
      const live = () => [...writtenBy.keys()].filter(id => {
        const item = writtenBy.get(id)
        if (item && !standing.has(item)) return false
        if (byHand.has(id)) return false
        return ![...standing].some(t => forgetsOf.get(t)!.includes(id))
      })
      for (const o of ops) {
        const now = live()
        if (o.kind === 'remember') writtenBy.set(store.remember('l', 't', 'me').id, undefined)
        else if (o.kind === 'forget' && now.length) {
          const id = now[o.pick % now.length]!
          expect(store.forget(id, 'r', 'me')).toBe(true)
          byHand.add(id)
        } else if (o.kind === 'merge' && now.length) {
          const ids = [...new Set(o.picks.map(p => now[p % now.length]!))]
          const [item] = store.tidy([{ ids, label: 'm', text: 'merged' }], [])
          items.push(item!.id); standing.add(item!.id); forgetsOf.set(item!.id, ids); writtenBy.set((item as { memory: string }).memory, item!.id)
        } else if (o.kind === 'drop' && now.length) {
          const id = now[o.pick % now.length]!
          const [item] = store.tidy([], [{ id, reason: 'old' }])
          items.push(item!.id); standing.add(item!.id); forgetsOf.set(item!.id, [id])
        } else if (o.kind === 'untidy' && items.length) {
          const item = items[o.pick % items.length]!
          store.untidy(item, 'me')
          standing.delete(item)
        }
        expect(store.memories(undefined, 1000).map(m => m.id).sort(), JSON.stringify(ops)).toEqual(live().sort())
      }
    }), { numRuns: 1000 })
  })
})
