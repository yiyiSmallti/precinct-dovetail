/**
 * 「改设置要人确认」。
 * C-1（静态审计）：src/ 里写设置／提示词的入口只有 Confirmations.settled（origin 'confirmed'）和来源同步（'sync'）；
 *     没有别的调用方以 'tool' 或 'panel' 直接保存，saveSettings 只在 settings.ts 里。
 * C-2（随机序列）：真实 Confirmations ＋ 假 Settings：保存只发生在「对一条 pending、未过期的提议点了 confirm」时，
 *     保存的正是提议里的那个改动，每条提议至多保存一次；伪造的 messageId、别的按钮、重放都不保存。
 * 运行：npx vitest run --config vitest.invariants.config.ts tests/invariants/confirmations.invariant.test.ts
 */
import '../../src/app/runtime.ts'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import fc from 'fast-check'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Confirmations, type ConfirmationsHost } from '../../src/app/confirmations.ts'
import { trigger } from './engine-harness.ts'

const RUNS = Number(process.env.INVARIANT_RUNS ?? 300)
const SRC = join(import.meta.dirname, '../../src')

function files(dir: string): string[] {
  return readdirSync(dir).flatMap(name => { const p = join(dir, name); return statSync(p).isDirectory() ? files(p) : p.endsWith('.ts') ? [p] : [] })
}

describe('C-1 写设置／提示词的调用点只有确认和同步', () => {
  it('静态审计 src/', () => {
    const hits: string[] = []
    for (const file of files(SRC)) {
      const text = readFileSync(file, 'utf8')
      const rel = file.slice(SRC.length + 1)
      for (const m of text.matchAll(/settings\.(save|pause)\(([^)]*)\)/g)) hits.push(`${rel}: ${m[0]}`)
      for (const m of text.matchAll(/savePrompts\([^)]*\)/g)) hits.push(`${rel}: ${m[0]}`)
      for (const m of text.matchAll(/\.saveSettings\(/g)) hits.push(`${rel}: ${m[0]}`)
    }
    const origins = hits.flatMap(hit => [...hit.matchAll(/'(panel|tool|sync|confirmed)'/g)].map(m => m[1]))
    expect(origins).not.toContain('tool')
    expect(origins).not.toContain('panel')
    // 只有 confirmations.ts、settings.ts（同步与 write 内部）、prompts.ts（定义）、runtime.ts（把 savePrompts 绑成 'confirmed'）。
    const where = new Set(hits.map(hit => hit.split(':')[0]))
    expect([...where].sort()).toEqual(['app/confirmations.ts', 'app/prompts.ts', 'app/runtime.ts', 'app/settings.ts'])
    expect(hits.filter(hit => hit.startsWith('app/runtime.ts')).every(hit => hit.includes("'confirmed'"))).toBe(true)
  })
})

type Op =
  | { kind: 'propose'; t: number; x: number; pause: boolean }
  | { kind: 'click'; p: number; action: 'confirm' | 'reject' | 'later' | 'mismatch' }
  | { kind: 'forged'; id: string }
  | { kind: 'external' }
  | { kind: 'time'; hours: number }

const opArb: fc.Arbitrary<Op> = fc.oneof(
  { weight: 3, arbitrary: fc.record({ kind: fc.constant('propose' as const), t: fc.nat(3), x: fc.nat(3), pause: fc.boolean() }) },
  { weight: 4, arbitrary: fc.record({ kind: fc.constant('click' as const), p: fc.nat(20), action: fc.constantFrom<'confirm' | 'reject' | 'later' | 'mismatch'>('confirm', 'reject', 'later', 'mismatch') }) },
  fc.record({ kind: fc.constant('forged' as const), id: fc.string({ maxLength: 12 }) }),
  fc.record({ kind: fc.constant('external' as const) }),
  fc.record({ kind: fc.constant('time' as const), hours: fc.integer({ min: 1, max: 30 }) }),
)

class Conflict extends Error {}
Object.defineProperty(Conflict, 'name', { value: 'SettingsConflict' })

