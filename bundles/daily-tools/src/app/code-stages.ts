/**
 * The coding task's stage machine (ADR 0011 设计 1), written as a table (pstack's Model the Domain): every stage's entry,
 * exit and limit is one row here, not a branch scattered through the code. `CodeTasks` looks up the row for the task's stage
 * and the event, moves the task to the row's stage and queues its actions; the actions call the host and their outcomes
 * come back as events.
 */

export type CodeStage = 'intake' | 'plan' | 'awaiting_start' | 'implement' | 'review' | 'fix' | 'deliver' | 'follow'
  | 'follow_fix' | 'handback' | 'ended'

export const STAGE_LABEL: Record<CodeStage, string> = {
  intake: '受理', plan: '计划', awaiting_start: '待确认', implement: '实现与自检', review: '独立审查', fix: '修正',
  deliver: '交付', follow: '跟进', follow_fix: '跟进修复', handback: '交还', ended: '结束',
}

export type CodeEvent =
  /** The host started the lead executor's task in its worktree, or refused it (not a git repository, failed fetch). */
  | 'started' | 'refused'
  /** The lead executor's or the reviewer's turn ended; its verdict decides which. */
  | 'planned' | 'pass' | 'issues' | 'blocked'
  /** The reviewer found nothing, or problems. */
  | 'clean' | 'findings'
  /** The person, at the start gate or in the conversation; `retry` only says to push again after a refused push. */
  | 'start' | 'return' | 'input' | 'retry' | 'stop'
  /** How the host's publish ended. */
  | 'published' | 'published_no_pr' | 'publish_refused'
  /** The host refused the commit for a state only a person can change (the worktree left its branch). */
  | 'commit_refused'
  /** What a wake-up read from the pull request. */
  | 'merged' | 'closed' | 'ci_red' | 'threads' | 'pending' | 'green' | 'watch_expired'
  /** The task ran past its wall-clock limit. */
  | 'deadline'
  /** Not in the table: the card the host's stop ended it with came back, and it goes on in its stage (`CodeTasks.resume`). */
  | 'resume'

/** What a row does, in order. */
export type CodeAction =
  | 'report_refused' | 'ask_start' | 'send_implement' | 'send_revise_plan' | 'commit' | 'launch_review' | 'restore'
  | 'send_fix' | 'publish' | 'report_delivered' | 'wake' | 'wake_slow' | 'report_closed' | 'send_ci_fix'
  | 'send_threads_fix' | 'publish_update' | 'report_handback' | 'send_input' | 'stop_tasks' | 'report_stopped'
  | 'report_returned' | 'hold' | 'hold_limit' | 'unwake' | 'arm_deadline'
  /** Not in the table: the first launch, reading the pull request when a wake-up fires, showing a card's task on its card, stopping a review made moot, going on after the card came back, asking the lead once for the verdict its turn left out. */
  | 'launch_plan' | 'poll' | 'sync_card' | 'stop_review' | 'reopen' | 'send_verdict'

/** Guards a row may name; `CodeTasks` evaluates them on the task. */
export type CodeGuard = 'gate' | 'direct' | 'review_left' | 'ci_left' | 'comments_left' | 'repeated' | 'has_input' | 'held'
  /** Held because the host refused the last push (the wall clock may have held it since). */
  | 'refused'
  /** No push of the task is queued or running. */
  | 'publish_idle'

export interface CodeRow {
  stage: CodeStage | '*'
  on: CodeEvent
  when?: CodeGuard
  unless?: CodeGuard
  to: CodeStage | 'same'
  do: CodeAction[]
}

