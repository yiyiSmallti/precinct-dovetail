// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { DatabaseSync } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import { Daily, DailyStore, dailyTools, nextOccurrence, type Schedule } from '../src/app/daily.ts'

const setUp = () => {
  const store = new DailyStore(new DatabaseSync(':memory:'))
  const daily = new Daily(store, work => work())
  const tools = dailyTools(daily, () => ({ actor: { source: 'engine', id: 'prop' } }))
  const run = async (name: string, args: Record<string, unknown>) => {
    const t = tools.find(t => t.name === name)!
    return await t.execute(t.schema.parse(args), new AbortController().signal) as Record<string, unknown>
  }
  return { store, run }
}

describe('daily memory reading properties', () => {
  // [N10 8c32f37] Following next_offset page by page reads every live memory that matches, newest
  // first, each once, however many there are and whatever the page size.
  it('reads every matching memory by paging', async () => {
    await fc.assert(fc.asyncProperty(fc.array(fc.record({ tag: fc.constantFrom('qq', 'zz'), forget: fc.boolean() }), { maxLength: 130 }),
      fc.integer({ min: 1, max: 50 }), fc.option(fc.constantFrom('qq', 'zz'), { nil: undefined }), async (writes, limit, query) => {
        const { store, run } = setUp()
        for (const [i, w] of writes.entries()) {
          const entry = store.remember(`L-${w.tag}`, `text ${i}`, 'me')
          if (w.forget) store.forget(entry.id, 'gone', 'me')
        }
        const expected = writes.flatMap((w, i) => !w.forget && (!query || w.tag === query) ? [`text ${i}`] : []).reverse()
        const read: string[] = []
        let offset: number | undefined, pages = 0
        do {
          const page = await run('memory_read', { limit, ...query ? { query } : {}, ...offset !== undefined ? { offset } : {} })
          read.push(...(page.memories as { text: string }[]).map(m => m.text))
          offset = page.next_offset as number | undefined
        } while (offset !== undefined && ++pages < 200)
        expect(read).toEqual(expected)
      }), { numRuns: 150 })
  })

  // [N42 699392a, memory_forget] Any live memory can be forgotten by id, not only one of the newest 50.
  it('forgets a live memory wherever it is', async () => {
    await fc.assert(fc.asyncProperty(fc.integer({ min: 1, max: 120 }), fc.nat(), async (count, seed) => {
      const { store, run } = setUp()
      const ids = Array.from({ length: count }, (_, i) => store.remember('l', `t${i}`, 'me').id)
      const id = ids[seed % count]!
      expect(await run('memory_forget', { id, reason: 'no longer holds' })).toEqual({ forgotten: true })
      expect(store.memories(undefined, 1000).map(m => m.id)).not.toContain(id)
      expect(await run('memory_forget', { id, reason: 'again' })).toEqual({ forgotten: false })
    }), { numRuns: 100 })
  })
})

describe('recurrence properties', () => {
  // [N42 699392a, recurrence] A daily schedule keeps the first occurrence's time of day: a day on
  // which that time is skipped by the clock change moves that one occurrence, not every later one.
  it('keeps the time of day across a clock change', () => {
    const zone = 'America/New_York'
    const clock = (ms: number) => new Intl.DateTimeFormat('en-US', { timeZone: zone, hourCycle: 'h23', month: 'numeric', day: 'numeric',
      hour: 'numeric', minute: 'numeric' }).formatToParts(ms).reduce<Record<string, number>>((all, p) => ({ ...all, [p.type]: Number(p.value) }), {})
    fc.assert(fc.property(fc.integer({ min: 1, max: 13 }), fc.constantFrom(0, 1, 2, 2, 2, 3, 9, 23), fc.integer({ min: 0, max: 59 }),
      fc.integer({ min: 1, max: 3 }), (day, hour, minute, interval) => {
        // Before 14 March 2027 New York is five hours behind UTC; that night 02:00 to 03:00 is skipped.
        const start = new Date(Date.UTC(2027, 2, day, hour + 5, minute)).toISOString()
        const schedule = { at: start, recurrence: `FREQ=DAILY;INTERVAL=${interval}`, timezone: zone, fired: 0 }
        const first = clock(Date.parse(start))
        let at = start
        for (let n = 0; n < 30; n++) {
          const next = nextOccurrence(schedule, at)!
          expect(Date.parse(next)).toBeGreaterThan(Date.parse(at))
          const c = clock(Date.parse(next))
          const skipped = c.month === 3 && c.day === 14 && first.hour === 2
          if (!skipped) expect({ n, hour: c.hour, minute: c.minute }).toEqual({ n, hour: first.hour, minute: first.minute })
          at = next
        }
      }), { numRuns: 60 })
  }, 120_000)
})

