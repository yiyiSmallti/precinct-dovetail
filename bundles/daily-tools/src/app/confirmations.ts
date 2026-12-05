/**
 * Changes of settings and prompts that wait for the person.
 *
 * The main Session does not save them. It proposes a change in answer to a person's explicit request (`Engine.explicitRequest`
 * decides that much); this keeps the change, tells the person in the engine's own words what it would do, and asks. Their
 * click comes back from the host (`action.settled`), a path the model has no part in, and only then is the kept change
 * applied, as kept. Who asked is not enough on its own: content read while a request is open can talk the model into a
 * save in that request's name, and nothing short of the person looking at the change stops that.
 */
import { UserError, key, type ChannelRef, type OutboundMessage, type Trigger } from '../core/index.ts'
import { KV } from '../kv.ts'
import type { SettingsBlock } from '../policy.ts'
import type { Prompts } from './prompts.ts'
import type { SessionManager as Sessions } from './agents.ts'
import type { Settings } from './settings.ts'
import type { Store } from './store.ts'

/** A card nobody answered for this long offers a change the person may no longer have in mind. */
const TTL_MS = 24 * 3600_000
const MESSAGE = 'confirm:'
/**
 * The longest card. A change is shown whole or not proposed: what is left off a card would be confirmed unread, so there
 * is no shortening it, and one this long is for the settings page.
 */
const MAX_CARD = 6000

export type ProposedChange =
  | { kind: 'settings'; block: SettingsBlock; value: unknown; revision: number }
  | { kind: 'pause'; paused: boolean; revision: number }
  | { kind: 'prompts'; config: unknown; baseRevision: number }
/** `stale`: what it was made against changed before the click; `failed`: the save refused it then. */
export type ProposalState = 'pending' | 'applied' | 'rejected' | 'stale' | 'expired' | 'failed'
export interface Proposal {
  id: string; messageId: string; triggerId: string; channel: ChannelRef; change: ProposedChange
  /** What the person was shown. */
  text: string
  /** Whether the request was written in Chinese, for what the engine says to the person afterwards. */
  zh: boolean
  at: string; state: ProposalState; settledAt?: string; detail?: string
}

export interface ConfirmationsHost {
  readonly store: Pick<Store, 'get' | 'set' | 'atomic' | 'triggers' | 'storedSettings' | 'blockRevision'>
  readonly settings: Pick<Settings, 'preview' | 'save' | 'pause'>
  readonly prompts: Pick<Prompts, 'changes'>
  readonly sessions: Pick<Sessions, 'notify'>
  readonly outbox: { send(message: OutboundMessage): void }
  /** Saves a prompt configuration as confirmed; `within` runs in the save's own transaction. */
  savePrompts(config: unknown, baseRevision: number, within: () => void): Promise<unknown>
}

/** A value as the person reads it on the card, whole. */
const shown = (value: unknown): string => value === undefined ? '—' : JSON.stringify(value) ?? String(value)

/**
 * Keeps the changes of settings and prompts the main Session proposes, asks the person who requested each one, and applies
 * a change only when the host reports that person's confirming click.
 */
export class Confirmations {
  private sources: ReadonlySet<string> = new Set()
  constructor(private readonly host: ConfirmationsHost) {}

  /** The host said in which Sources' conversations it shows the buttons and brings the click back (`confirmSources`). */
  confirmable(sources: readonly string[]): void { this.sources = new Set(sources) }

  /**
   * Keep a change the main Session proposes for the request `trigger` and ask the person who made it. The change is checked
   * now as a save would check it, so nobody is asked about one that cannot be saved or that changes nothing.
   * @throws UserError (`cannotConfirmHere`) when the request's conversation has no way to ask; and whatever the check throws.
   */
  async propose(trigger: Trigger, proposed: Omit<Extract<ProposedChange, { kind: 'pause' }>, 'revision'> | Exclude<ProposedChange, { kind: 'pause' }>) {
    const channel = trigger.channel
    if (!channel || !this.sources.has(channel.source)) throw new UserError('cannotConfirmHere')
    // The pause has a revision like any block; the card is for the state it was proposed against.
    const change: ProposedChange = proposed.kind === 'pause' ? { ...proposed, revision: this.host.store.blockRevision('pause') } : proposed
    const lines = await this.describe(change)
    if (!lines.length) return { proposed: false, saved: false, reason: 'Nothing would change' }
    // The same change for the same request is the same proposal: asked once, however often it is proposed.
    const id = key('proposal', trigger.id, JSON.stringify(change))
    const known = this.host.store.get(KV.proposals(id))
    if (known && known.state !== 'pending') {
      return { proposed: false, saved: known.state === 'applied', reason: `The person was already asked about exactly this change: ${known.state}` }
    }
    const zh = /[㐀-鿿]/.test(trigger.text)
    const text = [zh ? '要这样修改吗？点“确认修改”之前什么都不会变。' : 'Make this change? Nothing changes until you confirm.', ...lines].join('\n')
    if (text.length > MAX_CARD) throw new UserError('tooLargeToConfirm', { chars: String(text.length) })
    const proposal: Proposal = known ?? { id, messageId: `${MESSAGE}${id}`, triggerId: trigger.id, channel, change, text, zh, at: new Date().toISOString(), state: 'pending' }
    this.host.store.atomic(() => {
      this.host.store.set(KV.proposals(id), proposal)
      this.host.outbox.send({ id: proposal.messageId, channel, text: proposal.text, kind: 'notice', settlement: 'report', actions: [
        { id: 'confirm', kind: 'confirm', label: zh ? '确认修改' : 'Confirm' }, { id: 'reject', kind: 'reject', label: zh ? '不改' : 'Keep as is' }] })
    })
    return { proposed: true, saved: false, proposal: id,
      next: 'The person was shown the change and asked to confirm it. Nothing is saved until they do; you are told when they answer. Do not ask them again, and do not say it was changed.' }
  }

