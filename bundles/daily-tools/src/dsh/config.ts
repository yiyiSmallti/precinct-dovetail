import { LIMITS } from '../limits.ts'
import s from '@deepseek-ai/schemastery'
import { z } from 'zod'
import { absolutePattern, type Machine } from '../deployment.ts'
import type { RoleModel } from '../policy.ts'
/** `RoleModelSchema` of policy.ts, repeated: policy.ts imports infra/environment.ts, which imports this file. */
const ToolModelSchema: z.ZodType<RoleModel> = z.object({ provider: z.string().trim().min(1), model: z.string().trim().min(1),
  reasoningEffort: z.string().trim().min(1).optional() }).strict()

const absolute = (description: string) => s.string().pattern(absolutePattern(process.platform)).description(`${description} Absolute path.`)
/** Plugin configuration of the dsh-superagent entry. Volatile fields apply without a restart because dsh-superagent reads them on each use; changing `stateDir` remounts the plugin. */
export const Config = s.object({
  stateDir: absolute('Directory for the database, locks, worker shims, the agent\'s git configuration and, by default, the ticket directories.').required(),
  promptMaxChars: s.number().min(LIMITS.promptMaxChars.min).max(LIMITS.promptMaxChars.max).step(1).default(100000)
    .description('Largest saved prompt configuration, in characters.').volatile(),
  admissionContextMaxPages: s.number().min(LIMITS.admissionContextMaxPages.min).max(LIMITS.admissionContextMaxPages.max).step(1).default(10)
    .description('Pages of thread context one assessment may read.').volatile(),
  admissionContextTimeoutMs: s.number().min(LIMITS.admissionContextTimeoutMs.min).max(LIMITS.admissionContextTimeoutMs.max).step(1)
    .default(15000).description('Time limit of one context read during an assessment, in milliseconds.').volatile(),
  toolModel: s.any().default(null)
    .description('The model background housekeeping (a host\'s tidy.run) runs on: { provider, model, reasoningEffort? }, a fast and cheap one; null runs it on the main Session\'s model.'),
})
export type DeploymentConfig = ReturnType<typeof Config>
const MOVED: Record<string, string> = {
  repository: 'on the GitHub Source', branchPrefix: 'in the prepare command of the Execution settings', github: 'on the GitHub Source',
  feishu: 'on the Feishu Source', author: 'prompt text', repositoryPath: 'in the prepare command of the Execution settings',
  worktreeRoot: 'the ticket directory of the Execution settings', blockedCommands: 'in the Execution settings',
}

/** Read machine settings and reject unknown configuration keys (naming where deprecated keys moved). */
export function machineOf(config: DeploymentConfig): Machine {
  const unknown = Object.keys(config).filter(key => !(key in (Config.dict ?? {})))
  if (unknown.length) throw new Error(`dsh-superagent configuration has keys it does not use: ${unknown.map(key => MOVED[key] ? `${key} (now ${MOVED[key]})` : key).join(', ')}; docs/006-deployment.md lists the keys`)
  const { stateDir, promptMaxChars, admissionContextMaxPages, admissionContextTimeoutMs } = config
  const toolModel = ToolModelSchema.nullable().safeParse(config.toolModel ?? null)
  if (!toolModel.success) throw new Error(`dsh-superagent toolModel is not { provider, model, reasoningEffort? }: ${toolModel.error.message}`)
  return { stateDir, promptMaxChars, admissionContextMaxPages, admissionContextTimeoutMs, toolModel: toolModel.data }
}

