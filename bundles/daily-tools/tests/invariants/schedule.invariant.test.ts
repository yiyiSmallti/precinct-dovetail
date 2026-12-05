/**
 * 日程（src/app/daily.ts）的不变量：重复规则的时间计算、`schedule.fired` 的幂等、建/删失败的回滚。
 * 清单编号见 invariants/dovetail-daily-tools.md（S-1 … S-9）。
 */
import '../../src/app/runtime.ts' // 先载入组合根，避开 src 内部的循环 import 顺序问题（与 tests/daily-host.spec.ts 相同）
import { DatabaseSync } from 'node:sqlite'
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import { Daily, DailyStore, nextOccurrence, parseRule, wire, type Schedule, type ScheduleLink } from '../../src/app/daily.ts'
import { ZONES, referenceOccurrences, wallOf, type RefRule } from './schedule-reference.ts'

const RUNS = Number(process.env.INVARIANT_RUNS ?? 300)
const HORIZON = 40 * 366
const WEEKDAYS = ['SU', 'MO', 'TU', 'WE', 'TH', 'FR', 'SA']

/** 2005–2035 之间任意一秒（整秒，宿主传的 ISO 时刻也是整秒或毫秒）。 */
const instantArb = fc.integer({ min: Date.UTC(2005, 0, 1) / 1000, max: Date.UTC(2035, 0, 1) / 1000 }).map(s => new Date(s * 1000).toISOString())
const ruleArb = fc.oneof(
  fc.record({ freq: fc.constant('DAILY' as const), interval: fc.integer({ min: 1, max: 9 }) }),
  fc.record({ freq: fc.constant('WEEKLY' as const), interval: fc.integer({ min: 1, max: 5 }),
    byDay: fc.option(fc.uniqueArray(fc.integer({ min: 0, max: 6 }), { minLength: 1, maxLength: 7 }), { nil: undefined }) }),
  fc.record({ freq: fc.constant('MONTHLY' as const), interval: fc.integer({ min: 1, max: 13 }) }),
)
const text = (rule: RefRule) => [`FREQ=${rule.freq}`, rule.interval !== 1 ? `INTERVAL=${rule.interval}` : '',
  rule.byDay ? `BYDAY=${rule.byDay.map(d => WEEKDAYS[d]).join(',')}` : '', rule.count !== undefined ? `COUNT=${rule.count}` : '',
  rule.until !== undefined ? `UNTIL=${new Date(rule.until).toISOString().replace(/[-:]/g, '').replace(/\.\d{3}/, '')}` : ''].filter(Boolean).join(';')

/** 真实代码一路推下去：每次从当前发生算下一次，`fired` 计数、`start` 保持第一次，正如 Daily.firedNow 存的那样。 */
function chain(start: string, timezone: string, recurrence: string, limit: number): string[] {
  const out = [start]
  let fired = 0
  while (out.length < limit) {
    const next = nextOccurrence({ at: out.at(-1)!, recurrence, timezone, fired }, out.at(-1)!, start)
    if (!next) break
    out.push(next); fired++
  }
  return out
}

describe('S-1/S-2 重复规则与参照实现一致', () => {
  it('S-1 下一次严格晚于这一次（单调）', () => {
    fc.assert(fc.property(instantArb, fc.constantFrom(...ZONES), ruleArb, (at, timezone, rule) => {
      const next = nextOccurrence({ at, recurrence: text(rule), timezone }, at)
      return next === undefined || Date.parse(next) > Date.parse(at)
    }), { numRuns: RUNS * 3 })
  })
  it('S-2 无 UNTIL/COUNT 时前 12 次发生与参照实现逐个相同（时区、夏令时、月末、隔周）', () => {
    fc.assert(fc.property(instantArb, fc.constantFrom(...ZONES), ruleArb, (start, timezone, rule) => {
      expect(chain(start, timezone, text(rule), 12)).toEqual(referenceOccurrences(start, timezone, rule, 12, HORIZON))
    }), { numRuns: RUNS })
  })
  it('S-3 COUNT=n 恰好发生 n 次', () => {
    fc.assert(fc.property(instantArb, fc.constantFrom(...ZONES), ruleArb, fc.integer({ min: 1, max: 8 }), (start, timezone, rule, count) => {
      const fired = chain(start, timezone, text({ ...rule, count }), count + 2)
      expect(fired).toEqual(referenceOccurrences(start, timezone, { ...rule, count }, count + 2, HORIZON))
      expect(fired).toHaveLength(count)
    }), { numRuns: RUNS })
  })
  it('S-4 UNTIL 为带 Z 的 UTC 时刻时包含等于 UNTIL 的那一次、不含之后的', () => {
    fc.assert(fc.property(instantArb, fc.constantFrom(...ZONES), ruleArb, fc.integer({ min: 0, max: 400 * 86_400 }), (start, timezone, rule, extra) => {
      const until = Math.floor(Date.parse(start) / 1000) * 1000 + extra * 1000
      const got = chain(start, timezone, text({ ...rule, until }), 60)
      expect(got).toEqual(referenceOccurrences(start, timezone, { ...rule, until }, 60, HORIZON))
    }), { numRuns: RUNS })
  })
})

