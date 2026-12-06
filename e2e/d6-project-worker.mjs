// Scripted worker process: produces a workspace change, reports it, then rewrites it on real stdin follow-up.
import { writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const [directory, prompt] = process.argv.slice(2)
const work = JSON.parse(prompt)
const kind = work.deliverable
const name = `${kind}.txt`
const deliverable = kind === 'file' ? { kind, paths: [name] } : { kind, repo: 'team/repo', branch: 'issue-code', pr: 17 }
let turn = 0
const ready = text => {
  writeFileSync(join(directory, name), text)
  console.log(JSON.stringify({ id: `d6-worker-${++turn}`, kind: 'report', state: 'ready', final: true, text, deliverable }))
}
ready('Initial work')
for await (const line of createInterface({ input: process.stdin })) ready(JSON.parse(JSON.parse(line).text).text)
