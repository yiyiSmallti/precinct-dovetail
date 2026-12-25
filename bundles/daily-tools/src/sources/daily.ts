/**
 * Sources backed by the daily-tools host (HOST-INTERFACE.md), and the Cordis plugin entry that dials the host. The host
 * (Alcove daily sidecar or Cloister bot host) delivers Triggers with `source.deliver`; replies go back with `channel.send`.
 * One SourceKind is registered per Source the host may deliver, all sending through the same connection.
 */
import type { ExecutorInfo, Room } from '../../protocol/types.ts'
import type { SourceHost } from './host.ts'
import type { HostHello } from './host-link.ts'
import { readFileSync } from 'node:fs'
import { z } from 'zod'
import { reasonText, UserError, type Decision, type OutboundMessage, type Trigger } from '../core/index.ts'
import { ticketChanged } from '../app/ticket-projection.ts'
import { SCHEMA_VERSION } from '../app/migration.ts'
import { packagePath } from '../infra/paths.ts'
import { sourceContext, type Health } from './host.ts'
import { ENV_ENDPOINT, ENV_TOKEN, HostError, HostLink, RpcError, type HostOwner } from './host-link.ts'
import type { Localized, SourceKind } from './kind.ts'
import type { TaskUpdate } from '../executor/host.ts'
import type { LoggedChange, Replica, ReplicaRestore, StreamChange } from '../app/replica.ts'
import type { LogPage, LogPushed, SessionLog } from '../app/session-log.ts'
import { record } from '../kv.ts'
import { CODE_WAKE_PREFIX, type CodeStart } from '../app/code-tasks.ts'
import { markBounds } from '../app/recall.ts'

const ChannelSchema = z.object({ source: z.string(), thread: z.string(), address: z.record(z.string(), z.string()) })
const CodeStartSchema = z.object({ goal: z.string().trim().min(1).max(4000), title: z.string().trim().max(120).optional(),
  done: z.string().trim().max(2000).optional(), direct: z.boolean().optional(), actor: z.object({ source: z.string(), id: z.string() }),
  channel: ChannelSchema.optional(), cardId: z.string().max(128).optional(), owner: z.string().max(100).optional(),
  // `reviewer` from an older host is ignored: there is no review stage any more.
  reviewer: z.string().max(100).optional(),
  // An organisation Issue (ADR 0011 C5): the daily plugin starts the coding bot's organisation instance on it.
  issue: z.object({ projectId: z.string().min(1).max(128), issueId: z.string().min(1).max(128), generation: z.number().int().min(1).optional(),
    repo: z.string().max(200).optional(), ticketId: z.string().max(128).optional() }).optional() })

/** A coding task's start from the host's `code.start` (or `code.resume`) parameters. */
function codeStart({ goal, title, done, direct, actor, channel, cardId, owner, issue }: z.infer<typeof CodeStartSchema>): CodeStart {
  return { goal, actor, origin: cardId ? 'card' : 'host', direct: !!direct, ...(title ? { title } : {}), ...(done ? { done } : {}),
    ...(channel ? { channel } : {}), ...(cardId ? { cardId } : {}), ...(owner ? { owner } : {}), ...(issue ? { issue } : {}) }
}

/** The Sources a host delivers (protocol/types.ts `KnownSource`, less `task`, whose updates arrive as `task.update`). */
export const HOST_SOURCES: readonly { kind: string; title: Localized }[] = [
  { kind: 'chat', title: { zh: '对话', en: 'Chat' } },
  { kind: 'wecom', title: { zh: '企业微信', en: 'WeCom' } },
  { kind: 'org', title: { zh: '组织', en: 'Organization' } },
  { kind: 'schedule', title: { zh: '日程', en: 'Schedule' } },
  // Feishu messages a personal host receives with the person's own bot (Alcove daily through lark-cli); not the Feishu Source
  // of a team installation, which reads Feishu itself.
  { kind: 'lark', title: { zh: '飞书', en: 'Lark' } },
  { kind: 'qq', title: { zh: 'QQ', en: 'QQ' } },
  { kind: 'wechat', title: { zh: '微信', en: 'WeChat' } },
]
/** The health entry of the host connection, owned by the `chat` kind. */
export const HOST_HEALTH = 'host'

const AllowedSchema = z.object({ allowed: z.array(z.object({ id: z.string(), name: z.string().optional() }).strict()).default([]) }).strict()
const ThreadRefSchema = z.object({ source: z.string().trim().min(1), id: z.string().trim().min(1) })
const ThreadTargetSchema = { expectedTriggerId: z.string().trim().min(1).optional(), expectedTicketId: z.string().trim().min(1).nullable().optional() }
const ThreadClosedSchema = z.object({ thread: ThreadRefSchema, outcome: z.enum(['merged', 'closed']), at: z.iso.datetime({ offset: true }), ...ThreadTargetSchema })
const ThreadStopSchema = z.object({ thread: ThreadRefSchema, reason: z.string().trim().min(1),
  ticketId: z.string().trim().min(1).optional(), ...ThreadTargetSchema })
  .refine(p => p.ticketId === undefined || p.expectedTicketId === undefined || p.ticketId === p.expectedTicketId)
const ReviewRequirementsSchema = z.object({ review: z.literal(true).optional(), deliverable: z.enum(['file', 'code', 'answer']).optional() })

/**
 * A Source kind whose Triggers the host delivers and whose replies go back through `link`. `owner` is the person a personal
 * host serves (`host.hello` result `owner`): their Source's policy keeps them on its allowed list, synchronized from the host.
 * `trusted` holds the Sources whose senders the host already admitted (`host.hello` result `trustedSources`): their policy admits
 * any addressed sender explicitly.
 * `observed` holds the Sources the host only passes on (`observedSources`): it did not admit their senders and does not vouch
 * for them, so their policy lets anyone's message, addressed or not, be assessed as an inferred candidate and nothing more. A
 * Source the host also trusts keeps its explicit requests.
 */
