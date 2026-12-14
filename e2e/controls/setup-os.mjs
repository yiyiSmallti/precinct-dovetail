// Preloaded only into the settings sidecar in the test. Capture the operating
// system boundary so tests never open a window or write the user's clipboard.
import fs from 'node:fs'
import cp from 'node:child_process'
import { syncBuiltinESMExports } from 'node:module'
import { EventEmitter } from 'node:events'
import { join } from 'node:path'

const log = value => fs.appendFileSync(join(process.env.HOME, 'actions.jsonl'), JSON.stringify(value) + '\n')
const exists = fs.existsSync
fs.existsSync = path => /Google Chrome$|Microsoft Edge$|[\\/](?:chrome|msedge)\.exe$|^\/usr\/bin\/(?:google-chrome|microsoft-edge)/.test(path) || exists(path)
cp.spawn = (file, args, options) => {
  log({ file, args, shell: options.shell })
  const child = new EventEmitter()
  queueMicrotask(() => child.emit('exit', 0))
  return child
}
cp.execFileSync = (file, args, { input }) => {
  log({ file, args, copied: Buffer.isBuffer(input) ? input.toString('utf16le') : input })
}
syncBuiltinESMExports()
