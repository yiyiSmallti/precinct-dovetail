/** Host and context interfaces connecting Source plugins to the application; also imported by the web panel, so it must not import Node-only modules. */
import type { ExecutorInfo, Room } from '../../protocol/types.ts'
import type { TaskHost } from '../executor/host.ts'
import type { Daily } from '../app/daily.ts'
import type { DayBounds } from '../app/recall.ts'
import type { Replica, ReplicaRestore, StreamChange } from '../app/replica.ts'
import type { SessionLog } from '../app/session-log.ts'
import type { ThreadTarget } from '../core/tickets.ts'
import type { ChannelRef, Decision, GateAnswer, ReceiveResult, OutboundMessage, Thread, ThreadFact, ThreadRef, Ticket, Trigger } from '../core/index.ts'
import type { Commands } from '../infra/commands.ts'
import type { Deployment } from '../deployment.ts'
import type { SourceRegistry } from './registry.ts'
import type { SetupProblem } from '../setup.ts'
import type { Family, Key } from '../kv.ts'
import type { HostOwner } from './host-link.ts'
import { fill } from '../infra/text.ts'

/** Fixed English health templates (`{name}` placeholders); the panel localizes each `code` in the interface language. */
export const HEALTH_TEXT = {
  setupPending: 'Waiting for the deployment check',
  sourceOff: 'Off',
  noGithubAccount: 'This installation has no GitHub account',
  feishuCliUnset: 'The Source is on, and its bot lark-cli is not set',
  feishuBotMissing: 'Waiting for the Feishu bot',
  pollFailures: '{count} consecutive failed polls; last: {error}',
} as const
export type HealthCode = keyof typeof HEALTH_TEXT
export type Health = { state: 'starting' | 'ready' | 'paused' | 'error'; detail: string; at?: string; code?: HealthCode; values?: Record<string, string> }
export function health(state: Health['state'], code: HealthCode, values: Record<string, string> = {}): Health {
  return { state, detail: fill(HEALTH_TEXT[code], values), code, ...Object.keys(values).length ? { values } : {} }
}
export interface SourceHost {
  readonly sources: SourceRegistry
  /** Local tasks run by the daily-tools host; absent where no Runtime hosts them, such as in a Source's unit tests. */
  readonly tasks?: TaskHost
  /** Memory and schedules of the daily tools; the host plugin attaches the host's timers here. */
  readonly daily?: Daily
  /** Coding tasks (ADR 0011): their host task events, wake-ups and `code.*` requests go here. */
  readonly code?: import('../app/code-tasks.ts').CodeTasks
  /** Replication of the bot workspace (HOST-INTERFACE.md `replica`); see `Replica`. */
  readonly replica?: Replica
  /** The main Session's conversation as the log that follows the bot (HOST-INTERFACE.md `replica.log.*`); see `SessionLog`. */
  readonly sessionLog?: SessionLog
  /** Holds all work until the returned function is called; see `Runtime.replicaHold`. */
  replicaHold?(): () => void
  /** Replays stream changes; see `Runtime.replicaApply`. */
  replicaApply?(changes: readonly StreamChange[]): { applied: number }
  /** Puts records the stream did not take back to its version; see `Runtime.replicaRestore`. */
  replicaRestore?(records: readonly ReplicaRestore[]): void
  /** 「忘掉这一天」from the host's page (`history.forget`); see `Runtime.forgetDay`. */
  forgetDay?(day: string, at?: string, bounds?: DayBounds): { memories: number }
  /** Runs a host's background job in a Session of its own on the tool model (`tidy.run`); see `Housekeeping`. */
  tidyRun?(id: string, text: string): { accepted: boolean }
  /** Answers the host's `engine.idle`; see `Runtime.quiesce`. */
  quiesce?(): Promise<{ quiescent: true; pendingOutbox: number } | { quiescent: false; retryAfterMs: number }>
  /** Answers the host's `engine.settled`; see `Runtime.settled`. */
  settled?(): boolean
  /** Stops the Runtime, keeping unfinished Effects in SQLite. */
  stop?(): Promise<void>
  /** Re-reads a Source's policy from its own source of truth (its kind's `policy.sync`); see `Settings.sync`. */
  syncPolicy?(source: string): Promise<unknown>
  /**
   * Limits what the engine does with inferred candidates to what the host allows (`host.hello` result `acceptMode`),
   * whatever the person set. Returns the mode now in force, which is the lower of the two.
   */
  capAccept?(mode: 'off' | 'observe' | 'auto' | undefined): { mode: 'off' | 'observe' | 'auto'; capped: boolean }
  /**
   * The Sources in whose conversations the host shows a message's buttons and reports which one the person chose (`host.hello`
   * result `confirmSources`). Only there can a change of settings or prompts be proposed: elsewhere nobody could confirm it.
   */
  confirmSources?(sources: readonly string[]): void
  /** The person chose a button of a message that asked to hear of it (`action.settled`). */
  actionSettled?(params: { messageId?: unknown; actionId?: unknown; kind?: unknown }): Promise<{ applied: boolean; reason?: string }>
  /** Closes a host Thread once per outcome and timestamp. Returns the tickets that ended immediately. */
  closeHostThread?(thread: ThreadRef, outcome: 'merged' | 'closed', at: string, target?: ThreadTarget): string[]
  /** Stops the open subscribers of a host Thread, optionally limited to a given ticket. */
  stopHostThread?(thread: ThreadRef, reason: string, target?: ThreadTarget): string[]
  /** Reports every Decision the engine records to `sink`, for a host that shows them (capability `decisions`). */
  onDecision?(sink: (decision: Decision) => void): () => void
  /** Reports every ticket change to `sink`, for a host that shows them on its panel (capability `tickets`). */
  onTicketChange?(sink: (ticket: Ticket) => void): () => void
  /** Non-terminal tickets, for the resend after a handshake. */
  openTickets?(): Ticket[]
  /** A person's answer to a decision gate from the host (`gate.answer`, ADR 0016). */
  answerGate?(ticketId: string, gateId: string, answer: string, by: string): GateAnswer
  /** A plan edit from the host's task panel (`plan.update`). */
  planUpdate?(ticketId: string, change: unknown): { applied: boolean; reason?: string }
  /** Connects the engine's sub-Issue proposals to the host (capability `issues.propose`). */
  wireIssuePropose?(sink: (ticketId: string, title: string, body: string, assignee?: string) => Promise<{ proposalId: string }>): void
  /** The host's executors and primary form, for router executor selection and the cloud start card. */
  setHostExecutors?(executors: ExecutorInfo[], primary?: 'device' | 'cloud'): void
  /** The host's capabilities and a channel for engine-initiated host methods (`project.read`, `knowledge.write`). */
  setHostChannel?(capabilities: readonly string[], call: (method: string, params: unknown) => Promise<unknown>): void
  /** ADR 0012: the bots this one may hand cards to (`host.hello` result `contacts`), listed in the main Session's prompt. */
  setContacts?(contacts: readonly { id: string; name: string; signature?: string }[]): void
  /** T19: the groups this bot is in (`host.hello` result `rooms`, then `rooms.changed`), from which its main Session may hand part of a card's work to a peer. */
  setRooms?(rooms: readonly Room[]): void
  /** ADR 0010 决定 4: the person's own conversation (`host.hello` result `conversation`), with whom the host serves; undefined turns it off. */
  setConversation?(host: { owner?: HostOwner; trusted: ReadonlySet<string> } | undefined): void
  /** Returns the context for one Source kind; its `report` writes only the health entries declared by the kind. */
  context(kind: { kind: string; health: readonly string[] }): SourceContext
}
/** Display label, URL, and facts (`null` removes a fact) that a Source publishes on a Thread. */
export interface ThreadDescription { label?: string; url?: string; facts?: Record<string, ThreadFact | null> }
/** Application capabilities exposed to a Source kind for reading state, ingesting triggers, managing threads/tickets, and reporting health. */
export interface SourceContext {
  readonly deployment: Deployment
  readonly commands: Commands
  readonly ready: Promise<void>
  /** True once setup resolved the repository and accounts; Sources poll only then. */
  configured(): boolean
  /** Setup problem keeping this Source's account from running; only the Feishu bot check reports one. */
  readonly problem?: SetupProblem | undefined
  /** Returns a Source's configuration while enabled, or undefined while disabled or uninstalled. */
  config<C extends Record<string, unknown>>(kind: string): C | undefined
  /** Ingests a trigger into the Engine and schedules the next evaluation pass; callers should await completion before advancing read cursors. */
  receive(trigger: Trigger): ReceiveResult | Promise<ReceiveResult>
  atomic<T>(work: () => T): T
  /** Source-scoped KV records (such as read cursors); setting `undefined` removes an entry. */
  state: { get<V>(key: Key<V>): V | undefined; set<V>(key: Key<V>, value: V | undefined): void; keys<V>(family: Family<V, never>): Key<V>[] }
  threads: {
    get(key: string): Thread | undefined
    subscribed(source: string): Thread[]
    describe(key: string, description: ThreadDescription): void
    /** Sets or removes (`undefined`) keys in a Thread's `meta` after rereading it; a missing Thread is left alone. */
    patch(key: string, meta: Record<string, unknown>): void
  }
  tickets: {
    get(id: string): Ticket | undefined
    /** Open tickets, newest first. */
    open(): Ticket[]
    /** Binds an open ticket to follow a Source Thread (`own` when opened by the ticket) so the Thread's close, not a ready report, ends the ticket. */
    bindThread(id: string, thread: ThreadRef, own: boolean): void
    /** Reports that a followed Thread closed at `at`; each open ticket following it ends once no `own` Thread remains open and no resumed work is still running. */
    threadClosed(thread: ThreadRef, outcome: 'merged' | 'closed', at: string): void
  }
  triggers: { get(id: string): Trigger | undefined; /** The newest Trigger on a Thread. */ latest(thread: string): Trigger | undefined }
  notify(message: OutboundMessage): void
  /** Reports the state of one of this kind's declared health entries; throws for undeclared entry names. */
  report(entry: string, health: Health): void
}
export const sourceContext = (host: SourceHost, kind: { kind: string; health: readonly string[] }): SourceContext => host.context(kind)
