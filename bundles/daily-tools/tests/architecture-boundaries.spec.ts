import { describe, expect, it } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'

const ROOT = resolve(import.meta.dirname, '..')
const SRC = join(ROOT, 'src')

function walkTs(dir: string): string[] {
  const out: string[] = []
  for (const ent of readdirSync(dir)) {
    const full = join(dir, ent)
    if (statSync(full).isDirectory()) out.push(...walkTs(full))
    else if (ent.endsWith('.ts') && !ent.endsWith('.d.ts')) out.push(full)
  }
  return out
}

function relativeImports(source: string): string[] {
  const specs: string[] = []
  const re = /(?:import|export)\s+(?:type\s+)?(?:[\s\S]*?\s+from\s+)?['"]([^'"]+)['"]/g
  let m: RegExpExecArray | null
  while ((m = re.exec(source)) !== null) {
    if (m[1]) specs.push(m[1])
  }
  return specs
}

describe('architecture boundaries (replaces 007-architecture.md & 008-cookbook.md prose)', () => {
  it('keeps the application and standalone engine independent of dsh services', () => {
    for (const dir of ['app', 'standalone']) for (const file of walkTs(join(SRC, dir))) {
      expect(relativeImports(readFileSync(file, 'utf8')).filter(spec => spec.startsWith('@deepseek-ai/')), file).toEqual([])
    }
  })

  it('src/core only imports from within src/core or node:*', () => {
    const coreDir = join(SRC, 'core')
    const violations: string[] = []
    for (const file of walkTs(coreDir)) {
      const text = readFileSync(file, 'utf8')
      for (const spec of relativeImports(text)) {
        if (spec.startsWith('node:')) continue
        if (spec.startsWith('.')) {
          const target = resolve(file, '..', spec)
          if (!target.startsWith(coreDir + '/') && target !== coreDir) {
            violations.push(`${file.slice(ROOT.length + 1)} -> ${spec}`)
          }
          continue
        }
        violations.push(`${file.slice(ROOT.length + 1)} -> ${spec}`)
      }
    }
    expect(violations).toEqual([])
  })

  it('pure channel sources in src/sources never import from src/app', () => {
    const sourcesDir = join(SRC, 'sources')
    const appDir = join(SRC, 'app')
    // Host-bridge adapters (daily.ts, host.ts) coordinate with app-level daily/replica/migration modules;
    // all other channel sources (github, feishu, poll, etc.) must remain decoupled from src/app.
    const hostBridgeAllowlist = new Set(['src/sources/daily.ts', 'src/sources/host.ts'])
    const violations: string[] = []
    for (const file of walkTs(sourcesDir)) {
      const rel = file.slice(ROOT.length + 1)
      if (hostBridgeAllowlist.has(rel)) continue
      const text = readFileSync(file, 'utf8')
      for (const spec of relativeImports(text)) {
        if (!spec.startsWith('.')) continue
        const target = resolve(file, '..', spec)
        if (target.startsWith(appDir + '/') || target === appDir) {
          violations.push(`${rel} -> ${spec}`)
        }
      }
    }
    expect(violations).toEqual([])
  })

  it('tsdown.config.ts entries match package.json exports', () => {
    const pkg = JSON.parse(readFileSync(join(ROOT, 'package.json'), 'utf8')) as {
      exports: Record<string, unknown>
    }
    const tsdown = readFileSync(join(ROOT, 'tsdown.config.ts'), 'utf8')
    const entries = tsdown.match(/entry:\s*\{([^}]+)\}/)?.[1]
    if (entries === undefined) throw new Error('missing tsdown entry block')
    const keys = Array.from(entries.matchAll(/(?:['"]([^'"]+)['"]|([a-zA-Z0-9_-]+))\s*:/g))
      .map(m => m[1] ?? m[2]!)
    for (const key of keys) {
      const exportKey = key === 'index' ? '.' : `./${key}`
      expect(pkg.exports, `missing package.json export for tsdown entry "${key}"`).toHaveProperty(exportKey)
    }
  })

  it('Go daily sidecar wire types cover required host-interface schema fields', () => {
    const schemaPath = join(ROOT, 'protocol', 'host-interface.schema.json')
    const goTypesPath = resolve(ROOT, '..', '..', 'plugins', 'alcove', 'daily', 'internal', 'host', 'types.go')
    const schema = JSON.parse(readFileSync(schemaPath, 'utf8')) as {
      $defs?: Record<string, { required?: string[]; properties?: Record<string, unknown> }>
    }
    const goSrc = readFileSync(goTypesPath, 'utf8')
    const structsToCheck: Array<[string, string]> = [
      ['Trigger', 'type Trigger struct'],
      ['OutboxMessage', 'type OutboxMessage struct'],
      ['Schedule', 'type Schedule struct'],
    ]
    for (const [defName, marker] of structsToCheck) {
      const req = schema.$defs?.[defName]?.required ?? []
      const idx = goSrc.indexOf(marker)
      expect(idx, `missing ${marker} in types.go`).toBeGreaterThanOrEqual(0)
      const end = goSrc.indexOf('\n}', idx)
      const block = goSrc.slice(idx, end)
      for (const field of req) {
        expect(block, `Go ${defName} missing required JSON field "${field}"`).toContain(`json:"${field}`)
      }
    }
  })
})
