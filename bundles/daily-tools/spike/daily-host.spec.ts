import { createServer } from 'node:net'
import { chatKind, HostConnection } from '../src/sources/daily-host.ts'

// Validation week item 6: a stdin-style host Source drives Eval → Ticket → Worker → report → Outbox → host channel.send.
it('runs the full chain from a host-delivered chat message to a channel.send back to the host', async () => {
  const sent: Record<string, unknown>[] = []
  let deliver!: (trigger: unknown) => Promise<unknown>
  const endpoint = join(directory, 'host.sock')
  const server = createServer(socket => {
    const pending = new Map<number, (r: unknown) => void>(); let next = 1
    const write = (frame: object) => socket.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
    deliver = trigger => new Promise(resolve => { const id = next++; pending.set(id, resolve); write({ id, method: 'source.deliver', params: { trigger } }) })
    let buffer = ''
    socket.on('data', chunk => {
      buffer += chunk
      for (let i; (i = buffer.indexOf('\n')) >= 0;) {
        const frame = JSON.parse(buffer.slice(0, i)); buffer = buffer.slice(i + 1)
        if (frame.method === 'host.hello') write({ id: frame.id, result: { host: { name: 'stdin-host', version: '0' }, mode: 'personal', capabilities: [], now: new Date().toISOString() } })
        else if (frame.method === 'channel.send') { sent.push(frame.params.message); write({ id: frame.id, result: { status: 'sent' } }) }
        else pending.get(frame.id)?.(frame.result)
      }
    })
  })
  await new Promise<void>(resolve => server.listen(endpoint, resolve))
  const host = new HostConnection(trigger => runtime.receive(trigger))
  runtime.sources.register(chatKind(() => host))
  runtime.store.saveSettings({ ...runtime.store.settings(), policy: { ...runtime.store.settings().policy, sources: { ...runtime.store.settings().policy.sources, chat: { allowed: [{ id: 'me', name: 'Me' }] } } }, sources: { ...runtime.store.settings().sources, chat: { enabled: true, config: {} } } })
  await host.open(endpoint, 'token', { version: '0.0.0-spike', schemaVersion: 1 })

  // One line from the person, as the stdin host would read it.
  const line = '帮我修一下回归'
  const trigger = { id: 'chat:1', source: 'chat', threads: [{ source: 'chat', id: 'main' }], actor: { source: 'chat', id: 'me' }, human: true,
    addressed: 'direct', at: '2026-11-01T00:00:00.000Z', text: line, channel: { source: 'chat', thread: 'main', address: { view: 'daily' } }, meta: {} }
  expect(await deliver(trigger)).toEqual({ accepted: true, duplicate: false })
  expect(await deliver(trigger)).toEqual({ accepted: true, duplicate: true })
  await runtime.idle()
  // Eval: the main Session (here the test, in place of the model) routes the candidate it was given.
  expect(relays(runtime.masterId).some(item => item.trigger_id === 'chat:1')).toBe(true)
  const routed = await route({ kind: 'accept', trigger_id: 'chat:1', title: '修复回归', worktree_name: 'fix', acknowledgement: '收到，修复回归。' })
  const ticket = runtime.store.tickets.get((routed.ticket as { ticket_id: string }).ticket_id)!
  expect(ticket.assignments.at(-1)!.state).toBe('running')
  // Worker reports; the Router relays; the Outbox delivers through the host.
  await runTool(`worker-${ticket.id}`, 'orchestrator_report', { state: 'ready', summary: '已修复并验证' })
  // Router relays the result (here the test stands in for the model's orchestrator_reply).
  expect(relays(runtime.masterId).some(item => JSON.stringify(item).includes(ticket.id))).toBe(true)
  expect(await runTool(runtime.masterId, 'orchestrator_reply', { ticket_id: ticket.id, purpose: 'result', text: '回归已修复并验证。' })).toEqual({ status: 'sent' })
  await vi.waitFor(() => expect(sent.map(m => m.kind)).toEqual(['acknowledgement', 'reply']))
  expect(sent[0]).toMatchObject({ channel: { source: 'chat', address: { view: 'daily' } }, text: '收到，修复回归。' })
  writeFileSync(join(tmpdir(), 'spike-out.json'), JSON.stringify({ sent: sent.map(m => ({ kind: m.kind, text: m.text })), ticket: runtime.store.tickets.get(ticket.id) }, null, 1))
  console.log('channel.send messages:', JSON.stringify(sent.map(m => ({ kind: m.kind, text: m.text }))))
  console.log('ticket state:', JSON.stringify({ ended: runtime.store.tickets.get(ticket.id)!.ended, assignments: runtime.store.tickets.get(ticket.id)!.assignments.map(a => a.state) }))
  host.close(); server.close()
})
