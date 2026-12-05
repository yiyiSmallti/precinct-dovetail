/**
 * Ticket 状态机的反例测试转正（原在 tickets.invariant-cex.test.ts，CEX-T-1/2/3）：修复后不变量成立，随 `pnpm test` 运行。
 * 清单：invariants/dovetail-daily-tools.md T-4、T-6、T-9。
 */
import '../../src/app/runtime.ts'
import { describe, expect, it } from 'vitest'
import { latestAssignment } from '../../src/core/index.ts'
import { harness, trigger, type Harness } from './engine-harness.ts'

/** 接受一个 Ticket、让它跑起来，拆成 A、B（B after A），A 跑起来。返回三者的 id。 */
function splitWithDependency(h: Harness) {
  const parent = h.accept('1', 't1')
  h.launch(parent)
  h.engine.split(parent, [{ title: 'A', scope: 'a' }, { title: 'B', scope: 'b', after: 0 }], ['A', 'B'])
  h.launch('A')
  return { parent, a: 'A', b: 'B' }
}
/** 一条人的新消息（在新线程上），由主 Session 附到 `ticketId`（orchestrator 的 attach 工具）。 */
function attachMessage(h: Harness, ticketId: string, id: string) {
  h.engine.receive(trigger(id, { threads: [{ source: 'chat', id: `x${id}` }], channel: { source: 'chat', thread: `x${id}`, address: { message: id } } }))
  h.engine.attach(ticketId, id)
}

describe('CEX-T-1（T-4 AfterRespected）依赖的兄弟被消息唤醒后，与依赖它、复用它 worktree 的兄弟同时有 worker', () => {
  it('B 在跑时 A 不应被恢复（或 B 应先停）', () => {
    const h = harness()
    const { a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A done' })     // A 结束 → afterChildEnded 放行 B
    h.launch(b)                                                    // B 在 A 的 worktree 里跑
    expect(h.repo.tickets.get(b)!.worktree).toMatchObject({ reuse: a })
    attachMessage(h, a, 'm1')                                      // 人的追问附到 A → Tickets.wake(A)
    h.launch(a)
    const A = h.repo.tickets.get(a)!, B = h.repo.tickets.get(b)!
    // 期望：A 有 worker 时 B 没有（两者共用一个 worktree）。
    expect(latestAssignment(A)?.state === 'running' && latestAssignment(B)?.state === 'running').toBe(false)
  })
  it('等着的消息在 B 结束后唤醒 A，父 Ticket 不会先结算', () => {
    const h = harness()
    const { parent, a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A done' })
    h.launch(b)
    attachMessage(h, a, 'm1')
    expect(h.repo.tickets.get(a)!.ended).toBeDefined()
    h.engine.report(b, { state: 'ready', summary: 'B done' })
    h.launch(a)
    expect(latestAssignment(h.repo.tickets.get(a)!)?.state).toBe('running')
    expect(h.repo.tickets.get(parent)!.ended).toBeUndefined()
  })
})

describe('CEX-T-2（T-6 ChildImpliesParent）父结算之后子被唤醒：父已结束而子在跑，子的新结果不再结算到父', () => {
  it('子 Ticket live 时父应 live；子再结束时父的结算应反映它', () => {
    const h = harness()
    const { parent, a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A v1' })
    h.launch(b)
    h.engine.report(b, { state: 'ready', summary: 'B v1' })      // 所有子结束 → 父按 settlement 结束（completed）
    expect(h.repo.tickets.get(parent)!.ended?.outcome).toBe('completed')
    attachMessage(h, a, 'm2')                                      // A 被唤醒
    h.launch(a)
    h.engine.report(a, { state: 'failed', summary: 'A v2 broke' })
    const P = h.repo.tickets.get(parent)!, A = h.repo.tickets.get(a)!
    expect(A.ended).toBeUndefined()
    // 期望：子 live ⇒ 父 live。
    expect(P.ended).toBeUndefined()
  })
  it('子再结束时父重新结算，汇总是子的新结果，结算 Assignment 的 id 不重复', () => {
    const h = harness()
    const { parent, a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A v1' })
    h.launch(b)
    h.engine.report(b, { state: 'ready', summary: 'B v1' })
    attachMessage(h, a, 'm2')
    h.launch(a)
    h.engine.report(a, { state: 'ready', summary: 'A v2' })
    const P = h.repo.tickets.get(parent)!
    expect(P.ended?.outcome).toBe('completed')
    expect(latestAssignment(P)?.report?.summary).toContain('A: A v2')
    const ids = P.assignments.map(item => item.id)
    expect(new Set(ids).size).toBe(ids.length)
  })
  it('人停掉父 Ticket 之后，附到已完成子 Ticket 的消息不会让它复工', () => {
    const h = harness()
    const { parent, a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A v1' })
    h.launch(b)
    h.engine.stopTicket(parent, 'no more')
    expect(() => attachMessage(h, a, 'm3')).toThrow()
    expect(h.repo.tickets.get(a)!.ended).toBeDefined()
    expect(h.repo.tickets.get(parent)!.ended?.by).toBe('human')
  })
})

describe('CEX-T-3（T-9 NotStuck）带 after 的子 Ticket launch 失败后，人的消息不会像别的 Ticket 那样重新 launch', () => {
  it('对照：没有 after 的 Ticket launch 失败后人回话会重新排 launch；带 after 的应同样', () => {
    const h = harness()
    // 对照组：普通 Ticket，launch 失败（launchFailed → report failed 落在 pending Assignment 上），人回话 → 重新 launch。
    const plain = h.accept('9', 't9')
    h.launches.length = 0
    h.engine.report(plain, { state: 'failed', summary: 'launch failed' })
    attachMessage(h, plain, 'p1')
    expect(h.launches.some(([id]) => id === plain)).toBe(true)
    // 带 after 的子 Ticket：依赖已结束、自己 launch 失败。
    const { a, b } = splitWithDependency(h)
    h.engine.report(a, { state: 'ready', summary: 'A done' })
    h.launches.length = 0                                          // B 的 launch 被取走并失败
    h.engine.report(b, { state: 'failed', summary: 'launch failed' })
    attachMessage(h, b, 'p2')
    // 期望：与对照组一样重新排 launch。
    expect(h.launches.some(([id]) => id === b)).toBe(true)
  })
  it('依赖还没结束时，人的消息不会让带 after 的子 Ticket 提前 launch', () => {
    const h = harness()
    const { b } = splitWithDependency(h)
    h.launches.length = 0
    attachMessage(h, b, 'p3')
    expect(h.launches.some(([id]) => id === b)).toBe(false)
  })
})
