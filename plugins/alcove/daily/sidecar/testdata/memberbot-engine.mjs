// A scripted engine for memberbot_test.go, the one entry the sidecar launches for every bot: it writes what its host told it
// and what its host answered to engine-log.jsonl in its folder (the bot's), one JSON object a line.
//   - The organisation's Index (folder bot-org): an org Trigger whose meta.script is { method, params } makes it call the host
//     with them (task.launch of a project Ticket, task.input, task.stop), as the real engine does once a Ticket is started;
//     { notify, params } sends that notification instead (ticket.changed of an Issue's Ticket). plan.update is written down.
//   - Any other bot: code.start is answered as the real engine's coding tasks answer it, by launching the lead's planning brief
//     (task.launch brief, cardId, as code-tasks.ts launch_plan does) and asking the host for the pull request's state (pr.status,
//     a worktree delivery method), and for a goal with [pr] shows the card waiting on the organisation's review with the pull
//     request (card.update review); code.input pushes the rework again (worktree.publish); code.stop is written down; code.resume
//     (the card came back) is written down and, as the real coding task going on, shows it on the card with a note. A launch
//     the host refuses, at once or by a failed task.update, ends the task: its card goes failed with the host's reason
//     (card.update, as cardView shows a refused task).
//   - Like the real engine (runtime.ts callHost), it calls a worktree delivery method only when the host's hello declared
//     `code` or `worktree`, and otherwise writes down the refusal the real engine's coding task would get.
import { appendFileSync } from 'node:fs'
import { connect } from 'node:net'
import { basename } from 'node:path'
import { Peer } from '../../../../../bundles/daily-tools/conformance/rpc.mjs'

const role = basename(process.cwd()) === 'bot-org' ? 'org' : 'bot'
const log = entry => appendFileSync('engine-log.jsonl', JSON.stringify(entry) + '\n')
let inflight = 0, markReady, capabilities = []
const ready = new Promise(resolve => { markReady = resolve })
const delivery = ['worktree.commit', 'worktree.publish', 'worktree.restore', 'pr.status']
const call = async (method, params) => {
  if (delivery.includes(method) && !capabilities.includes('code') && !capabilities.includes('worktree')) {
    log({ event: 'call', method, params, error: { code: 0, message: 'The host did not declare the capability code or worktree' } })
    return
  }
  inflight++
  try { const answer = await peer.request(method, params); log({ event: 'call', method, params, answer }); return answer }
  catch (error) { log({ event: 'call', method, params, error: { code: error.code, message: error.message } }) }
  finally { inflight-- }
}
const socket = connect(process.env.DAILY_TOOLS_HOST)
const peer = new Peer(socket, 'engine', {
  async 'source.deliver'({ trigger }) {
    await ready
    log({ event: 'deliver', trigger })
    const script = trigger.meta?.script
    if (role === 'org' && script?.notify) setImmediate(() => { log({ event: 'notify', method: script.notify, params: script.params }); peer.notify(script.notify, script.params) })
    else if (role === 'org' && script) setImmediate(() => { void call(script.method, script.params) })
    return { accepted: true, duplicate: false }
  },
  async 'executors.changed'({ executors }) { log({ event: 'executors.changed', executors }); return { ok: true } },
  async 'task.update'(params) {
    log({ event: 'task.update', params })
    // Alcove did not start a coding task's brief: the task ends and its card says why, as code-tasks.ts does at intake.
    const cardId = /^code-(.+)$/.exec(params.ticketId ?? '')?.[1]
    if (role === 'bot' && cardId && params.event?.kind === 'failed') {
      setImmediate(() => { void call('card.update', { cardId, state: 'failed', question: params.event.reason ?? '' }) })
    }
    return { ok: true }
  },
  async 'code.start'(params) {
    await ready
    log({ event: 'code.start', params })
    const id = `code-${params.cardId}`
    setImmediate(async () => {
      const launched = await call('task.launch', { taskId: `${id}-owner`, ticketId: id, assignmentId: `${id}-owner`, title: `编码：${params.title}`,
        prompt: `/poteto-mode\n\n阶段：计划\n${params.goal}`, origin: 'daily', brief: true, base: 'remote-default',
        worktree: { name: `issue-${params.issue?.issueId ?? 'x'}` }, cardId: params.cardId })
      if (launched && !launched.accepted) {
        await call('card.update', { cardId: params.cardId, state: 'failed', question: launched.reason ?? '' })
        return
      }
      await call('pr.status', { workspaceId: 'ws-org', worktree: `issue-${params.issue?.issueId ?? 'x'}` })
      // A goal with [pr]: the pull request is open, and the card waits on the organisation's review (code-tasks.ts after the push).
      if (params.goal?.includes('[pr]')) {
        const url = `https://forge.example/${params.issue?.repo}/pulls/7`
        await call('card.update', { cardId: params.cardId, state: 'waiting', question: `已开 PR：${url}，等评审。`, review: true,
          deliverable: { kind: 'code', repo: params.issue?.repo, pr: 7, url } })
      }
    })
    return { id, stage: 'intake', owner: 'claude-code', reviewer: 'claude-code', sameModel: true }
  },
  // A review's rework: the coding task pushes again (worktree.publish), as it does after a fix.
  async 'code.input'(params) {
    log({ event: 'code.input', params })
    setImmediate(() => { void call('worktree.publish', { cardId: params.cardId, rework: params.text }) })
    return { delivered: true }
  },
  async 'code.stop'(params) { log({ event: 'code.stop', params }); return { stopped: true } },
  async 'code.resume'(params) {
    await ready
    log({ event: 'code.resume', params })
    setImmediate(() => { void call('card.update', { cardId: params.cardId, state: 'running', question: '', note: 'Alcove 重启后接着做：从「独立审查」继续' }) })
    return { id: `code-${params.cardId}`, resumed: true }
  },
  async 'plan.update'(params) { log({ event: 'plan.update', params }); return { applied: true } },
  async 'engine.settled'() { return { settled: inflight === 0 } },
  async 'engine.idle'() {
    if (inflight > 0) return { quiescent: false, retryAfterMs: 100 }
    setTimeout(() => { socket.end(); process.exit(0) }, 50)
    return { quiescent: true, pendingOutbox: 0 }
  },
})
socket.on('close', () => process.exit(0))
socket.on('connect', async () => {
  try {
    const hello = await peer.request('host.hello', { protocol: 'daily-tools-host/1', token: process.env.DAILY_TOOLS_HOST_TOKEN,
      engine: { version: '0.0.0-memberbot', schemaVersion: 1 } })
    capabilities = hello.capabilities ?? []
    log({ event: 'hello', capabilities: hello.capabilities, executors: hello.executors ?? null })
    markReady()
  } catch (error) { console.error('memberbot-engine: hello failed:', error.message); process.exit(2) }
})
process.on('exit', () => { if (peer.violations.length) log({ event: 'violations', violations: peer.violations }) })
