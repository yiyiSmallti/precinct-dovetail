// Two independent engine processes use the same session id. Check stale
// runtime recovery, forwarded prompt/cancel replies and per-bot idle events.
import assert from 'node:assert/strict'
import { appendFileSync, realpathSync, writeFileSync } from 'node:fs'
import { connect } from 'node:net'
import { basename, dirname } from 'node:path'
import { Peer } from '../../../../../bundles/daily-tools/conformance/rpc.mjs'

const bot = basename(process.cwd())
const params = { sessionId: 'shared', messageId: bot, text: bot, mode: 'steer',
  agent: { systemPrompt: bot, tools: [], model: 'tool' } }
const peer = new Peer(connect(process.env.DAILY_TOOLS_HOST), 'engine', {
  'source.deliver': () => ({ accepted: true, duplicate: false }),
  'agent.idle': ev => appendFileSync('idle-events', JSON.stringify(ev) + '\n')
})
const hello = await peer.request('host.hello', { protocol: 'daily-tools-host/1', token: process.env.DAILY_TOOLS_HOST_TOKEN })
assert(hello.capabilities.includes('agents'))
assert.deepEqual(hello.agents, { kind: 'index', models: ['default','tool'] })
const ensure = () => peer.request('agent.ensure', {})
const runtime = await ensure()
assert.equal(realpathSync(dirname(runtime.home)), realpathSync(process.cwd()))
assert.equal(basename(runtime.home), '.alcove-index')
await assert.rejects(peer.request('agent.prompt', { ...params, messageId: 'stale' }), { code: -32020 })
assert.deepEqual(await ensure(), runtime)
assert.deepEqual(await peer.request('agent.prompt', params), { messageId: bot, duplicate: true, running: true })
assert.deepEqual(await peer.request('agent.cancel', { sessionId: 'shared' }), { cancelled: true })
writeFileSync('agent-ready', runtime.runtimeId)