/** The table. The first row whose stage, event and guards match wins; a `*` row matches every stage but `ended`. */
export const CODE_TABLE: readonly CodeRow[] = [
  // Every stage: the person stops it (what was queued is dropped first); the task ran past its wall clock (`CodeTasks`
  // drops the queued work and holds it until the person speaks, and the reports that come meanwhile wait for that).
  { stage: '*', on: 'stop', to: 'ended', do: ['stop_tasks', 'unwake', 'report_stopped'] },
  { stage: '*', on: 'deadline', to: 'same', do: [] },
  // 受理: the host builds the worktree from the remote's default branch.
  { stage: 'intake', on: 'started', to: 'plan', do: [] },
  { stage: 'intake', on: 'refused', to: 'ended', do: ['report_refused'] },
  // 计划: the lead executor plans without touching files; a person confirms unless they said to go straight on.
  { stage: 'plan', on: 'planned', when: 'gate', to: 'awaiting_start', do: ['ask_start'] },
  { stage: 'plan', on: 'planned', to: 'implement', do: ['send_implement'] },
  { stage: 'plan', on: 'input', to: 'plan', do: ['send_revise_plan'] },
  // 待确认
  { stage: 'awaiting_start', on: 'start', to: 'implement', do: ['send_implement'] },
  { stage: 'awaiting_start', on: 'return', to: 'ended', do: ['stop_tasks', 'report_returned'] },
  { stage: 'awaiting_start', on: 'input', to: 'plan', do: ['send_revise_plan'] },
  // 实现与自检
  { stage: 'implement', on: 'pass', to: 'review', do: ['commit', 'launch_review'] },
  { stage: 'implement', on: 'issues', to: 'same', do: ['hold'] },
  { stage: 'implement', on: 'blocked', to: 'same', do: ['hold'] },
  { stage: 'implement', on: 'input', to: 'same', do: ['send_input'] },
  // 独立审查 (read-only: what the reviewer changed is put back) and 修正, at most `review` rounds; the same finding twice
  // in a row stops too (pstack's Attack the Premise).
  // What the person said during the review goes to the lead before anything is delivered, and is reviewed again.
  { stage: 'review', on: 'clean', when: 'has_input', to: 'fix', do: ['restore', 'send_input'] },
  { stage: 'review', on: 'clean', to: 'deliver', do: ['restore', 'commit', 'publish'] },
  { stage: 'review', on: 'findings', when: 'repeated', to: 'same', do: ['restore', 'hold'] },
  { stage: 'review', on: 'findings', when: 'review_left', to: 'fix', do: ['restore', 'send_fix'] },
  { stage: 'review', on: 'findings', to: 'same', do: ['restore', 'hold_limit'] },
  { stage: 'review', on: 'blocked', to: 'same', do: ['restore', 'hold'] },
  // A held review (reviewer failed, blocked, repeated or at its limit) resumes through the lead: the words go to it, then
  // a new review. While the reviewer runs, the words wait for its verdict.
  { stage: 'review', on: 'input', when: 'held', to: 'fix', do: ['send_input'] },
  { stage: 'fix', on: 'pass', to: 'review', do: ['commit', 'launch_review'] },
  { stage: 'fix', on: 'issues', to: 'same', do: ['hold'] },
  { stage: 'fix', on: 'blocked', to: 'same', do: ['hold'] },
  { stage: 'fix', on: 'input', to: 'same', do: ['send_input'] },
  // The host refused the commit a pass queued, for a state only a person can change (the worktree left its branch): its
  // review or push is dropped, and the task holds where the person's answer goes to the lead, whose next pass commits again.
  { stage: 'review', on: 'commit_refused', to: 'fix', do: ['hold'] },
  { stage: 'deliver', on: 'commit_refused', to: 'fix', do: ['hold'] },
  { stage: 'follow_fix', on: 'commit_refused', to: 'same', do: ['hold'] },
  // 交付: the host pushes and opens the pull request; starting the work authorized it (待拍板 2). Words that came while
  // it pushed go to the lead next, as a fix of the pull request. After a refused push only `retry` pushes the same result
  // again; anything the person says goes to the lead and is reviewed before the next push.
  { stage: 'deliver', on: 'published', when: 'has_input', to: 'follow_fix', do: ['report_delivered', 'send_input'] },
  { stage: 'deliver', on: 'published', to: 'follow', do: ['report_delivered', 'wake'] },
  { stage: 'deliver', on: 'published_no_pr', when: 'has_input', to: 'follow_fix', do: ['report_delivered', 'send_input'] },
  { stage: 'deliver', on: 'published_no_pr', to: 'handback', do: ['report_delivered'] },
  // Words that came while the refused push ran go to the lead the same way.
  { stage: 'deliver', on: 'publish_refused', when: 'has_input', to: 'fix', do: ['send_input'] },
  { stage: 'deliver', on: 'publish_refused', to: 'same', do: ['hold'] },
  { stage: 'deliver', on: 'retry', when: 'refused', to: 'same', do: ['publish'] },
  { stage: 'deliver', on: 'input', when: 'publish_idle', to: 'fix', do: ['send_input'] },
  // 跟进: CI and review comments, each at most its rounds; a fix is pushed to the same branch, then the new head is watched.
  { stage: 'follow', on: 'merged', to: 'ended', do: ['report_closed'] },
  { stage: 'follow', on: 'closed', to: 'ended', do: ['report_closed'] },
  { stage: 'follow', on: 'pending', to: 'follow', do: ['wake'] },
  { stage: 'follow', on: 'ci_red', when: 'ci_left', to: 'follow_fix', do: ['send_ci_fix'] },
  { stage: 'follow', on: 'ci_red', to: 'same', do: ['hold_limit'] },
  { stage: 'follow', on: 'threads', when: 'comments_left', to: 'follow_fix', do: ['send_threads_fix'] },
  { stage: 'follow', on: 'threads', to: 'same', do: ['hold_limit'] },
  { stage: 'follow', on: 'green', to: 'handback', do: ['report_handback', 'wake_slow'] },
  { stage: 'follow', on: 'watch_expired', to: 'handback', do: ['report_handback'] },
  { stage: 'follow', on: 'input', to: 'follow_fix', do: ['send_input'] },
  // The fix is followed again only once its push went through; a refused push holds here.
  { stage: 'follow_fix', on: 'pass', to: 'same', do: ['commit', 'publish_update'] },
  // Words that came while its push ran go to the lead once the push is answered, whichever way.
  { stage: 'follow_fix', on: 'published', when: 'has_input', to: 'same', do: ['send_input'] },
  { stage: 'follow_fix', on: 'published', to: 'follow', do: ['wake'] },
  // An organisation Issue's fix (ADR 0011 C5): pushed to the same branch, the open pull request takes it; back to 交还.
  { stage: 'follow_fix', on: 'published_no_pr', when: 'has_input', to: 'same', do: ['send_input'] },
  { stage: 'follow_fix', on: 'published_no_pr', to: 'handback', do: ['report_delivered'] },
  { stage: 'follow_fix', on: 'issues', to: 'same', do: ['hold'] },
  { stage: 'follow_fix', on: 'blocked', to: 'same', do: ['hold'] },
  { stage: 'follow_fix', on: 'publish_refused', when: 'has_input', to: 'same', do: ['send_input'] },
  { stage: 'follow_fix', on: 'publish_refused', to: 'same', do: ['hold'] },
  { stage: 'follow_fix', on: 'retry', when: 'refused', to: 'same', do: ['publish_update'] },
  { stage: 'follow_fix', on: 'input', when: 'publish_idle', to: 'same', do: ['send_input'] },
  // 交还: the pull request waits for review; merged or closed ends the task, new comments or the person's rework go back.
  { stage: 'handback', on: 'merged', to: 'ended', do: ['report_closed'] },
  { stage: 'handback', on: 'closed', to: 'ended', do: ['report_closed'] },
  { stage: 'handback', on: 'threads', when: 'comments_left', to: 'follow_fix', do: ['send_threads_fix'] },
  { stage: 'handback', on: 'threads', to: 'same', do: ['hold_limit'] },
  { stage: 'handback', on: 'ci_red', to: 'handback', do: ['wake_slow'] },
  { stage: 'handback', on: 'pending', to: 'handback', do: ['wake_slow'] },
  { stage: 'handback', on: 'green', to: 'handback', do: ['wake_slow'] },
  { stage: 'handback', on: 'watch_expired', to: 'handback', do: [] },
  { stage: 'handback', on: 'input', to: 'follow_fix', do: ['send_input'] },
]

