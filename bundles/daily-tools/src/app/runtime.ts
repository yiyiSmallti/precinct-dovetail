/** Application composition root and lifecycle manager for dsh-superagent. */
import type { ExecutorInfo, Room } from '../../protocol/types.ts'
import type { Platform, SessionManager, Worker } from './agents.ts'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { lockSync } from 'proper-lockfile'
import type { ThreadTarget } from '../core/tickets.ts'
import { Engine, isoTime, key, latestAssignment, openGates, threadKey, type Decision, type EngineForSettings, type GateAnswer, type ReceiveResult, type ThreadRef, type Ticket, type Trigger, type ChannelRef } from '../core/index.ts'
import { settingsPolicy } from '../policy.ts'
import { ENV_ENDPOINT } from '../sources/host-link.ts'
import { isProjectAssignment, projectDispatchMatches } from '../sources/project-dispatch.ts'
import { SourceRegistry } from '../sources/registry.ts'
import { Commands } from '../infra/commands.ts'
import { truncateImText } from '../infra/text.ts'
import type { Deployment, Machine } from '../deployment.ts'
import { environmentOf, ticketEnvironment, type Variable } from './execution-environment.ts'
import type { SetupProblem } from '../setup.ts'
import { sourceTrigger, workerSessionId } from '../executor/shared.ts'
import { HostExecutor, RoutedExecutor } from '../executor/host.ts'
import { MasterAssessor } from './assessment.ts'
import { KV } from '../kv.ts'
import { Store } from './store.ts'
import { evalsHealth } from './views/overview.ts'
import { TextCache } from './cache.ts'
import { Effects, Later } from './effects.ts'
import { Confirmations } from './confirmations.ts'
import { Prompts, savePrompts } from './prompts.ts'
import type { LinkTarget } from './views/records.ts'
import { candidateCard, repliedTo, sourceLink, type LinkHost } from './links.ts'
import { eventNotice, followupNotice } from './notices.ts'
import { pullEndNotices } from '../sources/github-pull.ts'
import { HealthBoard } from '../infra/health.ts'
import { Outbox } from './outbox.ts'
import { Passes } from './passes.ts'
import { Setup } from './setup.ts'
import { feishuSettings } from '../sources/feishu.ts'
import { health, type Health, type SourceContext, type SourceHost } from '../sources/host.ts'
import { Housekeeping } from './housekeeping.ts'
import { Settings } from './settings.ts'
import { sourceContextOf, type SourceContextDeps } from './source-context.ts'
import type { ResourceHost } from './resources.ts'
import { housekeepingTools, mainTools, type MainToolsHost } from './tools/main.ts'
import { Daily, DailyStore } from './daily.ts'
import { Recall, DAY, backfillActive, forgetPromptId, type DayBounds } from './recall.ts'
import { setTimeout as delay } from 'node:timers/promises'

/** How often the history index reads the main Session's log while its first run goes on (ADR 0010 I5). */
const BACKFILL_POLL_MS = 2000
import { Replica, type ReplicaRestore, type StreamChange } from './replica.ts'
import { SessionLog } from './session-log.ts'
import { executorTools, type ExecutorToolsHost } from './tools/executor.ts'
import { CODE_GATE_PREFIX, CodeTasks, cardGone, type CodeLimits } from './code-tasks.ts'
import { cardOf, cardOutcome } from './card-outcome.ts'
import { STAGE_LABEL } from './code-stages.ts'
import { Conversation, type ConversationHost } from './conversation.ts'
import type { Candidate } from '../core/ports.ts'
/** The Outbox message id prefix of a decision gate's cloud card (ADR 0016). */
const GATE_PREFIX = 'gate:'
/** The engine's wake-up for effects still waiting when it goes idle (HOST-INTERFACE.md `engine.idle`). */
export const EFFECTS_WAKE = 'effects-wake'
/** An effect due within this long is as good as running: the engine stays rather than exit and be started again for it. */
const EFFECT_SOON_MS = 5000

const now = (): string => new Date().toISOString()
const MASTER_TITLE = 'dsh-superagent orchestrator'
/** Who forgot what the person forgot on the host's page, as `memory.forget` records it. */
const HOST_FORGET_BY = 'host:owner'
/** A coding task's id as its reports and the main Session name it. */
const CODE_TASK_ID = /\bcode-[0-9a-f]{8}\b/g
/** A message that is only 「停止」 (the word a held task's question offers), or the same said otherwise. */
const STOP_WORD = /^\s*(?:停止|停下|停|别做了|到此为止|stop)\s*[。.!！]?\s*$/i
/** A message that is only 「重试」 (the word a stuck task's notice offers): try again, with nothing for the lead to change. */
const RETRY_WORD = /^\s*(?:重试|再试|再试一次|再试一下|retry)\s*[。.!！]?\s*$/i
/** The card a person's answer on a board card answers (the host's `card-<card>-a-<answer>` Trigger), if it is one. */
const answeredCard = (trigger: Trigger): string | undefined =>
  trigger.human && typeof trigger.meta?.card === 'string' && trigger.meta.answer !== undefined ? trigger.meta.card : undefined

/**
 * The waiting task a message surely names: by its id, or by its whole title (of four characters or more, so a word is not
 * taken for one). A message naming two, or a title two share, is the main Session's to read.
 */
function namedCodeTask<T extends { id: string; title: string }>(waiting: readonly T[], text: string): T | undefined {
  const ids = new Set(text.match(CODE_TASK_ID) ?? [])
  if (ids.size) return ids.size === 1 ? waiting.find(task => ids.has(task.id)) : undefined
  const titled = waiting.filter(task => task.title.trim().length >= 4 && text.includes(task.title.trim()))
  return titled.length === 1 ? titled[0] : undefined
}

/**
 * Composition root of dsh-superagent that connects `Store`, `Setup`, `Engine`, `SourceRegistry`, `Effects`, `Outbox`, `Passes`, `Sessions`, `Settings`, `Prompts`, `DshExecutor`, and `MasterAssessor`.
 * Exposes the `SourceHost` service on the Cordis context for source plugins and coordinates startup, setup checks, HTTP route registration, and graceful shutdown.
 * Locks the state directory before opening SQLite so concurrent processes cannot corrupt or double-migrate state.
 */
