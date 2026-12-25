/** The main Session's prompt as Alcove runs it (standalone/sessions.ts), which composes its own sections. */
import { expect, it } from 'vitest'
import '../src/app/runtime.ts' // first: loads the modules in the order the app does
import { IndexSessions } from '../src/standalone/sessions.ts'

it('tells the main Session its contacts, how to work with cards and its groups, in that order, and leaves out the empty ones', async () => {
  let cards = 'how to work with cards', rooms = 'the groups'
  const prompts: string[] = []
  const host = { masterId: 'master', effects: { handle() {} }, holding: () => false,
    prompts: { current: () => ({ revision: 1, config: {} }), compose: () => 'base', skills: () => [] },
    store: { get: () => undefined, set() {}, settings: () => ({ eval: {}, executor: {} }) },
    contacts: () => 'the bots', cards: () => cards, rooms: () => rooms }
  const agents = { prompt: async (_id: string, _request: string, _text: string, _mode: string, options: { systemPrompt: string }) => { prompts.push(options.systemPrompt) } }
  const sessions = new IndexSessions(host as never, agents as never, {} as never, '/nonexistent', () => [])
  await sessions.prompt('master', 'r1', 'hi', 'queue')
  expect(prompts[0]).toContain('## Contacts\nthe bots\n\n## Cards\nhow to work with cards\n\n## Rooms\nthe groups')
  cards = rooms = ''
  await sessions.prompt('master', 'r2', 'hi', 'queue')
  expect(prompts[1]).not.toMatch(/## (Cards|Rooms)/)
})
