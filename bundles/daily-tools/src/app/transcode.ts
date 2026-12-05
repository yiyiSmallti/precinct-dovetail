import { randomUUID } from 'node:crypto'
import type { LogEvent, SessionStore } from './agents.ts'

export function localEvent(wire: LogEvent, kind: SessionStore['kind'], sessionId: string, position: number): LogEvent {
  const { runtime, ...event } = wire
  const seq = position + (kind === 'index' ? 1 : 0)
  if (event.type === 'session-log-deepseek/delivery-accepted') return { ...event, seq, data: { ...event.data, sessionId } }
  return { ...event, seq }
}

/** The message shared by both runtimes. Each store supplies its own event envelope. */
export function foreignMessage(event: LogEvent, kind: SessionStore['kind']) {
  const user = event.type === 'user/message'
  if (!user && event.type !== 'assistant/message' && event.type !== 'tool/result') return
  const message = user ? event.data : event.data.message
  const content = message.content.filter((b: {type: string}) => b.type === 'text' || (event.type === 'assistant/message' && b.type === 'tool-call'))
  if (!content.length && event.type !== 'tool/result') return
  const relay = message.source?.kind === 'dsh-superagent' || message.source?.kind === 'plugin'
  const attribution = !relay ? {kind:'user'} : kind === 'index' ? {kind:'plugin', plugin:'dsh-superagent'} : {kind:'dsh-superagent'}
  const source = user ? attribution : event.type === 'tool/result' ? {kind:'tool', callId:message.toolCallId} : {kind:'model', provider:'index', model:'default'}
  return { ...message, id: message.id || randomUUID(), source, content }
}
