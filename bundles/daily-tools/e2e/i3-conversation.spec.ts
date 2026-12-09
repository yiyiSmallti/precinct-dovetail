/**
 * I3 at the engine's conversation: the person's own message goes to the main Session as a plain message, and the text the
 * turn that took it in ends with goes back to where it came from. Here the first prompt never reaches the Session, a policy
 * change replaces the Eval, and the replacement delivers the same message under a new request id: the turn that takes the
 * new message in answers it, once. The log is the main Session's, as Index writes it; the Outbox is what the engine sends.
 */
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterAll, expect, it } from 'vitest'
import { Conversation } from '../src/app/conversation.ts'
import type { LogEvent } from '../src/app/agents.ts'
import type { Trigger } from '../src/core/index.ts'

const sections: string[] = []
afterAll(() => {
  const dir = fileURLToPath(new URL('./report/', import.meta.url))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'I3-conversation-reassess.md'), ['# I3 对话 · 评估被替换后的回答', '',
    '`pnpm exec vitest run --config e2e/i3.config.ts`：真实 `Conversation`，主 Session 日志按 Index 的事件写，Outbox 记下引擎发出的回答。', '',
    ...sections].join('\n') + '\n')
})

function harness() {
  const log: LogEvent[] = []
  const sent: { id: string; text: string }[] = []
  const conversation = new Conversation({
    read: async (_id, offset) => log.slice(offset),
    promptedId: requestId => `prompt:${requestId}`,
    // The Outbox takes an answer it already has once, by its id.
    send: message => { if (!sent.some(item => item.id === message.id)) sent.push({ id: message.id, text: message.text }) },
    warn: message => { throw new Error(message) },
  })
  conversation.configure({ owner: { source: 'chat', id: 'owner' }, trusted: new Set(['chat']) })
  const turn = (messageId: string, answer: string) => {
    const at = Date.now()
    log.push({ seq: log.length, type: 'user/message', time: at, data: { id: messageId } },
      { seq: log.length + 1, type: 'assistant/message', time: at, data: { message: { content: [{ type: 'text', text: answer }] } } },
      { seq: log.length + 2, type: 'turn/end', time: at, data: { reason: { kind: 'completed' } } })
  }
  return { conversation, log, sent, turn }
}

const message = (id: string, text: string): Trigger => ({ id, source: 'chat', threads: [{ source: 'chat', id: 'main' }], actor: { source: 'chat', id: 'owner' },
  human: true, addressed: 'direct', at: new Date().toISOString(), text, channel: { source: 'chat', thread: 'main', address: {} }, meta: {} })

it('评估被替换、换了 request id 后，新回合的回答照样发回；同一请求重试不重复', async () => {
  const { conversation, sent, turn } = harness()
  const trigger = message('chat-in-1', '明天几点开会？')
  // The first Eval's prompt fails before the Session accepts it: nothing in the log.
  conversation.delivering('candidate:eval-1', [trigger], () => true)
  // Its effect retries the same request: still one waiting entry, one request.
  conversation.delivering('candidate:eval-1', [trigger], () => true)
  await conversation.settle('master')
  expect(sent).toEqual([])
  // A policy change replaces the Eval; the replacement delivers the same message under its own request, which succeeds.
  conversation.delivering('candidate:eval-2', [trigger], () => true)
  turn('prompt:candidate:eval-2', '明天上午 10 点。')
  await conversation.settle('master')
  expect(sent.map(item => item.text)).toEqual(['明天上午 10 点。'])
  expect(conversation.busy).toBe(false)
  sections.push('## 评估被替换', '',
    '- 第一次评估 `candidate:eval-1` 的 prompt 没进主 Session（日志里没有它），同一请求重试一次：不重复登记，也没有回答。',
    '- 策略变更换成 `candidate:eval-2`，同一条消息用新 request id 送达，主 Session 的回合以「明天上午 10 点。」结束。',
    `- 引擎发回：${sent.map(item => `\`${item.id}\` → 「${item.text}」`).join('；')}；之后不再等这条消息。`, '')
})

it('两次请求都进了主 Session：只回第一次进去的那个回合，一次', async () => {
  const { conversation, sent, turn } = harness()
  const trigger = message('chat-in-2', '帮我看下周报')
  conversation.delivering('candidate:eval-3', [trigger], () => true)
  conversation.delivering('candidate:eval-4', [trigger], () => true)
  turn('prompt:candidate:eval-3', '周报看过了，没问题。')
  turn('prompt:candidate:eval-4', '（同一条消息又来一次）')
  await conversation.settle('master')
  expect(sent.map(item => item.text)).toEqual(['周报看过了，没问题。'])
  sections.push('## 两个请求都送达', '',
    `- 同一条消息先后以 eval-3、eval-4 送达且都进了日志：只发回先进去的那个回合的回答（${sent.length} 条：「${sent[0]!.text}」）。`, '')
})
