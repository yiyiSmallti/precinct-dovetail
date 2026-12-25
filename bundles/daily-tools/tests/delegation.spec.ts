/** T19: a bot hands part of a card's work to a peer (card_create for_card + wait). The card's Ticket waits for the host's word that the */
/** delegated card ended: no ready report ends it meanwhile, the word (an `h-` onCardAnswer, human:false) reaches the Ticket as an Input  */
/** that grants nothing, and the next ready report ends it. With no live Ticket to take it, the main Session hears of it as a candidate.    */
import { describe, expect, it, vi } from 'vitest'
import { SettingsSchema, settingsPolicy } from '../src/policy.ts'
import { SourceRegistry } from '../src/sources/registry.ts'
import { feishuKind } from '../src/sources/feishu.ts'
import { githubKind } from '../src/sources/github.ts'
import { harness, trigger as baseTrigger } from './core-harness.ts'
import { startRuntime } from './fixtures/host.ts'
import { waitingDelegations, type Policy, type Ticket, type Trigger } from '../src/core/index.ts'
import { ticketPanelState, ticketChanged } from '../src/app/ticket-projection.ts'
import { reportRelay } from '../src/app/notices.ts'

/** The host's Trigger for card `card`: as the sidecar hands a card to its bot (HOST-INTERFACE 11.3). */
const cardTrigger = (card: string, id = `card-${card}`): Trigger => ({ id, source: 'chat', threads: [{ source: 'chat', id: `card:${card}` }],
  actor: { source: 'chat', id: 'owner' }, human: true, addressed: 'direct', at: '2026-09-23T00:00:00Z', text: `卡片 ${card}：修导航`, meta: { card } })
/** The host's word that work card `card` delegated came to an end: the `h-` answer of onCardAnswer, not a person's message. */
const cardResult = (card: string, id = card === 'D' ? 'h-E' : 'h-B'): Trigger => ({ id: `card-${card}-a-${id}`, source: 'chat', threads: [{ source: 'chat', id: `card:${card}` }],
  actor: { source: 'card', id: card }, human: false, addressed: 'direct', at: '2026-09-23T00:01:00Z', text: '派出去的活有结果了（宿主写的说明）：B 做完了', meta: { card, answer: id, cardResult: true } })
/** A harness whose gate takes the card's owner and, like the real one, admits the host's card result as an inferred candidate. */
const gate = (): Partial<Policy> => ({ gate: (t: Trigger) => !t.human
  ? isCardResult(t) ? { admissible: true, strength: 'inferred', basis: { via: 'admission', cell: 'unlistedAddressed' } } : { admissible: false, reason: 'not_human' }
  : { admissible: true, strength: 'explicit', basis: { via: 'listed' } },
  admitsInferred: () => true })
const isCardResult = (t: Trigger) => t.source === 'chat' && !t.human && t.meta?.cardResult === true

/** Accepts card `card` on the harness: its Trigger is delivered and accepted, the Ticket started. */
function ticketOf(h: ReturnType<typeof harness>, card: string): Ticket {
  h.engine.receive(cardTrigger(card)); h.pump()
  const candidate = h.requests.at(-1)!
  h.decide(candidate, { kind: 'accept', title: `卡片 ${card}`, scope: '', reason: 'requested', acknowledgement: 'ok' })
  h.settle()
  const ticket = h.repo.tickets.open()[0]!
  expect(ticket.origin.triggerId).toBe(`card-${card}`)
  return ticket
}

