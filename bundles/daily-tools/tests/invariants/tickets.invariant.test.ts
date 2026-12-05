/**
 * Ticket / Assignment 状态机的不变量，对真实 Engine 做随机操作序列（fast-check 命令式）。与 TLA+ 规格
 * invariants/proofs/dovetail-daily-tools/TicketSplit.tla 的不变量一一对应（T-1 … T-9）；TLC 找到反例的两条
 * （T-4 AfterRespected、T-6 ChildImpliesParent）不在这里断言，见 tickets.invariant-cex.test.ts。
 */
import '../../src/app/runtime.ts'
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import { latestAssignment, waitsForPerson, type Ticket } from '../../src/core/index.ts'
import { harness, trigger, type Harness } from './engine-harness.ts'

const RUNS = Number(process.env.INVARIANT_RUNS ?? 300)

type Op =
  | { kind: 'accept'; gated: boolean }
  | { kind: 'split'; t: number; dependent: boolean }
  | { kind: 'launch'; t: number }
  | { kind: 'deliver' }
  | { kind: 'report'; t: number; state: 'ready' | 'failed' | 'progress' | 'dropped' | 'blocked' | 'waiting' }
  | { kind: 'stop'; t: number }
  | { kind: 'plan'; t: number; change: 'start' | 'return' | 'cancel' | 'executor' }
  | { kind: 'retry'; t: number }
  | { kind: 'message'; t: number }
  | { kind: 'interrupted'; t: number }

const opArb: fc.Arbitrary<Op> = fc.oneof(
  fc.record({ kind: fc.constant('accept' as const), gated: fc.boolean() }),
  fc.record({ kind: fc.constant('split' as const), t: fc.nat(9), dependent: fc.boolean() }),
  fc.record({ kind: fc.constant('launch' as const), t: fc.nat(9) }),
  fc.record({ kind: fc.constant('deliver' as const) }),
  fc.record({ kind: fc.constant('report' as const), t: fc.nat(9), state: fc.constantFrom<'ready' | 'failed' | 'progress' | 'dropped' | 'blocked' | 'waiting'>('ready', 'failed', 'progress', 'dropped', 'blocked', 'waiting') }),
  fc.record({ kind: fc.constant('stop' as const), t: fc.nat(9) }),
  fc.record({ kind: fc.constant('plan' as const), t: fc.nat(9), change: fc.constantFrom<'start' | 'return' | 'cancel' | 'executor'>('start', 'return', 'cancel', 'executor') }),
  fc.record({ kind: fc.constant('retry' as const), t: fc.nat(9) }),
  fc.record({ kind: fc.constant('message' as const), t: fc.nat(9) }),
  fc.record({ kind: fc.constant('interrupted' as const), t: fc.nat(9) }),
)

