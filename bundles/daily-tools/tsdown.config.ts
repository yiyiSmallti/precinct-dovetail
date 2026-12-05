import { defineConfig } from 'tsdown'
import { cpSync, writeFileSync, readFileSync } from 'node:fs'
export default defineConfig([
  { entry: { index: 'src/dsh/index.ts', 'github-watch': 'src/sources/github.ts', 'feishu-watch': 'src/sources/feishu.ts', host: 'src/sources/daily.ts', 'no-uploads': 'src/dsh/no-uploads.ts' }, outDir: 'lib', format: 'esm', fixedExtension: false, platform: 'node', target: 'es2024', dts: true, clean: true, deps: { neverBundle: [/^@deepseek-ai\//, 'zod', 'proper-lockfile'] } },
  {
    entry: { engine: 'src/standalone/main.ts', mcp: 'src/standalone/mcp.ts' },
    outDir: 'engine', format: 'esm', platform: 'node', target: 'es2024', dts: false, clean: true,
    outExtensions: () => ({js: '.mjs'}), deps: { alwaysBundle: [/./] },
    onSuccess() {
      for (const name of ['prompts', 'skills', 'locale']) cpSync(name, 'engine/' + name, {recursive:true})
      const {name, version, type} = JSON.parse(readFileSync('package.json','utf8'))
      writeFileSync('engine/package.json', JSON.stringify({name, version, type}) + '\n')
    }
  }
])