  /**
   * The person chose a button of a message that asked for a report (host interface `action.settled`). Only this applies a
   * proposal. Answers whether the change is in force; the same click delivered again gets the same answer.
   */
  async settled(params: { messageId?: unknown; actionId?: unknown; kind?: unknown }): Promise<{ applied: boolean; reason?: string }> {
    const { messageId, actionId, kind } = params
    const proposal = typeof messageId === 'string' && messageId.startsWith(MESSAGE) ? this.host.store.get(KV.proposals(messageId.slice(MESSAGE.length))) : undefined
    if (!proposal) return { applied: false, reason: 'No proposal waits behind this message' }
    const confirm = actionId === 'confirm' && kind === 'confirm'
    if (!confirm && !(actionId === 'reject' && kind === 'reject')) return { applied: false, reason: 'Not a button of this message' }
    if (proposal.state !== 'pending') return { applied: proposal.state === 'applied', reason: `Already settled: ${proposal.state}` }
    if (!confirm) return this.finish(proposal, 'rejected')
    if (Date.now() - Date.parse(proposal.at) > TTL_MS) return this.finish(proposal, 'expired')
    const { change } = proposal
    // Noted in the save's own transaction: saved and noted, or neither. An engine that goes away right after the save
    // is asked again by the host, and must then find its own save, not a revision that moved and a change to disown.
    const applied = () => { this.host.store.set(KV.proposals(proposal.id), { ...proposal, state: 'applied', settledAt: new Date().toISOString() }) }
    try {
      if (change.kind === 'pause') {
        // The person paused or resumed since the card: it speaks of a state that is gone.
        if (this.host.store.blockRevision('pause') !== change.revision) return this.finish(proposal, 'stale')
        await this.host.settings.pause(change.paused, 'confirmed', applied)
      } else if (change.kind === 'prompts') await this.host.savePrompts(change.config, change.baseRevision, applied)
      else await this.host.settings.save(change.block, change.value, change.revision, 'confirmed', applied)
    } catch (error) {
      // Committed, and what came after the commit failed: it is applied all the same.
      if (this.host.store.get(KV.proposals(proposal.id))?.state === 'applied') return { applied: true }
      // A revision that moved on: somebody changed it since the card. Anything else the save refuses at this point.
      const conflict = error instanceof Error && /Conflict$/.test(error.constructor.name)
      return this.finish(proposal, conflict ? 'stale' : 'failed', error instanceof Error ? error.message : String(error))
    }
    return this.finish(proposal, 'applied')
  }

  /** Record how a proposal ended, tell the main Session, and tell the person when their yes did not take effect. */
  private finish(proposal: Proposal, state: ProposalState, detail?: string) {
    const settled: Proposal = { ...proposal, state, settledAt: new Date().toISOString(), ...detail ? { detail } : {} }
    const told = state === 'stale' ? (proposal.zh ? '没有应用：这项设置在这期间已经被改过了。需要的话请再说一次。' : 'Not applied: this was changed in the meantime. Ask again if you still want it.')
      : state === 'expired' ? (proposal.zh ? '没有应用：这张确认卡已经过期。需要的话请再说一次。' : 'Not applied: this request for confirmation has expired. Ask again if you still want it.')
      : state === 'failed' ? (proposal.zh ? `没有应用：${detail ?? '保存时被拒绝'}` : `Not applied: ${detail ?? 'the save was refused'}`) : undefined
    this.host.store.atomic(() => {
      this.host.store.set(KV.proposals(proposal.id), settled)
      if (told) this.host.outbox.send({ id: `${proposal.messageId}:${state}`, channel: proposal.channel, text: told, kind: 'notice' })
      // An applied settings or prompt save tells the main Session itself (its origin is not `tool`); the pause and the rest are told here.
      if (state !== 'applied' || proposal.change.kind === 'pause') {
        this.host.sessions.notify(`proposed-change:${proposal.id}`, { proposal_answered: proposal.id, trigger_id: proposal.triggerId, outcome: state, ...detail ? { detail } : {} },
          `The person answered a proposed change: ${state}`)
      }
    })
    return { applied: state === 'applied', ...state === 'applied' ? {} : { reason: state } }
  }

  /**
   * What a change would do, as lines for the card, from the values themselves and all of it: every setting that differs
   * with its value before and after, every prompt text that differs before and after. Empty when it would do nothing.
   */
  private async describe(change: ProposedChange): Promise<string[]> {
    if (change.kind === 'pause') {
      const paused = this.host.store.storedSettings().paused
      return paused === change.paused ? [] : [`paused: ${shown(paused)} → ${shown(change.paused)}`]
    }
    if (change.kind === 'prompts') {
      return this.host.prompts.changes(change.config, change.baseRevision)
        .flatMap(({ name, from, to }) => [`prompts: ${name}`, `- ${from ?? '—'}`, `+ ${to ?? '—'}`])
    }
    return (await this.host.settings.preview(change.block, change.value, change.revision, 'confirmed'))
      .map(({ path, from, to }) => `${path}: ${shown(from)} → ${shown(to)}`)
  }
}
