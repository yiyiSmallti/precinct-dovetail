import type { Context } from '@deepseek-ai/cordis'
import type { SessionId } from '@deepseek-ai/dsh-session'
import type { AgentPort, Mode } from '../app/agents.ts'
import { AgentDelivery } from './delivery.ts'

type DeliveryOptions = {ignoreMissing?: boolean; summary?: string; authorize?: () => void; accepted?: () => void}

/** Uses dsh's existing agent registry and durable inbox for the shared runtime. */
export class DshAgents implements AgentPort<DeliveryOptions> {
  readonly delivery: AgentDelivery
  constructor(private ctx: Context, private signal: AbortSignal) {
    this.delivery = new AgentDelivery(ctx)
  }
  async ensure() { /* The bundle is mounted inside the runtime. */ }
  async prompt(id: string, messageId: string, text: string, mode: Mode, options: DeliveryOptions) {
    const result = await this.ctx.sessionController.resolveAgent(id as SessionId)
    if ('error' in result) {
      if (options.ignoreMissing) return
      throw result.error
    }
    await this.delivery.send(result.agent, messageId, text, mode === 'inject' ? {inject:options.summary ?? ''} : mode,
      this.signal, options.authorize, options.accepted)
  }
  status(id: string) { return this.ctx.agents.get(id as SessionId)?.status === 'running' ? 'running' as const : 'idle' as const }
  async cancel(id: string, keepQueued: boolean) {
    this.ctx.agents.get(id as SessionId)?.cancel({kind:'user'}, {keepInbox:keepQueued})
  }
  async whenIdle(id: string) { await this.ctx.agents.get(id as SessionId)?.whenIdle() }
  onIdle(cb: (id:string) => void) {
    return this.ctx.on('agent/status', ({agent,status}) => { if (status === 'idle') cb(agent.id) })
  }
}
