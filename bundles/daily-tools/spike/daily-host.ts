/**
 * Spike for Charter validation week item 6: a Source kind backed by the daily-tools host interface v1 (Precinct Dovetail
 * bundles/daily-tools/HOST-INTERFACE.md). The engine dials the host over local IPC; the host's `source.deliver` becomes
 * `SourceContext.receive`, and this kind's channel sends Outbox messages back with `channel.send`.
 */
import { connect, type Socket } from 'node:net'
import { createInterface } from 'node:readline'
import { z } from 'zod'
import type { OutboundMessage, ReceiveResult, Trigger } from '../core/index.ts'
import type { SourceKind } from './kind.ts'

export const SOURCE = 'chat'
type Pending = { resolve: (value: any) => void; reject: (error: Error & { code?: number }) => void }

/** One JSON-RPC 2.0 connection to the host, newline framed, both directions. */
export class HostConnection {
  private readonly pending = new Map<number, Pending>()
  private next = 1
  private socket?: Socket
  private ready!: () => void
  readonly attached = new Promise<void>(resolve => { this.ready = resolve })
  constructor(private readonly receive: (trigger: Trigger) => ReceiveResult | Promise<ReceiveResult>) {}

  async open(endpoint: string, token: string, engine: { version: string; schemaVersion: number }): Promise<void> {
    const socket = this.socket = connect(endpoint)
    socket.on('error', () => {})
    socket.on('close', () => { for (const p of this.pending.values()) p.reject(new Error('host connection closed')); this.pending.clear() })
    createInterface({ input: socket }).on('line', line => { void this.frame(line) }).on('error', () => {})
    await new Promise<void>((resolve, reject) => { socket.once('connect', resolve); socket.once('error', reject) })
    await this.request('host.hello', { protocol: 'daily-tools-host/1', token, engine })
    this.ready()
  }
  close(): void { this.socket?.end() }

  request(method: string, params: unknown): Promise<any> {
    const id = this.next++
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject })
      this.socket!.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n')
    })
  }
  private async frame(line: string): Promise<void> {
    const frame = JSON.parse(line)
    if (!('method' in frame)) {
      const p = this.pending.get(frame.id); this.pending.delete(frame.id)
      if (frame.error) p?.reject(Object.assign(new Error(frame.error.message), { code: frame.error.code })); else p?.resolve(frame.result)
      return
    }
    const reply = (body: object) => { if (frame.id !== undefined) this.socket!.write(JSON.stringify({ jsonrpc: '2.0', id: frame.id, ...body }) + '\n') }
    try {
      await this.attached
      if (frame.method !== 'source.deliver') throw Object.assign(new Error(`method not found: ${frame.method}`), { code: -32601 })
      const { attachments: _a, ...trigger } = frame.params.trigger as Trigger & { attachments?: unknown }
      const result = await this.receive(trigger)
      reply({ result: { accepted: result !== 'filtered', duplicate: result === 'duplicate', ...result === 'filtered' ? { reason: 'out of scope' } : {} } })
    } catch (error) {
      reply({ error: { code: (error as { code?: number }).code ?? -32603, message: String((error as Error).message) } })
    }
  }
}

/** The Source kind the Engine sees; `connection()` supplies the live host connection. */
export function chatKind(connection: () => HostConnection | undefined): SourceKind<Record<string, never>> {
  return {
    kind: SOURCE,
    title: { zh: '对话', en: 'Chat' },
    description: { zh: '宿主（Alcove daily 边车或 Cloister bot 宿主）送来的对话消息。', en: 'Chat messages delivered by the host.' },
    schema: z.object({}).strict() as unknown as z.ZodType<Record<string, never>>,
    fields: [],
    health: ['host'],
    scope: () => ({ listened: true, observed: false, row: 'direct' }),
    channel: {
      async send(_host, message: OutboundMessage) {
        const host = connection()
        if (!host) throw new Error('host not attached')
        const { status } = await host.request('channel.send', { message: { ...message, at: new Date().toISOString() } })
        return status === 'dropped' ? 'gone' : 'sent'
      },
      link: () => ({ url: '', label: { zh: '对话', en: 'Chat' } }),
    },
    policy: {
      unnamed: { person: { zh: '用户', en: 'User' }, bot: { zh: '机器人', en: 'Bot' } },
      schema: z.object({ allowed: z.array(z.object({ id: z.string(), name: z.string().optional() }).strict()).default([]) }).strict(),
      fields: [],
      explicit: { zh: '对话视图里的消息都是直接发给 bot 的', en: 'Every chat message is addressed to the bot' },
    },
  }
}
