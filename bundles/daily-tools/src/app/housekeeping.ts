/**
 * Background housekeeping a host asks for (HOST-INTERFACE.md `tidy.run`): tidying memories and learning about the person while
 * they are away. Each job runs in a Session of its own (`housekeeping-<job id>`) on the deployment's tool model, with a short
 * prompt and only the tools it needs (`Sessions.decorateHousekeeping`), not in the main Session: the main Session's history
 * and tool surface would make a fast, cheap model slow and costly, and the conversations a job reads would stay in the
 * main Session's history.
 */
import type { Context } from '@deepseek-ai/cordis'
import type { Agent } from '@deepseek-ai/dsh-agent'
import type { SessionHeader, SessionId } from '@deepseek-ai/dsh-session'
import { rm } from 'node:fs/promises'
import { dirname } from 'node:path'
import { KV } from '../kv.ts'
import { HOUSEKEEPING_PREFIX, type Sessions } from './sessions.ts'
import type { Store } from './store.ts'

/**
 * A job as the host gave it: its id (the host's, unique per job) and what to do. `request` is the delivery its Session was
 * last given (the job's id, or a resume's) and `resumes` how many times a stop interrupted it.
 */
export interface HousekeepingJob { id: string; text: string; at: string; request?: string; resumes?: number }

export interface HousekeepingHost {
  readonly context: Context
  readonly store: Pick<Store, 'get' | 'set'>
  readonly sessions: Pick<Sessions, 'ensure' | 'prompt' | 'promptedId' | 'holds'>
  /** The workspace housekeeping Sessions run in (the state directory). */
  readonly cwd: string
  closing(): boolean
  /** True while no work may start (paused, or holding for a replay); jobs wait. */
  paused(): boolean
  warn(message: string): void
}

/** How many finished job ids are remembered, so a host's retry of one of them is not run again. */
const DONE_KEEP = 20
/** How many times a job a stop interrupted is resumed before it is given up, so a job that brings the process down ends. */
const MAX_RESUMES = 2
/** What a Session whose turn a stop interrupted is told: its job's message is in its history already. */
const RESUME_TEXT = 'Your last turn on this job was stopped before it ended. Continue it where it stopped; do not redo changes already made.'