export function hostKind(source: { kind: string; title: Localized }, link: () => HostLink | undefined,
  owner: () => HostOwner | undefined = () => undefined, trusted: () => ReadonlySet<string> = () => new Set(),
  observed: () => ReadonlySet<string> = () => new Set()): SourceKind<Record<string, never>> {
  return {
    kind: source.kind,
    title: source.title,
    description: { zh: `宿主送来的${source.title.zh}消息。`, en: `${source.title.en} messages delivered by the host.` },
    schema: z.object({}).strict() as unknown as z.ZodType<Record<string, never>>,
    fields: [],
    health: source.kind === 'chat' ? [HOST_HEALTH] : [],
    // The host's programmatic layer already filtered what it delivers: every Trigger is listened to as addressed directly.
    // On a Source the host observes, what does not address the bot is delivered too and counts as heard.
    scope: () => ({ listened: true, observed: observed().has(source.kind), row: 'direct' }),
    channel: {
      async send(_host, message: OutboundMessage) {
        const host = link()
        // Not attached yet (or the host went away): the Outbox keeps the message pending and tries again shortly.
        if (!host?.open) return 'waiting'
        try {
          const { status } = await host.request('channel.send', { message: { ...message, at: new Date().toISOString() } }) as { status: 'sent' | 'dropped' }
          return status === 'dropped' ? 'gone' : 'sent'
        } catch (error) {
          if (error instanceof RpcError && error.code === HostError.retryLater) throw new Error(`The host asked to retry later: ${error.message}`)
          throw error
        }
      },
      link: () => ({ url: '', label: source.title }),
    },
    policy: {
      unnamed: { person: { zh: '用户', en: 'User' }, bot: { zh: '机器人', en: 'Bot' } },
      schema: AllowedSchema,
      fields: [],
      explicit: { zh: '宿主只送来发给 bot 的消息', en: 'The host delivers only messages addressed to the bot' },
      sync: {
        label: { zh: '从宿主同步身份与准入', en: 'Sync the owner and admission from the host' },
        ready: () => owner()?.source === source.kind || trusted().has(source.kind) || observed().has(source.kind),
        async run(_host, part) {
          const who = owner()
          let next = part
          if (who && who.source === source.kind && !part.allowed.some(entry => entry.id === who.id)) {
            next = { ...next, allowed: [...next.allowed, { id: who.id, ...who.name ? { name: who.name } : {} }] }
          }
          // Every Trigger of a trusted Source arrives addressed directly (deliverHandler), so the direct row decides.
          const admission = (next.admission ?? {}) as Record<string, Record<string, string> | undefined>
          if (trusted().has(source.kind) && admission.direct?.unlistedAddressed !== 'explicit') {
            next = { ...next, admission: { ...admission, direct: { ...admission.direct, unlistedAddressed: 'explicit' } } }
          }
          // An observed Source: nobody on it is listed, and what they say is looked at all the same, never as a request.
          // Addressing the bot earns nothing there unless the host also trusts the Source (above).
          if (observed().has(source.kind)) {
            const direct = ((next.admission ?? {}) as typeof admission).direct ?? {}
            const want = { unlistedAddressed: trusted().has(source.kind) ? 'explicit' : 'inferred', unlistedUnaddressed: 'inferred' }
            if (direct.unlistedAddressed !== want.unlistedAddressed || direct.unlistedUnaddressed !== want.unlistedUnaddressed) {
              next = { ...next, admission: { ...(next.admission as object | undefined), direct: { ...direct, ...want } } }
            }
          }
          return next
        },
      },
    },
  }
}

/** Handles `source.deliver`: hands the Trigger to the Engine and answers once it is stored. */
export function deliverHandler(receive: (trigger: Trigger) => unknown, trusted: () => ReadonlySet<string> = () => new Set()) {
  return async (params: { trigger?: Trigger & { attachments?: unknown } }) => {
    if (!params?.trigger || typeof params.trigger.id !== 'string') throw new RpcError(-32602, 'source.deliver needs a trigger')
    const requirements = ReviewRequirementsSchema.safeParse(params.trigger)
    if (!requirements.success) throw new RpcError(-32602, 'Invalid source.deliver review or deliverable')
    const { id, source, threads, actor, human, addressed, at, text, channel, url, meta } = params.trigger
    const trigger: Trigger = { id, source, threads, actor, human, at, text, meta, ...requirements.data,
      ...(addressed !== undefined ? { addressed } : {}), ...(channel !== undefined ? { channel } : {}), ...(url !== undefined ? { url } : {}) }
    // A Source the engine does not know is refused by its scope rule (HOST-INTERFACE.md, Trigger.source); the host does not retry.
    if (!HOST_SOURCES.some(source => source.kind === trigger.source)) return { accepted: false, duplicate: false, reason: `unknown source ${trigger.source}` }
    // A timed task (`schedule_create` kind trigger) is its creator's request, made again at its time: it carries the creator as
    // actor and is admitted by that person's standing now, as their own message would be.
    if (trigger.source === 'schedule') Object.assign(trigger, { human: true, addressed: trigger.addressed ?? 'direct' })
    // The host admitted a trusted Source's sender before delivering: the message is for the bot.
    else if (trusted().has(trigger.source)) Object.assign(trigger, { addressed: trigger.addressed ?? 'direct' })
    const result = await receive(trigger)
    return result === 'filtered' ? { accepted: false, duplicate: false, reason: 'out of scope' }
      : { accepted: true, duplicate: result === 'duplicate' }
  }
}

/** Who a memory removed in the host's view is recorded as forgotten by. */
const HOST_OWNER_BY = 'host:owner'

/** One Decision as the host shows it (host interface `decision.recorded`). */
export function decisionReport(decision: Decision): Record<string, unknown> {
  const wouldAccept = decision.kind === 'ignore' && (decision.audit as { would_accept?: unknown } | undefined)?.would_accept === true
  const reason = reasonText(decision.reason)
  return {
    id: decision.id, triggerId: decision.triggerIds[0] ?? '', triggerIds: decision.triggerIds, kind: decision.kind,
    ...(wouldAccept ? { wouldAccept } : {}), ...(reason ? { reason } : {}), at: decision.at,
  }
}

type ProjectUpdateBoundary = { ticketId: string; eventId: string }
const projectUpdateBoundary = record<ProjectUpdateBoundary>('project-task-update-transaction')
const isProjectBoundary = (change: LoggedChange) => change.table === 'kv' && change.pk.key === projectUpdateBoundary

/**
 * Pushes the changes the engine logged to a host that replicates the bot (`replica.push`), oldest first, in batches; a batch
 * leaves the log only once the host took it. Runs while attached: a failed push is tried again on the next tick, and what is
 * left at exit is pushed after the next start.
 */
