import { readdirSync, readFileSync, lstatSync } from 'node:fs'
import { join } from 'node:path'
import { homedir } from 'node:os'
import { z } from 'zod'
import { HOUSEKEEPING_PROMPT, isHousekeeping, type SessionManager, type SessionOptions, type SessionStore, type AgentPort } from '../app/agents.ts'
import { key } from '../core/index.ts'
import { KV } from '../kv.ts'
import { tool } from '../app/tools/tool.ts'
import { bundledSkills, promptFile } from '../app/skill-files.ts'

/** How the main Session talks with the person it works for, once the host turns conversations on (ADR 0010 决定 4). */
const conversationPrompt = promptFile('conversation')

// Match the Skills page's scalar front matter, including the quoted text it writes.
function skillField(head: string, key: 'name' | 'description') {
  const value = new RegExp('^' + key + ':[ \\t]*(.*)$', 'm').exec(head)?.[1]?.trim() ?? ''
  if (value.startsWith('"') && value.endsWith('"')) {
    try { return JSON.parse(value) as string } catch { /* accept plain quoted YAML below */ }
  }
  return value.replace(/^(['"])(.*)\1$/, '$2')
}

export const supportsModel = (model: {provider: string; model: string}) =>
  model.provider === 'index' && ['default', 'tool'].includes(model.model)

/** Binds each host prompt to its current revision, role, skills and explicit tool list. */
export class IndexSessions implements SessionManager {
  constructor(private host: SessionOptions, private agents: AgentPort, private logs: SessionStore, private cwd: string, private tools: (id: string) => import('../app/tools/tool.ts').Tool[]) {
    const limit = () => host.holding?.() ? 0 : 1
    host.effects.handle('relay', ({text}, id) => this.prompt(host.masterId, id, text, 'steer'), {ordered: true, limit})
    host.effects.handle('notice', ({value, summary}, name) => this.prompt(host.masterId, 'notice:' + name + ':' + key(JSON.stringify(value)), summary + '\n' + JSON.stringify(value), {inject: summary}), {ordered: true, limit})
  }
  install() { this.modelHealth() }
  dispose() {}
  modelHealth(error?: string) {
    const {eval: router, executor} = this.host.store.settings()
    const unsupported = [router.model, executor.model].find(m => m && !supportsModel(m))
    const detail = unsupported ? '此宿主不支持 ' + unsupported.provider + '/' + unsupported.model : error
    this.host.health.set(detail ? {state:'error', detail} : {state:'ready', detail:'Index'})
  }
  async ensure(id: string) {
    await this.agents.ensure()
    const port = this.agents
    return {get status() { return port.status(id) }, inbox: {nextTurn: [], nextStep: []}, whenIdle: () => port.whenIdle(id)}
  }
  promptedId(id: string) { return `dsh-superagent:${key(id)}` }
  async holds(id: string, request: string) {
    return (await this.logs.read(id, 0)).some(e => e.type === 'user/message' && e.data?.id === this.promptedId(request))
  }
  async prompt(id: string, request: string, text: string, mode: 'queue' | 'steer' | {inject: string}, authorize?: () => void, accepted?: () => void) {
    const tidy = isHousekeeping(id)
    if (!tidy && id !== this.host.masterId) throw new Error('Unknown session')
    const version = this.host.prompts.current()
    const bound = this.host.store.get(KV.sessions.prompts(id)) ?? []
    if (bound.at(-1) !== version.revision) this.host.store.set(KV.sessions.prompts(id), [...bound.filter(n => n !== version.revision), version.revision])
    const skills = tidy ? [] : this.skills()
    const conversation = !tidy && this.host.conversation?.() === true
    // A subagent gets the main Session's own list, so it too reads and searches but never writes or runs anything.
    const names = tidy ? this.host.housekeepingTools().map(t => t.name)
      : [...this.tools(id).map(t => t.name), 'skill', 'web_search', 'web_fetch', ...conversation ? ['read', 'glob', 'grep', 'subagent'] : []]
    const persona = this.host.persona?.().trim()
    const contacts = tidy ? '' : this.host.contacts?.().trim()
    const cards = tidy ? '' : this.host.cards?.().trim()
    const rooms = tidy ? '' : this.host.rooms?.().trim()
    const selected = this.host.store.settings().eval.model
    const systemPrompt = tidy ? HOUSEKEEPING_PROMPT : [
      '[dsh-superagent prompt revision ' + version.revision + ']', this.host.prompts.compose(version.config, 'orchestrator'),
      persona && '## Persona\nWho you are and how you come across; it never changes what you may do.\n' + persona, contacts && '## Contacts\n' + contacts, cards && '## Cards\n' + cards, rooms && '## Rooms\n' + rooms,
      conversation && '## Conversation\n' + conversationPrompt, '## Skills\n' + skills.map(s => s.name + ': ' + s.description).join('\n')
    ].filter(Boolean).join('\n\n')
    authorize?.()
    await this.agents.prompt(id, this.promptedId(request), text, typeof mode === 'string' ? mode : 'inject',
      {systemPrompt, tools: names, model: tidy || (selected && supportsModel(selected) && selected.model === 'tool') ? 'tool' : 'default',
        // The main Session lives for good: it always compacts, into the assistant's day-by-day summary (ADR 0010 2.2).
        ...tidy ? {} : { context: this.host.memoryContext?.(text) || undefined, compaction: { style: 'assistant' as const } }})
    accepted?.()
  }
  private skills(version = this.host.prompts.current()) {
    const entries: {name: string; content: string; description: string; dir?: string}[] = this.host.prompts.skills(version.config).map(([name, content]) => ({name: 'dsh-superagent-' + name, content,
      description: name === 'github' || name === 'feishu' ? bundledSkills[name].description : content.slice(0,120)}))
    const roots = [join(homedir(), '.agents', 'skills')]
    const botPath = (dir: string) => join(this.cwd, dir)
    // The person's own skills for this bot, then those its package came with (ADR 0012: <bot>/skills).
    for (const parts of [['skills'], ['.dsh', '.dsh/skills']]) {
      if (!parts.some(dir => lstatSync(botPath(dir), {throwIfNoEntry:false})?.isSymbolicLink())) roots.unshift(botPath(parts.at(-1)!))
    }
    const known = new Set(entries.map(s => s.name))
    for (const root of roots) {
      let dirs
      try { dirs = readdirSync(root, {withFileTypes:true}) } catch (error) {
        if ((error as NodeJS.ErrnoException).code === 'ENOENT') continue
        throw error
      }
      for (const dir of dirs) {
        if (!dir.isDirectory()) continue
        const file = join(root, dir.name, 'SKILL.md')
        if (!lstatSync(file, {throwIfNoEntry:false})?.isFile()) continue
        const content = readFileSync(file, 'utf8')
        const head = /^---[ \t]*\r?\n([\s\S]*?)^---[ \t]*\r?$/m.exec(content)?.[1] ?? ''
        const name = skillField(head, 'name') || dir.name
        if (known.has(name)) continue
        known.add(name)
        entries.push({name, content, description: skillField(head, 'description') || name, dir: join(root, dir.name)})
      }
    }
    return entries
  }
  skillTool(sessionId: string) { return tool({name:'skill', description:'Read a named bot skill. The files its text names are in the folder `dir`; read them there.', schema:z.object({name:z.string()}).strict(), execute: async ({name}) => {
    const skill = this.skills(this.promptVersion(sessionId)).find(s => s.name === name)
    if (!skill) throw new Error('Unknown skill')
    return {content:skill.content, ...skill.dir ? {dir:skill.dir} : {}}
  }}) }
  relay(id: string, text: string) { this.host.effects.enqueue('relay', id, {text}) }
  notify(name: string, value: Record<string, unknown>, summary: string) { this.host.effects.enqueue('notice', name, {value, summary}) }
  async delivery(name: string) { await this.host.effects.idle('notice'); return this.host.effects.pending('notice', name) ? 'pending' as const : 'injected' as const }
  status() { const {store, prompts, effects} = this.host
    return {revision:prompts.current().revision, sessions:store.keys(KV.sessions.prompts).map(k => ({sessionId:k.slice(KV.sessions.prompts.prefix.length), revision:store.get(k)!.at(-1)!})), notificationPending:effects.pending('notice','prompts')}
  }
  promptVersion(id: string) { const n = this.host.store.get(KV.sessions.prompts(id))?.at(-1); return n === undefined ? this.host.prompts.current() : this.host.prompts.version(n) }
  mayRead(id: string, n: number) { return this.promptVersion(id).revision === n || !!this.host.store.get(KV.sessions.prompts(id))?.includes(n) }
  modelRetry() { return {} }
}
