// Opt-in integration test, run on a Mac with a graphical session. Only bind
// the exact child we launch here. Never inspect an existing user's app.
import { spawn, execFileSync } from 'node:child_process'
import { once } from 'node:events'
import { setTimeout as wait } from 'node:timers/promises'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { fileURLToPath, pathToFileURL } from 'node:url'
import assert from 'node:assert/strict'
import { test } from 'node:test'

test('macOS Cua pinned window, AX input, app callback, incremental read and JPEG', {
  skip: process.platform !== 'darwin', timeout: 60000
}, async t => {
  const plugins = process.env.CONTROLS_PACKAGES || fileURLToPath(new URL('../../plugins/alcove/', import.meta.url))
  const mod = file => import(pathToFileURL(join(plugins, 'computer-use/dist/' + file + '.mjs')))
  const { openDriver } = await mod('driver')
  const { desktop } = await mod('desktop')
  const { createCua } = await mod('client')
  const dir = mkdtempSync(join(tmpdir(), 'alcove-window-'))
  const bundle = join(dir, 'AlcoveFixture.app')
  const bin = join(bundle, 'Contents/MacOS/AlcoveFixture')
  mkdirSync(join(bundle, 'Contents/MacOS'), { recursive: true })
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(bundle, 'Contents/Info.plist'), `<?xml version="1.0" encoding="UTF-8"?>
    <plist version="1.0"><dict>
    <key>CFBundleName</key><string>AlcoveFixture</string>
    <key>CFBundleExecutable</key><string>AlcoveFixture</string>
    <key>CFBundleIdentifier</key><string>com.example.AlcoveFixture</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    </dict></plist>`)
  execFileSync('swiftc', ['-module-cache-path', join(dir, 'cache'),
    fileURLToPath(new URL('Fixture.swift', import.meta.url)), '-o', bin])
  execFileSync('codesign', ['--force', '--sign', '-', bundle])
  const view = spawn(bin, [], { stdio: ['ignore', 'pipe', 'inherit'] })
  const signal = AbortSignal.timeout(15000)
  t.after(() => view.kill('SIGKILL'))
  assert.match(String((await once(view.stdout, 'data', { signal }))[0]), /ready/)
  await wait(500)
  const runtime = desktop(async () => ({
    approved: view.exitCode === null, pid: view.pid, bundle_id: 'com.example.AlcoveFixture'
  }), openDriver)
  t.after(runtime.close)
  const cua = createCua(async (name, args) => ({
    content: await runtime.execute(name, args, { session: 'fixture', signal })
  }))
  const app = await cua.getApp('AlcoveFixture')
  const window = app.getWindow(app.windows.find(w => w.title === 'Alcove Test Fixture').window)
  const { tree } = await window.getAXState()
  const field = tree.match(/\[(\d+)\] AXTextField/)
  const checkbox = tree.match(/\[(\d+)\] AXCheckBox/)
  const checked = once(view.stdout, 'data', { signal })
  const result = await window.batch([
    { action: 'fill', ref: 'e' + field[1], text: 'Only AlcoveFixture' },
    { action: 'click', ref: 'e' + checkbox[1] }
  ])
  assert.equal(result.remaining, 0)
  assert.equal(result.outcomes[0].effect, 'confirmed')
  assert.equal(result.mode, 'diff')
  assert.match(result.tree, /Only AlcoveFixture/)
  assert.match(String((await checked)[0]), /checked/)
  const image = await window.getScreenshot()
  assert.equal(image.mimeType, 'image/jpeg')
  assert.ok(image.data.startsWith('/9j/'))
  await app.stop()
})