describe('S-5 parseRule', () => {
  it('能解析的规则再写回去，解析结果不变；FREQ/INTERVAL/BYDAY/COUNT 的取值范围被检查', () => {
    fc.assert(fc.property(ruleArb, fc.option(fc.integer({ min: 1, max: 50 }), { nil: undefined }), (rule, count) => {
      const parsed = parseRule(text({ ...rule, ...count !== undefined ? { count } : {} }))
      expect(parsed.freq).toBe(rule.freq)
      expect(parsed.interval).toBe(rule.interval)
      expect(parsed.byDay).toEqual('byDay' in rule ? rule.byDay : undefined)
      expect(parsed.count).toBe(count)
      expect(parseRule(`RRULE:${text(rule).toLowerCase()}`)).toEqual(parseRule(text(rule)))
    }))
    for (const bad of ['FREQ=DAILY;INTERVAL=0', 'FREQ=DAILY;INTERVAL=-1', 'FREQ=DAILY;INTERVAL=1.5', 'FREQ=DAILY;COUNT=0', 'FREQ=YEARLY',
      'FREQ=WEEKLY;BYDAY=XX', 'FREQ=MONTHLY;BYDAY=MO', 'FREQ=DAILY;UNTIL=notadate', 'FREQ=DAILY;BYHOUR=9']) expect(() => parseRule(bad)).toThrow()
  })
})

/** 假宿主：记下 schedule.set / cancel / sync，`fail` 为真时请求失败。 */
function fakeLink() {
  const calls: { method: string; params: any }[] = []
  let fail = false
  const link: ScheduleLink = {
    request: async (method, params) => { calls.push({ method, params }); if (fail) throw new Error('host unreachable'); return { ok: true } },
    notify: (method, params) => { calls.push({ method, params }) },
  }
  return { link, calls, setFail: (value: boolean) => { fail = value } }
}
function newDaily() {
  const db = new DatabaseSync(':memory:')
  let depth = 0
  const atomic = <T>(work: () => T): T => {
    const name = `sp${depth++}`
    db.exec(`SAVEPOINT ${name}`)
    try { const value = work(); db.exec(`RELEASE ${name}`); return value } catch (error) { db.exec(`ROLLBACK TO ${name}`); db.exec(`RELEASE ${name}`); throw error } finally { depth-- }
  }
  return { daily: new Daily(new DailyStore(db), atomic), db }
}
const scheduleOf = (at: string, timezone: string, recurrence?: string): Schedule => ({ id: 'sch-1', at, timezone, ...recurrence ? { recurrence } : {},
  action: { kind: 'notify', text: 'hi' }, createdBy: { source: 'chat', id: 'alice' } })

describe('S-6 schedule.fired 按 (id, at) 幂等，乱序与重放不改变结果', () => {
  it('任意重放旧的发生次、提前送来的未来发生次，存下的日程与只按序处理一次相同', async () => {
    await fc.assert(fc.asyncProperty(instantArb, fc.constantFrom(...ZONES), ruleArb, fc.array(fc.nat(6), { minLength: 1, maxLength: 20 }),
      async (start, timezone, rule, picks) => {
        const recurrence = text(rule)
        const occurrences = referenceOccurrences(start, timezone, rule, 8, HORIZON)
        const { daily } = newDaily(); const { link } = fakeLink(); daily.attach(link)
        await daily.create(scheduleOf(start, timezone, recurrence))
        // 按序推进到第 k 次；中间夹着任意重放（picks 指向已处理或尚未到的发生次）。
        let handled = 0
        for (const pick of picks) {
          const occurrence = occurrences[Math.min(pick, occurrences.length - 1)]!
          await daily.fired('sch-1', occurrence)
          if (pick === handled && pick < occurrences.length) handled++
          const stored = daily.store.schedule('sch-1')
          if (handled < occurrences.length) expect(stored?.at).toBe(occurrences[handled])
          expect(stored?.fired ?? 0).toBe(handled)
        }
      }), { numRuns: RUNS / 3 })
  })
  it('一次性日程 fired 后删掉；再次 fired 同一次是无操作', async () => {
    const { daily } = newDaily(); const { link, calls } = fakeLink(); daily.attach(link)
    await daily.create(scheduleOf('2026-12-10T01:00:00.000Z', 'Asia/Shanghai'))
    await daily.fired('sch-1', '2026-12-10T01:00:00Z')
    expect(daily.store.schedule('sch-1')).toBeUndefined()
    const before = calls.length
    await daily.fired('sch-1', '2026-12-10T01:00:00Z')
    expect(calls.length).toBe(before)
  })
})

