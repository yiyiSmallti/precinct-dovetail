import { z } from 'zod'

const workspacePath = z.string().min(1).refine(path => !/^(?:[/\\]|[a-z]:)/i.test(path) && !path.split(/[/\\]/).includes('..'),
  'Use a path relative to the workspace root')

export const DeliverableSchema = z.discriminatedUnion('kind', [
  z.object({ kind: z.literal('file'), paths: z.array(workspacePath).min(1), note: z.string().optional(), revision: z.string().optional() }),
  z.object({ kind: z.literal('code'), repo: z.string().regex(/^[^/\s]+\/[^/\s]+$/), branch: z.string().min(1), pr: z.number().int().positive().optional(), url: z.string().optional() })
    .refine(d => d.pr !== undefined || !!d.url, 'A code deliverable needs pr, or url while the member opens the PR'),
  z.object({ kind: z.literal('answer'), text: z.string().min(1), sources: z.array(z.string().min(1)).optional() }),
])
