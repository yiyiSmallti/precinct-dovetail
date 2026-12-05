import type {} from '@deepseek-ai/dsh-api-session-controller'
import type {} from '@deepseek-ai/dsh-session-persistence'
import type {} from '@deepseek-ai/dsh-workspace'
import type {} from '@deepseek-ai/dsh-permission-presets'
import type {} from '@deepseek-ai/dsh-system-prompt'
import type {} from '@deepseek-ai/dsh-tools'
import type {} from '@deepseek-ai/dsh-skill'
import type {} from '@deepseek-ai/dsh-subprocess'
import type { Context } from '@deepseek-ai/cordis'
import { DshAgents } from './agents.ts'
import type { Machine } from '../deployment.ts'
import { Runtime as Application } from '../app/runtime.ts'
import type { SourceHost } from '../sources/host.ts'
import { Sessions } from './sessions.ts'
import { resolveRoleModel } from './role-models.ts'
import { DshExecutor } from './executor.ts'
import { DshSessionStore } from './session-store.ts'
declare module '@deepseek-ai/cordis' { interface Context { orchestrator: SourceHost } }

/** Installs the shared application with in-process dsh workers and session services. */
export class Runtime extends Application {
  constructor(readonly ctx: Context, machine: Machine, restart: () => void) {
    let agents: DshAgents
    let sessions: Sessions
    super({
      logger: ctx.logger, setupContext: ctx, resources: ctx,
      resolveModel: model => resolveRoleModel(ctx, model),
      sessions: options => {
        agents = new DshAgents(ctx, options.lifetime)
        sessions = new Sessions({ ...options, get masterId() { return options.masterId }, context: ctx }, agents)
        return sessions
      },
      worker: options => new DshExecutor({ ...options, get engine() { return options.engine }, context: ctx, sessions }),
      logs: new DshSessionStore(ctx), get agents() { return agents },
      watch: cb => ctx.on('session/event', session => { cb(session.id) }),
      flush: () => ctx.sessionPersistence.flush()
    }, machine, restart)
    ctx.reflect.provide('orchestrator', this)
  }
}