/** 跑一串操作；Engine 以 UserError 拒绝的操作视为「不允许」，跳过。 */
function run(ops: Op[], check: (h: Harness) => void) {
  const h = harness({}, { isProjectDispatch: t => t.meta.gated === true })
  let n = 0
  const ids = () => h.repo.tickets.list().map(t => t.id).sort()
  const pick = (t: number) => { const all = ids(); return all.length ? all[t % all.length]! : undefined }
  for (const op of ops) {
    try {
      if (op.kind === 'accept') h.accept(`a${++n}`, `th${n}`, { meta: { gated: op.gated } })
      else if (op.kind === 'deliver') h.deliver()
      else {
        const id = pick(op.t)
        if (!id) continue
        const ticket = h.repo.tickets.get(id)!
        switch (op.kind) {
          case 'split': h.engine.split(id, [{ title: 'c0', scope: 'c0' }, { title: 'c1', scope: 'c1', ...op.dependent ? { after: 0 } : {} }],
            [`${id}-c0-${n}`, `${id}-c1-${n++}`]); break
          case 'launch': h.launch(id); break
          case 'report': h.engine.report(id, { state: op.state, summary: op.state }); break
          case 'stop': h.engine.stopTicket(id, 'stop'); break
          case 'plan': h.engine.planUpdate(id, op.change === 'executor' ? { kind: 'executor', executor: 'x' } : op.change === 'return' ? { kind: 'return' }
            : { kind: op.change } as never); break
          case 'retry': h.engine.retryTicket(id); break
          case 'interrupted': { const a = latestAssignment(ticket); if (a?.state === 'running') h.engine.assignmentInterrupted(id, a.id); break }
          case 'message': {
            const tid = `m${++n}`
            h.engine.receive(trigger(tid, { threads: [{ source: 'chat', id: `mt${n}` }], channel: { source: 'chat', thread: `mt${n}`, address: { message: tid } } }))
            h.engine.attach(id, tid)
            break
          }
        }
      }
    } catch (error) {
      if (!(error instanceof Error) || error.constructor.name !== 'UserError') throw error
    }
    check(h)
  }
}
/** 排着、且 launch 效果真会启动的 Assignment（launch 处理器只认 live、最新、pending 的）。 */
const queued = (h: Harness, t: Ticket) => {
  const latest = latestAssignment(t)
  return !t.ended && latest?.state === 'pending' && h.launches.some(([ticketId, assignmentId]) => ticketId === t.id && assignmentId === latest.id)
}
const afterMet = (h: Harness, t: Ticket) => !t.after || !!h.repo.tickets.get(t.after)?.ended
const ancestorAwaiting = (h: Harness, t: Ticket): boolean => {
  for (let id = t.parent; id;) { const p = h.repo.tickets.get(id); if (p?.awaitingStart) return true; id = p?.parent }
  return false
}

function invariants(h: Harness) {
  for (const t of h.repo.tickets.list()) {
    const open = t.assignments.filter(a => a.state !== 'ended')
    // T-5 至多一个没结束的 Assignment，且是最新的那个。
    expect(open.length).toBeLessThanOrEqual(1)
    if (open.length) expect(open[0]).toBe(latestAssignment(t))
    // T-1 结束的 Ticket：所有 Assignment 都结束，没有 undelivered，没有 attention。
    if (t.ended) { expect(open).toEqual([]); expect(t.attention).toBeUndefined() }
    // T-2 等开工确认的不跑、不排 launch。
    if (t.awaitingStart) { expect(latestAssignment(t)?.state).not.toBe('running'); expect(queued(h, t)).toBe(false) }
    // T-3 已拆分的父没有自己的 worker。
    if (t.split) { expect(open).toEqual([]); expect(queued(h, t)).toBe(false) }
    // T-8 undelivered 引用存在的 Input，Input id 唯一。
    const inputIds = t.inputs.map(i => i.id)
    expect(new Set(inputIds).size).toBe(inputIds.length)
    for (const id of t.undelivered) expect(inputIds).toContain(id)
    // T-9 不变量（安全形式的不卡死）在 cex 里另测：带 after 的子 Ticket launch 失败后人的消息不会重新 launch。
    if (!t.ended && !t.split && !t.after && latestAssignment(t)?.state === 'pending' && !queued(h, t)) {
      expect(t.awaitingStart || ancestorAwaiting(h, t) || waitsForPerson(t) || !afterMet(h, t)
        // 一次 launch 失败后（report failed 落在 pending 上），在人回话之前保持不动是设计如此。
        || latestAssignment(t)?.report?.state === 'failed').toBe(true)
    }
    if (process.env.INVARIANTS_ALL) {
      // T-4（TLC 反例）：带 after 的子 Ticket 跑或排 launch 时，它等的兄弟已结束。
      if (t.after && (latestAssignment(t)?.state === 'running' || queued(h, t))) expect(h.repo.tickets.get(t.after)?.ended).toBeDefined()
      // T-6（TLC 反例）：子 Ticket live ⇒ 父 live。
      if (t.parent && !t.ended) expect(h.repo.tickets.get(t.parent)?.ended).toBeUndefined()
    }
  }
}

describe('T-1/2/3/5/8/9 Ticket 状态机（真实 Engine，随机操作序列）', () => {
  it('任意操作序列之后各不变量都成立', () => {
    fc.assert(fc.property(fc.array(opArb, { minLength: 1, maxLength: 40 }), ops => { run(ops, invariants) }), { numRuns: RUNS })
  })
})