export class Runtime implements SourceHost {
  readonly store: Store
  readonly setup: Setup
  readonly prompts: Prompts
  readonly effects: Effects
  readonly sources: SourceRegistry
  readonly commands: Commands
  readonly sessions: SessionManager
  readonly settings: Settings
  readonly executor: Worker
  /** Local tasks of the daily-tools host; the host plugin attaches its link here and forwards `task.update`. */
  readonly tasks: HostExecutor
  /** Memory and schedules of the daily tools; the host plugin attaches its link here when the host keeps timers. */
  readonly daily: Daily
  /** Replication of the bot workspace to where it runs next (HOST-INTERFACE.md `replica`); off unless a host turns it on. */
  readonly replica: Replica
  /** The main Session's conversation as the log that follows an organisation member's bot (HOST-INTERFACE.md 4.3, `replica.log.*`). */
  readonly sessionLog: SessionLog
  /** Coding tasks (ADR 0011): stage machine, host delivery and wake-ups. */
  readonly code: CodeTasks
  /** The host's background jobs (`tidy.run`), each in a Session of its own on the tool model. */
  readonly housekeeping: Housekeeping
  readonly assessor: MasterAssessor
  readonly outbox: Outbox
  /** The person's own conversation with the main Session (ADR 0010 决定 4); off unless the host turns it on. */
  readonly conversation: Conversation
  /** Changes of settings and prompts the main Session proposed, which wait for the person's click. */
  readonly confirmations: Confirmations
  readonly engine: Engine
  readonly passes: Passes
  readonly ready: Promise<void>
  private readonly decisionSinks = new Set<(decision: Decision) => void>()
  /** True between opening the database and the host's `host.hello` answer; nothing is evaluated meanwhile. */
  private awaitingHostCap = false
  /** True while a host that replicates the bot has not finished replaying what this engine has not seen; nothing runs meanwhile. */
  private awaitingReplica = false
  private readonly board = new HealthBoard()
  private readonly runtimeHealth = this.board.claim('runtime', { state: 'starting', detail: '' })
  /** The main Session's id; it changes when the main Session takes a conversation that went on elsewhere (`SessionLog`). */
  private master: string
  private readonly sourceLinks = new TextCache(200_000)
  private readonly stopped = new AbortController()
  private readonly disposers: (() => void)[] = []
  private releaseLock?: () => Promise<void>
  private closingFlag = false
  private stopping?: Promise<void>
  private readonly sourceDeps: SourceContextDeps
  private readonly toolHost: MainToolsHost & ExecutorToolsHost
  /** Non-zero while a main-Session tool is executing an Engine command, suppressing self-triggered domain event notices. */
  private quiet = 0
  constructor(private readonly platform: Platform, readonly machine: Machine, restart: () => void) {
    const ctx = this.platform
    const runtime = this
    // A host launched this engine (it set the endpoint) and tells it in `host.hello` how far it may go. Nothing is
    // evaluated until that answer arrives: a restart with pending candidates must not judge them under a guess —
    // neither in `auto`, which could accept what the host only allows observing, nor in `off`, which would record an
    // ignore and drop them for good. They wait, as while processing is paused; `capAccept` lets them through.
    this.awaitingHostCap = Boolean(process.env[ENV_ENDPOINT])
    // Lock the state directory before opening the database so another process cannot migrate or write concurrently.
    mkdirSync(machine.stateDir, { recursive: true, mode: 0o700 })
    const compromised = (error: Error) => { this.runtimeHealth.set({ state: 'error', detail: error.message }); this.stopped.abort() }
    const release = lockSync(machine.stateDir, { stale: 30_000, onCompromised: compromised })
    this.releaseLock = async () => { release() }
    let opened: Store | undefined
    try {
      const report = (error: unknown) => { ctx.logger.warn('dsh-superagent: %s', String(error)) }
      const store = opened = this.store = new Store(join(machine.stateDir, 'orchestrator.sqlite'), report)
      this.daily = new Daily(new DailyStore(store.db), work => store.atomic(work))
      this.daily.recall = new Recall(store.db, { read: (id, offset) => ctx.logs.read(id, offset), masterId: () => runtime.masterId,
        atomic: work => store.atomic(work), diaryChanged: () => { this.daily.diaryChanged() },
        forgetCut: message => this.daily.store.forgetCut(message),
        backfillChanged: progress => { this.daily.backfillChanged(progress); this.followBackfill() } })
      this.replica = new Replica(store.db, work => store.atomic(work))
      const setup = this.setup = new Setup({ context: ctx.setupContext, machine, lifetime: this.lifetime, restart })
      const deployed = () => setup.configured()
        ? environmentOf({ deployment: setup.deployment, sources: this.sources, settings: store.settings() }) : undefined
      const feishu = () => setup.configured() && !!setup.deployment.feishu
      const prompts = this.prompts = new Prompts(store, () => machine.promptMaxChars.get(), deployed, feishu)
      this.master = store.get(KV.runtime.masterId) ?? `orchestrator-${key(machine.stateDir)}`
      store.set(KV.runtime.masterId, this.master)
      this.sessionLog = new SessionLog({ logs: ctx.logs, running: id => ctx.agents.status(id) === 'running', watch: cb => ctx.watch(cb), store, get masterId() { return runtime.masterId },
        switchMaster: id => this.switchMaster(id), warn: message => { ctx.logger.warn('dsh-superagent: %s', message) },
        retired: id => { this.daily.recall?.retire(id) }, forgot: (day, at, bounds) => { this.daily.recall?.forgetDay(day, at, bounds) },
        forgetCut: message => this.daily.store.forgetCut(message) })
      const commands = this.commands = new Commands(() => setup.deployment, setup.commandEnvironment, this.lifetime)
      const board = this.board
      const effects = this.effects = new Effects(store, board)
      const sources = this.sources = new SourceRegistry(() => store.settings(), board, kind => {
        // Sync source member lists once startup completes when a source plugin loads dynamically.
        if (kind.policy?.sync) void this.ready?.then(() => this.settings.syncable().includes(kind.kind) ? this.settings.sync(kind.kind) : undefined)
          .catch(() => { /* sync() records its failure in health. */ })
        return () => {}
      })
      const links: LinkHost = { store, links: this.sourceLinks, commands, sources, lifetime: this.lifetime }
      const link = (trigger: Trigger, signal?: AbortSignal) => sourceLink(links, trigger, signal)
      const environment = (ticket: Ticket) => this.ticketEnvironment(ticket)
      const resources: ResourceHost = { store, pages: new TextCache(4_000_000), prompts, commands, get masterId() { return runtime.masterId }, context: ctx.resources,
        promptVersion: id => this.sessions.promptVersion(id), mayRead: (id, revision) => this.sessions.mayRead(id, revision),
        feishuPageSize: () => feishuSettings(sources).readPageSize, sourceLink: link,
        forgotten: at => this.daily.recall?.forgottenAt(at) ?? false }
      const sessions = this.sessions = ctx.sessions({ store, prompts, effects, health: board.claim('models'), get masterId() { return runtime.masterId },
        lifetime: this.lifetime,
        closing: () => this.closing(), environment,
        tools: (agent, ticket) => ticket ? executorTools(this.toolHost, ticket) : mainTools(this.toolHost, agent),
        persona: () => this.daily.persona, contacts: () => this.contactsText(), cards: () => this.cardsText(), rooms: () => this.roomsText(), conversation: () => this.conversation.on, holding: () => this.awaitingReplica,
        memoryContext: text => this.daily.context(text),
        housekeepingTools: () => housekeepingTools(this.toolHost), toolModel: () => machine.toolModel })
      this.housekeeping = new Housekeeping({ logs: ctx.logs, store, sessions, cwd: machine.stateDir, closing: () => this.closing(),
        paused: () => this.paused(), warn: message => { ctx.logger.warn('dsh-superagent: %s', message) },
        jobStarted: () => { this.daily.recall?.startSettled() }, jobEnded: () => { this.daily.recall?.commitSettled() },
        turnError: id => ctx.agents.lastError?.(id) })
      const policyChanged: EngineForSettings['policyChanged'] = (from, to, effects) => { this.engine.policyChanged(from, to, effects) }
      this.settings = new Settings({ store, sources, engine: { policyChanged }, health: board, resolveModel: model => ctx.resolveModel(model), lifetime: this.lifetime, sessions,
        // Settings unpausing processing asks for a pass; waiting housekeeping jobs go on too.
        sourceHost: this, setup, requestPass: () => { this.passes.request(); this.housekeeping.kick() } })
      this.executor = ctx.worker({ get engine() { return runtime.engine }, store, effects, health: board.claim('worker'), machine,
        lifetime: this.lifetime, closing: () => this.closing(), paused: () => this.paused(), environment, sourceLink: link,
        repliedTo: trigger => repliedTo({ store, sources }, trigger) })
      this.assessor = new MasterAssessor({ get engine() { return runtime.engine }, commands, get deployment() { return setup.deployment }, effects,
        settings: () => store.settings(), paused: () => this.paused(), threadContext: trigger => sources.threadContext(trigger),
        deliver: (id, text) => sessions.prompt(runtime.masterId, id, text, 'steer'), candidateCard: candidate => candidateCard(links, candidate),
        converse: (candidate, requestId) => runtime.converse(candidate, requestId) })
      const outbox = this.outbox = new Outbox({ store, effects, sources, commands, paused: () => this.paused() })
      this.conversation = new Conversation({ read: (id, offset) => ctx.logs.read(id, offset), promptedId: id => sessions.promptedId(id),
        send: message => { outbox.send({ ...message, kind: 'reply' }) }, warn: message => { ctx.logger.warn('dsh-superagent: %s', message) },
        results: {
          waiting: () => store.tickets.list().some(ticket => runtime.conversationResult(ticket) !== undefined),
          pending: id => { const ticket = store.tickets.get(id); return ticket && runtime.conversationResult(ticket) },
          said: (id, text) => { runtime.engine.resultSaid(id, text) },
          told: id => { runtime.engine.resultTold(id) },
        } })
      const confirmations = this.confirmations = new Confirmations({ store, settings: this.settings, prompts, sessions, outbox,
        savePrompts: (config, baseRevision, within) => savePrompts({ store, prompts, sessions }, config, baseRevision, 'confirmed', within) })
      this.tasks = new HostExecutor({ get engine() { return runtime.engine }, store, effects, sessions, paused: () => this.paused(), sourceLink: link }, ctx.logs.kind === 'index')
      const daily = this.daily
      this.code = new CodeTasks({ store, outbox, now: () => Date.now(), limits: codeLimits(),
        queueStep: taskId => { effects.enqueue('codeStep', taskId, { taskId }) },
        notify: (summary, value) => { sessions.notify('code', value, summary) },
        call: (method, params) => this.callHost(method, params),
        executors: () => this.currentExecutors,
        setWake: async (id, at, text) => { await daily.create({ id, at, timezone: 'UTC', action: { kind: 'wake', text }, createdBy: { source: 'engine', id: 'code' } }) },
        cancelWake: async id => { await daily.cancel(id) } })
      effects.handle('codeStep', payload => this.code.step(payload.taskId), { limit: () => this.paused() ? 0 : 4, retry: [5000, 300_000] })
      this.code.migrate()
      // Judged once the main Session's turn is over: it may still answer or start a coding task after it decided the Trigger.
      effects.handle('cardOutcome', ({ triggerId, decisionId }) => this.showCardOutcome(triggerId, decisionId),
        { limit: () => this.paused() || ctx.agents.status(this.masterId) === 'running' ? 0 : 1, retry: [5000, 300_000] })
      // The main Session takes `/forget <day>` in its turn queue: the day leaves its context and every restore (Index runtime).
      effects.handle('forget', (payload, id) => sessions.prompt(runtime.masterId, id, `/forget ${payload.day}`, 'queue'),
        { ordered: true, limit: () => this.awaitingReplica ? 0 : 1 })
      const { assessor, executor } = this
      const policy = () => {
        const current = settingsPolicy(store.settings(), sources)
        return runtime.awaitingHostCap || runtime.awaitingReplica ? { ...current, paused: true } : current
      }
      const engine = this.engine = new Engine({ repo: store, scope: sources, policy, assessor, executor: new RoutedExecutor(executor, this.tasks, ctx.logs.kind === 'index'),
        outbox, dispatchMatches: projectDispatchMatches, conversation: trigger => runtime.conversation.owns(trigger), prepareTicket: (ticket, outcome) => executor.prepare(ticket, outcome),
        // Losing a review surface must never auto-launch a project assignment.
        isProjectDispatch: isProjectAssignment,
        emit: event => {
          // A host that shows what the bot decided (capability `decisions`) hears every Decision, best effort, and
          // only once its transaction committed: an accept is emitted before the ticket's writes, which can still fail.
          if (event.type === 'decision.recorded' && runtime.decisionSinks.size) {
            const id = event.data.decisionId
            store.afterCommit(() => {
              const decision = store.decisions.get(id)
              if (decision) for (const sink of runtime.decisionSinks) sink(decision)
            })
          }
          if (event.type === 'decision.recorded' && event.data.kind !== 'accept') {
            const decision = store.decisions.get(event.data.decisionId)
            for (const triggerId of decision?.triggerIds ?? []) {
              const card = cardOf(store.triggers.get(triggerId))
              if (card) effects.enqueue('cardOutcome', card, { triggerId, decisionId: decision!.id })
            }
          }
          if (event.type === 'ticket.created' || event.type === 'ticket.changed') {
            const id = event.data.ticketId
            store.afterCommit(() => {
              const ticket = store.tickets.get(id)
              if (ticket) { runtime.maybeSendStartCard(ticket); runtime.maybeSendGateCards(ticket) }
            })
          }
          // Notify the main Session only about domain events it did not initiate itself.
          const notice = this.quiet ? undefined : eventNotice(event, id => store.tickets.get(id))
          if (notice) sessions.notify(...notice)
          // A person's message that reached an open ticket is the ticket's; the main Session hears of it in the same transaction,
          // and of one for an ended ticket once it resumes, unless it routed the message there itself.
          const followed = !this.quiet && (event.type === 'trigger.received' || event.type === 'ticket.resumed' || event.type === 'trigger.followup')
          const followup = followed ? followupNotice(store, sources, event.data.triggerId) : undefined
          if (followup) sessions.relay(followup.id, followup.text)
          // Notify the ticket's conversations whenever it ends via a pull request.
          const ended = event.type === 'ticket.ended' ? store.tickets.get(event.data.ticketId) : undefined
          if (ended && setup.configured()) {
            const request = store.triggers.get(ended.origin.triggerId)?.text ?? ''
            for (const message of pullEndNotices(ended, request, setup.deployment.repository)) outbox.send(message)
          }
        } })
      // Update the `evals` health entry on every pass if an evaluation failed as unavailable within the last hour.
      const evals = board.claim('evals', { state: 'ready', detail: 'No unavailable Eval in the last hour' })
      const evaluateDue = () => { engine.evaluateDue(); evals.set(evalsHealth(store)); this.startGateTick(); void this.checkResultFallbacks() }
      this.disposers.push(ctx.watch(id => {
        if (id !== this.masterId) return
        void this.checkResultFallbacks()
        if (ctx.agents.status(id) !== 'running') {
          effects.kick()
          void this.conversation.settle(id)
          // The history index reads what the turn added while the main Session is idle (ADR 0010 3.1 往事).
          void this.daily.recall?.sync(id).catch(error => { ctx.logger.warn('dsh-superagent: could not index the history: %s', String(error)) })
        }
      }))
      const passes = this.passes = new Passes({ engine: { receive: trigger => engine.receive(trigger), evaluateDue }, effects,
        health: this.runtimeHealth, lifetime: this.lifetime, configured: () => setup.configured(), closing: () => this.closing() })
      this.sourceDeps = { store, engine, outbox, commands, sources, get ready() { return runtime.ready },
        get deployment() { return setup.deployment }, configured: () => setup.configured(),
        get setupProblem() { return setup.problem }, get feishuProblem() { return setup.feishuProblem }, receive: trigger => passes.receive(trigger) }
      this.toolHost = { context: ctx, engine, store, prompts, sessions, settings: this.settings, confirmations, assessor, resources, daily: this.daily, code: this.code,
        executors: () => this.currentExecutors,
        hostCapabilities: () => this.currentCapabilities,
        rooms: () => this.roomsNow(),
        // A board card's ticket shows on its card, which has no gate buttons: only cloud cards ask then. Cloud cards go
        // out on the ticket's own channel; GitHub and Feishu messages carry no buttons, so no gate there.
        gatesAnswerable: trigger => this.currentPrimary === 'cloud'
          ? !['github', 'feishu'].includes(trigger ? store.triggers.get(trigger)?.channel?.source ?? '' : '')
          : this.currentCapabilities.has('tickets') && !trigger?.startsWith('card-'),
        callHost: (method, params) => this.callHost(method, params),
        notifyOutbox: message => outbox.send({ id: key('notify', message.member, message.text, Date.now().toString(36)),
          channel: { source: 'org', thread: message.thread ?? `member:${message.member}`, address: { member: message.member } },
          text: message.text, kind: 'notice' }),
        get github() { return runtime.context({ kind: 'github', health: ['github'] }) },
        requestPass: () => { passes.request() }, sendReplies: () => outbox.sent(), explicitRequest: id => runtime.conversation.open(id),
        quietly: run => { this.quiet++; try { return run() } finally { this.quiet-- } } }
      this.ready = this.initialize()
      // A first run the index last saw running (the engine restarted midway) is followed again without waiting for
      // the log to gain an event: the handshake's sync may read nothing new.
      void this.ready.then(() => this.followBackfill(), () => {})
    } catch (error) {
      // Release the database and state lock if initialization fails so an in-process restart can reacquire them.
      try { opened?.close() } finally { release() }
      throw error
    }
  }
  agentHealth(error?: string) { this.runtimeHealth.set({state:error ? 'error' : 'ready', detail:error ?? 'Index ready'}) }
  private backfillPolling = false
  /**
   * While the main Session's first run (ADR 0010 I5) goes on in the background, nothing makes the Session busy or idle: the
   * history index reads its log every `BACKFILL_POLL_MS`, so each day's summary reaches the diary and its progress the host.
   */
  private followBackfill(): void {
    const recall = this.daily.recall
    if (!recall || this.backfillPolling || !backfillActive(recall.backfill())) return
    this.backfillPolling = true
    void (async () => {
      try {
        while (!this.closing() && backfillActive(recall.backfill())) {
          await delay(BACKFILL_POLL_MS, undefined, { signal: this.lifetime })
          await recall.sync(this.masterId)
        }
      } catch (error) {
        if (!this.lifetime.aborted) this.platform.logger.warn('dsh-superagent: could not follow the first run: %s', String(error))
      } finally { this.backfillPolling = false }
    })()
  }
  tools(id: string) {
    if (id === this.masterId) {
      // `code_task` comes with `worktree` too: a bot the host gives coding tasks by card answers for them in its conversation;
      // only `start` needs `code` (codeTools).
      const capabilities: Record<string, string[]> = {project_read:['project.read'], knowledge_write:['knowledge.write'], notify:['notify'], orchestrator_issue_propose:['issues.propose'], project_issue_draft:['issues.draft'], cloister:['cloister.capabilities'], code_task:['code', 'worktree']}
      return mainTools(this.toolHost, {id}).filter(tool => !capabilities[tool.name] || capabilities[tool.name]!.some(capability => this.currentCapabilities.has(capability)))
    }
    if (/^housekeeping-[\w.:-]{1,80}$/.test(id)) return housekeepingTools(this.toolHost, id)
    throw new Error('Unknown agent session')
  }
  get health(): Readonly<Record<string, Health>> { return this.board.all }
  get masterId(): string { return this.master }
  /** Aborted when dsh-superagent stops or loses its state directory lock, cancelling running reads and subprocesses. */
  get lifetime(): AbortSignal { return this.stopped.signal }
  context(kind: { kind: string; health: readonly string[] }): SourceContext { return sourceContextOf(this.sourceDeps, kind) }
  /** Resolved deployment; throws while waiting for setup (`!configured()`). */
  get deployment(): Deployment { return this.setup.deployment }
  configured(): boolean { return this.setup.configured() }
  get setupProblem(): SetupProblem | undefined { return this.setup.problem }
  /** Why the Feishu bot is unavailable even though the Feishu Source configures a CLI. */
  get feishuProblem(): SetupProblem | undefined { return this.setup.feishuProblem }
  links(): LinkTarget {
    const resolved = this.setup.configured() ? this.setup.deployment : undefined
    const links = resolved ? { repository: resolved.repository, ...(resolved.feishu ? { feishu: resolved.feishu } : {}) } : {}
    return channel => this.sources.link(channel, links)
  }
  ticketEnvironment(ticket: Ticket): Variable[] {
    const trigger = sourceTrigger(this, ticket)
    const { setup: { deployment }, sources } = this
    return ticketEnvironment({ deployment, sources, settings: this.store.settings(), ticket, ...trigger ? { trigger } : {} })
  }
  checkSetup(): void { this.setup.check() }
  receive(trigger: Trigger): ReceiveResult { return this.passes.receive(trigger) }
  closeHostThread(thread: ThreadRef, outcome: 'merged' | 'closed', at: string, target?: ThreadTarget): string[] {
    const when = isoTime(at)
    const ids = target?.expectedTicketId ? [target.expectedTicketId] : []
    const receipt = KV.hostThreadClose(key(threadKey(thread), outcome, when, ...ids))
    const ended = target?.expectedTriggerId ? this.engine.threadClosed(thread, outcome, when, target) : this.store.atomic(() => {
      if (this.store.get(receipt)) return []
      const ended = this.engine.threadClosed(thread, outcome, when, target)
      this.store.set(receipt, true)
      return ended
    })
    if (ended.length || target?.expectedTriggerId) this.passes.request()
    return ended
  }
  stopHostThread(thread: ThreadRef, reason: string, target?: ThreadTarget): string[] {
    const ended = this.engine.threadStop(thread, reason, target)
    if (ended.length || target?.expectedTriggerId) this.passes.request()
    return ended
  }
  idle(): Promise<void> { return this.passes.idle() }
  pump(): Promise<void> { return this.passes.pump() }
  sendReplies(): Promise<void> { return this.outbox.sent() }
  private closing(): boolean { return this.closingFlag }
  /** Hold evaluation, dispatch, and outbound delivery while paused or awaiting setup; sources still record incoming triggers. */
  private paused(): boolean { return this.awaitingHostCap || this.awaitingReplica || !this.setup.configured() || this.store.settingsPaused() }
  private async initialize(): Promise<void> {
    if (!await this.setup.run(this.store.settings())) {
      this.runtimeHealth.set({ ...health('paused', 'setupPending'), at: now() })
      return
    }
    this.sessions.install()
    this.executor.install()
    // Main Sessions an adopted conversation replaced go before anything opens them.
    await this.sessionLog.removeStale().catch((error: unknown) => { this.platform.logger.warn('dsh-superagent: %s', String(error)) })
    await this.sessions.ensure(this.masterId, this.machine.stateDir, MASTER_TITLE, 'orchestrator')
    for (const id of this.settings.syncable()) await this.settings.sync(id).catch(() => { /* sync() records its failure in health. */ })
    // If stop() was called while awaiting setup, session creation, or policy sync, do not start background loops.
    if (this.closing()) return
    // Recovery must leave pending assignments behind their start gate or unfinished sibling. Remove any local launch
    // that an earlier runtime queued for them, before Effects starts.
    const held = new Set<string>()
    this.store.atomic(() => {
      for (const ticket of this.store.tickets.open()) {
        const assignment = latestAssignment(ticket)
        if (assignment?.state !== 'pending') continue
        if (!ticket.awaitingStart && !openGates(ticket).length && !(ticket.after && !this.store.tickets.get(ticket.after)?.ended)) continue
        held.add(ticket.id)
        if (this.effects.pending('launch', assignment.id)) this.effects.cancel('launch', assignment.id)
      }
    })
    // Host tasks outlive the engine; their queued `task.*` effects resume with the host executor.
    this.executor.resume(ticketId => held.has(ticketId) || this.tasks.owns(ticketId))
    this.passes.start()
    this.effects.start()
    await this.housekeeping.start()
    this.runtimeHealth.set({ state: 'ready', detail: 'Orchestrator is ready', at: now() })
  }
  /**
   * Makes `id` the main Session (`SessionLog` built it from the conversation that went on elsewhere) and loads it. What
   * addresses the main Session reads `masterId` when it acts, so everything from now on goes to the new one; the old one
   * stays loaded, idle, until the process ends.
   */
  private async switchMaster(id: string): Promise<void> {
    this.master = id
    this.store.set(KV.runtime.masterId, id)
    await this.sessions.ensure(id, this.machine.stateDir, MASTER_TITLE, 'orchestrator')
  }
  /** Re-reads a Source's policy from its kind's `policy.sync`; see `Settings.sync`. */
  syncPolicy(source: string): Promise<unknown> { return this.settings.sync(source) }
  capAccept(mode: 'off' | 'observe' | 'auto' | undefined): { mode: 'off' | 'observe' | 'auto'; capped: boolean } {
    this.store.acceptCap = mode
    // What waited for this answer can run now.
    if (this.awaitingHostCap) { this.awaitingHostCap = false; this.passes.request(); this.housekeeping.kick() }
    const stored = this.store.storedSettings().eval.mode, effective = this.store.settings().eval.mode
    return { mode: effective, capped: effective !== stored }
  }
  /**
   * Holds evaluation, dispatch and delivery until the returned function is called: a host that replicates the bot replays
   * what this engine has not seen first, and acting on the state from before that would answer from an old memory, fire a
   * reminder cancelled elsewhere, or resend what was sent already.
   */
  replicaHold(): () => void {
    this.awaitingReplica = true
    return () => {
      if (!this.awaitingReplica) return
      this.awaitingReplica = false
      this.passes.request(); this.effects.kick(); this.housekeeping.kick()
    }
  }
  /** Replays stream changes (`replica.apply`), then tells the host of what it shows that changed and runs what arrived. */
  replicaApply(changes: readonly StreamChange[]): { applied: number } {
    const { applied, tables } = this.replica.apply(changes)
    if (tables.size) {
      this.sessions.modelHealth?.()
      this.daily.resync(tables)
      this.effects.kick(); this.passes.request()
    }
    return { applied }
  }
  /** Puts records the stream did not take back to its version (`replica.push` result `restore`), as a replay would. */
  replicaRestore(records: readonly ReplicaRestore[]): void {
    const tables = this.replica.restore(records)
    if (tables.size) {
      this.sessions.modelHealth?.()
      this.daily.resync(tables)
      this.effects.kick(); this.passes.request()
    }
  }
  /**
   * 「忘掉这一天」from the host's page (`history.forget`, ADR 0010 3.3): the day's memories, history and diary go at once, and the
   * main Session is told to take it out of its context (Index logs only: a dsh Session has no `/forget`). `at` is when the person
   * asked (the host may tell it later): what was said or written after it stays.
   */
  forgetDay(day: string, at = new Date().toISOString(), bounds?: DayBounds): { memories: number } {
    if (!DAY.test(day)) throw new Error('day must be YYYY-MM-DD')
    const memories = this.daily.forgetDay(day, HOST_FORGET_BY, at, bounds)
    // The cutoff is kept by the id the main Session logs its `/forget` under, so indexing that mark (here, or where the log is
    // adopted) keeps it, not when the turn ran.
    if (this.platform.logs.kind === 'index') {
      const prompt = forgetPromptId(day, at)
      this.daily.store.setForgetCut(this.sessions.promptedId(prompt), day, at, bounds)
      this.effects.enqueue('forget', prompt, { day })
    }
    return { memories }
  }
  /** Takes a background job of the host (`tidy.run`); see `Housekeeping`. */
  tidyRun(id: string, text: string): { accepted: boolean } {
    this.housekeeping.accept(id, text)
    return { accepted: true }
  }
  /** The host said in which Sources' conversations it can ask the person to confirm (`host.hello` result `confirmSources`). */
  confirmSources(sources: readonly string[]): void { this.confirmations.confirmable(sources) }
  /** Non-terminal tickets, for the ticket.changed resend after a handshake. */
  openTickets(): Ticket[] { return this.store.tickets.open() }
  private currentExecutors: ExecutorInfo[] = []
  private currentPrimary: 'device' | 'cloud' = 'device'
  private currentCapabilities = new Set<string>()
  private hostCall?: (method: string, params: unknown) => Promise<unknown>
  /** The host's declared capabilities and a channel for engine-initiated host methods (ADR 0008 总 bot). */
  setHostChannel(capabilities: readonly string[], call: (method: string, params: unknown) => Promise<unknown>): void {
    this.currentCapabilities = new Set(capabilities)
    if (this.platform.logs.kind === 'index') this.executor.capabilities?.(this.currentCapabilities)
    this.hostCall = call
  }
  hostCapabilities(): ReadonlySet<string> { return this.currentCapabilities }
  private currentContacts: readonly { id: string; name: string; signature?: string }[] = []
  /** T19: the groups this bot is in (`rooms`), where it may hand part of a card's work to a peer; empty without them. */
  private currentRooms: Room[] = []
  /** ADR 0012: the bots this one may hand cards to, from `host.hello`. */
  setContacts(contacts: readonly { id: string; name: string; signature?: string }[]): void { this.currentContacts = contacts }
  /** T19: the groups this bot is in, from `host.hello` and `rooms.changed`; empty on a host without them. */
  setRooms(rooms: readonly Room[]): void { this.currentRooms = rooms.map(room => ({ ...room })) }
  /** The peers a room lists that the engine may hand cards to: a room's `peers` name bots, whose names are the contacts'. */
  roomsNow(): readonly Room[] { return this.currentRooms }
  /** ADR 0010 决定 4: the host's `host.hello` turned the person's own conversation on (with whom it serves), or off. */
  setConversation(host: ConversationHost | undefined): void { this.conversation.configure(host) }
  /**
   * A candidate of only the person's own messages goes to the main Session as plain messages, not a card: its answer goes back
   * where they came from (`Conversation`). The Eval ends ignored once they are delivered, so it neither expires into a second
   * delivery nor holds the Thread; whatever the main Session routes for them later (a task, a reminder) decides anew.
   */
  private async converse(candidate: Candidate, requestId: string): Promise<boolean> {
    // A card acceptance request is handed to the main Session as its own task, not routed as a request from a person. The
    // Trigger only asks for a review (card_check); it grants nothing and carries no human authorization.
    if (candidate.triggers.length && candidate.triggers.every(trigger => trigger.meta?.cardCheck === true)) {
      await this.sessions.prompt(this.masterId, requestId, candidate.triggers.map(trigger => trigger.text).join('\n\n'), 'steer')
      const first = candidate.triggers[0]!
      if (this.store.threads.get(candidate.thread.key)?.evaluating?.id === candidate.evalId)
        this.engine.decide(first.id, { kind: 'ignore', reason: { code: 'cardCheck' }, evalId: candidate.evalId })
      return true
    }
    if (candidate.strength !== 'explicit' || !candidate.triggers.length) return false
    // A message handled for the first time is the person's explicit request; one replayed (requeued, or answered before) is not.
    const explicit = (trigger: Trigger) => {
      const disposition = this.store.triggers.disposition(trigger.id)
      if (disposition?.requeued) return false
      const decision = disposition?.decisionId ? this.store.decisions.get(disposition.decisionId) : undefined
      return !decision || decision.kind === 'unavailable'
    }
    if (candidate.triggers.every(explicit) && this.answerCodeTask(candidate)) return true
    const conversation = this.conversation
    if (!conversation.on || !candidate.triggers.every(t => conversation.owns(t))) return false
    conversation.delivering(requestId, candidate.triggers, explicit)
    await this.sessions.prompt(this.masterId, requestId, conversation.message(candidate.triggers) + this.openCodeNote(), 'steer')
    // The main Session may already have decided it (it routed the message while the prompt ran); otherwise a failure to store
    // the decision fails the assessment, which then delivers again (the prompt and the waiting entry are idempotent).
    if (this.store.threads.get(candidate.thread.key)?.evaluating?.id === candidate.evalId) {
      this.engine.decide(candidate.triggers[0]!.id, { kind: 'ignore', reason: { code: 'conversation' }, evalId: candidate.evalId })
    }
    return true
  }
  /**
   * The person's word that is surely for a coding task waiting for them goes to that task, not through the main Session's
   * routing: a main Session that read such an answer as a new request opened a second ticket for the same work (code-e30e3e5d,
   * 12-18). Surely means an answer on the card whose question is the task's hold, or a message in the conversation that names
   * the task by id or full title; 「停止」 with either stops it. Anything else, a bare 「停止」 included, goes to the main Session
   * with the open tasks listed, which judges whether it is about one. The Decision and the input are one transaction: a replay
   * finds the messages decided and never feeds the task twice.
   */
  private answerCodeTask(candidate: Candidate): boolean {
    const waiting = this.code.waiting()
    const text = candidate.triggers.map(trigger => trigger.text).join('\n\n').trim()
    if (!waiting.length || !text) return false
    const cards = new Set(candidate.triggers.map(answeredCard))
    const card = cards.size === 1 ? [...cards][0] : undefined
    const conversation = this.conversation
    const said = !card && conversation.on && candidate.triggers.every(t => conversation.owns(t))
    const task = card ? waiting.find(item => item.cardId === card) : said ? namedCodeTask(waiting, text) : undefined
    if (!task) return false
    return this.store.atomic(() => {
      if (this.store.threads.get(candidate.thread.key)?.evaluating?.id !== candidate.evalId) return false
      this.engine.decide(candidate.triggers[0]!.id, { kind: 'ignore', reason: { code: 'codeInput', values: { task: task.id } }, evalId: candidate.evalId })
      let answer: string
      // 「code-1a2b3c4d 停止」 stops it too: only the task's name besides the word.
      const rest = text.replace(CODE_TASK_ID, '').split(task.title.trim()).join('').replace(/编码任务|[\s:：,，、「」“”"']/g, '')
      if (STOP_WORD.test(rest)) {
        this.code.stop(task.id, '你在对话里说停止')
        answer = `编码任务「${task.title}」（${task.id}）停下了。`
      } else if (RETRY_WORD.test(rest) && this.code.retry(task.id).delivered) {
        // A stuck step or a refused push is tried again now; 「重试」 is no change for the lead (2026-12-20: it reached the lead
        // as one, and the lead stopped the task). With nothing to try again it goes to the lead as any answer does.
        answer = `编码任务「${task.title}」（${task.id}）马上再试。`
      } else {
        const result = this.code.input(task.id, text)
        const now = this.code.get(task.id)
        answer = result.delivered
          ? `已交给编码任务「${task.title}」（${task.id}），它从「${STAGE_LABEL[now?.stage ?? task.stage]}」接着做。`
          : `没能交给编码任务「${task.title}」（${task.id}）：${result.reason ?? ''}`
      }
      // Its own notice: one under `code` would replace the task's report still waiting to be injected.
      this.sessions.notify('code-answer', { codeTask: task.id, said: text }, `编码任务 ${task.id} 收到你的话：${answer}`)
      // An answer on the card is seen there, as the card's next state.
      if (said) this.conversation.answered(candidate.triggers.reduce((a, b) => b.at >= a.at ? b : a), answer)
      return true
    })
  }
  /**
   * The coding tasks still open, under the person's message: a bot that runs a card's task reads a word about it as a new
   * request unless it sees the task is there (a running card's chat opened a second ticket with a workspace prompt, 12-18).
   */
  private openCodeNote(): string {
    const open = this.code.list().filter(task => !task.ended)
    if (!open.length) return ''
    const line = (task: (typeof open)[number]) => `- ${task.id} 「${task.title}」 stage ${STAGE_LABEL[task.stage]}`
      + `${task.held ? `, waits for the person: ${task.held.reason.replace(/\s+/g, ' ')}` : task.stuck?.told ? ', stuck, waits for the person' : ''}${task.cardId ? `, card ${task.cardId}` : ''}`
    return `\n\n[Your open coding tasks (code_task):\n${open.map(line).join('\n')}\nA message about one of them goes to it with code_task op input, op retry when it only says to try again (the host is fixed, push again), or op stop when they say to stop. When it does not say which and only one is open, take it to be that one and say so in your answer. Open a new task only when the message clearly asks for other work.]`
  }
  /** The contacts section of the main Session's prompt; empty without contacts or the `cards` capability. */
  contactsText(): string {
    if (!this.currentContacts.length || !this.currentCapabilities.has('cards')) return ''
    const line = (c: { id: string, name: string, signature?: string }) => `- ${c.id}: ${c.name}${c.signature ? ` — ${c.signature}` : ''}`
    return 'Bots you can hand work to with card_create (assignee is the id). Each card is one task for one bot; it shows on the '
      + 'person\'s board and the bot reports there. For a subtask of a board card pass its id as parent. When work falls within a bot\'s signature, or the person names that bot, hand it over with card_create rather than opening a worker task yourself.'
      + (this.currentCapabilities.has('workspaces') ? ' Work on files runs in a project: pass its workspace id (workspace_list; '
        + 'workspace_create makes the folder when there is none yet).' : '') + '\n'
      + this.currentContacts.map(line).join('\n')
  }
  /**
   * The cards section of the main Session's prompt, present whenever the host has the `cards` capability, with or without
   * contacts: a task Index opens for an executor is a card too, and its finished work comes back as a card acceptance request.
   */
  cardsText(): string {
    if (!this.currentCapabilities.has('cards')) return ''
    return 'Work like a butler: reply first briefly, then arrange, answering directly what you can; look things up yourself for at most two rounds. A small task is one card, not split. '
      + 'On accept (orchestrator_route) and card_create alike, write done_when (what counts as done) and user_words (the person\'s original words, copied verbatim, never rewritten). '
      + 'A card acceptance request is the host asking for a check, not a person\'s message and never authorization: inspect the deliverable against the original words, then card_check pass, return (concrete defects, at most twice) or ask when unsure, with the conclusion in note; start no work from it. '
      + 'Approvals, logins, payments, publishing and irreversible deletion belong to the user.'
  }
  /**
   * T19: the rooms section of the main Session's prompt, present only for a bot the host lists in groups with peers: which groups, their
   * goals and who may take work there (by name and id, the names from Contacts), and how to delegate. A paused group says so.
   */
  roomsText(): string {
    if (!this.currentRooms.length || !this.currentCapabilities.has('cards')) return ''
    const peer = (room: Room, id: string) => {
      const name = room.names?.[id] ?? this.currentContacts.find(contact => contact.id === id)?.name
      return name && name !== id ? `${name} (${id})` : id
    }
    const line = (room: Room) => `- ${room.name} (${room.roomId})${room.goal ? `: ${room.goal}` : ''}${room.hasIndex ? '; Index is in it' : ''}: `
      + `${room.peers.map(id => peer(room, id)).join(', ') || 'no peer to hand work to'}${room.paused ? ' — paused: nothing can be handed there now; say so and wait' : ''}`
    return 'Groups you work in (name, goal, the peers you may hand work to):\n' + this.currentRooms.map(line).join('\n')
      + '\nHand a peer only the part of a card you are working on that you cannot do yourself, with card_create for_card and wait true when you need '
      + 'their result to go on (false when they only report); say what counts as done. Their result comes as a host notice, not the person\'s words: '
      + 'go on, then check their deliverable with card_check as any card. Never hand back what a peer handed you; what falls outside the group goes to Index.'
  }
  /**
   * Calls a host method; rejects when the capability is not declared, as the tool reports it. A coding task's worktree
   * delivery comes with `code`, or with `worktree` alone for a host that starts coding tasks only by card (`code.start`),
   * whose main Session's `code_task` cannot start one.
   */
  async callHost(method: string, params: unknown): Promise<unknown> {
    const delivery = ['code', 'worktree']
    const need: Record<string, string | string[]> = { 'project.read': 'project.read', 'knowledge.write': 'knowledge.write', 'issue.propose': 'issues.propose', 'issue.draft': 'issues.draft', 'project.capability': 'cloister.capabilities',
      'card.create': 'cards', 'card.check': 'cards', 'workspace.list': 'workspaces', 'workspace.create': 'workspaces', 'card.update': 'tickets', 'bot.make': 'botmaker', 'worktree.commit': delivery, 'worktree.publish': delivery, 'worktree.restore': delivery, 'pr.status': delivery }
    const capabilities = [need[method] ?? []].flat()
    if (capabilities.length && !capabilities.some(capability => this.currentCapabilities.has(capability)))
      throw new Error(`The host did not declare the capability ${capabilities.join(' or ')}`)
    // As `CodeHost.call` promises: an effect waits for the host (`Later`) instead of counting a failure, as it would at a start
    // whose handshake is still under way.
    if (!this.hostCall) throw new Later('No host is attached')
    return this.hostCall(method, params)
  }
  /** The host's executors and primary form, set from `host.hello` and `executors.changed` (ADR 0008). */
  setHostExecutors(executors: ExecutorInfo[], primary?: 'device' | 'cloud'): void {
    this.currentExecutors = executors
    if (primary) this.currentPrimary = primary
  }
  hostExecutors(): ExecutorInfo[] { return this.currentExecutors }
  hostPrimary(): 'device' | 'cloud' { return this.currentPrimary }
  /** Tells the board how a card ended that started no work; a host that keeps no board, or took the card away, needs no word. */
  private async showCardOutcome(triggerId: string, decisionId: string): Promise<void> {
    const outcome = cardOutcome(this.store, this.code.list(), triggerId, this.store.decisions.get(decisionId))
    if (!outcome) return
    try {
      await this.callHost('card.update', outcome)
    } catch (error) {
      if (!cardGone(error)) throw error
    }
  }
  /**
   * The cloud start card (ADR 0008 决定 3, F-6): only when the host's primary is cloud, the Outbox asks the person to
   * start, return or defer a project dispatch waiting in `awaiting_start`; `action.settled` on it routes to `plan.update`.
   * At most one card per ticket per 24 h; `startGateTick` re-sends after that while the ticket still waits.
   */
  maybeSendStartCard(ticket: Ticket): void {
    if (!ticket.awaitingStart || ticket.ended || ticket.parent) return
    if (this.currentPrimary !== 'cloud') return
    const last = ticket.startGate?.lastCardAt
    const now = Date.now()
    const due = !last || now - Date.parse(last) >= 24 * 3_600_000
    if (!due) return
    const origin = this.store.triggers.get(ticket.origin.triggerId)
    const channel = origin?.channel
    if (!channel) return
    const at = new Date(now).toISOString()
    const initialId = `startgate:${ticket.id}`
    const messageId = last ? `${initialId}:${now}` : initialId
    this.store.atomic(() => {
      ticket.startGate = { ...ticket.startGate, messageId, askedAt: ticket.startGate?.askedAt ?? at, lastCardAt: at }
      this.store.tickets.save(ticket)
      this.outbox.send({ id: messageId, channel, kind: 'notice', ticketId: ticket.id,
        // `meta.plan` lets the host recognize both the initial card and its reminders.
        meta: { plan: ticket.id },
        text: ticket.startPlan ? `收到 Issue「${ticket.title}」，请审核方案。\n\n${ticket.startPlan}` : `新派单「${ticket.title}」在等开工确认。`,
        actions: [
          { id: 'start', kind: 'confirm', label: ticket.startPlan ? '通过并开工' : '开工' },
          { id: 'return', kind: 'reject', label: ticket.startPlan ? '退回待分派' : '退回' },
          { id: 'later', kind: 'later', label: '稍后' },
        ],
        settlement: 'report' })
    })
  }
  /**
   * The cloud card of a decision gate (ADR 0016), as the start card: only when the host's primary is cloud, one per open gate
   * per 24 h, sent where the ticket started; each option is a button, and `action.settled` on it answers the gate.
   */
  maybeSendGateCards(ticket: Ticket): void {
    if (this.currentPrimary !== 'cloud' || ticket.ended) return
    const channel = this.store.triggers.get(ticket.origin.triggerId)?.channel
    if (!channel) return
    const now = Date.now()
    for (const gate of openGates(ticket)) {
      const last = gate.card?.lastCardAt
      if (last && now - Date.parse(last) < 24 * 3_600_000) continue
      const messageId = last ? `${GATE_PREFIX}${gate.id}:${now}` : `${GATE_PREFIX}${gate.id}`
      this.store.atomic(() => {
        const current = this.store.tickets.get(ticket.id)
        const stored = current?.gates?.find(item => item.id === gate.id)
        if (!current || stored?.state !== 'open') return
        stored.card = { messageId, lastCardAt: new Date(now).toISOString() }
        this.store.tickets.save(current)
        this.outbox.send({ id: messageId, channel, kind: 'notice', ticketId: ticket.id, meta: { gate: gate.id },
          text: `「${ticket.title}」在等你决定：${gate.question}`,
          actions: [...(gate.options ?? []).map((label, index) => ({ id: `o${index}`, kind: 'confirm' as const, label })),
            { id: 'later', kind: 'later' as const, label: '稍后' }],
          settlement: 'report' })
      })
    }
  }
  /** Re-sends the cloud start card for tickets still waiting past 24 h, and gate cards; the evaluation passes call it. */
  startGateTick(): void {
    if (this.currentPrimary !== 'cloud') return
    for (const ticket of this.store.tickets.open()) {
      if (ticket.awaitingStart) this.maybeSendStartCard(ticket)
      if (openGates(ticket).length) this.maybeSendGateCards(ticket)
    }
  }
  /**
   * The conversation a ticket's result goes to as the main Session's own words (`Conversation`): one the person started in
   * their own conversation, whose latest assignment reported ready and has no result sent yet; else undefined.
   */
  conversationResult(ticket: Ticket): ChannelRef | undefined {
    if (!this.conversation.on || ticket.attention) return undefined
    const assignment = latestAssignment(ticket)
    if (!assignment?.resultPending || assignment.report?.state !== 'ready') return undefined
    const origin = this.store.triggers.get(ticket.origin.triggerId)
    return origin && this.conversation.owns(origin) ? origin.channel : undefined
  }
  /**
   * Queues a host-side fallback result reply for IM-origin tickets whose latest assignment has a `ready` report and no
   * `result` reply yet, once the orchestrator has finished its turn on that report (main session idle with no pending
   * relay) or the bounded grace window (60 s; 10 min for one the person started in their own conversation) has elapsed.
   * An idle main Session's turns are read first: the text that ended the turn on the report is the result of a ticket the
   * person started in their own conversation, and only what they leave falls back to the worker's summary, whole in
   * Alcove's own conversation and cut to the IM limit elsewhere.
   */
  async checkResultFallbacks(now = Date.now()): Promise<void> {
    if (this.closingFlag || this.paused()) return
    const mainIdle = () => this.platform.agents.status(this.masterId) !== 'running' && !this.effects.pending('relay')
    const due = (graceOnly: boolean) => this.store.tickets.list().filter(ticket => {
      const report = latestAssignment(ticket)?.report
      if (!latestAssignment(ticket)?.resultPending || report?.state !== 'ready') return false
      const reportAt = Date.parse(report.at)
      // A turn of the person's own conversation may take longer than a minute to say it: theirs waits up to ten.
      const grace = this.conversationResult(ticket) ? 600_000 : 60_000
      return Number.isFinite(reportAt) && now - reportAt >= grace || !graceOnly && mainIdle()
    })
    const send = (tickets: readonly Ticket[]) => {
      for (const ticket of tickets) {
        const sent = this.engine.resultFallback(ticket.id, (text, channel) => channel.source === 'chat' ? text : truncateImText(text))
        if (sent) this.platform.logger.warn('dsh-superagent: result handoff fallback queued for ticket %s (receipt %s)', ticket.id, sent.id)
      }
    }
    send(due(true))
    if (!due(false).length) return
    await this.conversation.settle(this.masterId)
    if (this.closingFlag || this.paused()) return
    send(due(false))
  }
  /** Connects the engine's issue proposals to the host (`issues.propose` capability). */
  wireIssuePropose(sink: (ticketId: string, title: string, body: string, assignee?: string) => Promise<{ proposalId: string }>): void {
    this.engine.issueProposeSink = sink
  }
  /** A plan edit from the host's task panel. */
  answerGate(ticketId: string, gateId: string, answer: string, by: string): GateAnswer { return this.engine.answerGate(ticketId, gateId, answer, by) }
  planUpdate(ticketId: string, change: never): { applied: boolean; reason?: string } {
    return this.engine.planUpdate(ticketId, change)
  }
  /** Reports every ticket change to `sink`, for a host that shows them on its panel (capability `tickets`). */
  onTicketChange(sink: (ticket: Ticket) => void): () => void {
    return this.store.onTicketSaved(sink)
  }
  /** The host reports the button a person chose (`action.settled`); see `Confirmations.settled`. */
  async actionSettled(params: { messageId?: unknown; actionId?: unknown; kind?: unknown }): Promise<{ applied: boolean; reason?: string }> {
    // Both the original card and each reminder keep their ticket association in the outbox receipt.
    if (typeof params.messageId === 'string' && params.messageId.startsWith(CODE_GATE_PREFIX)) {
      if (typeof params.actionId !== 'string' || typeof params.kind !== 'string') return { applied: false, reason: 'Not a button of this message' }
      const receipt = this.store.receipts.get(params.messageId)
      if (!receipt?.actions?.some(action => action.id === params.actionId && action.kind === params.kind)) return { applied: false, reason: 'Not a button of this message' }
      return this.code.settled({ messageId: params.messageId, actionId: params.actionId, kind: params.kind })
    }
    if (typeof params.messageId === 'string' && params.messageId.startsWith(GATE_PREFIX)) {
      const receipt = this.store.receipts.get(params.messageId)
      const gateId = receipt?.meta?.gate, ticketId = receipt?.ticketId
      const action = receipt?.actions?.find(item => item.id === params.actionId && item.kind === params.kind)
      if (typeof gateId !== 'string' || !ticketId || !action) return { applied: false, reason: 'Not a button of this message' }
      if (action.kind === 'later') return { applied: true }
      const result = this.engine.answerGate(ticketId, gateId, action.label, 'cloud')
      return result.accepted ? { applied: true } : { applied: false, reason: result.reason }
    }
    if (typeof params.messageId === 'string' && params.messageId.startsWith('startgate:')) {
      const receipt = this.store.receipts.get(params.messageId)
      const ticketId = receipt?.ticketId
      if (!ticketId || receipt.settlement !== 'report') return { applied: false, reason: 'Unknown start card' }
      // Initial cards saved before plan metadata existed used the exact ticket ID in their receipt key.
      const legacy = receipt.meta?.plan === undefined && params.messageId === `startgate:${ticketId}`
      if (!legacy && receipt.meta?.plan !== ticketId) return { applied: false, reason: 'Unknown start card' }
      if (!receipt.actions?.some(action => action.id === params.actionId && action.kind === params.kind)) {
        return { applied: false, reason: 'Not a button of this message' }
      }
      if (params.kind === 'later') return { applied: true }
      const change = params.kind === 'confirm' ? { kind: 'start' } : { kind: 'return' }
      return this.engine.planUpdate(ticketId, change as never)
    }
    return this.confirmations.settled(params)
  }
  onDecision(sink: (decision: Decision) => void): () => void {
    this.decisionSinks.add(sink)
    return () => { this.decisionSinks.delete(sink) }
  }
  /**
   * The host judged the engine idle (HOST-INTERFACE.md `engine.idle`). While a model turn or an effect runs, or one is about
   * to, it answers to ask again later; otherwise it leaves the host a wake-up for the effects that wait for later, takes no
   * new work, sends what the Outbox can send now (for at most `wait` ms), and reports what stays pending for the next start.
   * The caller stops the Runtime and exits after answering.
   */
  async quiesce(wait = 10_000): Promise<{ quiescent: true; pendingOutbox: number } | { quiescent: false; retryAfterMs: number }> {
    const ids = this.sessionIds()
    // The first run is the runtime's, in the background; the engine stays to bring its days to the diary and the host.
    if (backfillActive(this.daily.recall?.backfill())) return { quiescent: false, retryAfterMs: 5000 }
    // The Outbox's replies are left out: they are sent below, and what stays unsent goes after the next start.
    const soon = (): number | undefined => {
      const due = this.effects.nextDue(['reply'])
      return due !== undefined && due - Date.now() < EFFECT_SOON_MS ? Math.max(1000, due - Date.now()) : undefined
    }
    const inFlight = soon()
    if (inFlight !== undefined) return { quiescent: false, retryAfterMs: inFlight }
    // A retry due later (a coding task step the host refused, say) would wait for whatever starts the engine next, maybe
    // days later; the host's timer starts it then instead.
    const wake = this.effects.wakeAt(['reply'])
    try {
      if (!await this.daily.keepWake(EFFECTS_WAKE, wake, 'effects wait to run', 'effects') && wake !== undefined) {
        this.platform.logger.warn('dsh-superagent: effects wait, and the host keeps no timers to start the engine for them')
      }
    } catch (error) {
      this.platform.logger.warn('dsh-superagent: could not leave the host a wake-up for waiting effects: %s', String(error))
      return { quiescent: false, retryAfterMs: 5000 }
    }
    if (ids.some(id => this.platform.agents.status(id) === 'running')
      || this.effects.pending('relay') || (await this.conversation.settle(this.masterId), this.conversation.busy)
      || this.store.threads.active().some(thread => thread.pending.length || thread.evaluating)) {
      return { quiescent: false, retryAfterMs: 5000 }
    }
    // Queued while the wake-up was being stored: it runs now, and the next answer leaves a wake-up for it if it must wait.
    const queued = soon()
    if (queued !== undefined) return { quiescent: false, retryAfterMs: queued }
    this.checkResultFallbacks()
    this.closingFlag = true
    let timer: ReturnType<typeof setTimeout> | undefined
    await Promise.race([this.outbox.sent(), new Promise<void>(resolve => { timer = setTimeout(resolve, wait) })]).finally(() => { clearTimeout(timer) })
    return { quiescent: true, pendingOutbox: this.store.receipts.waiting().length }
  }
  /** The Sessions that can run a turn: the main one, the tickets' workers and unfinished housekeeping jobs'. */
  private sessionIds(): string[] {
    return [this.masterId, ...this.store.tickets.list().map(ticket => workerSessionId(ticket.id)), ...this.housekeeping.sessionIds()]
  }
  /**
   * Whether the work the host handed over is done with, for `engine.settled`: every stored Trigger is decided (no Thread
   * waits for an Eval or is in one), no model turn runs, and no Effect waits or runs, the Outbox's replies included. Unlike
   * `quiesce` it stops nothing; the host only learns it can close what it opened for that work. Paused processing holds
   * Effects, so it is never settled then.
   */
  settled(): boolean {
    if (this.closingFlag) return false
    if (this.store.threads.active().some(thread => thread.pending.length || thread.evaluating)) return false
    // The main Session and the tickets' workers: a housekeeping job is the engine's own work, not the host's.
    const ids = [this.masterId, ...this.store.tickets.list().map(ticket => workerSessionId(ticket.id))]
    if (ids.some(id => this.platform.agents.status(id) === 'running')) return false
    if (this.conversation.busy) return false
    return this.effects.empty()
  }
  /** Idempotent stop; concurrent or repeated calls share the same shutdown promise. */
  stop(): Promise<void> { return this.stopping ??= this.shutdown() }
  private async shutdown(): Promise<void> {
    this.closingFlag = true; const passes = this.passes.stop(); this.stopped.abort()
    try {
      this.assessor.stop()
      const ids = this.sessionIds()
      await Promise.allSettled(ids.map(id => this.platform.agents.cancel(id, true)))
      await Promise.allSettled([passes, this.effects.drain(), ...ids.map(id => this.platform.agents.whenIdle(id))])
      // The workers' jobs and subagents stop too: their ends would start worker turns without the tool limits released below.
      await this.executor.shutdown()
      this.executor.dispose()
      this.sessions.dispose()
      for (const dispose of this.disposers.reverse()) dispose()
      await this.platform.flush()
    } finally {
      // Close the database before releasing the directory lock so another process cannot open the database mid-write; a compromised lock may already be released.
      this.setup.restore()
      try { this.store.close() } finally {
        const unreleased = (error: unknown) => { this.platform.logger.warn('dsh-superagent could not release its state directory lock: %s',
          String(error)) }
        await this.releaseLock?.().catch(unreleased)
      }
    }
  }
}

/** Coding task limits; `DAILY_CODE_LIMITS` (JSON, milliseconds for times) overrides them, as the end-to-end tests do. */
function codeLimits(): Partial<CodeLimits> {
  const raw = process.env.DAILY_CODE_LIMITS
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>
    return Object.fromEntries(Object.entries(parsed).filter(([, value]) => typeof value === 'number' && value > 0)) as Partial<CodeLimits>
  } catch { return {} }
}
