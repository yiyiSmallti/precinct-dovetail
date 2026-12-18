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

/** The shape of a repository pattern an executor may carry (bot.json `orgIssues.repos`); a pattern of another shape matches nothing. */
const REPO_PATTERN = /^[A-Za-z0-9._*?/-]{1,64}$/

/**
 * Whether a repository (`owner/name`) is one of `patterns`, matched as Go's `path.Match` does and the daily sidecar does
 * (`issueRepoMatches`): `*` any run of characters but `/`, `?` one character but `/`, the rest literally, the whole of it; a pattern
 * without `/` against the name, one with `/` against `owner/name`. Both sides check the shared cases in
 * `conformance/repo-patterns.json`.
 */
export function repoPatternMatches(patterns: readonly string[], repo: string): boolean {
  const slash = repo.indexOf('/')
  const name = slash < 0 ? repo : repo.slice(slash + 1)
  return patterns.some(pattern => {
    if (!REPO_PATTERN.test(pattern)) return false
    // Of the pattern's characters only `.`, `*` and `?` mean something to a RegExp.
    const source = pattern.replace(/[.*?]/g, c => c === '*' ? '[^/]*' : c === '?' ? '[^/]' : '\\.')
    return new RegExp(`^${source}$`, 'u').test(pattern.includes('/') ? repo : name)
  })
}

/** The executor a code Issue goes to by its repository (ADR 0012, members' bots): the first the host lists whose `repos` match it. */
export function issueExecutor<E extends { id: string; repos?: readonly string[] | undefined }>(source: Trigger | undefined, known: readonly E[]): E | undefined {
  const repo = source && isProjectAssignment(source) && source.deliverable === 'code' ? source.meta.repo : undefined
  if (typeof repo !== 'string' || !repo) return undefined
  return known.find(executor => executor.repos?.length && repoPatternMatches(executor.repos, repo))
}
