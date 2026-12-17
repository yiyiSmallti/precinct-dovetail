// Drives the daily sidecar as Alcove does: hello, then an inbox input with two attachments whose names differ only in case
// (Report.txt, report.txt from two folders). Every host call the sidecar makes is answered with an empty result.
// Usage: node e2e/d2-daily-attachments.mjs <sidecar binary> <work dir>; prints a JSON summary of what was kept.
import { spawn } from 'node:child_process'
import { mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const [bin, work] = process.argv.slice(2)
const data = join(work, 'alcove')
for (const dir of ['a', 'b', 'alcove']) mkdirSync(join(work, dir), { recursive: true })
writeFileSync(join(work, 'a', 'Report.txt'), 'first attachment: the upper-case Report\n')
writeFileSync(join(work, 'b', 'report.txt'), 'second attachment: the lower-case report\n')

const child = spawn(bin, [], { env: { ...process.env, ALCOVE_DATA_DIR: data, ALCOVE_NODE: '' }, stdio: ['pipe', 'pipe', 'inherit'] })
const pending = new Map()
let seq = 0
const send = frame => child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
const call = (method, params) => new Promise((resolve, reject) => {
  const id = `drv-${++seq}`
  pending.set(id, frame => frame.error ? reject(new Error(`${method}: ${frame.error.message}`)) : resolve(frame.result))
  send({ id, method, params })
})
createInterface({ input: child.stdout }).on('line', line => {
  const frame = JSON.parse(line)
  if (frame.method) { if (frame.id !== undefined) send({ id: frame.id, result: {} }); return }
  pending.get(frame.id)?.(frame)
  pending.delete(frame.id)
})
const timeout = setTimeout(() => { console.error('timed out'); child.kill(); process.exit(1) }, 30_000)

await call('hello', { protocol: 1, alcoveVersion: 'e2e', grantedCaps: ['inbox', 'background'] })
const input = { id: 'in-case-1', text: '看看这两个文件', ts: new Date().toISOString(),
  attachments: [{ path: join(work, 'a', 'Report.txt'), name: 'Report.txt', size: 41 }, { path: join(work, 'b', 'report.txt'), name: 'report.txt', size: 41 }] }
await call('onInboxInput', input)
// Alcove resends an input it got no answer for: the same copies, nothing more.
await call('onInboxInput', input)
// Two files whose names are as long as a file name may be (255 bytes): their numbered copies still fit.
const long = 'L'.repeat(251) + '.txt'
mkdirSync(join(work, 'c'), { recursive: true }); mkdirSync(join(work, 'd'), { recursive: true })
writeFileSync(join(work, 'c', long), 'third attachment: long name one\n')
writeFileSync(join(work, 'd', long), 'fourth attachment: long name two\n')
await call('onInboxInput', { id: 'in-long-1', text: '两个长名字', ts: new Date().toISOString(),
  attachments: [{ path: join(work, 'c', long), name: long, size: 32 }, { path: join(work, 'd', long), name: long, size: 32 }] })
const longFolder = join(data, 'bot', 'attachments', 'in-long-1')
const longKept = readdirSync(longFolder).filter(name => !name.startsWith('.')).sort()
  .map(name => ({ bytes: Buffer.byteLength(name), ext: name.endsWith('.txt'), text: readFileSync(join(longFolder, name), 'utf8').trim() }))
const folder = join(data, 'bot', 'attachments', input.id)
const kept = Object.fromEntries(readdirSync(folder).filter(name => !name.startsWith('.')).sort().map(name => [name, readFileSync(join(folder, name), 'utf8')]))
const state = JSON.parse(readFileSync(join(data, 'bot', 'alcove-daily-host.json'), 'utf8'))
const text = JSON.stringify(state).match(/附件（已存到本机）[^"]*/)?.[0] ?? ''
clearTimeout(timeout)
child.stdin.end()
await new Promise(resolve => child.once('exit', resolve))
process.stdout.write(JSON.stringify({ folder, kept, listed: text, longKept }) + '\n')