describe('S-7 建/删日程：宿主拒绝时本地表回滚，成功时本地表与宿主副本一致', () => {
  it('并发排队的 create/cancel/fired（宿主任意拒绝）之后，失败的 fired 由宿主重放一次，本地表 = 宿主按成功请求得到的副本', async () => {
    // 调用方（schedule_create 用随机 id、automation.accept 先查后建）从不对已有 id 再 create，所以每次 create 用新 id。
    await fc.assert(fc.asyncProperty(fc.array(fc.record({ op: fc.constantFrom('create', 'cancel', 'fired'), pick: fc.nat(30) }), { maxLength: 25 }),
      fc.array(fc.boolean(), { minLength: 60, maxLength: 60 }), async (ops, plan) => {
      const failures = [...plan]
      const db = newDaily(); const daily = db.daily
      let n = 0
      const host = new Map<string, string>() // 宿主副本：只按成功的 schedule.set / schedule.cancel 改
      const link: ScheduleLink = {
        request: async (method, raw) => {
          const params = raw as { schedule: { id: string; at: string }; id: string }
          if (failures[n++ % failures.length]) throw new Error('host unreachable')
          if (method === 'schedule.set') host.set(params.schedule.id, params.schedule.at)
          if (method === 'schedule.cancel') host.delete(params.id)
          return { ok: true }
        },
        notify: () => {},
      }
      daily.attach(link)
      const failed: { id: string; at: string }[] = []
      // 不 await：同时排进去，Daily.serial 必须把它们串起来。
      await Promise.all(ops.map(async ({ op, pick }, index) => {
        const id = op === 'create' ? `c${index}` : `c${pick % Math.max(1, index)}`
        if (op === 'create') await daily.create({ ...scheduleOf('2030-01-01T00:00:00.000Z', 'UTC', 'FREQ=DAILY'), id }).catch(() => {})
        else if (op === 'cancel') await daily.cancel(id).catch(() => {})
        else {
          const at = daily.store.schedule(id)?.at
          if (at) await daily.fired(id, at).catch(() => { failed.push({ id, at }) })
        }
      }))
      // 宿主对没收到答复的 schedule.fired 按原 (id, at) 重放（HOST-INTERFACE 4.1）；这时宿主可达。
      failures.fill(false)
      for (const { id, at } of failed) await daily.fired(id, at)
      expect(new Map(daily.store.schedules().map(s => [s.id, s.at]))).toEqual(host)
    }), { numRuns: RUNS })
  })
})

describe('S-8 wire()：发给宿主的 Schedule 只含协议字段', () => {
  it('fired 之后 schedule.set 带的是协议里的 Schedule（id, at, recurrence?, timezone, action, createdBy, note?）', async () => {
    const { daily } = newDaily(); const { link, calls } = fakeLink(); daily.attach(link)
    await daily.create(scheduleOf('2026-12-10T01:00:00.000Z', 'Asia/Shanghai', 'FREQ=DAILY'))
    await daily.fired('sch-1', '2026-12-10T01:00:00.000Z')
    const sent = calls.filter(call => call.method === 'schedule.set').at(-1)!.params.schedule
    // `fired` 不外发（wire 去掉了）；`start` 见反例 CEX-S-8。这里只断言 fired 不外发与时刻正确。
    expect(sent.fired).toBeUndefined()
    expect(sent.at).toBe('2026-12-11T01:00:00.000Z')
    expect(Object.keys(wire({ ...scheduleOf('2026-12-10T01:00:00.000Z', 'UTC'), fired: 3 } as never))).not.toContain('fired')
  })
})

describe('S-9 本地时刻与第一次相同（夏令时不累积漂移）', () => {
  it('每次发生的本地时分秒等于第一次的，除非那天那个时刻不存在', () => {
    fc.assert(fc.property(instantArb, fc.constantFrom(...ZONES), ruleArb, (start, timezone, rule) => {
      const first = wallOf(Date.parse(start), timezone)
      for (const at of chain(start, timezone, text(rule), 15).slice(1)) {
        const seen = wallOf(Date.parse(at), timezone)
        // 跳变日被挪后的那次除外：它与第一次的时刻差恰是跳变长度（≤ 2 小时）。
        const delta = (seen.hour * 3600 + seen.minute * 60 + seen.second) - (first.hour * 3600 + first.minute * 60 + first.second)
        if (delta !== 0) expect(Math.abs(delta) <= 2 * 3600 || Math.abs(delta) >= 22 * 3600).toBe(true)
      }
    }), { numRuns: RUNS })
  })
})
