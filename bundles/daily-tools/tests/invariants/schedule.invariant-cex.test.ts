/**
 * 日程的反例（预期失败）。运行：INVARIANTS_CEX=1 npx vitest run --config vitest.invariants.config.ts tests/invariants/schedule.invariant-cex.test.ts
 * 每个用例断言的是「应该成立」的行为，所以在当前代码上失败；失败信息即实际行为。清单见 invariants/dovetail-daily-tools.md。
 */
import '../../src/app/runtime.ts'
import { DatabaseSync } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import { Daily, DailyStore, nextOccurrence, parseRule, type ScheduleLink } from '../../src/app/daily.ts'
import { referenceOccurrences, wallOf } from './schedule-reference.ts'

function chain(start: string, timezone: string, recurrence: string, limit = 20): string[] {
  const out = [start]
  for (let fired = 0; out.length < limit; fired++) {
    const next = nextOccurrence({ at: out.at(-1)!, recurrence, timezone, fired }, out.at(-1)!, start)
    if (!next) break
    out.push(next)
  }
  return out
}
const local = (at: string, timezone: string) => { const w = wallOf(Date.parse(at), timezone); return `${w.year}-${w.month}-${w.day} ${w.hour}:${String(w.minute).padStart(2, '0')}` }
function daily() {
  const calls: { method: string; params: any }[] = []
  const link: ScheduleLink = { request: async (method, params) => { calls.push({ method, params }); return { ok: true } }, notify: () => {} }
  const instance = new Daily(new DailyStore(new DatabaseSync(':memory:')), work => work())
  instance.attach(link)
  return { daily: instance, calls }
}

describe('CEX-S-1 只写日期的 UNTIL 按 UTC 当天 23:59:59 截止，而不是日程时区里的那一天', () => {
  it('洛杉矶每天 18:00、UNTIL=20261231：12 月 31 日那次应发生', () => {
    // 2026-12-29T02:00Z = 洛杉矶 12-28 18:00
    const got = chain('2026-12-29T02:00:00.000Z', 'America/Los_Angeles', 'FREQ=DAILY;UNTIL=20261231').map(at => local(at, 'America/Los_Angeles'))
    expect(got).toContain('2026-12-31 18:00') // 实际：只到 12-30 18:00
  })
  it('奥克兰每天 09:00、UNTIL=20261231：2027 年 1 月 1 日那次不应发生', () => {
    // 2026-12-29T20:00Z = 奥克兰 12-30 09:00（NZDT +13）
    const got = chain('2026-12-29T20:00:00.000Z', 'Pacific/Auckland', 'FREQ=DAILY;UNTIL=20261231').map(at => local(at, 'Pacific/Auckland'))
    expect(got).not.toContain('2027-1-1 9:00') // 实际：多发了 2027-01-01 09:00
  })
})

describe('CEX-S-2 INTERVAL 没有上界：DAILY 的大 INTERVAL 让 schedule.fired 永远抛错，日程卡住', () => {
  it('建得成功（parseRule 接受），到点 fired 应前进或结束，而不是抛 RangeError', async () => {
    const { daily: d } = daily()
    const at = '2026-12-10T01:00:00.000Z'
    expect(() => parseRule('FREQ=DAILY;INTERVAL=100000000')).not.toThrow()
    await d.create({ id: 'sch-x', at, timezone: 'Asia/Shanghai', recurrence: 'FREQ=DAILY;INTERVAL=100000000', action: { kind: 'notify', text: 'x' },
      createdBy: { source: 'chat', id: 'alice' } })
    // 宿主按协议把没答好的 fired 重放；每次都抛，日程停在原地。
    await expect(d.fired('sch-x', at)).resolves.toEqual({ ok: true }) // 实际：RangeError: Invalid time value
  })
})

describe('CEX-S-3 WEEKLY 的大 INTERVAL 让 nextOccurrence 同步循环 7×INTERVAL 次，阻塞事件循环', () => {
  it('INTERVAL=1000000 的下一次应在 200ms 内算完', () => {
    const begin = performance.now()
    nextOccurrence({ at: '2026-12-01T01:00:00.000Z', timezone: 'UTC', recurrence: 'FREQ=WEEKLY;INTERVAL=1000000' }, '2026-12-01T01:00:00.000Z')
    expect(performance.now() - begin).toBeLessThan(200) // 实际：数秒（与 INTERVAL 成正比，在 firedNow 的事务里同步执行）
  })
})

describe('CEX-S-4 一整天被跳过时（Pacific/Apia 2011-12-30），INTERVAL>1 的 DAILY 此后永久错开一天', () => {
  it('隔天 09:00 从 2011-12-26 起：应与逐日枚举的参照一致', () => {
    // 2011-12-26 09:00 Apia（-10）= 19:00Z
    const start = '2011-12-26T19:00:00.000Z'
    const got = chain(start, 'Pacific/Apia', 'FREQ=DAILY;INTERVAL=2', 6).map(at => local(at, 'Pacific/Apia'))
    const want = referenceOccurrences(start, 'Pacific/Apia', { freq: 'DAILY', interval: 2 }, 6).map(at => local(at, 'Pacific/Apia'))
    expect(got).toEqual(want) // 实际：12-31 之后变成 1-2、1-4…（参照：1-1、1-3…）
  })
})

describe('CEX-S-5 wire() 漏掉了引擎自己记的 start：schedule.set 外发了协议没有的字段', () => {
  it('第一次 fired 之后发给宿主的 Schedule 只应有协议字段', async () => {
    const { daily: d, calls } = daily()
    await d.create({ id: 'sch-1', at: '2026-12-10T01:00:00.000Z', timezone: 'Asia/Shanghai', recurrence: 'FREQ=DAILY',
      action: { kind: 'notify', text: 'x' }, createdBy: { source: 'chat', id: 'alice' } })
    await d.fired('sch-1', '2026-12-10T01:00:00.000Z')
    const sent = calls.filter(call => call.method === 'schedule.set').at(-1)!.params.schedule
    expect(Object.keys(sent).sort()).toEqual(['action', 'at', 'createdBy', 'id', 'recurrence', 'timezone']) // 实际：多了 start
    // schedule_list 工具的返回同样带 start（daily.store.schedules().map(wire)）。
  })
})

describe('CEX-S-6 对已有 id 的 create 失败时回滚成「删除」，丢掉原来那条（当前调用方不可达）', () => {
  it('第二次 create 同 id 被宿主拒绝后，原日程应还在', async () => {
    const d = new Daily(new DailyStore(new DatabaseSync(':memory:')), work => work())
    let fail = false
    d.attach({ request: async () => { if (fail) throw new Error('refused'); return { ok: true } }, notify: () => {} })
    const schedule = { id: 'sch-1', at: '2026-12-10T01:00:00.000Z', timezone: 'UTC', action: { kind: 'notify' as const, text: 'x' }, createdBy: { source: 'chat', id: 'a' } }
    await d.create(schedule)
    fail = true
    await d.create({ ...schedule, at: '2026-12-11T01:00:00.000Z' }).catch(() => {})
    expect(d.store.schedule('sch-1')?.at).toBe('2026-12-10T01:00:00.000Z') // 实际：undefined，宿主那边仍有 12-10 那条
  })
})
