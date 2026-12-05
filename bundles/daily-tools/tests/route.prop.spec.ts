// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).
import '../src/app/runtime.ts'
import fc from 'fast-check'
import { describe, expect, it } from 'vitest'
import { startRuntime } from './fixtures/host.ts'

const POOL = [
  { id: 'codex-native', label: 'Codex', kind: 'codex', mode: 'native' as const },
  { id: 'claude-native', label: 'Claude', kind: 'claude', mode: 'native' as const },
  { id: 'dsh', label: 'DSH', kind: 'dsh', mode: 'native' as const },
]

describe('orchestrator_route accept properties', () => {
  // [N40 252ccc2 #54] Accepting an org Trigger: a named executor must be one the host lists; with
  // none named, a project Issue is refused exactly when the host lists executors (a device host
  // places its worktree only for a named one), and any other Trigger is never refused for it.
  it('asks for an executor exactly for a project Issue on a host that lists executors', async () => {
    await fc.assert(fc.asyncProperty(
      fc.subarray(POOL),
      fc.record({ cloisterSource: fc.constantFrom('project', 'chat'), kind: fc.constantFrom('issue.assigned', 'issue.commented') }),
      fc.constantFrom<'none' | 'listed' | 'unknown'>('none', 'listed', 'unknown'),
      async (executors, meta, pick) => {
        const h = await startRuntime()
        try {
          const settings = h.runtime.store.settings()
          h.runtime.store.saveSettings({ ...settings, policy: { ...settings.policy, sources: { ...settings.policy.sources, org: { allowed: [{ id: 'creator' }] } } } })
          h.runtime.setHostExecutors(executors, 'device')
          const id = 'i1'
          h.runtime.receive({ id, source: 'org', threads: [{ source: 'org', id: `issue:${id}` }], actor: { source: 'org', id: 'creator' }, human: true,
            addressed: 'direct', text: 'Add warmup.txt', at: new Date().toISOString(),
            meta: { ...meta, project_id: 'p', issue_id: id, generation: 1 } } as Parameters<typeof h.runtime.receive>[0])
          await h.runtime.pump()
          const executor = pick === 'listed' && executors.length ? executors[0]!.id : pick === 'unknown' ? 'nobody' : undefined
          const { results: [result] } = await h.runTool(h.runtime.masterId, 'orchestrator_route', { decisions: [{ kind: 'accept', trigger_id: id,
            title: 'Add warmup.txt', worktree_name: 'warmup', acknowledgement: 'OK', ...(executor ? { executor } : {}) }] }) as { results: Record<string, unknown>[] }
          const refused = String(result!.refused ?? '')
          const project = meta.cloisterSource === 'project' && meta.kind === 'issue.assigned'
          expect(refused.includes('Unknown executor'), refused).toBe(executor === 'nobody')
          expect(refused.includes('needs an executor'), refused).toBe(executor === undefined && executors.length > 0 && project)
        } finally {
          await h.stop()
        }
      }), { numRuns: 40 })
  }, 120_000)
})
