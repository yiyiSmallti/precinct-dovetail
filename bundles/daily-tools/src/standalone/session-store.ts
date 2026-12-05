import { readFile, mkdir, rm, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { foreignMessage } from '../app/transcode.ts'
import type { SessionStore, LogEvent } from '../app/agents.ts'

/** Reads Index's append-only events and seeds a fresh session before Index opens it. */
export class IndexSessionStore implements SessionStore {
  readonly kind = 'index'
  constructor(private home: () => Promise<string>) {}
  private async directory(id: string) {
    if (!id || id === '.' || id === '..') throw new Error('Invalid session id')
    const name = id.replace(/[^A-Za-z0-9._-]/g, c => '%' + c.charCodeAt(0).toString(16).padStart(2, '0').toUpperCase()).slice(0,140)
    return join(await this.home(), 'sessions', name)
  }
  async read(id: string, offset: number, limit?: number): Promise<LogEvent[]> {
    const file = join(await this.directory(id), 'events.jsonl')
    let text: string
    try { text = await readFile(file, 'utf8') }
    catch (error) { if ((error as NodeJS.ErrnoException).code === 'ENOENT') return []; throw error }
    return text.trimEnd().split('\n').filter(Boolean).slice(offset, limit === undefined ? undefined : offset + limit).map(line => JSON.parse(line))
  }
  appendForeign(target: LogEvent[], events: readonly LogEvent[]) {
    for (const event of events) {
      const message = foreignMessage(event, this.kind)
      if (!message) continue
      const data = event.type === 'user/message' ? message : {turn:event.data.turn, step:event.data.step, message}
      target.push({type:event.type, seq:target.length + 1, time:new Date(event.time).toISOString(), data})
    }
  }
  async length(id: string) { return (await this.read(id, 0)).length }
  async create(id: string, events: LogEvent[]) {
    const dir = await this.directory(id)
    await mkdir(dir, { recursive: true, mode: 0o700 })
    await writeFile(join(dir, 'events.jsonl'), events.map(e => JSON.stringify(e) + '\n').join(''), {flag: 'wx', mode: 0o600})
  }
  async remove(id: string) { await rm(await this.directory(id), { recursive: true, force: true }); return true }
}