type Step = { kind: 'create'; fail: boolean } | { kind: 'cancel'; pick: number; fail: boolean } | { kind: 'fire'; pick: number; fail: boolean } | { kind: 'replay'; pick: number }

describe('schedule properties', () => {
  // [N43 37670bc, N42 699392a] Creates, cancels and firings overlap while the host is slow and
  // sometimes refuses a create, a cancel or the next occurrence; a host timer is one-shot, so it drops a schedule when
  // it fires it and waits for the next occurrence, and it reports a firing again until it is answered. Once all is
  // settled the host holds exactly the engine's schedules, each at the same next occurrence.
  it('keeps the host timers equal to the engine schedules', async () => {
    const step = fc.oneof(
      fc.boolean().map<Step>(fail => ({ kind: 'create', fail })),
      fc.record({ pick: fc.nat(5), fail: fc.boolean() }).map<Step>(({ pick, fail }) => ({ kind: 'cancel', pick, fail })),
      fc.record({ pick: fc.nat(5), fail: fc.boolean() }).map<Step>(({ pick, fail }) => ({ kind: 'fire', pick, fail })),
      fc.nat(5).map<Step>(pick => ({ kind: 'replay', pick })))
    await fc.assert(fc.asyncProperty(fc.array(fc.record({ step, gap: fc.nat(3), delay: fc.nat(6) }), { minLength: 1, maxLength: 14 }), async steps => {
      const store = new DailyStore(new DatabaseSync(':memory:'))
      const daily = new Daily(store, work => work())
      const host = new Map<string, string>() // id → at of its pending timer
      const failing = new Set<string>()
      let delay = 0
      daily.attach({
        notify: () => {},
        request: async (method, params: any) => {
          const id: string = method === 'schedule.cancel' ? params.id : params.schedule.id
          const fail = failing.has(`${method}:${id}`)
          await new Promise(resolve => setTimeout(resolve, delay))
          if (fail) { failing.delete(`${method}:${id}`); throw new Error('host refused') }
          if (method === 'schedule.cancel') host.delete(id)
          else host.set(id, params.schedule.at)
          return { ok: true }
        },
      })
      const ids: string[] = [], fired: [string, string][] = [], unacked: [string, string][] = [], running: Promise<unknown>[] = []
      for (const [n, { step: s, gap, delay: d }] of steps.entries()) {
        delay = d
        if (s.kind === 'create') {
          const id = `s${n}`
          ids.push(id)
          if (s.fail) failing.add(`schedule.set:${id}`)
          const schedule: Schedule = { id, at: new Date(Date.UTC(2027, 0, 1 + n)).toISOString(), recurrence: 'FREQ=DAILY', timezone: 'UTC',
            action: { kind: 'notify', text: 'x' }, createdBy: { source: 'engine', id: 'prop' } }
          running.push(daily.create(schedule))
        } else if (s.kind === 'cancel' && ids.length) {
          const id = ids[s.pick % ids.length]!
          if (s.fail) failing.add(`schedule.cancel:${id}`)
          running.push(daily.cancel(id))
        } else if (s.kind === 'fire' && host.size) {
          const [id, at] = [...host][s.pick % host.size]!
          host.delete(id)
          fired.push([id, at])
          if (s.fail) failing.add(`schedule.set:${id}`)
          const firing = daily.fired(id, at)
          running.push(firing)
          firing.catch(() => unacked.push([id, at]))
        } else if (s.kind === 'replay' && fired.length) {
          const [id, at] = fired[s.pick % fired.length]!
          running.push(daily.fired(id, at))
        }
        await new Promise(resolve => setTimeout(resolve, gap))
      }
      await Promise.allSettled(running)
      // The host reports again every firing it got no answer for, as it does until one comes.
      failing.clear()
      for (const [id, at] of unacked) await daily.fired(id, at)
      const engine = Object.fromEntries(store.schedules().map(s => [s.id, new Date(s.at).toISOString()]))
      expect(Object.fromEntries([...host].map(([id, at]) => [id, new Date(at).toISOString()]))).toEqual(engine)
    }), { numRuns: 150 })
  }, 120_000)
})
