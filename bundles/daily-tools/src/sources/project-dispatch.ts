/** Cloister's project identity after Bothost or the device host maps the Source to org. */
import type { Trigger } from '../core/model.ts'

export function isProjectAssignment(source: Trigger | undefined): source is Trigger {
  return source?.source === 'org' && source.meta.cloisterSource === 'project' && source.meta.kind === 'issue.assigned'
}

export function issueOf(trigger: Trigger) {
  const { cloisterSource, project_id, issue_id, generation } = trigger.meta
  const thread = trigger.threads[0]
  if (trigger.source !== 'org' || trigger.actor.source !== 'project' || cloisterSource !== 'project'
    || typeof project_id !== 'string' || !project_id || typeof issue_id !== 'string' || !issue_id
    || typeof generation !== 'number' || !Number.isSafeInteger(generation) || generation < 1
    || thread?.source !== 'org' || thread.id !== `issue:${issue_id}`) return undefined
  return { project_id, issue_id, generation }
}

/** Only a comment or review on the same dispatch can share its Ticket origin. */
export function projectDispatchMatches(primary: Trigger, candidate: Trigger): boolean {
  if ((primary.meta.kind !== 'issue.comment' && primary.meta.kind !== 'issue.review') || !isProjectAssignment(candidate)) return false
  const issue = issueOf(primary), dispatch = issueOf(candidate)
  const expected = primary.meta.expected_trigger_id
  return !!issue && !!dispatch && issue.project_id === dispatch.project_id && issue.issue_id === dispatch.issue_id
    && issue.generation === dispatch.generation && (expected === undefined || expected === candidate.id)
}
