// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets). Named *.prop.spec.ts to match vitest's
// include glob (tests/**/*.spec.ts).
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
// The runtime first, as the app loads it: daily.ts sits in an import cycle with it.
import '../src/dsh/runtime.ts'
import { nextOccurrence } from '../src/app/daily.ts'

const zones = ['America/New_York', 'Europe/Berlin', 'Australia/Sydney', 'Pacific/Auckland', 'America/Santiago',
  'Australia/Lord_Howe', 'America/St_Johns', 'Europe/London', 'Asia/Shanghai', 'America/Havana']
// 2026's clock changes in those zones: the day before each one.
const changes: [string, string][] = [
  ['America/New_York', '2026-03-07'], ['America/New_York', '2026-10-31'], ['Europe/Berlin', '2026-03-28'], ['Europe/Berlin', '2026-10-24'],
  ['Australia/Sydney', '2026-04-04'], ['Australia/Sydney', '2026-10-03'], ['Pacific/Auckland', '2026-04-04'], ['Pacific/Auckland', '2026-09-26'],
  ['America/Santiago', '2026-04-04'], ['America/Santiago', '2026-09-05'], ['Australia/Lord_Howe', '2026-04-04'], ['Australia/Lord_Howe', '2026-10-03'],
  ['America/St_Johns', '2026-03-07'], ['America/St_Johns', '2026-10-31'], ['Europe/London', '2026-03-28'], ['Europe/London', '2026-10-24'],
  ['America/Havana', '2026-03-07'], ['America/Havana', '2026-10-31']]
// A zone and a day to start near: mostly just before one of its clock changes, sometimes anywhere in the year.
const startNear = fc.oneof(
  { arbitrary: fc.constantFrom(...changes), weight: 4 },
  { arbitrary: fc.tuple(fc.constantFrom(...zones), fc.integer({ min: 0, max: 364 }).map(d => new Date(Date.UTC(2026, 0, 1 + d)).toISOString().slice(0, 10))), weight: 1 })

const formatters = new Map<string, Intl.DateTimeFormat>()
function wall(ms: number, tz: string) {
  let f = formatters.get(tz)
  if (!f) {
    f = new Intl.DateTimeFormat('en-US', { timeZone: tz, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric',
      hour: 'numeric', minute: 'numeric', second: 'numeric' })
    formatters.set(tz, f)
  }
  const p = Object.fromEntries(f.formatToParts(ms).map(x => [x.type, Number(x.value)]))
  return { year: p.year!, month: p.month!, day: p.day!, hour: p.hour!, minute: p.minute!, second: p.second! }
}
const offset = (ms: number, tz: string) => { const w = wall(ms, tz); return Date.UTC(w.year, w.month - 1, w.day, w.hour, w.minute, w.second) - ms }

/**
 * Oracle: the instant reading `fields` in `tz`, found from every offset the zone uses within a day and a half of it (sampled
 * each half hour): the earliest that reads the fields; when none does (a skipped time), the time moved forward by the
 * offset in force before the change.
 */
function oracleInstant(fields: { year: number; month: number; day: number; hour: number; minute: number }, tz: string): number {
  const target = Date.UTC(fields.year, fields.month - 1, fields.day, fields.hour, fields.minute)
  const offsets = new Set<number>()
  for (let h = -36; h <= 36; h += 0.5) offsets.add(offset(target + h * 3_600_000, tz))
  const reads = (ms: number) => { const w = wall(ms, tz); return w.year === fields.year && w.month === fields.month && w.day === fields.day && w.hour === fields.hour && w.minute === fields.minute && w.second === 0 }
  const valid = [...offsets].map(o => target - o).filter(reads)
  return valid.length ? Math.min(...valid) : target - offset(target - 36 * 3_600_000, tz)
}

describe('recurrence properties', () => {
  // [B25 B26] A daily schedule fires every day at its first occurrence's wall-clock time in its zone, whatever clock
  // changes lie between: an existing time is read exactly (a repeated one at its first instant), a skipped one moves forward
  // by the offset in force before the change, and a moved occurrence does not move the ones after it.
  it('daily occurrences keep the first wall-clock time across clock changes in every zone', () => {
    fc.assert(fc.property(
      startNear, fc.integer({ min: 0, max: 3 }),
      fc.oneof({ arbitrary: fc.integer({ min: 0, max: 3 }), weight: 4 }, { arbitrary: fc.integer({ min: 0, max: 23 }), weight: 1 }),
      fc.constantFrom(0, 15, 30, 45), fc.integer({ min: 0, max: 5 }),
      ([tz, anchor], back, hour, minute, extra) => {
        const shift = -back, days = back + 2 + extra
        const [y, m, d] = anchor.split('-').map(Number) as [number, number, number]
        const day0 = new Date(Date.UTC(y, m - 1, d + shift))
        const fieldsOn = (k: number) => { const t = new Date(day0.getTime() + k * 86_400_000); return { year: t.getUTCFullYear(), month: t.getUTCMonth() + 1, day: t.getUTCDate(), hour, minute } }
        const first = oracleInstant(fieldsOn(0), tz)
        // The schedule's own time is what its first instant reads: a first occurrence in a skipped hour is another time.
        fc.pre(wall(first, tz).hour === hour && wall(first, tz).minute === minute)
        const at = new Date(first).toISOString()
        const schedule = { at, recurrence: 'FREQ=DAILY', timezone: tz }
        let from = at
        for (let k = 1; k <= days; k++) {
          const next = nextOccurrence(schedule, from, at)
          const want = new Date(oracleInstant(fieldsOn(k), tz)).toISOString()
          expect(next, `${tz} daily at ${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')} from ${at}, occurrence ${k}`).toBe(want)
          from = next!
        }
      }), { numRuns: 200 })
  })
})