export class ReplicaPusher {
  private timer?: ReturnType<typeof setInterval>
  private running?: Promise<boolean>
  started = false
  /**
   * `restore` puts back what the host's change stream did not take (`replica.push` result `restore`): changes made while the
   * bot ran elsewhere, which the stream's version replaces here.
   */
  constructor(private readonly replica: Replica, private readonly link: HostLink, private readonly warn: (message: string) => void,
    private readonly restore: (records: readonly ReplicaRestore[]) => void = () => {},
    private readonly atomic: (work: () => void) => void = work => work()) {}
  start(every = 250): void {
    this.started = true
    this.timer = setInterval(() => { if (!this.running && this.replica.backlog()) void this.push() }, every)
    this.timer.unref?.()
  }
  stop(): void { clearInterval(this.timer) }
  /** Pushes until the log is empty (true) or a push fails (false). One push runs at a time. */
  push(): Promise<boolean> {
    if (this.running) return this.running
    const run = (async (): Promise<boolean> => {
      try {
        for (;;) {
          const { changes, end, project, complete } = this.batch()
          if (end === undefined) return true
          if (!complete) {
            this.discardReplayedProjectUpdate(changes, end, project!)
            return false
          }
          if (!changes.length) { this.replica.pushed(end); continue }
          if (!this.link.open) return false
          let result: { ok?: boolean; restore?: ReplicaRestore[] } | undefined
          try { result = await this.link.request('replica.push', { changes }) as typeof result }
          catch (error) { this.warn(`replica.push: ${error instanceof Error ? error.message : String(error)}`); return false }
          if (project && result?.ok !== true) return false
          const rejected = result?.restore
          // Keep removal and restoration together: a crash must not leave
          // a rejected project receipt in SQLite after its log was removed.
          this.atomic(() => {
            this.replica.pushed(end)
            if (rejected?.length) {
              this.warn(`replica.push: ${rejected.length} change(s) not taken, the bot ran elsewhere; put back to the stream's version`)
              this.restore(rejected)
            }
          })
          if (project && rejected?.length) return false
        }
      } catch (error) {
        this.warn(`replica.push: ${error instanceof Error ? error.message : String(error)}`)
        return false
      }
    })()
    // Cleared once the run settles, not in the run itself: one with nothing to push ends before its first await, before
    // this assignment, and clearing it there would leave `running` set for good.
    this.running = run
    void run.then(() => { if (this.running === run) this.running = undefined })
    return run
  }
  private batch(): { changes: LoggedChange[]; end?: number; project?: ProjectUpdateBoundary; complete: boolean } {
    let changes = this.replica.pending(200)
    const begin = changes.findIndex(isProjectBoundary)
    if (begin !== 0) {
      if (begin > 0) changes = changes.slice(0, begin)
      return { changes, end: changes.at(-1)?.n, complete: true }
    }
    const marker = changes[0]!
    const project = JSON.parse(String(marker.row?.value)) as ProjectUpdateBoundary
    let end = changes.findIndex((change, i) => i > 0 && isProjectBoundary(change))
    if (end < 0) {
      changes = this.replica.pending(this.replica.backlog())
      end = changes.findIndex((change, i) => i > 0 && isProjectBoundary(change))
    }
    const last = changes[end]
    if (!last || last.op !== 'delete') throw new Error('Unclosed project task update in the replica log')
    // Keep the task update and its dedup record in one Sync transaction,
    // even if the usual 200-row boundary would fall inside it.
    return { changes: changes.slice(1, end), end: last.n, project, complete: last.n - marker.n === end }
  }
  private discardReplayedProjectUpdate(changes: LoggedChange[], end: number, project: ProjectUpdateBoundary): void {
    // Catch-up can replace some local rows after a handover. Never push the
    // remainder of an old group. If the local receipt survived, drop just
    // this event's entry so the host's unacknowledged event can run again.
    const receipt = changes.find(change => change.table === 'kv' && change.pk.key === `host-task-events:${project.ticketId}`)
    this.atomic(() => {
      this.replica.pushed(end)
      if (receipt?.row) {
        const ids = JSON.parse(String(receipt.row.value)) as string[]
        this.restore([{ table: receipt.table, pk: receipt.pk, current: {
          op: 'update', row: { ...receipt.row, value: JSON.stringify(ids.filter(id => id !== project.eventId)) },
        } }])
      }
    })
  }
  /** Force the current journal through Sync, reporting conflicts to the caller so it can apply the event again. */
  async confirmPendingChanges(): Promise<boolean> {
    do { if (!await this.push()) return false } while (this.replica.backlog())
    return this.link.open
  }
  /** Keeps pushing for at most `wait` ms; true once nothing is left. */
  async flush(wait = 10_000): Promise<boolean> {
    const until = Date.now() + wait
    for (;;) {
      await this.running
      if (await this.push()) return true
      if (Date.now() >= until) return false
      await new Promise(resolve => setTimeout(resolve, 500))
    }
  }
}

/** Whether the host answered that it does not do what was asked (an older host, or one that does not keep the log). */
const refused = (error: unknown) => error instanceof RpcError && (error.code === HostError.methodNotFound || error.code === HostError.unsupported)
const message = (error: unknown) => error instanceof Error ? error.message : String(error)

/**
 * Keeps the main Session's conversation in the log that follows the bot (`replica.log.pull` / `replica.log.push`): after
 * the rows caught up it takes what the log has and this engine has not, then pushes what the main Session adds, once its
 * turn ended. A host that does not know the methods leaves the conversation where it is, as before.
 */
export class LogPusher {
  private timer?: ReturnType<typeof setInterval>
  private running?: Promise<boolean>
  private catching?: Promise<void>
  private release?: () => void
  /** Whether the main Session gained events since the last push started. */
  private dirty = true
  started = false
  /** The host does not keep the log: nothing is pulled or pushed. */
  off = false
  /** The connection ended: catch-up stops asking. */
  private closed = false
  constructor(private readonly log: SessionLog, private readonly link: HostLink, private readonly warn: (message: string) => void) {}
  /**
   * Takes what the log has and this engine has not. Work waits for it (the caller holds it), so a log that cannot be
   * read now (the host or sync unreachable) is asked again, backing off, rather than the bot going on with the
   * conversation it had: that would answer from old context, and its pushes would only conflict. A host that does not
   * keep the log lets work go on as before; so does a log that was read but could not be taken here (the main Session
   * stays as it is, and its pushes are refused at the log's length).
   */
  catchUp(): Promise<void> {
    return this.catching ??= (async () => {
      for (let wait = 1000; !this.closed; wait = Math.min(wait * 2, 30_000)) {
        let unread = false
        try {
          await this.log.catchUp(async (offset, limit) => {
            try { return await this.link.request('replica.log.pull', { offset, limit }) as LogPage }
            catch (error) { unread = true; throw error }
          })
          return
        } catch (error) {
          if (refused(error)) { this.off = true; return }
          if (!unread) { this.warn(`the conversation that went on elsewhere was not taken: ${message(error)}`); return }
          this.warn(`replica.log.pull: ${message(error)}; asking again in ${wait / 1000} s, no work meanwhile`)
          await new Promise(resolve => setTimeout(resolve, wait))
        }
      }
    })()
  }
  start(every = 1000): void {
    if (this.started || this.off) return
    this.started = true
    this.release = this.log.watch(() => { this.dirty = true })
    this.timer = setInterval(() => { if (this.dirty && !this.running && this.log.idle()) void this.push() }, every)
    this.timer.unref?.()
  }
  stop(): void { this.closed = true; clearInterval(this.timer); this.release?.() }
  /** Pushes what the main Session added (true once nothing is left); one push runs at a time. */
  push(): Promise<boolean> {
    if (this.off) return Promise.resolve(true)
    if (this.running) return this.running
    this.dirty = false
    const run = (async (): Promise<boolean> => {
      try {
        const done = await this.log.push((offset, events) => this.link.request('replica.log.push', { offset, events }) as Promise<LogPushed>,
          (offset, limit) => this.link.request('replica.log.pull', { offset, limit }) as Promise<LogPage>)
        if (!done) this.dirty = true
        return done
      } catch (error) {
        if (refused(error)) { this.off = true; return true }
        this.dirty = true
        this.warn(`replica.log.push: ${message(error)}`)
        return false
      }
    })()
    // Cleared once the run settles; see ReplicaPusher.push.
    this.running = run
    void run.then(() => { if (this.running === run) this.running = undefined })
    return run
  }
  /**
   * Pushes everything for at most `wait` ms; true once nothing is left. Not while the main Session is in a turn: its events
   * go together once it ended (the host asks again).
   */
  async flush(wait = 10_000): Promise<boolean> {
    await this.catching
    const until = Date.now() + wait
    for (;;) {
      await this.running
      if (!this.log.idle()) return false
      if (await this.push()) return true
      if (Date.now() >= until) return false
      await new Promise(resolve => setTimeout(resolve, 500))
    }
  }
}