function fixture() {
  const kv = new Map<string, unknown>()
  const state = { eval: { revision: 0, value: { x: 0 } }, pause: { revision: 0, value: { paused: false } } }
  const saves: { block: string; value: unknown; revision: number; origin: string }[] = []
  const host: ConfirmationsHost = {
    store: {
      get: ((k: string) => structuredClone(kv.get(k))) as never,
      set: ((k: string, v: unknown) => { kv.set(k, structuredClone(v)) }) as never,
      atomic: (<T>(work: () => T) => { const copy = new Map(kv); try { return work() } catch (e) { kv.clear(); for (const [k, v] of copy) kv.set(k, v); throw e } }) as never,
      triggers: undefined as never,
      storedSettings: (() => ({ paused: state.pause.value.paused })) as never,
      blockRevision: ((block: 'eval' | 'pause') => state[block].revision) as never,
    },
    settings: {
      preview: (async (block: 'eval', value: { x: number }, revision: number) => {
        if (state[block].revision !== revision) throw new Conflict('moved')
        return state[block].value.x === value.x ? [] : [{ path: 'x', from: state[block].value.x, to: value.x }]
      }) as never,
      save: (async (block: 'eval', value: { x: number }, revision: number, origin: string, within?: () => void) => {
        if (state[block].revision !== revision) throw new Conflict('moved')
        saves.push({ block, value, revision, origin }); state[block] = { revision: revision + 1, value }; within?.()
        return {}
      }) as never,
      pause: (async (paused: boolean, origin: string, within?: () => void) => {
        saves.push({ block: 'pause', value: { paused }, revision: state.pause.revision, origin })
        state.pause = { revision: state.pause.revision + 1, value: { paused } }; within?.()
        return { paused }
      }) as never,
    },
    prompts: { changes: () => [] } as never,
    sessions: { notify: () => {} } as never,
    outbox: { send: () => {} },
    savePrompts: async () => { throw new Error('not in this model') },
  }
  const confirmations = new Confirmations(host)
  confirmations.confirmable(['chat'])
  return { confirmations, state, saves, kv }
}

afterEach(() => { vi.useRealTimers() })

describe('C-2 只有对 pending、未过期提议的 confirm 才保存，且保存的就是提议的改动、至多一次', () => {
  it('随机提议／点击／伪造／外部修改／时间流逝', async () => {
    await fc.assert(fc.asyncProperty(fc.array(opArb, { minLength: 1, maxLength: 30 }), async ops => {
      vi.useFakeTimers({ toFake: ['Date'] })
      vi.setSystemTime(new Date('2026-12-01T00:00:00Z'))
      const { confirmations, state, saves } = fixture()
      const proposals: { id: string; change: { kind: string; value?: unknown; paused?: boolean } ; at: number; answered?: string; applied: boolean }[] = []
      for (const op of ops) {
        const before = saves.length
        if (op.kind === 'propose') {
          const t = trigger(`t${op.t}`)
          const change = op.pause ? { kind: 'pause' as const, paused: !state.pause.value.paused }
            : { kind: 'settings' as const, block: 'eval' as const, value: { x: op.x }, revision: state.eval.revision }
          const result = await confirmations.propose(t, change).catch(() => undefined) as { proposal?: string } | undefined
          if (result?.proposal && !proposals.some(p => p.id === result.proposal)) proposals.push({ id: result.proposal, change, at: Date.now(), applied: false })
          expect(saves.length).toBe(before)
        } else if (op.kind === 'click') {
          if (!proposals.length) continue
          const p = proposals[op.p % proposals.length]!
          const [actionId, kind] = op.action === 'mismatch' ? ['confirm', 'reject'] : [op.action, op.action]
          const answer = await confirmations.settled({ messageId: `confirm:${p.id}`, actionId, kind })
          const firstAnswer = !p.answered && actionId === kind && actionId !== 'later'
          const live = firstAnswer && op.action === 'confirm' && Date.now() - p.at <= 24 * 3600_000
          if (saves.length > before) {
            // 保存了：必须是第一次有效回答、confirm、未过期；保存的值就是提议的值。
            expect(live).toBe(true)
            expect(saves.length).toBe(before + 1)
            const saved = saves.at(-1)!
            expect(saved.origin).toBe('confirmed')
            if (p.change.kind === 'pause') expect(saved.value).toEqual({ paused: p.change.paused })
            else expect(saved.value).toEqual(p.change.value)
            expect(answer.applied).toBe(true)
            p.applied = true
          } else if (p.answered && p.answered === op.action) {
            // 没保存：同一次点击的重放（宿主按 messageId 重发）给出与第一次相同的 applied。
            expect(answer.applied).toBe(p.applied)
          }
          if (firstAnswer) p.answered = op.action
        } else if (op.kind === 'forged') {
          const answer = await confirmations.settled({ messageId: op.id, actionId: 'confirm', kind: 'confirm' })
          expect(answer.applied).toBe(false)
          expect(saves.length).toBe(before)
        } else if (op.kind === 'external') {
          state.eval = { revision: state.eval.revision + 1, value: { x: state.eval.value.x } }
          state.pause = { revision: state.pause.revision + 1, value: state.pause.value }
        } else vi.setSystemTime(Date.now() + op.hours * 3600_000)
      }
      // 每条提议至多保存一次。
      expect(saves.length).toBeLessThanOrEqual(proposals.length)
    }), { numRuns: RUNS })
  })
})