describe('a card that delegated part of its work', () => {
  it('waits on its Ticket from the start when delegated before the Ticket existed, and on the Ticket itself when after', () => {
    const h = harness(gate())
    // Before: the card's Trigger is delivered, not accepted yet; the delegation waits on the card's thread.
    h.engine.receive(cardTrigger('A')); h.pump()
    expect(h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })).toBeUndefined()
    const ticket = ticketOf(h, 'A')
    expect(ticket.delegations).toEqual([{ card: 'B', title: '做图表', waiting: true, at: expect.any(String) }])
    expect(h.repo.threads.get('chat:card:A')!.meta.delegations).toBeDefined()
    // After: a second delegation lands on the Ticket at once.
    expect(h.engine.delegate('A', { card: 'C', title: '写说明', waiting: false })?.id).toBe(ticket.id)
    expect(h.repo.tickets.get(ticket.id)!.delegations).toHaveLength(2)
  })

  it('is not ended by its worker\'s ready report while it waits, shows waiting with what it waits for, and tells the main Session nothing', () => {
    const h = harness(gate())
    const ticket = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    const before = h.repo.tickets.get(ticket.id)!
    const relay = reportRelay(before, { state: 'ready', summary: '图表交给 B 了' })
    expect(relay).toBeUndefined()
    h.engine.report(ticket.id, { state: 'ready', summary: '图表交给 B 了，其余做完了' })
    const waiting = h.repo.tickets.get(ticket.id)!
    expect(waiting.ended).toBeUndefined()
    expect(waiting.assignments.at(-1)!.report).toMatchObject({ state: 'ready' })
    expect(ticketPanelState(waiting)).toBe('waiting')
    // Nothing for the person to answer: a question would put the card on them.
    expect(ticketChanged(waiting).question).toBeUndefined()
    // A progress report is routine, and a ready one that waits is not relayed to the main Session either.
    expect(reportRelay(waiting, { state: 'progress', summary: '中' })).toBeUndefined()
    expect(reportRelay(waiting, { state: 'ready', summary: 'x' })).toBeUndefined()
    // A ticket delegated to with wait false ends on ready as before.
    const other = ticketOf(h, 'D')
    h.engine.delegate('D', { card: 'E', title: '顺带', waiting: false })
    h.engine.report(other.id, { state: 'ready', summary: 'done' })
    expect(h.repo.tickets.get(other.id)!.ended).toMatchObject({ outcome: 'completed' })
  })

  it('goes on when the host\'s word arrives: the Ticket takes it as an Input, nothing is waited on from then, and the next ready report ends it', () => {
    const h = harness(gate())
    const ticket = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    h.engine.report(ticket.id, { state: 'ready', summary: '等图表' })
    h.engine.receive(cardResult('A')); h.settle()
    const after = h.repo.tickets.get(ticket.id)!
    expect(after.delegations).toEqual([expect.objectContaining({ card: 'B', done: true })])
    expect(after.undelivered).toEqual([])
    expect(h.delivered).toContainEqual([ticket.id, after.inputs.at(-1)!.id])
    expect(after.inputs.at(-1)).toMatchObject({ kind: 'trigger', triggerId: 'card-A-a-h-B' })
    expect(after.inputs.at(-1)).not.toHaveProperty('human')
    expect(ticketPanelState(after)).toBe('running')
    // The worker, asked again, says ready: that ends the Ticket, and only now does the main Session hear a ready report.
    h.engine.report(ticket.id, { state: 'ready', summary: '图表装好了' })
    const ended = h.repo.tickets.get(ticket.id)!
    expect(ended.ended).toMatchObject({ by: 'executor', outcome: 'completed' })
    expect(reportRelay(ended, { state: 'ready', summary: '图表装好了' })).toBeDefined()
  })

  it('takes the word while its worker is still running, and while it waits on a person, where other automated messages are held back', () => {
    const h = harness(gate())
    const ticket = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    // Running: the Input is delivered to the running assignment at once.
    h.engine.receive(cardResult('A')); h.settle()
    expect(h.delivered.filter(([id]) => id === ticket.id)).toHaveLength(1)
    expect(h.repo.tickets.get(ticket.id)!.delegations![0]!.done).toBe(true)
    // Waiting on a person (blocked): a bot's message would be held back; the host's word is not.
    const other = ticketOf(h, 'D')
    h.engine.delegate('D', { card: 'E', title: '写说明', waiting: true })
    h.engine.report(other.id, { state: 'blocked', summary: '需要说明才能继续' })
    const bot = baseTrigger('bot-1', { human: false, threads: [{ source: 'chat', id: 'card:D' }] })
    h.engine.receive(bot); h.settle()
    // The bot's message is held back (an Input, not undelivered) while the worker waits on the person; the host's word goes out.
    const waiting = h.repo.tickets.get(other.id)!
    expect(waiting.inputs.some(input => input.kind === 'trigger' && input.triggerId === bot.id)).toBe(true)
    expect(waiting.undelivered).toEqual([])
    h.engine.receive(cardResult('D')); h.settle()
    expect(h.delivered.filter(([id]) => id === other.id)).toEqual([[other.id, h.repo.tickets.get(other.id)!.inputs.at(-1)!.id]])
    expect(h.repo.tickets.get(other.id)!.undelivered).toEqual([])
    expect(h.repo.tickets.get(other.id)!.delegations![0]!.done).toBe(true)
  })

  it('waits for every card it handed out: one that ended, or one it does not wait for, does not end the wait for another', () => {
    const h = harness(gate())
    const ticket = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    h.engine.delegate('A', { card: 'B-2', title: '写说明', waiting: true })
    h.engine.delegate('A', { card: 'C', title: '顺带', waiting: false })
    const left = () => waitingDelegations(h.repo.tickets.get(ticket.id)!).map(item => item.card)
    h.engine.receive(cardResult('A', 'h-C')); h.settle()
    expect(left()).toEqual(['B', 'B-2'])
    // B was tried again, so its word carries which time it ended.
    h.engine.receive(cardResult('A', 'h-B-3')); h.settle()
    expect(left()).toEqual(['B-2'])
    h.engine.report(ticket.id, { state: 'ready', summary: '图表好了' })
    expect(h.repo.tickets.get(ticket.id)!.ended).toBeUndefined()
    expect(ticketPanelState(h.repo.tickets.get(ticket.id)!)).toBe('waiting')
    h.engine.receive(cardResult('A', 'h-B-2')); h.settle()
    h.engine.report(ticket.id, { state: 'ready', summary: '都好了' })
    expect(h.repo.tickets.get(ticket.id)!.ended).toMatchObject({ outcome: 'completed' })
  })

  it('does not wait for a card that ended before the Ticket existed', () => {
    const h = harness(gate())
    h.engine.receive(cardTrigger('A')); h.pump()
    const own = h.requests.at(-1)!
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    h.engine.receive(cardResult('A')); h.settle()
    h.decide(own, { kind: 'accept', title: '卡片 A', scope: '', reason: 'requested', acknowledgement: 'ok' }); h.settle()
    const ticket = h.repo.tickets.open()[0]!
    expect(ticket.delegations).toEqual([expect.objectContaining({ card: 'B', done: true })])
    h.engine.report(ticket.id, { state: 'ready', summary: 'done' })
    expect(h.repo.tickets.get(ticket.id)!.ended).toMatchObject({ outcome: 'completed' })
  })

  it('takes the word once: the same Trigger delivered again is a duplicate, and it never resumes a Ticket that ended or was stopped', () => {
    const h = harness(gate())
    const stopped = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    // The worker's ready ends the Ticket only once nothing is waited on; a person's stop ends it whatever is waited on.
    h.engine.stopTicket(stopped.id, '不要了')
    expect(h.repo.tickets.get(stopped.id)!.ended).toMatchObject({ by: 'human' })
    expect(h.engine.receive(cardResult('A'))).toBe('stored')
    expect(h.engine.receive(cardResult('A'))).toBe('duplicate')
    expect(h.repo.tickets.get(stopped.id)!.ended).toBeDefined()
    expect(h.repo.tickets.get(stopped.id)!.inputs).toHaveLength(0)
    // No live Ticket has the card: the word is the main Session's to hear, as a candidate that is no person's request.
    const heard = h.requests.length
    h.pump()
    expect(h.requests).toHaveLength(heard + 1)
    expect(h.requests.at(-1)!.triggers).toEqual([expect.objectContaining({ id: 'card-A-a-h-B', human: false })])
    expect(h.requests.at(-1)!.strength).toBe('inferred')
  })

  it('keeps the word out of the main Session\'s candidates while a live Ticket of the card took it', () => {
    const h = harness(gate())
    const ticket = ticketOf(h, 'A')
    h.engine.delegate('A', { card: 'B', title: '做图表', waiting: true })
    h.engine.receive(cardResult('A'))
    expect(h.requests.filter(candidate => candidate.triggers.some(item => item.meta.cardResult === true))).toEqual([])
    expect(h.repo.threads.get('chat:card:A')!.pending).toEqual([])
    expect(h.repo.tickets.get(ticket.id)!.delegations![0]!.done).toBe(true)
  })
})

