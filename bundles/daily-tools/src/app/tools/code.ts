/** The main Session's coding task tool (ADR 0011 决定 5): a person asks in conversation, or a board card given to the coding bot (ADR 0012 B6). */
import { z } from 'zod'
import type { ActorRef, ChannelRef } from '../../core/model.ts'
import { STAGE_LABEL } from '../code-stages.ts'
import type { CodeTask, CodeTasks } from '../code-tasks.ts'
import { tool, type Tool } from './tool.ts'

const view = (task: CodeTask) => ({ id: task.id, title: task.title, stage: task.stage, stage_label: STAGE_LABEL[task.stage],
  ...(task.held ? { held: task.held.reason } : {}), owner: task.owner, rounds: { ci: task.rounds.ci, comments: task.rounds.comments },
  ...(task.pr?.url ? { pr: task.pr.url } : {}), ...(task.ended ? { ended: task.ended } : {}) })

/**
 * `canStart`: whether the host declared `code`. A host that declared only `worktree` (a member's bot that takes the
 * organisation's code Issues as board cards) runs coding tasks the host starts (`code.start`), and its main Session still needs
 * input, retry, stop and status for them: a held task asks the person in that bot's conversation how to go on.
 */
export function codeTools(code: CodeTasks, asker: (triggerId?: string) => { actor: ActorRef; channel?: ChannelRef; human?: boolean; cardId?: string },
  canStart: () => boolean = () => true): Tool[] {
  return [tool({
    name: 'code_task',
    description: 'Coding work in a git workspace: an executor plans in its own worktree, the person confirms (unless 直接做), it '
      + 'implements and checks, the host opens a pull request and follows CI and comments. Only the person merges.',
    schema: z.object({
      op: z.enum(['start', 'input', 'retry', 'stop', 'status']).describe('retry: try again with nothing to change: push a refused '
        + 'result again, or run a stuck step (「卡住了」) now; use it for "try again" or "the host is fixed". input: words the executor '
        + 'should act on (a change, an answer to its question)'),
      trigger_id: z.string().optional().describe('start: the request; reports go to its conversation.'),
      goal: z.string().trim().min(1).max(4000).optional().describe('start: what to build or fix, in their words.'),
      title: z.string().trim().max(120).optional(),
      done: z.string().trim().max(2000).optional().describe('start: completion conditions they gave.'),
      direct: z.boolean().optional().describe('start: they said to go on without confirming the plan.'),
      id: z.string().optional(),
      text: z.string().trim().min(1).max(4000).optional().describe('input: their words for the executor.'),
      reason: z.string().trim().max(500).optional(),
    }).strict(),
    execute: async args => {
      switch (args.op) {
        case 'start': {
          if (!canStart()) throw new Error('This bot takes coding work only from board cards and organisation Issues; it cannot start a coding task from conversation. Its open tasks take input, retry, stop and status')
          if (!args.goal) throw new Error('start needs goal')
          const who = asker(args.trigger_id)
          if (!args.trigger_id || who.actor.source === 'engine') throw new Error('start needs the trigger_id of the person\'s request')
          // Starting (and 直接做 above all) authorizes pushing a branch and opening a pull request: only a person's own request
          // may, never a CI event, a webhook or another bot.
          if (who.human !== true) throw new Error('Only a request a person sent can start coding work; this trigger is not one')
          // Started from a card: the host runs it on the device of the card's workspace and the card shows its stage.
          const task = code.start({ goal: args.goal, ...(args.title ? { title: args.title } : {}), ...(args.done ? { done: args.done } : {}),
            direct: !!args.direct, actor: who.actor, ...(who.channel ? { channel: who.channel } : {}),
            ...(who.cardId ? { origin: 'card' as const, cardId: who.cardId } : { origin: 'chat' as const }) })
          return { started: view(task) }
        }
        case 'input': {
          if (!args.id || !args.text) throw new Error('input needs id and text')
          return code.input(args.id, args.text)
        }
        case 'retry': {
          if (!args.id) throw new Error('retry needs id')
          return code.retry(args.id)
        }
        case 'stop': {
          if (!args.id) throw new Error('stop needs id')
          return { stopped: code.stop(args.id, args.reason ?? '你让停的') }
        }
        case 'status': {
          const task = args.id ? code.get(args.id) : undefined
          return task ? { task: view(task) } : { tasks: code.list().filter(item => !item.ended).map(view) }
        }
      }
    },
  })]
}