/** The row for `stage` and `event` whose guards hold, or none: the event changes nothing in that stage. */
export function codeRow(stage: CodeStage, event: CodeEvent, holds: (guard: CodeGuard) => boolean): CodeRow | undefined {
  if (stage === 'ended') return undefined
  return CODE_TABLE.find(row => (row.stage === stage || row.stage === '*') && row.on === event
    && (!row.when || holds(row.when)) && (!row.unless || !holds(row.unless)))
}

/** A turn's verdict, from its last `结论：PASS | ISSUES | BLOCKED` (pstack's report format); none when it gave none. */
export function verdictOf(text: string): 'PASS' | 'ISSUES' | 'BLOCKED' | undefined {
  const all = [...text.matchAll(/(?:结论|verdict)\s*[:：]\s*\**\s*(PASS|ISSUES|BLOCKED)\b/gi)]
  const last = all.at(-1)?.[1]?.toUpperCase()
  return last === 'PASS' || last === 'ISSUES' || last === 'BLOCKED' ? last : undefined
}

/** The remote branch a plan named (`分支：feat/…`), limited to the prefixes the playbooks use (待拍板 6). */
export function branchOf(text: string): string | undefined {
  const match = /分支\s*[:：]\s*`?((?:feat|fix|refactor|docs|chore|test|perf)\/[A-Za-z0-9._/-]{1,80})`?/.exec(text)
  return match?.[1]?.replace(/[./-]+$/, '')
}

/** At most `bytes` of UTF-8, cut at a character, with a note that the rest stays in the task's session. */
export function clipReport(text: string, bytes = 2048): string {
  const encoder = new TextEncoder()
  if (encoder.encode(text).length <= bytes) return text
  const note = '\n…（超出部分只留在任务会话里）'
  const room = bytes - encoder.encode(note).length
  let out = ''
  let used = 0
  for (const char of text) {
    const size = encoder.encode(char).length
    if (used + size > room) break
    out += char
    used += size
  }
  return out + note
}