/** Runs the host's housekeeping jobs one at a time, in the order they came, and keeps the ones not run across restarts. */
export class Housekeeping {
  private running?: Promise<void>
  constructor(private readonly host: HousekeepingHost) {}
  /** Takes a job (a repeated id is taken once) and starts it when nothing else runs. */
  accept(id: string, text: string): void {
    const { store } = this.host
    const jobs = store.get(KV.housekeeping.jobs) ?? []
    if (!jobs.some(job => job.id === id) && !(store.get(KV.housekeeping.done) ?? []).includes(id)) {
      store.set(KV.housekeeping.jobs, [...jobs, { id, text, at: new Date().toISOString() }])
    }
    this.kick()
  }
  /** At start: removes the Sessions of finished jobs (they hold excerpts of the person's conversations) and runs what is left. */
  async start(): Promise<void> {
    await this.removeFinished()
    this.kick()
  }
  /** Starts again after a pause ended; a no-op while a job runs. */
  kick(): void {
    if (this.running || this.host.closing() || this.host.paused()) return
    this.running = this.drain().finally(() => { this.running = undefined })
  }
  /** The Sessions of jobs not finished, which `Runtime.quiesce` and `Runtime.stop` look at. */
  sessionIds(): string[] {
    return (this.host.store.get(KV.housekeeping.jobs) ?? []).map(job => HOUSEKEEPING_PREFIX + job.id)
  }
  private async drain(): Promise<void> {
    const { store } = this.host
    for (;;) {
      if (this.host.closing() || this.host.paused()) return
      const job = (store.get(KV.housekeeping.jobs) ?? [])[0]
      if (!job) return
      try {
        await this.run(job)
      } catch (error) {
        // Stopping cancels the turn: the job runs again at the next start. Any other failure is the job's, which is dropped.
        if (this.host.closing()) return
        this.host.warn(`housekeeping job ${job.id} failed: ${error instanceof Error ? error.message : String(error)}`)
      }
      if (this.host.closing()) return
      store.set(KV.housekeeping.jobs, (store.get(KV.housekeeping.jobs) ?? []).filter(item => item.id !== job.id))
      store.set(KV.housekeeping.done, [...(store.get(KV.housekeeping.done) ?? []).filter(id => id !== job.id), job.id].slice(-DONE_KEEP))
      // Its Session goes at the next start, however many jobs end before then.
      const cleanup = store.get(KV.housekeeping.cleanup) ?? []
      if (!cleanup.includes(job.id)) store.set(KV.housekeeping.cleanup, [...cleanup, job.id])
    }
  }
  /**
   * Delivers the job to its Session once and waits for the turn it starts to end. A delivery a turn took before a stop
   * interrupted it is in the Session's history, so delivering it again starts nothing: the Session is asked to go on instead.
   */
  private async run(job: HousekeepingJob): Promise<void> {
    const { sessions } = this.host
    const sessionId = HOUSEKEEPING_PREFIX + job.id
    const agent = await sessions.ensure(sessionId, this.host.cwd, `housekeeping ${job.id}`, 'housekeeping')
    const queued = (item: Agent, id: string) => [...item.inbox.nextTurn, ...item.inbox.nextStep].some(message => message.id === id)
    let request = job.request ?? job.id
    if (await sessions.holds(sessionId, request) && !queued(agent, sessions.promptedId(request))) {
      const resumes = (job.resumes ?? 0) + 1
      if (resumes > MAX_RESUMES) throw new Error(`stopped ${MAX_RESUMES} times before it ended`)
      request = `${job.id}:resume:${resumes}`
      this.update(job.id, { request, resumes })
    }
    await sessions.prompt(sessionId, request, request === job.id ? job.text : RESUME_TEXT, 'queue')
    const id = sessions.promptedId(request)
    // Queued on an idle Session it starts a turn; wait until the turn took it, then until the turn ended.
    while (queued(agent, id) || agent.status !== 'idle') {
      if (this.host.closing()) throw new Error('stopping')
      if (!queued(agent, id)) await agent.whenIdle()
      else await new Promise(resolve => setTimeout(resolve, 100))
    }
  }
  private update(id: string, change: Partial<HousekeepingJob>): void {
    const { store } = this.host
    store.set(KV.housekeeping.jobs, (store.get(KV.housekeeping.jobs) ?? []).map(job => job.id === id ? { ...job, ...change } : job))
  }
  /**
   * Removes the files of finished jobs' Sessions that are not open, as `SessionLog.removeStale` does for replaced main
   * Sessions: dsh has no deletion API, and only the JSONL backend says where a Session's log is. A job stays on the cleanup
   * list until its Session is gone, so one that could not be removed is tried again at the next start.
   */
  private async removeFinished(): Promise<void> {
    const ctx = this.host.context
    const persistence = ctx.sessionPersistence as typeof ctx.sessionPersistence & { locate?(header: SessionHeader): { kind: string; path: string } }
    const removed = new Set<string>()
    for (const id of this.host.store.get(KV.housekeeping.cleanup) ?? []) {
      const sessionId = (HOUSEKEEPING_PREFIX + id) as SessionId
      if (ctx.agents.get(sessionId)) continue
      try {
        const snapshot = await persistence.stat(sessionId)
        const where = snapshot && persistence.locate?.(snapshot.header)
        if (where?.kind === 'jsonl') await rm(dirname(where.path), { recursive: true, force: true })
        // Gone, or kept by a backend that says not where: either way there is nothing left to try.
        if (!snapshot || where?.kind === 'jsonl' || !persistence.locate) removed.add(id)
      } catch (error) {
        this.host.warn(`could not remove housekeeping Session ${sessionId}: ${error instanceof Error ? error.message : String(error)}`)
      }
    }
    if (removed.size) this.host.store.set(KV.housekeeping.cleanup, (this.host.store.get(KV.housekeeping.cleanup) ?? []).filter(id => !removed.has(id)))
  }
}
