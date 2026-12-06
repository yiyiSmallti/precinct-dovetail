/**
 * 日程重复规则的参照实现（不变量审查用，见 invariants/dovetail-daily-tools.md S-2）。
 *
 * 与 src/app/daily.ts 的 `nextOccurrence` 独立地写：不从上一次发生往后推，而是从第一次发生所在的本地日期起逐日枚举，
 * 按 RFC 5545 的含义筛出日期，再把「日期 + 第一次的本地时刻」换成时刻。本地时刻换时刻也独立实现：收集目标前后三天内
 * 出现过的所有 UTC 偏移逐个试，不存在的本地时刻（夏令时跳过）按跳变前的偏移往后挪，出现两次的取较早的。
 * 只共用 `Intl.DateTimeFormat` 这一个时区数据来源。
 */
export interface Fields { year: number; month: number; day: number; hour: number; minute: number; second: number }
const DAY = 86_400_000

const formats = new Map<string, Intl.DateTimeFormat>()
export function wallOf(ms: number, timezone: string): Fields {
  let format = formats.get(timezone)
  if (!format) {
    format = new Intl.DateTimeFormat('en-US', { timeZone: timezone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric',
      hour: 'numeric', minute: 'numeric', second: 'numeric' })
    formats.set(timezone, format)
  }
  const parts: Record<string, number> = {}
  for (const part of format.formatToParts(ms)) if (part.type !== 'literal') parts[part.type] = Number(part.value)
  return { year: parts.year!, month: parts.month!, day: parts.day!, hour: parts.hour!, minute: parts.minute!, second: parts.second! }
}
const naive = (f: Fields) => Date.UTC(f.year, f.month - 1, f.day, f.hour, f.minute, f.second)
const offsetAt = (ms: number, timezone: string) => naive(wallOf(ms, timezone)) - Math.floor(ms / 1000) * 1000
const same = (a: Fields, b: Fields) => a.year === b.year && a.month === b.month && a.day === b.day && a.hour === b.hour
  && a.minute === b.minute && a.second === b.second

/** 本地时刻 → 时刻：存在的取最早一个；不存在的用跳变前的偏移。 */
export function refInstant(fields: Fields, timezone: string): number {
  const target = naive(fields)
  const offsets = new Set<number>()
  for (let t = target - 3 * DAY; t <= target + 3 * DAY; t += 15 * 60_000) offsets.add(offsetAt(t, timezone))
  const valid = [...offsets].map(offset => target - offset).filter(ms => same(wallOf(ms, timezone), fields))
  if (valid.length) return Math.min(...valid)
  // 跳过的本地时刻：找离它最近的一次偏移变化，用变化之前的偏移。
  let best: { at: number; before: number } | undefined
  for (let t = target - 3 * DAY; t < target + 3 * DAY; t += 15 * 60_000) {
    const a = offsetAt(t, timezone), b = offsetAt(t + 15 * 60_000, timezone)
    if (a === b) continue
    let lo = t, hi = t + 15 * 60_000
    while (hi - lo > 1000) { const mid = Math.floor((lo + hi) / 2000) * 1000; if (offsetAt(mid, timezone) === a) lo = mid; else hi = mid }
    if (!best || Math.abs(hi - (target - a)) < Math.abs(best.at - (target - best.before))) best = { at: hi, before: a }
  }
  return target - (best?.before ?? offsetAt(target, timezone))
}

export interface RefRule { freq: 'DAILY' | 'WEEKLY' | 'MONTHLY'; interval: number; byDay?: number[]; until?: number; count?: number }
const mondayIndex = (y: number, m: number, d: number) => { const t = Date.UTC(y, m - 1, d) / DAY; return t - ((new Date(t * DAY).getUTCDay() + 6) % 7) }

/** 前 `limit` 次发生（含第一次），按 UNTIL/COUNT 截止；相同时刻只算一次（整天被跳过的日子会和第二天落在同一时刻）。 */
export function referenceOccurrences(start: string, timezone: string, rule: RefRule, limit: number, horizonDays = 3 * 366): string[] {
  const first = wallOf(Date.parse(start), timezone)
  const out: number[] = [Date.parse(start)]
  const days = rule.byDay ?? [new Date(Date.UTC(first.year, first.month - 1, first.day)).getUTCDay()]
  const day0 = Date.UTC(first.year, first.month - 1, first.day) / DAY
  const week0 = mondayIndex(first.year, first.month, first.day)
  for (let k = 1; k <= horizonDays && out.length < limit; k++) {
    const date = new Date((day0 + k) * DAY)
    const y = date.getUTCFullYear(), m = date.getUTCMonth() + 1, d = date.getUTCDate()
    let ok = false
    if (rule.freq === 'DAILY') ok = k % rule.interval === 0
    else if (rule.freq === 'WEEKLY') ok = days.includes(date.getUTCDay()) && ((mondayIndex(y, m, d) - week0) / 7) % rule.interval === 0
    else ok = d === first.day && ((y - first.year) * 12 + (m - first.month)) % rule.interval === 0
    if (!ok) continue
    const at = refInstant({ year: y, month: m, day: d, hour: first.hour, minute: first.minute, second: first.second }, timezone)
    if (rule.until !== undefined && at > rule.until) break
    if (at <= out.at(-1)!) continue
    out.push(at)
  }
  const counted = rule.count === undefined ? out : out.slice(0, rule.count)
  return counted.map(ms => new Date(ms).toISOString())
}

/** 测试里用的时区：夏令时规则各不相同（南半球、半小时、2 小时、负夏令时、午夜切换、斋月暂停夏令时）。 */
export const ZONES = ['UTC', 'Asia/Shanghai', 'America/New_York', 'America/Los_Angeles', 'Europe/Berlin', 'Europe/Dublin', 'Australia/Sydney',
  'Australia/Lord_Howe', 'America/Santiago', 'America/Havana', 'America/Asuncion', 'Asia/Tehran', 'Pacific/Chatham', 'America/St_Johns',
  'Africa/Casablanca', 'Asia/Gaza', 'Antarctica/Troll', 'Pacific/Auckland', 'Asia/Kolkata', 'America/Sao_Paulo'] as const