describe('the gate and the word of delegated work', () => {
  const settings = SettingsSchema.parse({ eval: { mode: 'auto' }, sources: { feishu: { enabled: true, config: { chats: [], directMessages: true } }, github: { enabled: true, config: {} } } })
  const sources = new SourceRegistry(() => settings)
  sources.register(feishuKind); sources.register(githubKind)
  const real = settingsPolicy(settings, sources)
  const thread = { key: 'chat:card:A', ref: { source: 'chat', id: 'card:A' }, createdAt: '', subscriptions: [], correlated: [], pending: [], meta: {} }
  it('admits the host\'s word as an inferred candidate, never as an explicit request, and only from the host\'s chat Source', () => {
    expect(real.gate(cardResult('A'), thread as never, [])).toMatchObject({ admissible: true, strength: 'inferred', basis: { via: 'admission', source: 'chat' } })
    for (const source of ['feishu', 'github']) {
      expect(real.gate({ ...cardResult('A'), source, threads: [{ source: source as 'feishu', id: 'x' }], actor: { source, id: 'bot' } }, thread as never, [])).toEqual({ admissible: false, reason: 'not_human' })
    }
    // A person's message on the card's thread carrying the marker is an ordinary message, judged by its sender.
    expect(real.gate({ ...cardResult('A'), human: true }, thread as never, [])).toMatchObject({ admissible: false })
  })
})

