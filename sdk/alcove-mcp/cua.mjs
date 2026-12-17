// Shared, declarative equivalent of a bound app/tab. Keep code execution out
// of the model-facing API. All steps must pass validation before the first
// side effect, and every batch ends with an observation of the same target.
import { createHash } from 'node:crypto'
import { choice, text, tool, validate } from './stdio.mjs'

export function surface (kind, actions, context = {}, required = []) {
  const names = Object.keys(actions)
  const properties = { action: choice(...names) }
  for (const action of Object.values(actions)) Object.assign(properties, action.inputSchema.properties)
  for (const key of Object.keys(context)) delete properties[key]
  const steps = {
    type: 'array', minItems: 1, maxItems: 8,
    items: { type: 'object', properties, required: ['action'], additionalProperties: false }
  }
  const entry = tool('cua_' + kind,
    '在当前' + (kind === 'browser' ? '共享标签页' : '授权窗口') + '执行 1–8 步并读取最新控件树。参数同对应单步工具。遇到未确认效果时停止并检查状态。' +
    names.map(n => n + '=' + actions[n].name).join(' '),
    { ...context, steps }, [...required, 'steps'])
  function prepare (input) {
    validate(entry.inputSchema, input)
    const { steps, ...common } = input
    return steps.map(({ action, ...args }) => {
      const t = actions[action]
      const merged = { ...common, ...args }
      validate(t.inputSchema, kind === 'browser' ? args : merged)
      return { name: t.name, args: merged }
    })
  }
  return { entry, prepare }
}

export async function runSteps (steps, perform, observe, signal) {
  const outcomes = []
  for (const step of steps) {
    signal.throwIfAborted()
    try {
      const result = await perform(step)
      outcomes.push(result)
      if (result.effect !== 'confirmed') break
    } catch (err) {
      signal.throwIfAborted()
      outcomes.push({ name: step.name ?? step[0], effect: err.effect ?? 'unknown', error: err.message })
      break
    }
  }
  signal.throwIfAborted()
  const summary = { outcomes, remaining: steps.length - outcomes.length }
  try {
    const state = await observe()
    return [text(summary), ...state]
  } catch (err) {
    signal.throwIfAborted()
    return [text({ ...summary, observationError: err.message })]
  }
}

// A repeated line may move or appear several times. Keep the unchanged prefix
// and suffix, and emit a single splice (zero based) that reconstructs the tree.
const revision = tree => createHash('sha256').update(tree).digest('hex').slice(0, 16)
export function treeUpdate (previous, tree) {
  const full = { mode: 'full', revision: revision(tree), tree }
  if (previous === undefined) return full
  const a = previous.split('\n')
  const b = tree.split('\n')
  let start = 0
  let end = 0
  while (start < a.length && a[start] === b[start]) ++start
  while (end < Math.min(a.length, b.length) - start && a.at(-1 - end) === b.at(-1 - end)) ++end
  const change = { mode: 'diff', start, remove: a.length - start - end, insert: b.slice(start, b.length - end) }
  return JSON.stringify(change).length < tree.length || previous === tree
    ? { ...change, revision: full.revision, base: revision(previous) } : full
}
