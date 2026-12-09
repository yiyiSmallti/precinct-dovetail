import { setTimeout as delay } from 'node:timers/promises'
import type { AgentPort, AgentProfile, Mode } from '../app/agents.ts'
import type { HostLink } from '../sources/host-link.ts'

/** Owns the runtime lease and correlates host idle notifications to that incarnation. */
export class HostAgents implements AgentPort {
  private attached = Promise.withResolvers<HostLink>()
  private lease?: Promise<{runtimeId: string; home: string}>
  private runtimeId?: string
  private busy = new Map<string, Set<symbol>>()
  private listeners = new Set<(id: string) => void>()
  constructor(private signal: AbortSignal, private health: (error?: string) => void, private modelHealth: (error?: string) => void) {}
  attach(link: HostLink) { this.attached.resolve(link) }
  private acquire() {
    return this.lease ??= this.attached.promise.then(async link => {
      for (let wait = 200; ; wait = Math.min(5000, wait * 2)) {
        this.signal.throwIfAborted()
        try {
          const result = await link.request('agent.ensure', {})
          if (!result?.runtimeId || !result.home) throw new Error('agent.ensure returned no runtime or home')
          this.runtimeId = result.runtimeId
          this.health()
          return result as {runtimeId: string; home: string}
        } catch (error) {
          this.health(String(error))
          if ((error as {code?: number}).code !== -32020) throw error
          await delay(wait, undefined, {signal: this.signal})
        }
      }
    }).catch(error => { this.lease = undefined; throw error })
  }
  async ensure() { await this.acquire() }
  async home() { return (await this.acquire()).home }
  async prompt(id: string, messageId: string, text: string, mode: Mode, agent: AgentProfile) {
    const link = await this.attached.promise
    for (let attempt = 0; ; attempt++) {
      const lease = await this.acquire()
      const previous = this.busy.get(id)
      const pending = previous ?? new Set<symbol>()
      const marker = Symbol()
      pending.add(marker)
      this.busy.set(id, pending)
      try {
        const result = await link.request('agent.prompt', {sessionId: id, messageId, text, mode, agent})
        if (!result.running) this.forget(id, pending, marker)
        return
      } catch (error) {
        this.forget(id,pending,marker)
        if ((error as {code?: number}).code !== -32020 || attempt > 0) throw error
        if (this.runtimeId === lease.runtimeId) { this.runtimeId = undefined; this.lease = undefined; this.releaseAll() }
      }
    }
  }
  private forget(id: string, pending: Set<symbol>, marker: symbol) {
    if (pending.delete(marker) && !pending.size && this.busy.get(id) === pending) this.release(id)
  }
  status(id: string) { return this.busy.get(id)?.size ? 'running' as const : 'idle' as const }
  async cancel(id: string) {
    if (this.status(id) !== 'running') return
    const result = await (await this.attached.promise).request('agent.cancel', {sessionId:id})
    if (!result.cancelled) this.release(id)
  }
  async whenIdle(id: string) {
    if (this.status(id) === 'idle') return
    await new Promise<void>(resolve => {
      const off = this.onIdle(changed => { if (id === changed) { off(); resolve() } })
    })
  }
  onIdle(cb: (id: string) => void) { this.listeners.add(cb); return () => { this.listeners.delete(cb) } }
  /** How each Session's last turn ended: its error, when it failed. */
  private readonly errors = new Map<string, string>()
  lastError(id: string) { return this.errors.get(id) }
  idle(event: {runtimeId: string; sessionId: string; error?: string}) {
    if (event.runtimeId !== this.runtimeId) return
    this.modelHealth(event.error)
    if (event.error) this.errors.set(event.sessionId, event.error)
    else this.errors.delete(event.sessionId)
    this.release(event.sessionId)
  }
  private release(id: string) { this.busy.delete(id); for (const cb of this.listeners) cb(id) }
  releaseAll() { for (const id of this.busy.keys()) this.release(id) }
}
