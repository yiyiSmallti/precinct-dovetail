import { Runtime } from '../app/runtime.ts'
import { HostAgents } from './host-agents.ts'
import { IndexSessions, supportsModel } from './sessions.ts'
import { IndexSessionStore } from './session-store.ts'
import { attachHost } from '../sources/daily.ts'
import { serveTools } from './tool-server.ts'
import { HeldExecutor } from './held-executor.ts'

if (!process.env.DAILY_TOOLS_HOST || !process.env.DAILY_TOOLS_HOST_TOKEN) throw new Error('A daily-tools host endpoint and token are required')
const cwd = process.cwd()
const lifetime = new AbortController()
let sessions: IndexSessions
const agents = new HostAgents(lifetime.signal, error => runtime.agentHealth(error), error => sessions.modelHealth(error))
const logs = new IndexSessionStore(() => agents.home())
const fixed = (n: number) => ({get: () => n})
const runtime: Runtime = new Runtime({
  logger:console, setupContext:{logger:console}, logs,
  resources:{sessionController:{
    inspect:async id => ({events:await logs.read(id,0)}),
    modelCatalog:async () => ({default:'default', groups:[{id:'index', name:'Index',models:['default','tool']}],failures:[]})
  }},
  resolveModel:async m => { if (!supportsModel(m)) throw new Error('此宿主不支持 ' + m.model) },
  sessions:host => sessions = new IndexSessions(host, agents, logs, cwd, id => runtime.tools(id)),
  worker:host => new HeldExecutor(host),
  agents,
  watch:cb => agents.onIdle(cb), flush:async () => {}
}, {stateDir:cwd, promptMaxChars:fixed(100000), admissionContextMaxPages:fixed(10), admissionContextTimeoutMs:fixed(15000), toolModel:null}, () => process.kill(process.pid,'SIGTERM'))

const server = await serveTools(cwd, {get masterId() {return runtime.masterId}, tools(id) {
  const tools = runtime.tools(id)
  return id === runtime.masterId ? [...tools, sessions.skillTool(id)] : tools
}})
const releases: (() => unknown)[] = []
attachHost({orchestrator:runtime, logger:console, effect:run => releases.push(run())}, {
  attached(link,hello) {
    if (!hello.capabilities.includes('agents') || hello.agents?.kind !== 'index') throw new Error('Host must provide Index agents')
    agents.attach(link)
  },
  cleanup:() => server.close(),
  changed:() => server.changed(),
  idle:event => agents.idle(event), disconnected:() => { lifetime.abort(); agents.releaseAll() }
})
const stop = async () => { lifetime.abort(); await server.close(); await runtime.stop(); for (const dispose of releases.reverse()) await dispose() }
process.once('SIGTERM', () => { void stop().finally(() => process.exit()) })
process.once('SIGINT', () => { void stop().finally(() => process.exit()) })