describe('a bot in groups', () => {
  it('lists its groups, goals and peers by name and id in the main Session\'s prompt, says when one is paused, and shows nothing without rooms', async () => {
    const h = await startRuntime()
    try {
      h.runtime.setHostChannel(['cards'], async () => ({}))
      h.runtime.setContacts([{ id: 'coder', name: '编码', signature: 'writes code' }, { id: 'writer', name: '写手' }])
      // No rooms (an old host, or Index): no section, and card_create keeps its shape.
      expect(h.runtime.roomsText()).toBe('')
      expect(h.promptOf(h.runtime.masterId)).not.toContain('\n## Rooms\n')
      const plain = h.runtime.tools(h.runtime.masterId).find(tool => tool.name === 'card_create')!
      expect(Object.keys((plain.schema as unknown as { shape: Record<string, unknown> }).shape)).not.toContain('for_card')
      h.runtime.setRooms([{ roomId: 'r1', name: '发布组', goal: '每周发一版', members: ['me', 'coder', 'writer'], peers: ['coder', 'writer'], hasIndex: true },
        { roomId: 'r2', name: '停用的组', members: ['me'], peers: ['writer', 'painter'], names: { painter: '画师' }, paused: true }])
      const text = h.runtime.roomsText()
      for (const want of ['发布组 (r1): 每周发一版; Index is in it: 编码 (coder), 写手 (writer)', '停用的组 (r2): 写手 (writer), 画师 (painter) — paused: nothing can be handed there now; say so and wait']) expect(text).toContain(want)
      for (const rule of ['part of a card you are working on that you cannot do yourself', 'wait true when you need their result to go on', 'say what counts as done',
        'not the person\'s words', 'Never hand back what a peer handed you', 'what falls outside the group goes to Index']) expect(text).toContain(rule)
      const prompt = h.promptOf(h.runtime.masterId)
      expect(prompt).toContain('\n## Rooms\n')
      // Without the cards capability a group is listed but there is nothing to hand around: the section stays out.
      h.runtime.setHostChannel([], async () => ({}))
      expect(h.runtime.roomsText()).toBe('')
    } finally { await h.stop() }
  })

  it('shows for_card and wait in card_create only with rooms, refuses them together with parent, workspace or needs, and passes for/blocks and reused through', async () => {
    const h = await startRuntime()
    try {
      const calls: { method: string; params: Record<string, unknown> }[] = []
      let next: unknown = { card: { id: 'card-B', state: 'queued' } }
      h.runtime.setHostChannel(['cards'], async (method, params) => { calls.push({ method, params: params as Record<string, unknown> }); return next })
      h.runtime.setContacts([{ id: 'writer', name: '写手' }])
      const run = async (args: unknown) => {
        const tool = h.runtime.tools(h.runtime.masterId).find(item => item.name === 'card_create')!
        return await tool.execute(tool.schema.parse(args), new AbortController().signal) as Record<string, unknown>
      }
      // Index (no rooms): the fields are unknown to the schema, as before.
      await expect(run({ title: '写说明', assignee: 'writer', for_card: 'card-A' })).rejects.toThrow(/for_card/)
      h.runtime.setRooms([{ roomId: 'r1', name: '发布组', members: ['me', 'writer'], peers: ['writer'] }])
      expect(await run({ title: '写说明', assignee: 'writer', for_card: 'card-A', wait: true, done_when: '说明写完' }))
        .toEqual({ card_id: 'card-B', state: 'queued', for_card: 'card-A', waiting: true })
      expect(calls.at(-1)).toEqual({ method: 'card.create', params: { title: '写说明', assignee: 'writer', doneMeans: '说明写完', for: 'card-A', blocks: true } })
      // A card the group already had: reused comes back, and no blocks when wait is false or absent.
      next = { card: { id: 'card-B', state: 'running' }, reused: true }
      expect(await run({ title: '写说明', assignee: 'writer', for_card: 'card-A', wait: false })).toEqual({ card_id: 'card-B', state: 'running', reused: true, for_card: 'card-A', waiting: false })
      expect(calls.at(-1)!.params).not.toHaveProperty('blocks')
      // Without for_card the card is as before: no for, no blocks, no reused.
      next = { card: { id: 'card-C', state: 'queued' } }
      expect(await run({ title: '写说明', assignee: 'writer', parent: 'card-A' })).toEqual({ card_id: 'card-C', state: 'queued' })
      expect(calls.at(-1)!.params).not.toHaveProperty('for')
      // parent, workspace and needs do not go with for_card; wait goes with for_card only; the host is not asked.
      const before = calls.length
      for (const bad of [{ parent: 'card-0' }, { workspace: 'ws-1' }, { needs: ['card-0'] }]) {
        expect(await run({ title: '写说明', assignee: 'writer', for_card: 'card-A', ...bad })).toEqual({ error: 'With for_card, pass neither parent, workspace nor needs: the host takes the group and project from that card' })
      }
      expect(await run({ title: '写说明', assignee: 'writer', wait: true })).toEqual({ error: 'wait goes with for_card only' })
      expect(calls).toHaveLength(before)
      // The host's refusal (group paused, out of the group, a cycle, the limit) is the model's to read as it is.
      next = new Error('群已暂停，现在不能派活')
      h.runtime.setHostChannel(['cards'], async () => { throw new Error('群已暂停，现在不能派活；恢复后再派') })
      expect(await run({ title: '写说明', assignee: 'writer', for_card: 'card-A' })).toEqual({ error: 'The card was not created: 群已暂停，现在不能派活；恢复后再派' })
      // Rooms gone: a freshly listed schema has no for_card, and a schema listed before the bot left its groups (stale) refuses it
      // rather than passing it on.
      const stale = h.runtime.tools(h.runtime.masterId).find(tool => tool.name === 'card_create')!
      h.runtime.setRooms([])
      const stillListed = calls.length
      expect(await stale.execute(stale.schema.parse({ title: '写说明', assignee: 'writer', for_card: 'card-A' }), new AbortController().signal))
        .toEqual({ error: 'for_card needs a group the host lists you in (none now); create the card without for_card' })
      expect(calls).toHaveLength(stillListed)
      expect(Object.keys((h.runtime.tools(h.runtime.masterId).find(tool => tool.name === 'card_create')!.schema as unknown as { shape: Record<string, unknown> }).shape)).not.toContain('wait')
    } finally { await h.stop() }
  })
})