/** How the engine process ends; tests replace `exit`. */
export const lifecycle = { exit: (code: number): void => { process.exit(code) } }

const engineVersion = (): string => {
  try { return (JSON.parse(readFileSync(packagePath('package.json'), 'utf8')) as { version?: string }).version ?? '0.0.0' }
  catch { return '0.0.0' }
}

export const name = 'daily-tools-host'
export const inject = ['orchestrator']
interface BridgeContext {
  orchestrator: SourceHost
  logger: {warn(message: string, ...args: unknown[]): void}
  effect(run: () => () => unknown, name: string): unknown
}
export function apply(ctx: BridgeContext): void { attachHost(ctx) }
export function attachHost(ctx: BridgeContext, agents?: {
  attached(link: HostLink, hello: HostHello): void
  idle(event: {runtimeId:string; sessionId:string; error?:string}): void
  cleanup(): Promise<void>
  changed(): void
  disconnected(): void
}): void {
  let link: HostLink | undefined, owner: HostOwner | undefined, trusted: ReadonlySet<string> = new Set(), observed: ReadonlySet<string> = new Set()
  let hostExecutors: ExecutorInfo[] = []
  let hostPrimary: 'device' | 'cloud' = 'device'
  const kinds = HOST_SOURCES.map(source => hostKind(source, () => link, () => owner, () => trusted, () => observed))
  for (const kind of kinds) ctx.effect(() => ctx.orchestrator.sources.register(kind), `daily-tools: ${kind.kind} source kind`)
  ctx.effect(() => {
    const source = sourceContext(ctx.orchestrator, kinds[0]!)
    const report = (health: Health) => { source.report(HOST_HEALTH, { ...health, at: new Date().toISOString() }) }
    const endpoint = process.env[ENV_ENDPOINT]
    if (!endpoint) { report({ state: 'paused', detail: `${ENV_ENDPOINT} is not set; no host to attach to` }); return () => {} }
    // Set once the engine is on its way out: deliveries are refused for the host to repeat after the next start.
    let exiting = false, ended = false
    // Whether the host allows less than the person's own setting; said in the health entry, where they can see it.
    let capped = false
    /** Stops the Runtime, keeping unfinished Effects in SQLite, and ends the process; the host starts it again for new work. */
    const exit = (code: number) => {
      if (ended) return
      ended = exiting = true
      void (async () => {
        try { await agents?.cleanup() } finally { try { await ctx.orchestrator.stop?.() } finally { lifecycle.exit(code) } }
      })()
    }
    const deliver = deliverHandler(trigger => source.receive(trigger), () => trusted)
    // The host delivers as soon as the handshake answers; Triggers wait until the owner is on the allowed list, so the
    // owner's first message is admitted.
    let settle!: () => void
    const settled = new Promise<void>(resolve => { settle = resolve })
    // With replication, what the host hands over waits until the rows that changed elsewhere are replayed: a replayed row
    // wins over a change made here that was not pushed yet (Replica.apply), so a message taken in before would lose what
    // it changed in its Threads, the Eval it waits for among them. Resolved at once when the host does not replicate.
    let replayed: Promise<void> = Promise.resolve()
    const current = link = new HostLink()
      .handle('agent.idle', params => agents?.idle(params))
      .handle('source.deliver', async params => {
        await settled
        await replayed
        if (exiting) throw new RpcError(HostError.retryLater, 'The engine is exiting; deliver again after the next start')
        return deliver(params)
      })
      .handle('thread.closed', async params => {
        await settled
        await replayed
        if (exiting) throw new RpcError(HostError.retryLater, 'The engine is exiting; close the thread after the next start')
        const parsed = ThreadClosedSchema.safeParse(params)
        if (!parsed.success) throw new RpcError(-32602, 'thread.closed needs thread {source, id}, outcome merged or closed, and an ISO timestamp')
        const orchestrator = ctx.orchestrator
        if (!orchestrator.closeHostThread) throw new RpcError(HostError.unsupported, 'This engine cannot close host threads')
        const { thread, outcome, at, expectedTriggerId, expectedTicketId } = parsed.data
        return { ended: orchestrator.closeHostThread(thread, outcome, at, { expectedTriggerId, expectedTicketId }) }
      })
      .handle('thread.stop', async params => {
        await settled
        await replayed
        if (exiting) throw new RpcError(HostError.retryLater, 'The engine is exiting; stop the thread after the next start')
        const parsed = ThreadStopSchema.safeParse(params)
        if (!parsed.success) throw new RpcError(-32602, 'thread.stop needs thread {source, id}, reason and valid expectedTriggerId and expectedTicketId when supplied')
        const orchestrator = ctx.orchestrator
        if (!orchestrator.stopHostThread) throw new RpcError(HostError.unsupported, 'This engine cannot stop host threads')
        const { thread, reason, ticketId, expectedTriggerId, expectedTicketId } = parsed.data
        return { ended: orchestrator.stopHostThread(thread, reason, { expectedTriggerId, expectedTicketId: expectedTicketId ?? ticketId }) }
      })
      .handle('task.update', async (params: TaskUpdate & { requireReplica?: boolean }) => {
        await settled
        await replayed
        const tasks = ctx.orchestrator.tasks
        // A coding task's executors report to the coding tasks, not to a ticket (ADR 0011).
        const code = ctx.orchestrator.code
        if (!params.requireReplica && code?.owns(params.ticketId)) return code.update(params as never)
        if (!params.requireReplica) return tasks?.update(params) ?? { ok: true }
        if (exiting || !pusher?.started || !tasks) {
          throw new RpcError(HostError.retryLater, 'Project task updates require an active replica')
        }
        source.atomic(() => {
          source.state.set(projectUpdateBoundary, { ticketId: params.ticketId, eventId: params.event.id })
          tasks.update(params)
          source.state.set(projectUpdateBoundary, undefined)
        })
        if (!await pusher.confirmPendingChanges()) {
          throw new RpcError(HostError.retryLater, 'The project task update was not committed to the replica')
        }
        return { ok: true, replicated: true }
      })
      .handle('schedule.fired', async (params: { id?: string; at?: string }) => {
        await settled
        await replayed
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no schedules')
        if (typeof params?.id !== 'string' || typeof params.at !== 'string') throw new RpcError(-32602, 'schedule.fired needs id and at')
        const { id, at } = params
        const wake = daily.store.schedule(id)?.action.kind === 'wake'
        const result = await daily.fired(id, at)
        if (wake && id.startsWith(CODE_WAKE_PREFIX)) ctx.orchestrator.code?.wake(id)
        // Bothost uses this receipt to release the cloud lease. The next device must
        // see the deletion (or next occurrence) before the receipt clears that gate.
        if (hostPrimary === 'cloud' && pusher) {
          if (!await pusher.confirmPendingChanges() || Date.parse(daily.store.schedule(id)?.at ?? '') === Date.parse(at)) {
            throw new RpcError(HostError.retryLater, 'The fired schedule occurrence was not committed to the replica')
          }
        }
        return result
      })
      // The person edited the plan on the host's task panel (ADR 0008): start/return the start gate, reassign a child's
      // executor, cancel it, or reorder siblings.
      // A person answered a decision gate on the host (ADR 0016): the first answer counts.
      .handle('gate.answer', async (params: { ticketId?: unknown; gateId?: unknown; answer?: unknown; by?: unknown }) => {
        const { ticketId, gateId, answer, by } = params ?? {}
        if (typeof ticketId !== 'string' || typeof gateId !== 'string' || typeof answer !== 'string' || typeof by !== 'string') {
          throw new RpcError(-32602, 'gate.answer needs ticketId, gateId, answer and by')
        }
        if (!ctx.orchestrator.answerGate) throw new RpcError(HostError.unsupported, 'This engine has no decision gates')
        // A gate answered elsewhere may still be replaying: the first answer is the replicated one.
        await settled
        await replayed
        try { return ctx.orchestrator.answerGate(ticketId, gateId, answer, by) } catch (error) {
          if (error instanceof UserError) throw new RpcError(-32602, error.message)
          throw error
        }
      })
      .handle('plan.update', async (params: { id?: unknown; change?: unknown }) => {
        if (typeof params?.id !== 'string') throw new RpcError(-32602, 'plan.update needs id')
        const change = params.change as { kind?: unknown; assignmentId?: unknown; returnKey?: unknown } | undefined
        if (!change || typeof change.kind !== 'string' || !['start', 'return', 'executor', 'cancel', 'retry', 'order', 'review', 'acceptance-return'].includes(change.kind)
          || change.kind === 'retry' && (typeof change.assignmentId !== 'string' || !change.assignmentId)
          || change.kind === 'review' && typeof (change as { text?: unknown }).text !== 'string'
          || change.kind === 'acceptance-return' && (typeof (change as { text?: unknown }).text !== 'string' || !(change as { text: string }).text.trim()
            || change.returnKey !== undefined && typeof change.returnKey !== 'string')) {
          throw new RpcError(-32602, 'plan.update change must be one of start, return, executor, cancel, retry {assignmentId}, order, review {text}, acceptance-return {text, returnKey?}')
        }
        if (!ctx.orchestrator.planUpdate) throw new RpcError(HostError.unsupported, 'This engine takes no plan edits')
        // An edit of a ticket a replica still replays would be overwritten by the replay.
        await settled
        await replayed
        return ctx.orchestrator.planUpdate(params.id, change as never)
      })
      // A coding task the host starts (ADR 0011): from a task, or a board card once the board lands (`cardId`).
      .handle('code.start', async (params: Record<string, unknown>) => {
        await settled
        const code = ctx.orchestrator.code
        if (!code) throw new RpcError(HostError.unsupported, 'This engine runs no coding tasks')
        const parsed = CodeStartSchema.safeParse(params)
        if (!parsed.success) throw new RpcError(-32602, 'code.start needs goal, actor {source, id} and, for reports, channel {source, thread, address}')
        if (parsed.data.issue && !parsed.data.cardId) throw new RpcError(-32602, 'code.start for an organisation Issue needs its cardId')
        const task = code.start(codeStart(parsed.data))
        return { id: task.id, stage: task.stage, owner: task.owner }
      })
      // The card the host's stop (`code.stop` with `by: "card"`) ended its coding task with came back to this bot: Alcove
      // restarted and placed it again. With the card's `code.start` parameters, for a card that never had a task here.
      .handle('code.resume', async (params: Record<string, unknown>) => {
        await settled
        const code = ctx.orchestrator.code
        if (!code) throw new RpcError(HostError.unsupported, 'This engine runs no coding tasks')
        const parsed = CodeStartSchema.safeParse(params)
        const cardId = parsed.success ? parsed.data.cardId : undefined
        if (!parsed.success || !cardId) throw new RpcError(-32602, 'code.resume needs the card\'s code.start parameters with cardId')
        return code.resume({ ...codeStart(parsed.data), cardId })
      })
      // By the task's id, or by its card's (the daily plugin's organisation Issues). `automated`: no person wrote it (the review
      // bot's findings, a failed CI): data for the lead, a round of the comments' limit.
      .handle('code.input', async (params: { id?: unknown; cardId?: unknown; text?: unknown; automated?: unknown }) => {
        const code = ctx.orchestrator.code
        if (!code) throw new RpcError(HostError.unsupported, 'This engine runs no coding tasks')
        const id = typeof params?.cardId === 'string' ? code.byCard(params.cardId)?.id ?? '' : params?.id
        if (typeof id !== 'string' || typeof params.text !== 'string' || !params.text.trim()) throw new RpcError(-32602, 'code.input needs id (or cardId) and text')
        return code.input(id, params.text, params.automated === true)
      })
      .handle('code.stop', async (params: { id?: unknown; cardId?: unknown; reason?: unknown; by?: unknown }) => {
        const code = ctx.orchestrator.code
        if (!code) throw new RpcError(HostError.unsupported, 'This engine runs no coding tasks')
        const id = typeof params?.cardId === 'string' ? code.byCard(params.cardId)?.id ?? '' : params?.id
        if (typeof id !== 'string') throw new RpcError(-32602, 'code.stop needs id (or cardId)')
        // Who stopped it decides whether the card's coming back resumes it (`code.resume`): only the host's stop of a card does.
        const by = params.by === 'card' || params.by === 'org' ? params.by : 'person'
        return { stopped: code.stop(id, typeof params.reason === 'string' ? params.reason : '你让停的', by) }
      })
      // The host's executor list changed (Alcove registered or dropped a runtime); the router reads the new list from now on.
      .handle('executors.changed', async (params: { executors?: unknown }) => {
        if (!Array.isArray(params?.executors)) throw new RpcError(-32602, 'executors.changed needs executors')
        hostExecutors = (params.executors as ExecutorInfo[]).map(executor => ({ ...executor }))
        ctx.orchestrator.setHostExecutors?.(hostExecutors)
        return { ok: true }
      })
      // The bot's groups changed (onBotsChanged brought new rooms): the main Session's prompt reads them anew at each request, and a
      // host that lists the tools (Index agents) is told to list them again, since card_create shows for_card/wait only with rooms.
      .handle('rooms.changed', async (params: { rooms?: unknown }) => {
        if (!Array.isArray(params?.rooms)) throw new RpcError(-32602, 'rooms.changed needs rooms')
        ctx.orchestrator.setRooms?.(params.rooms as Room[])
        agents?.changed()
        return { ok: true }
      })
      // The person chose a button of a message that asked to hear of it: what a proposed change of settings waits for.
      // It comes from the host alone; no Trigger, and nothing the model writes, stands in for it.
      .handle('action.settled', async (params: { messageId?: unknown; actionId?: unknown; kind?: unknown }) => {
        if (typeof params?.messageId !== 'string' || typeof params.actionId !== 'string') throw new RpcError(-32602, 'action.settled needs messageId and actionId')
        return await ctx.orchestrator.actionSettled?.(params) ?? { applied: false, reason: 'This engine keeps no proposals' }
      })
      // The person removed a memory or a schedule in the host's own view; it is gone as if they had asked the bot.
      .handle('memory.forget', async (params: { id?: string }) => {
        // After the replica caught up: a row replayed afterwards would undo what this changed (as source.deliver).
        await settled
        await replayed
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no memories')
        if (typeof params?.id !== 'string') throw new RpcError(-32602, 'memory.forget needs id')
        return { forgotten: daily.forget(params.id, 'Removed by the person in the host', HOST_OWNER_BY) }
      })
      // The person added a memory, or changed one (its words, 常记, scope), on the host's page (ADR 0010 3.3).
      .handle('memory.edit', async (params: { id?: unknown; op?: unknown; label?: unknown; text?: unknown; pinned?: unknown; scope?: unknown }) => {
        // After the replica caught up: a row replayed afterwards would undo what this changed (as source.deliver).
        await settled
        await replayed
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no memories')
        const optional = (value: unknown, type: string) => value === undefined || typeof value === type
        if (!optional(params?.id, 'string') || !optional(params?.op, 'string') || !optional(params?.label, 'string') || !optional(params?.text, 'string') || !optional(params?.pinned, 'boolean')
          || !optional(params?.scope, 'string')) throw new RpcError(-32602, 'memory.edit takes id, op, label, text, scope as strings and pinned as a boolean')
        try {
          const memory = daily.edit(params as { id?: string; op?: string; label?: string; text?: string; pinned?: boolean; scope?: string }, HOST_OWNER_BY)
          return memory ? { edited: true, memory } : { edited: false }
        } catch (error) { throw new RpcError(-32602, error instanceof Error ? error.message : String(error)) }
      })
      // 「导出」on the host's page: every memory and diary day, not only what the syncs carry.
      .handle('memory.export', async () => {
        // After the replica caught up, so the export has what changed elsewhere too.
        await settled
        await replayed
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no memories')
        return { export: daily.exportAll() }
      })
      // 「忘掉这一天」on the host's page: the day's memories, history and diary go, and the main Session forgets it (ADR 0010 3.3).
      .handle('history.forget', async (params: { day?: unknown; at?: unknown; start?: unknown; end?: unknown }) => {
        // After the replica caught up: a row replayed afterwards would undo what this changed (as source.deliver).
        await settled
        await replayed
        if (!ctx.orchestrator.forgetDay) throw new RpcError(HostError.unsupported, 'This engine keeps no history')
        if (typeof params?.day !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(params.day)) throw new RpcError(-32602, 'history.forget needs day as YYYY-MM-DD')
        // When the person asked: the host may tell it after reconnecting, and what came after it stays.
        if (params.at !== undefined && (typeof params.at !== 'string' || Number.isNaN(Date.parse(params.at)))) throw new RpcError(-32602, 'history.forget at must be an ISO time')
        // The day's span on the host's calendar: an engine in another timezone forgets the same messages.
        const bounds = markBounds(params)
        if ((params.start !== undefined || params.end !== undefined) && !bounds) throw new RpcError(-32602, 'history.forget start and end must be ISO times, start first')
        return { forgotten: true, ...ctx.orchestrator.forgetDay(params.day, params.at === undefined ? undefined : new Date(params.at).toISOString(), bounds) }
      })
      // Conversations of the person's personal workspaces the host read (ADR 0010 3.1): into the history index.
      .handle('history.personal', async (params: { conversations?: unknown }) => {
        // After the replica caught up: a row replayed afterwards would undo what this changed (as source.deliver).
        await settled
        await replayed
        const recall = ctx.orchestrator.daily?.recall
        if (!recall) throw new RpcError(HostError.unsupported, 'This engine keeps no history')
        const list = Array.isArray(params?.conversations) ? params.conversations : undefined
        const text = (value: unknown) => typeof value === 'string'
        if (!list || !list.every((c: any) => c && text(c.workspace) && text(c.title) && text(c.updatedAt) && Array.isArray(c.messages)
          && c.messages.every((m: any) => m && text(m.role) && text(m.text)))) {
          throw new RpcError(-32602, 'history.personal needs conversations: { workspace, title, updatedAt, messages: { role, text }[] }[]')
        }
        return { indexed: recall.takePersonal(list) }
      })
      // The person undid one change of a tidy in the host's record (capability `tidy`).
      .handle('memory.untidy', async (params: { item?: string }) => {
        // After the replica caught up: a row replayed afterwards would undo what this changed (as source.deliver).
        await settled
        await replayed
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no memories')
        if (typeof params?.item !== 'string') throw new RpcError(-32602, 'memory.untidy needs item')
        return { undone: daily.untidy(params.item, HOST_OWNER_BY) }
      })
      // A background job of the host (capability `tidy`): tidying memories, learning about the person. It runs in a Session of
      // its own on the tool model, one at a time, and a repeated id runs once.
      .handle('tidy.run', (params: { id?: unknown; text?: unknown }) => {
        if (!ctx.orchestrator.tidyRun) throw new RpcError(HostError.unsupported, 'This engine runs no background jobs')
        if (typeof params?.id !== 'string' || !/^[\w.:-]{1,80}$/.test(params.id) || typeof params.text !== 'string' || !params.text.trim()) {
          throw new RpcError(-32602, 'tidy.run needs id and text')
        }
        return ctx.orchestrator.tidyRun(params.id, params.text)
      })
      // The person took a profile entry out, or brought it back, on the host's page (capability `learn`).
      .handle('profile.set', (params: { id?: unknown; active?: unknown }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no profile')
        if (typeof params?.id !== 'string' || typeof params.active !== 'boolean') throw new RpcError(-32602, 'profile.set needs id and active')
        // A full profile is the person's to make room in, not worth retrying: the host drops what the engine calls invalid.
        try { return { updated: daily.setProfileItem(params.id, params.active) } }
        catch (error) { throw new RpcError(-32602, error instanceof Error ? error.message : String(error)) }
      })
      // The person took a drafted timed task: it becomes a schedule acting for them in their conversation.
      .handle('automation.accept', async (params: { id?: unknown; text?: unknown; at?: unknown; timezone?: unknown; recurrence?: unknown; actor?: any; channel?: any }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no schedules')
        const { id, text, at, timezone, recurrence, actor, channel } = params ?? {}
        if (typeof id !== 'string' || typeof text !== 'string' || typeof at !== 'string' || typeof timezone !== 'string'
          || (recurrence !== undefined && typeof recurrence !== 'string')
          || typeof actor?.source !== 'string' || typeof actor?.id !== 'string'
          || typeof channel?.source !== 'string' || typeof channel?.thread !== 'string' || typeof channel?.address !== 'object' || channel.address === null) {
          throw new RpcError(-32602, 'automation.accept needs id, text, at, timezone, actor {source, id} and channel {source, thread, address}')
        }
        const schedule = await daily.acceptAutomation({ id, text, at, timezone, ...recurrence ? { recurrence } : {} },
          { source: actor.source, id: actor.id, ...typeof actor.name === 'string' ? { name: actor.name } : {} },
          { source: channel.source, thread: channel.thread, address: channel.address })
        return { schedule }
      })
      .handle('schedule.remove', async (params: { id?: string }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no schedules')
        if (typeof params?.id !== 'string') throw new RpcError(-32602, 'schedule.remove needs id')
        return { removed: await daily.cancel(params.id) }
      })
      // The person's to-do list in the host's own view (capability `todo`).
      .handle('todo.done', (params: { id?: string; done?: boolean }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no to-dos')
        if (typeof params?.id !== 'string') throw new RpcError(-32602, 'todo.done needs id')
        return { updated: daily.setDone(params.id, params.done !== false) }
      })
      .handle('todo.add', (params: { id?: string; text?: string; due?: string }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no to-dos')
        if (typeof params?.id !== 'string' || !/^todo-[\w-]{1,80}$/.test(params.id) || typeof params.text !== 'string' || !params.text.trim()) {
          throw new RpcError(-32602, 'todo.add needs id (todo-…) and text')
        }
        try { return { todo: daily.addTodo(params.text.trim().slice(0, 500), HOST_OWNER_BY, params.due, undefined, params.id) } }
        catch (error) { throw new RpcError(-32602, error instanceof Error ? error.message : String(error)) }
      })
      .handle('todo.remove', (params: { id?: string }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine keeps no to-dos')
        if (typeof params?.id !== 'string') throw new RpcError(-32602, 'todo.remove needs id')
        return { removed: daily.removeTodo(params.id) }
      })
      // How the person wants the bot to come across changed in the host; the next turn's prompt has it.
      .handle('persona.set', (params: { text?: string }) => {
        const daily = ctx.orchestrator.daily
        if (!daily) throw new RpcError(HostError.unsupported, 'This engine has no persona')
        if (typeof params?.text !== 'string') throw new RpcError(-32602, 'persona.set needs text')
        daily.persona = params.text
        return { ok: true }
      })
      // What a host that replicates the bot has and this engine has not seen yet; `done` ends the replay that holds all
      // work after the handshake. Later calls (before each piece of work, say) only replay.
      .handle('replica.apply', async (params: { changes?: StreamChange[]; done?: boolean }) => {
        await settled
        const orchestrator = ctx.orchestrator
        if (!orchestrator.replicaApply || !orchestrator.replica?.enabled) throw new RpcError(HostError.unsupported, 'Replication is off: the host did not name this engine in host.hello')
        if (!Array.isArray(params?.changes)) throw new RpcError(-32602, 'replica.apply needs changes')
        const result = orchestrator.replicaApply(params.changes)
        if (params.done) caughtUp?.()
        return result
      })
      .handle('engine.idle', async () => {
        if (!ctx.orchestrator.quiesce) throw new RpcError(HostError.unsupported, 'This engine cannot quiesce')
        // Still taking the conversation that went on elsewhere: its pusher has not started, and exiting now would leave
        // turns of an earlier run that were never pushed behind.
        if (starting) return { quiescent: false, retryAfterMs: 1000 }
        // What it changed goes to the host before it exits, so the place that runs the bot next starts from it.
        if (pusher?.started && !await pusher.flush(5000)) return { quiescent: false, retryAfterMs: 2000 }
        // And the main Session's last turns, so the conversation goes on where the bot runs next.
        if (logPusher?.started && !await logPusher.flush(5000)) return { quiescent: false, retryAfterMs: 2000 }
        const result = await ctx.orchestrator.quiesce()
        // Sending the Outbox on the way out marks messages sent; that is a change too. Left over, it goes after the next start.
        if (result.quiescent && pusher?.started) await pusher.flush(5000)
        if (result.quiescent && logPusher?.started) await logPusher.flush(5000)
        // Exit once the answer is on its way: the host reads it, then sees the connection end.
        if (result.quiescent) { exiting = true; setImmediate(() => { current.close(); exit(0) }) }
        return result
      })
      // Whether what the host handed over is done with, replies sent and changes pushed, while the engine keeps running: an
      // org host closes the device turn on it instead of waiting for the engine to go idle and exit.
      .handle('engine.settled', async () => {
        const orchestrator = ctx.orchestrator
        if (!orchestrator.settled) throw new RpcError(HostError.unsupported, 'This engine cannot tell whether it settled')
        await settled
        if (exiting || !orchestrator.settled()) return { settled: false, retryAfterMs: 500 }
        if (pusher?.started && !await pusher.flush(5000)) return { settled: false, retryAfterMs: 2000 }
        // New work may have come while the changes went out.
        return orchestrator.settled() ? { settled: true } : { settled: false, retryAfterMs: 500 }
      })
    const detach: (() => void)[] = []
    // Replication, when the host asks for it: the pusher, and the release of the hold that waits for the first replay.
    let pusher: ReplicaPusher | undefined, logPusher: LogPusher | undefined, caughtUp: (() => void) | undefined
    // Set from the rows' replay until the conversation was taken and its pusher runs; the engine is not idle meanwhile.
    let starting: Promise<void> | undefined
    current.onClose = expected => {
      agents?.disconnected()
      for (const done of detach.splice(0)) done()
      if (expected) return
      // Only the host ends the engine (engine.idle); when the connection ends otherwise the engine stops taking work and exits,
      // and the host starts it again when there is work.
      report({ state: 'error', detail: 'The host connection ended unexpectedly' })
      exit(1)
    }
    const attaching = (async () => {
      if (!agents) await source.ready
      try {
        // A host that replicates the bot replays from where this engine is (from the start when it never replicated).
        const replica = ctx.orchestrator.replica
        const hello = await current.attach(endpoint, process.env[ENV_TOKEN] ?? '', { version: engineVersion(), schemaVersion: SCHEMA_VERSION },
          replica?.enabled ? { replica: { applied: replica.applied } } : {})
        if (current.open) {
          agents?.attached(current, hello)
          await source.ready
          const { tasks, daily } = ctx.orchestrator
          const local = hello.capabilities.includes('task.local'), project = hello.capabilities.includes('task.project')
          // ADR 0008: the host's executors and primary form, for router selection and the cloud start card.
          hostExecutors = (hello.executors ?? []).map(executor => ({ ...executor }))
          hostPrimary = hello.primary ?? 'device'
          ctx.orchestrator.setHostExecutors?.(hostExecutors, hostPrimary)
          ctx.orchestrator.setHostChannel?.(hello.capabilities, (method, params) => current.request(method, params))
          ctx.orchestrator.setContacts?.(hello.contacts ?? [])
          ctx.orchestrator.setRooms?.(hello.rooms ?? [])
          agents?.changed()
          if (hello.capabilities.includes('issues.propose')) {
            ctx.orchestrator.wireIssuePropose?.((ticketId: string, title: string, body: string, assignee?: string) =>
              current.request('issue.propose', { ticketId, title, body, ...(assignee ? { assignee } : {}) }) as Promise<{ proposalId: string }>)
          }
          // A host that shows tickets on its panel (capability `tickets`) hears every change; after the handshake it first
          // gets every non-terminal ticket again, then live changes as they commit.
          const orchestrator = ctx.orchestrator
          const attachPanel = () => {
            if (hello.capabilities.includes('tickets') && orchestrator.onTicketChange) {
              const send = (ticket: import('../core/index.ts').Ticket) => current.notify('ticket.changed', { ticket: ticketChanged(ticket) })
              detach.push(orchestrator.onTicketChange(send))
              // The panel accepts a child only after its parent row exists. The store lists newest first.
              for (const ticket of (orchestrator.openTickets?.() ?? []).toReversed()) send(ticket)
            }
          }
          if ((local || project) && tasks) {
            const legacyProjectLaunch = hello.host.name === 'cloister-bothost' && hello.host.version === '0.1.0' &&
              hello.executors === undefined && !hello.capabilities.includes('tickets')
            detach.push(tasks.attach(current, { local, project, legacyProjectLaunch, resume: local && hello.capabilities.includes('task.resume') }))
          }
          // The host keeps the timers of schedules; it gets the full set first.
          if (hello.capabilities.includes('schedule') && daily) detach.push(daily.attach(current))
          // The host shows memories to the person, who can remove them there.
          if (hello.capabilities.includes('memory') && daily) detach.push(daily.attachMemory(current))
          // And the to-do list, which the person ticks off there.
          if (hello.capabilities.includes('todo') && daily) detach.push(daily.attachTodos(current))
          // And a record of tidies, with skill proposals for the person to take or not.
          if (hello.capabilities.includes('tidy') && daily) detach.push(daily.attachTidy(current))
          // And learning about the person for their personal workspaces: never for an org's bot, whose workspace leaves the device.
          if (hello.capabilities.includes('learn') && hello.mode === 'personal' && daily) detach.push(daily.attachLearn(current))
          if (typeof hello.persona === 'string' && daily) daily.persona = hello.persona
          // Every Decision goes to a host that shows them; losing one only costs that host an entry.
          if (hello.capabilities.includes('decisions')) {
            const stop = ctx.orchestrator.onDecision?.(decision => {
              void current.request('decision.recorded', { decision: decisionReport(decision) })
                .catch((error: unknown) => { ctx.logger.warn('daily-tools: could not report %s to the host: %s', decision.id, String(error)) })
            })
            if (stop) detach.push(stop)
          }
          // A personal host names whom it serves; their messages are admitted like a listed member's. Sources the host
          // already admitted take any addressed sender. Both are in the policy before the first delivery is handled.
          const known = (kind: string) => HOST_SOURCES.some(source => source.kind === kind)
          trusted = new Set((hello.trustedSources ?? []).filter(known))
          // Sources the host passes on without admitting anyone: assessed, never trusted.
          observed = new Set((hello.observedSources ?? []).filter(known))
          if (hello.owner && known(hello.owner.source)) owner = hello.owner
          for (const kind of new Set([...owner ? [owner.source] : [], ...trusted, ...observed])) {
            await ctx.orchestrator.syncPolicy?.(kind).catch((error: unknown) => {
              ctx.logger.warn('daily-tools: could not sync the host policy of %s: %s', kind, String(error))
            })
          }
          // Where the host can ask the person to confirm a change of settings; nowhere once it is gone.
          // Held now: the detach may run when this context is no longer active and has no services to give.
          orchestrator.confirmSources?.((hello.confirmSources ?? []).filter(known))
          detach.push(() => orchestrator.confirmSources?.([]))
          orchestrator.setConversation?.(hello.conversation === true ? { owner, trusted } : undefined)
          detach.push(() => orchestrator.setConversation?.(undefined))
          // The bot's state follows where it runs: log every change from now on, push them, and do nothing until the host
          // has replayed what happened elsewhere (replica.apply with done). Held before the accept cap releases the rest.
          if (hello.replica?.origin && replica && orchestrator.replicaHold) {
            const release = orchestrator.replicaHold()
            replica.enable(hello.replica.origin)
            const warn = (message: string) => { ctx.logger.warn('daily-tools: %s', message) }
            const push = pusher = new ReplicaPusher(replica, current, warn, records => { orchestrator.replicaRestore?.(records) }, source.atomic)
            const log = logPusher = orchestrator.sessionLog && new LogPusher(orchestrator.sessionLog, current, warn)
            // Nothing is pushed before the replay: what this engine changed until then was made on old state. The
            // conversation that went on elsewhere is taken after the rows and before any work, which may need it.
            let rowsReplayed!: () => void
            replayed = new Promise<void>(resolve => { rowsReplayed = resolve })
            let once = false
            caughtUp = () => {
              if (once) return
              once = true
              attachPanel()
              rowsReplayed()
              // The rows replayed: what changes from here on goes out. Work waits for the conversation too.
              if (!push.started) push.start()
              starting = (async () => {
                await log?.catchUp()
                release()
                log?.start()
              })().finally(() => { starting = undefined })
            }
            detach.push(() => { push.stop(); log?.stop() })
          } else attachPanel()
          // Last: how far the engine may go. This also lets what waited for the handshake run, so everything that
          // decides how it is judged — the Decision sink, the owner, the trusted and the observed Sources — is in place by now.
          capped = ctx.orchestrator.capAccept?.(hello.acceptMode)?.capped === true
        }
        settle()
        const limit = capped ? `; accepting at most ${hello.acceptMode} by the host` : ''
        report({ state: 'ready', detail: `Attached to ${hello.host.name} ${hello.host.version} (${hello.mode})${limit}` })
      } catch (error) {
        report({ state: 'error', detail: `Attaching to the host failed: ${error instanceof Error ? error.message : String(error)}` })
        // A host that refused the handshake will not deliver work; the engine exits as when the connection ends.
        settle()
        current.close()
        exit(1)
      }
    })()
    return async () => { current.close(); await attaching; if (link === current) link = undefined }
  }, 'daily-tools: host connection')
}
