import { rm } from 'node:fs/promises'
import { dirname } from 'node:path'
import type { Context } from '@deepseek-ai/cordis'
import { ToolCallRecovery } from '@deepseek-ai/dsh-session'
import { foreignMessage } from '../app/transcode.ts'
import type { SessionEvent, SessionHeader, SessionId } from '@deepseek-ai/dsh-session'
import type { SessionStore, LogEvent } from '../app/agents.ts'
import { placeRoute } from './role-models.ts'

/** Opens dsh's persistence API after its live writer has flushed. */
export class DshSessionStore implements SessionStore {
  readonly kind = 'dsh'
  constructor(private ctx: Context) {}
  async read(id: string, offset: number, limit?: number) {
    const p = this.ctx.sessionPersistence
    await p.flush()
    const reader = await p.open(id as SessionId, 'read')
    try { return (await reader.read(offset, limit)).events }
    finally { await reader.close() }
  }
  /** dsh validates the turn, step and advertised call around every restored assistant/result pair. */
  appendForeign(target: LogEvent[], events: readonly LogEvent[]) {
    let turn: number = target.findLast(e => e.type === 'turn/start')?.data.turn ?? 0
    let step = 0
    let indexTurn: number | undefined
    let time = 0
    const recovery = new ToolCallRecovery()
    const advertised = new Map<string, {name: string; arguments: string}>()
    const append = (type: string, data: LogEvent['data'], visible = false) => {
      const event = {type, seq:target.length, time, data, ...(visible ? {surfaceOp:'append'} : {})}
      target.push(event)
      recovery.observe(event as SessionEvent)
    }
    const closeStep = () => {
      // A crashed Index may have advertised a call without recording its result.
      for (const repair of recovery.results()) target.push(repair)
      append('step/end', {turn, step})
      advertised.clear()
    }
    const closeTurn = (reason: unknown) => {
      if (indexTurn === undefined) return
      closeStep()
      append('turn/end', {turn, reason})
      indexTurn = undefined
    }
    const startCall = (id: string) => {
      const call = advertised.get(id)
      if (call) {
        append('tool/call', {turn, step, callId:id, ...call})
        advertised.delete(id)
      }
    }
    for (const event of events) {
      time = new Date(event.time).getTime()
      if (event.type === 'turn/end') { closeTurn(event.data.reason); continue }
      if (event.type === 'tool/call') { startCall(event.data.callId); continue }
      const message = foreignMessage(event, this.kind)
      if (!message) continue
      if (event.type === 'user/message') {
        append(event.type, message, true)
      } else if (event.type === 'assistant/message') {
        if (event.data.turn !== indexTurn || indexTurn === undefined) {
          closeTurn({kind:'interrupted'})
          indexTurn = event.data.turn
          turn++
          step = 0
          append('turn/start', {turn})
        } else closeStep()
        step++
        append('step/start', {turn, step})
        append(event.type, {turn, step, message, stream:[]}, true)
        for (const block of message.content) {
          if (block.type === 'tool-call') advertised.set(block.id, {name:block.name, arguments:block.arguments})
        }
      } else {
        // A conversation seeded into Index may have the call in the assistant message alone.
        startCall(message.toolCallId)
        append(event.type, {turn, step, message}, true)
      }
    }
    closeTurn({kind:'interrupted'})
  }
  async length(id: string) {
    const p = this.ctx.sessionPersistence
    await p.flush()
    const snapshot = await p.stat(id as SessionId)
    return snapshot ? snapshot.eventCount ?? (await this.read(id, 0)).length : 0
  }
  async create(id: string, events: LogEvent[], previous: string) {
    const p = this.ctx.sessionPersistence
    const reader = await p.open(previous as SessionId, 'read')
    const { parentSession, origin, delegationDepth, ...header } = reader.header
    await reader.close()
    const agent = this.ctx.agents.get(previous as SessionId)
    const route = agent && placeRoute(this.ctx, agent)
    const chosen = route ? [{ type: 'model/selection', seq: events.length, time: Date.now(), data: route }] : []
    const writer = await p.create({ ...header, id: id as SessionId, createdAt: Date.now(), isSeeded: false })
    try { await writer.append([...events, ...chosen] as SessionEvent[]); await writer.flush() }
    finally { await writer.close() }
  }
  async remove(id: string) {
    if (this.ctx.agents.get(id as SessionId)) return false
    const p = this.ctx.sessionPersistence as typeof this.ctx.sessionPersistence & { locate?(header: SessionHeader): {kind: string; path: string} }
    const snapshot = await p.stat(id as SessionId)
    const where = snapshot && p.locate?.(snapshot.header)
    if (where?.kind === 'jsonl') await rm(dirname(where.path), {recursive: true, force: true})
    return !snapshot || !p.locate || where?.kind === 'jsonl'
  }
}
