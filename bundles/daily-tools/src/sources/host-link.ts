/**
 * The engine's end of the daily-tools host interface v1 (HOST-INTERFACE.md): one newline-delimited JSON-RPC 2.0 connection
 * that the engine dials, used in both directions. Methods the host calls are registered with `handle`; requests that
 * arrive before `host.hello` completes wait for it instead of failing.
 */
import type { ExecutorInfo, Room } from '../../protocol/types.ts'
import { connect, type Socket } from 'node:net'
import { createInterface } from 'node:readline'

export const HOST_PROTOCOL = 'daily-tools-host/1'
export const ENV_ENDPOINT = 'DAILY_TOOLS_HOST', ENV_TOKEN = 'DAILY_TOOLS_HOST_TOKEN'
/** `refused`: the host refused for a state only a person can change; the same call again does not help. */
export const HostError = { methodNotFound: -32601, internal: -32603, retryLater: -32020, unsupported: -32021, refused: -32032 } as const

/** The person a personal host serves, as their messages' `actor`. */
export interface HostOwner { source: string; id: string; name?: string }
/** The highest accept mode the host allows; the engine takes the lower of this and its own setting. */
export type HostAcceptMode = 'off' | 'observe' | 'auto'
export interface HostHello {
  agents?: {kind: string; models: string[]}
  host: { name: string; version: string }; mode: 'personal' | 'org'; capabilities: string[]; now: string
  owner?: HostOwner; trustedSources?: string[]; observedSources?: string[]; confirmSources?: string[]; persona?: string; acceptMode?: HostAcceptMode
  /** Set by a host that replicates the bot workspace: the name this engine's changes carry in the stream. */
  replica?: { origin: string }
  /**
   * ADR 0010 决定 4: the person's own messages (as `owner`, or from a trusted Source among `chat`, `lark`, `qq`, `wechat`) reach the
   * main Session as plain messages and its answer goes back where each came from. Only the personal Alcove host sets it.
   */
  conversation?: boolean
  /** ADR 0008: the executors the host can run; the router picks by `id`. */
  executors?: ExecutorInfo[]
  /** Where the person primarily works; absent means `device`. */
  primary?: 'device' | 'cloud'
  /** ADR 0012: the bots this one may hand cards to (capability `cards`). */
  contacts?: { id: string; name: string; signature?: string }[]
  /** T19: the groups this bot is in, where it may hand part of a card's work to a peer with `card.create { for, blocks }`; changes come as `rooms.changed`. */
  rooms?: Room[]
}
/** An error answered by the other end, with its JSON-RPC code. */
export class RpcError extends Error {
  constructor(readonly code: number, message: string, readonly data?: unknown) { super(message) }
}
type Handler = (params: any) => unknown
type Pending = { resolve: (value: any) => void; reject: (error: Error) => void }

/** One attachment to the host; a closed link is not reused, the next attach makes a new one. */
export class HostLink {
  private readonly pending = new Map<number, Pending>()
  private readonly handlers = new Map<string, Handler>()
  private next = 1
  private socket?: Socket
  private attached?: () => void
  private readonly ready = new Promise<void>(resolve => { this.attached = resolve })
  private closedBy?: 'engine' | 'host'
  /** The host's `host.hello` result once the handshake succeeded. */
  hello?: HostHello
  /** Called once when the connection ends; `expected` is false when the host or the transport ended it. */
  onClose: (expected: boolean) => void = () => {}

  handle(method: string, handler: Handler): this { this.handlers.set(method, handler); return this }
  get open(): boolean { return this.hello !== undefined && this.closedBy === undefined }

  async attach(endpoint: string, token: string, engine: { version: string; schemaVersion: number }, extra: Record<string, unknown> = {}): Promise<HostHello> {
    const socket = this.socket = connect(endpoint)
    socket.setEncoding('utf8')
    socket.on('error', () => { /* `close` follows and settles everything. */ })
    socket.on('close', () => {
      const expected = this.closedBy === 'engine'
      this.closedBy ??= 'host'
      for (const p of this.pending.values()) p.reject(new Error('host connection closed'))
      this.pending.clear()
      this.onClose(expected)
    })
    createInterface({ input: socket, crlfDelay: Infinity }).on('line', line => { void this.frame(line) }).on('error', () => {})
    await new Promise<void>((resolve, reject) => { socket.once('connect', resolve); socket.once('error', reject) })
    this.hello = await this.request('host.hello', { protocol: HOST_PROTOCOL, token, engine, ...extra }) as HostHello
    this.attached!()
    return this.hello
  }
  close(): void { this.closedBy ??= 'engine'; this.socket?.end() }

  request(method: string, params: unknown): Promise<any> {
    const socket = this.socket
    if (!socket || this.closedBy) return Promise.reject(new Error('host connection closed'))
    const id = this.next++
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject })
      socket.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n')
    })
  }
  notify(method: string, params: unknown): void {
    if (this.socket && !this.closedBy) this.socket.write(JSON.stringify({ jsonrpc: '2.0', method, params }) + '\n')
  }

  private async frame(line: string): Promise<void> {
    if (!line.trim()) return
    let frame: { id?: number | string; method?: string; params?: unknown; result?: unknown; error?: { code: number; message: string; data?: unknown } }
    try { frame = JSON.parse(line) } catch { return }
    if (frame.method === undefined) {
      const p = this.pending.get(frame.id as number)
      this.pending.delete(frame.id as number)
      if (frame.error) p?.reject(new RpcError(frame.error.code, frame.error.message, frame.error.data)); else p?.resolve(frame.result)
      return
    }
    const reply = (body: object) => {
      if (frame.id !== undefined && !this.closedBy) this.socket!.write(JSON.stringify({ jsonrpc: '2.0', id: frame.id, ...body }) + '\n')
    }
    try {
      await this.ready
      const handler = this.handlers.get(frame.method)
      if (!handler) throw new RpcError(HostError.methodNotFound, `method not found: ${frame.method}`)
      reply({ result: await handler(frame.params) })
    } catch (error) {
      const code = error instanceof RpcError ? error.code : HostError.internal
      reply({ error: { code, message: error instanceof Error ? error.message : String(error) } })
    }
  }
}
