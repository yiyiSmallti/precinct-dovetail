/**
 * Effects 有序种类（relay / notice）的反例（预期失败）。
 * 运行：INVARIANTS_CEX=1 npx vitest run --config vitest.invariants.config.ts tests/invariants/effects.invariant-cex.test.ts
 *
 * Effects 的 seq 计数器只在构造时取 MAX(seq)，此后只在本进程里自增；effect 表随 replica 复制，seq 列原样到达。
 * 接手的引擎（cloud）在 replica.apply 之后新排的 relay 拿到比复制来的旧 relay 小的 seq，
 * 有序种类按 `ORDER BY seq` 取第一行，于是新的先送达主 Session。
 */
import '../../src/app/runtime.ts'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import { Effects } from '../../src/app/effects.ts'
import { Replica, type StreamChange } from '../../src/app/replica.ts'
import { Store } from '../../src/app/store.ts'
import { HealthBoard } from '../../src/infra/health.ts'

const dirs: string[] = []
afterEach(() => { for (const d of dirs.splice(0)) rmSync(d, { recursive: true, force: true }) })
function engine(origin: string) {
  const dir = mkdtempSync(join(tmpdir(), `inv-effects-${origin}-`)); dirs.push(dir)
  const store = new Store(join(dir, 'db.sqlite'))
  const replica = new Replica(store.db, work => store.atomic(work))
  replica.enable(origin)
  const effects = new Effects(store, new HealthBoard())
  return { store, replica, effects }
}

describe('CEX-E-1 换到另一处运行后，新排的 relay 插到复制来的旧 relay 前面', () => {
  it('relay 应按排队先后送达主 Session', async () => {
    // 设备上的引擎跑了一阵：seq 随进程增长（这里排了又取消 40 条 notice 来模拟），然后排了一条人的追问 relay，
    // 还没送达就离线了（或 quiesce 之后 notice 仍排着）。
    const device = engine('device')
    for (let i = 0; i < 40; i++) { device.store.atomic(() => { device.effects.enqueue('notice', `n${i}`, { value: {}, summary: '' }) }); device.effects.cancel('notice', `n${i}`) }
    device.store.atomic(() => { device.effects.enqueue('relay', 'old', { text: 'first message' }) })
    const stream: StreamChange[] = device.replica.pending().map(c => ({ seq: c.n, table: c.table, pk: c.pk, op: c.op, row: c.row, origin_instance: 'device' }))
    device.store.close()

    // 云端的引擎接手：effect 表是空的，Effects 的 seq 从 0 开始；replica.apply 带来 seq=41 的旧 relay。
    const cloud = engine('cloud')
    cloud.replica.apply(stream)
    expect(cloud.effects.pending('relay', 'old')).toBe(true)
    const delivered: string[] = []
    cloud.effects.handle('relay', async (_payload, key) => { delivered.push(key) }, { ordered: true })
    // 接手之后人又说了一句：
    cloud.store.atomic(() => { cloud.effects.enqueue('relay', 'new', { text: 'second message' }) })
    cloud.effects.start()
    await cloud.effects.idle()
    cloud.store.close()
    expect(delivered).toEqual(['old', 'new']) // 实际：['new', 'old']
  })
})

describe('CEX-E-1b 同一问题在正常交接路径上：quiesce 只看 relay，不看 notice；留下的 notice 被接手方新排的 notice 插队', () => {
  it('notice 应按排队先后注入主 Session', async () => {
    const device = engine('device')
    for (let i = 0; i < 40; i++) { device.store.atomic(() => { device.effects.enqueue('relay', `r${i}`, { text: '' }) }); device.effects.cancel('relay', `r${i}`) }
    // 设备答 engine.idle 时 relay 已空（Runtime.quiesce 只查 effects.pending('relay')），但还有一条 notice 排着。
    device.store.atomic(() => { device.effects.enqueue('notice', 'proposed-change:p1', { value: { outcome: 'applied' }, summary: 'older' }) })
    expect(device.effects.pending('relay')).toBe(false)
    const stream: StreamChange[] = device.replica.pending().map(c => ({ seq: c.n, table: c.table, pk: c.pk, op: c.op, row: c.row, origin_instance: 'device' }))
    device.store.close()
    const cloud = engine('cloud')
    cloud.replica.apply(stream)
    const injected: string[] = []
    cloud.effects.handle('notice', async (_payload, key) => { injected.push(key) }, { ordered: true })
    cloud.store.atomic(() => { cloud.effects.enqueue('notice', 'prompts', { value: {}, summary: 'newer' }) })
    cloud.effects.start()
    await cloud.effects.idle()
    cloud.store.close()
    expect(injected).toEqual(['proposed-change:p1', 'prompts']) // 实际：['prompts', 'proposed-change:p1']
  })
})
