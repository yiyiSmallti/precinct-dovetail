// Run both plugins' build.sh first. No model, personal profile or actual
// desktop input is required. The browser test uses only a loopback fixture.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { once } from 'node:events'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { createServer } from 'node:http'
import { basename, join, sep } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { checkAutoLoad, openFixture, pair } from './controls/extension.mjs'

const plugins = process.env.CONTROLS_PACKAGES || fileURLToPath(new URL('../plugins/alcove/', import.meta.url))
const mod = file => import(pathToFileURL(join(plugins, 'computer-use/dist/' + file + '.mjs')))
const { desktop, tools } = await mod('desktop')
const { createCua } = await mod('client')
const { validate } = await mod('stdio')
const { openDriver } = await mod('driver')
const parse = result => JSON.parse(result.content[0].text)

function setupEnv (t) {
  const home = mkdtempSync(join(tmpdir(), 'alcove setup-'))
  t.after(() => rmSync(home, { recursive: true, force: true, maxRetries: 3 }))
  return { HOME: home, USERPROFILE: home, LOCALAPPDATA: home, XDG_DATA_HOME: home }
}

async function client (t, plugin, readOnly = false, profile) {
  const root = join(plugins, plugin)
  const manifest = JSON.parse(readFileSync(join(root, 'package.json')))
  const config = manifest.alcove.mcp[plugin]
  const script = config.args[0].replace('${package}', root)
  assert.equal(config.command, 'node')
  assert.deepEqual(manifest.alcove.profiles, ['personal'])
  assert.ok(readFileSync(join(root, 'skills', plugin, 'SKILL.md'), 'utf8').includes('name: ' + plugin))
  const child = spawn(process.execPath, [script], {
    env: { ...process.env, ...(plugin === 'browser' ? profile || setupEnv(t) : {}), ALCOVE_READ_ONLY: readOnly ? '1' : '0' },
    stdio: ['pipe', 'pipe', 'inherit']
  })
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]()
  t.after(async () => {
    if (child.exitCode !== null) return
    const exited = once(child, 'exit')
    child.stdin.end()
    const timer = setTimeout(() => child.kill('SIGKILL'), 5000)
    try { assert.equal((await exited)[0], 0) } finally { clearTimeout(timer) }
  })
  let id = 0
  function send (msg) { child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\n') }
  async function request (method, params = {}) {
    const requestId = ++id
    send({ id: requestId, method, params })
    const { value } = await lines.next()
    assert.ok(value, 'plugin exited before replying')
    const response = JSON.parse(value)
    assert.equal(response.id, requestId)
    if (response.error) throw new Error(response.error.message)
    return response.result
  }
  const init = await request('initialize', { protocolVersion: '2025-06-18', capabilities: {} })
  assert.equal(init.protocolVersion, '2025-06-18')
  assert.equal(init.serverInfo.name, manifest.name)
  send({ method: 'notifications/initialized' })
  const { tools } = await request('tools/list')
  const call = (name, args = {}, session = 'task-A') => request('tools/call', { name, arguments: args, _meta: { 'alcove/sessionId': session } })
  const ok = async (...args) => {
    const result = await call(...args)
    assert.ok(!result.isError, result.content[0].text)
    return result
  }
  const cancel = () => send({ method: 'notifications/cancelled', params: { requestId: id } })
  assert.ok(init.capabilities.experimental['alcove/turnEnded'])
  const end = (sessionId, reason) => send({ method: 'notifications/alcove/turnEnded', params: { sessionId, reason } })
  return { tools, call, ok, cancel, end }
}

test('read-only workspaces cannot call input tools even by name', async t => {
  for (const plugin of ['browser', 'computer-use']) {
    const { tools, call } = await client(t, plugin, true)
    assert.ok(tools.length > 0 && tools.every(t => t.annotations.readOnlyHint))
    if (plugin === 'computer-use') assert.deepEqual(tools.map(t => t.name), ['computer_status'])
    if (plugin === 'browser') await assert.rejects(call('browser_connect', { install: 'prepare' }), /disabled/)
    await assert.rejects(call(plugin === 'browser' ? 'browser_open' : 'computer_start'), /disabled/)
  }
})

test('control plugins ship their avatars and browser toolbar icons', () => {
  const size = (root, file) => {
    const png = readFileSync(join(root, file))
    assert.equal(png.subarray(1, 4).toString(), 'PNG')
    assert.equal(png.readUInt32BE(16), png.readUInt32BE(20))
    return png.readUInt32BE(16)
  }
  for (const name of ['browser', 'computer-use']) {
    const root = join(plugins, name)
    assert.equal(size(root, JSON.parse(readFileSync(join(root, 'package.json'))).alcove.avatar), 128)
  }
  const extension = join(plugins, 'browser', 'extension')
  const manifest = JSON.parse(readFileSync(join(extension, 'manifest.json')))
  for (const px of [16, 32, 48, 128]) assert.equal(size(extension, manifest.icons[px]), px)
  for (const px of [16, 32]) assert.equal(size(extension, manifest.action.default_icon[px]), px)
})

test('Alcove overview has four working setup buttons, no pairing or OS actions on load', { timeout: 15000 }, async t => {
  const env = { ...process.env, ...setupEnv(t), ALCOVE_READ_ONLY: '0' }
  const root = join(plugins, 'browser')
  const { name, version, alcove } = JSON.parse(readFileSync(join(root, 'package.json')))
  assert.deepEqual(alcove.capabilities, ['settings_page'])
  const fixture = new URL('./controls/setup-os.mjs', import.meta.url)
  const child = spawn(process.execPath, ['--import', fixture.href, join(root, alcove.sidecar.node)], {
    env, cwd: root, stdio: ['pipe', 'pipe', 'inherit']
  })
  t.after(() => { if (child.exitCode === null) child.kill() })
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]()
  const receive = async () => JSON.parse((await lines.next()).value)
  let id = 0
  const request = (method, params) => {
    child.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: ++id, method, params }) + '\n')
    return receive()
  }
  const click = (action, contributionId = 'extension-setup') => request('onUiAction', {
    contributionId, action, payload: { values: { path: 'untrusted', browser: 'untrusted' } }
  })
  assert.equal((await click('copy')).error.code, -32602)
  const { result } = await request('hello', { protocol: 1, grantedCaps: alcove.capabilities })
  assert.equal(result.name, name)
  assert.equal(result.version, version)
  const [page] = result.uiContributions
  assert.equal(page.type, 'settings_page')
  assert.equal(page.submit, false)
  const fields = page.sections.flatMap(row => row.fields || [])
  // Alcove links out instead of embedding a settings page with editable fields.
  assert.ok(fields.every(field => field.type === 'button'))
  assert.deepEqual(fields.map(f => f.id).sort(), ['chrome', 'copy', 'edge', 'reveal'])
  assert.equal((await click('copy', 'other')).error.code, -32602)
  assert.equal((await click('unknown')).error.code, -32602)
  const files = readdirSync(env.HOME, { recursive: true })
  assert.deepEqual(files.filter(f => !files.some(other => other.startsWith(f + sep))).map(f => basename(f)), ['relay-port'])
  for (const field of fields) {
    const update = await click(field.id)
    assert.equal(update.method, 'ui.update')
    assert.equal(update.params.id, page.id)
    assert.equal(update.params.data.sections.length, page.sections.length + 1)
    child.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: update.id, result: {} }) + '\n')
    assert.deepEqual(await receive(), { jsonrpc: '2.0', id, result: {} })
  }
  const calls = readFileSync(join(env.HOME, 'actions.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  assert.equal(calls.length, 6)
  assert.ok(!JSON.stringify(calls).includes('untrusted'))
  for (const browser of ['chrome', 'edge']) assert.ok(calls.some(c => c.args.includes(browser + '://extensions/')))
  assert.ok(calls.slice(0, -1).every(c => c.shell === false))
  const path = calls.at(-1).copied
  assert.ok(path.startsWith(env.HOME))
  assert.ok(path.endsWith('Alcove Browser'))
  assert.deepEqual(readFileSync(join(path, 'manifest.json')), readFileSync(join(root, 'extension/manifest.json')))
  const stopped = once(child, 'exit')
  assert.deepEqual((await request('shutdown')).result, {})
  assert.equal((await stopped)[0], 0)
})

test('bundled extension setup upgrades in place, preserves unrelated files and rejects launch arguments', t => {
  const env = { ...process.env, ...setupEnv(t), ALCOVE_READ_ONLY: '0' }
  const root = join(plugins, 'browser')
  const run = (...args) => spawnSync(process.execPath, [join(root, 'install-extension.mjs'), ...args], { env, encoding: 'utf8' })
  const prepare = () => {
    const result = run('prepare')
    assert.equal(result.status, 0, result.stderr)
    return JSON.parse(result.stdout)
  }
  assert.equal(run('--user-data-dir=/tmp').status, 1)
  assert.equal(run('edge', '--load-extension=other').status, 1)
  env.ALCOVE_READ_ONLY = '1'
  assert.equal(run('prepare').status, 1)
  env.ALCOVE_READ_ONLY = '0'
  const setup = prepare()
  assert.equal(setup.files, 'prepared')
  assert.ok(setup.extension.startsWith(env.HOME))
  assert.equal(setup.version, JSON.parse(readFileSync(join(root, 'package.json'))).version)
  assert.equal(prepare().files, 'unchanged')
  const file = join(setup.extension, 'manifest.json')
  const manifest = JSON.parse(readFileSync(file))
  const changeVersion = version => writeFileSync(file, JSON.stringify({ ...manifest, version }))
  changeVersion('0.1.9')
  writeFileSync(join(setup.extension, 'worker.js'), 'old')
  assert.deepEqual(prepare(), { ...setup, files: 'updated' })
  assert.deepEqual(readFileSync(join(setup.extension, 'worker.js')), readFileSync(join(root, 'extension/worker.js')))
  changeVersion('9.0.0')
  assert.equal(run('prepare').status, 1)
  assert.equal(JSON.parse(readFileSync(file)).version, '9.0.0')
  changeVersion('0.1.9')
  const extra = join(setup.extension, 'keep.txt')
  writeFileSync(extra, 'keep')
  assert.equal(run('prepare').status, 1)
  assert.equal(readFileSync(extra, 'utf8'), 'keep')
})

test('browser_connect can prepare the actual extension and load it in isolated Chromium', async t => {
  const { ok, call } = await client(t, 'browser')
  assert.equal((await call('browser_connect', { install: '--flag' })).isError, true)
  assert.equal((await call('browser_connect', { install: 'edge', executable: '/tmp/other' })).isError, true)
  const setup = parse(await ok('browser_connect', { install: 'prepare' }))
  assert.equal(setup.files, 'prepared')
  assert.equal(setup.connected, false)
  const { browserArgs } = await import(pathToFileURL(join(plugins, 'browser/install-extension.mjs')))
  for (const browser of ['chrome', 'edge']) {
    assert.deepEqual(browserArgs(browser, setup.extension), [browser + '://extensions/'])
  }
  await checkAutoLoad(setup, browserArgs('chromium', setup.extension))
  const { createCua: browserClient } = await import(pathToFileURL(join(plugins, 'browser/dist/client.mjs')))
  const cua = browserClient(call)
  await assert.rejects(cua.connect({ install: '--flag' }), /参数不符合要求/)
  const again = await cua.connect({ install: 'prepare' })
  assert.equal(again.files, 'unchanged')
  assert.equal(again.extension, setup.extension)
  assert.equal(again.pairing, true)
  assert.equal(again.code, undefined)
  assert.equal(setup.code, undefined)
})

test('unauthorized input and unknown fields never reach the desktop', async t => {
  const { ok, call } = await client(t, 'computer-use')
  assert.equal(parse(await ok('computer_status')).platform, process.platform)
  assert.equal((await call('computer_screenshot')).isError, true)
  assert.equal((await call('computer_start', { approved: true })).isError, true)
  assert.equal((await call('computer_click', { x: -1, y: 1, frame: 'abc' })).isError, true)
  assert.equal((await call('computer_key', { key: 'Run', frame: 'abc' })).isError, true)
})

test('MV3 pairing, snapshots, forms, tabs, screenshots, isolation and cancellation', { timeout: 60000 }, async t => {
  const server = createServer((req, res) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8')
    res.end(`<title>Alcove</title><input aria-label="名字">
      <select aria-label="颜色"><option>蓝</option><option>绿</option></select>
      <button onclick="document.querySelector('output').textContent = document.querySelector('input').value + document.querySelector('select').value">确认</button>
      <output></output><h1>${req.url === '/second' ? '第二页' : '第一页'}</h1>`)
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const url = 'http://127.0.0.1:' + server.address().port
  const { ok, call, cancel, end } = await client(t, 'browser')
  for (const bad of ['file:///private/test', 'javascript:0', 'data:text/plain,test', 'https://name:pass@example.invalid']) {
    assert.equal((await call('browser_open', { url: bad })).isError, true)
  }
  assert.equal((await call('browser_snapshot')).isError, true)
  const invitation = parse(await ok('browser_connect'))
  assert.equal((await call('browser_connect', {}, 'task-B')).isError, true)
  end('task-A', 'completed') // Waiting for the user's first pairing.
  const { tab, popup, extraPage } = await pair(t, invitation, url)
  const connected = parse(await ok('browser_connect', { install: 'auto' }))
  assert.equal(connected.connected, true)
  assert.equal(connected.version, invitation.version)
  assert.equal(connected.reloadRecommended, false)
  const page = await ok('browser_snapshot')
  const tree = page.content[1].text
  assert.match(tree, /第一页/)
  const ref = role => tree.split('\n').find(line => line.includes(role)).match(/ref=(\w+)/)[1]
  end('task-B', 'aborted')
  const same = parse(await ok('browser_snapshot', { diff: true }))
  assert.equal(same.mode, 'diff')
  assert.deepEqual(same.insert, [])
  const steps = [
    { action: 'fill', ref: ref('textbox'), text: '测试' },
    { action: 'select', ref: ref('combobox'), label: '绿' },
    { action: 'click', ref: ref('button') },
    { action: 'fill', ref: ref('textbox'), text: 'must not run' }
  ]
  const invalid = await call('cua_browser', { tab: same.tab, steps: [steps[0], { action: 'click', text: 'x' }] })
  assert.ok(invalid.isError)
  assert.equal(await tab.locator('input').inputValue(), '')
  const batch = parse(await ok('cua_browser', { tab: same.tab, steps }))
  assert.deepEqual(batch.outcomes.map(o => o.effect), ['confirmed', 'confirmed', 'unverifiable'])
  assert.equal(batch.remaining, 1)
  assert.equal(await tab.locator('input').inputValue(), '测试')
  assert.match((await ok('browser_wait', { text: '测试绿' })).content[1].text, /测试绿/)
  const shot = (await ok('browser_screenshot')).content[0]
  assert.equal(shot.mimeType, 'image/jpeg')
  assert.ok(shot.data.startsWith('/9j/') && shot.data.length > 1000)
  assert.equal((await call('browser_tabs', {}, 'task-B')).isError, true)
  assert.equal((await call('browser_snapshot', {}, 'task-B')).isError, true)
  const second = await ok('browser_open', { url: url + '/second', newTab: true })
  assert.match(second.content[1].text, /第二页/)
  assert.equal((await call('browser_click', { ref: ref('button') })).isError, true)
  assert.equal((await call('browser_switch', { tab: 123 })).isError, true)
  assert.equal(parse(await ok('browser_tabs')).length, 2)
  assert.match((await ok('browser_switch', { tab: parse(page).tab })).content[1].text, /测试绿/)
  const pending = call('browser_wait', { text: 'never-present' })
  cancel()
  assert.match((await pending).content[0].text, /取消/)
  const cua = createCua(call)
  const original = await cua.getTab(parse(page).tab)
  assert.match((await original.getAXState()).tree, /测试绿/)
  assert.equal((await original.getScreenshot()).mimeType, 'image/jpeg')
  assert.equal((await cua.listTabs()).length, 2)
  assert.equal((await original.setValue(ref('textbox'), 'Alcove')).outcomes[0].effect, 'confirmed')
  await ok('browser_close', { tab: parse(second).tab })
  assert.equal(parse(await ok('browser_tabs')).length, 1)
  const { extra, control } = await extraPage()
  assert.equal(parse(await ok('browser_tabs')).length, 1)
  await control.locator('#share').click({ timeout: 3000 })
  await control.locator('#share').waitFor({ state: 'hidden', timeout: 4000 })
  const shared = parse(await ok('browser_tabs'))
  assert.equal(shared.length, 2)
  const existing = shared.find(t => t.url.endsWith('/existing'))
  assert.equal(existing.created, false)
  assert.equal(parse(await ok('browser_close', { tab: existing.tab })).closed, false)
  assert.equal(extra.isClosed(), false)
  end('task-A', 'completed')
  assert.equal((await call('browser_snapshot')).isError, true)
  await popup.getByText('未连接', { exact: true }).waitFor({ state: 'visible' })
  assert.equal((await call('browser_tabs')).isError, true)
  assert.equal(tab.isClosed(), false)
})

async function startSettings (t, profile, readOnly = false) {
  const sidecar = spawn(process.execPath, [join(plugins, 'browser/settings.mjs')], {
    env: { ...process.env, ...profile, ALCOVE_READ_ONLY: readOnly ? '1' : '0' }, stdio: ['pipe', 'pipe', 'inherit']
  })
  t.after(() => sidecar.kill())
  const lines = createInterface({ input: sidecar.stdout })[Symbol.asyncIterator]()
  sidecar.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'hello', params: { protocol: 1, grantedCaps: ['settings_page'] } }) + '\n')
  assert.ok(JSON.parse((await lines.next()).value).result)
  return async () => {
    const exited = once(sidecar, 'exit')
    sidecar.stdin.end()
    assert.equal((await exited)[0], 0)
  }
}

test('startup only upgrades a previously managed, older extension', async t => {
  const profile = setupEnv(t)
  const { ok } = await client(t, 'browser', false, profile)
  const setup = parse(await ok('browser_connect'))
  const path = join(setup.extension, 'manifest.json')
  const original = JSON.parse(readFileSync(path))
  const pending = join(setup.extension, 'alcove-connect.json')
  const requestId = JSON.parse(readFileSync(pending, 'utf8')).id
  const replace = patch => writeFileSync(path, JSON.stringify({ ...original, ...patch }))
  const boot = async readOnly => {
    const stop = await startSettings(t, profile, readOnly)
    await stop()
    return JSON.parse(readFileSync(path))
  }
  replace({ version: '0.1.0' })
  assert.equal((await boot(true)).version, '0.1.0')
  assert.deepEqual(await boot(false), original)
  assert.equal(JSON.parse(readFileSync(pending, 'utf8')).id, requestId)
  await ok('browser_disconnect')
  assert.equal(existsSync(pending), false)
  replace({ version: '9.0.0' })
  assert.equal((await boot(false)).version, '9.0.0')
  replace({ version: '0.1.0', key: 'unrelated' })
  assert.equal((await boot(false)).key, 'unrelated')
  replace({ version: '0.1.0' })
  writeFileSync(join(setup.extension, 'other.txt'), 'keep')
  assert.equal((await boot(false)).version, '0.1.0')
  assert.equal(readFileSync(join(setup.extension, 'other.txt'), 'utf8'), 'keep')
})

test('plugin upgrade syncs the unpacked extension and reloads after sharing without losing pairing', { timeout: 60000 }, async t => {
  const profile = setupEnv(t)
  const stop = await startSettings(t, profile)
  const server = createServer((req, res) => res.end('<h1>Still shared</h1>'))
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const url = 'http://127.0.0.1:' + server.address().port
  const { ok } = await client(t, 'browser', false, profile)
  const setup = parse(await ok('browser_connect'))
  const { ctx, worker, tab } = await pair(t, setup, url, true, 'tabs', '0.2.3')
  assert.equal(parse(await ok('browser_connect')).remembered, true)
  await stop()
  await startSettings(t, profile)
  assert.equal(JSON.parse(readFileSync(join(setup.extension, 'manifest.json'))).version, setup.version)
  const pending = parse(await ok('browser_connect'))
  assert.equal(pending.updatePending, true)
  assert.equal(pending.openExtensionOnce, false)
  assert.equal(await worker.evaluate(() => chrome.runtime.getManifest().version), '0.2.3')
  assert.match((await ok('browser_snapshot')).content[1].text, /Still shared/)
  const [fresh] = await Promise.all([ctx.waitForEvent('serviceworker', { timeout: 12000 }), ok('browser_disconnect')])
  assert.equal(await fresh.evaluate(() => chrome.runtime.getManifest().version), setup.version)
  assert.equal(tab.url(), url + '/')
  const after = parse(await ok('browser_connect'))
  assert.equal(after.version, setup.version)
  assert.equal(after.automatic, true)
  assert.equal(after.updatePending, false)
  assert.deepEqual(parse(await ok('browser_tabs')), [])
})

test('remembered browser reconnects on demand without sharing another task’s tabs', { timeout: 45000 }, async t => {
  const profile = setupEnv(t)
  const shutdown = await startSettings(t, profile)
  const server = createServer((req, res) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8')
    res.end('<h1>' + (req.url === '/new' ? '任务新页面' : '私人页面') + '</h1>')
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const url = 'http://127.0.0.1:' + server.address().port
  const a = await client(t, 'browser', false, profile)
  const manual = parse(await a.ok('browser_connect'))
  const { tab, popup: firstPopup, restart } = await pair(t, manual, url, true)
  await firstPopup.locator('#forget').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(parse(await a.ok('browser_connect')).remembered, true)
  const original = parse(await a.ok('browser_snapshot')).tab
  a.end('task-A', 'completed')
  assert.match((await a.ok('browser_snapshot')).content[1].text, /私人页面/)
  assert.equal((await a.call('browser_open', { url }, 'task-B')).isError, true)
  a.end('task-A', 'completed')
  const auto = parse(await a.ok('browser_connect', {}, 'task-B'))
  assert.equal(auto.automatic, true)
  assert.equal(auto.code, undefined)
  assert.deepEqual(parse(await a.ok('browser_tabs', {}, 'task-B')), [])
  assert.equal((await a.call('browser_snapshot', { tab: original }, 'task-B')).isError, true)
  assert.equal((await a.call('browser_open', { url, newTab: false }, 'task-B')).isError, true)
  a.end('task-B', 'completed')
  const b = await client(t, 'browser', false, profile)
  const opened = await b.ok('browser_open', { url: url + '/new' })
  assert.match(opened.content[1].text, /任务新页面/)
  const tabs = parse(await b.ok('browser_tabs'))
  assert.equal(tabs.length, 1)
  assert.equal(tabs[0].created, true)
  assert.equal(tab.url(), url + '/')
  b.end('task-A', 'cancelled')
  assert.equal((await b.call('browser_snapshot')).isError, true)
  await shutdown()
  await startSettings(t, profile)
  const { popup, worker } = await restart()
  assert.equal(parse(await b.ok('browser_connect')).automatic, true)
  assert.deepEqual(parse(await b.ok('browser_tabs')), [])
  await popup.locator('#stop').click()
  await popup.locator('#resume').waitFor({ state: 'visible' })
  assert.equal((await b.call('browser_open', { url })).isError, true)
  assert.equal(parse(await b.ok('browser_connect')).paused, true)
  await popup.locator('#resume').click()
  await popup.locator('#resume').waitFor({ state: 'hidden' })
  assert.equal(parse(await b.ok('browser_connect')).automatic, true)
  await popup.locator('#forget').click()
  await popup.getByRole('button', { name: '连接 Alcove' }).waitFor({ state: 'visible', timeout: 5000 })
  assert.ok(await worker.evaluate(async () => !(await chrome.storage.local.get('browser')).browser))
  assert.equal(parse(await b.ok('browser_connect')).pairing, true)
  await popup.locator('#connect').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal((await b.call('browser_tabs')).isError, true)
  assert.ok(!readdirSync(profile.HOME, { recursive: true }).some(f => f.endsWith('remembered-browser.json')))
})

test('first approval stays local, cannot be stolen by another task and expires on cancellation', async t => {
  const profile = setupEnv(t)
  const a = await client(t, 'browser', false, profile)
  const b = await client(t, 'browser', false, profile)
  const setup = parse(await a.ok('browser_connect'))
  const file = join(setup.extension, 'alcove-connect.json')
  const read = () => JSON.parse(readFileSync(file, 'utf8'))
  const original = read()
  assert.equal(setup.pairing, true)
  assert.ok(setup.expiresInSeconds > 0 && setup.expiresInSeconds <= 120)
  if (process.platform !== 'win32') assert.equal(statSync(file).mode & 0o077, 0)
  for (const field of ['token', 'proof', 'id']) {
    assert.equal(JSON.stringify(setup).includes(original[field]), false)
  }
  assert.equal(parse(await a.ok('browser_connect')).pairing, true)
  assert.equal((await b.call('browser_connect')).isError, true)
  assert.equal(read().id, original.id)
  assert.equal((await a.call('browser_tabs')).isError, true)
  a.end('task-A', 'cancelled')
  await a.ok('browser_disconnect')
  assert.equal(existsSync(file), false)
  writeFileSync(file, JSON.stringify({ ...original, expires: Date.now() - 1 }), { mode: 0o600 })
  await b.ok('browser_connect')
  assert.notEqual(read().id, original.id)
  await b.ok('browser_disconnect')
  assert.equal(existsSync(file), false)
  writeFileSync(file, 'other data')
  assert.equal((await a.call('browser_connect')).isError, true)
  assert.equal(readFileSync(file, 'utf8'), 'other data')
})

test('popup discovers requests but does not approve a replacement or an expired request', { timeout: 20000 }, async t => {
  const server = createServer((req, res) => res.end('<h1>Approval</h1>'))
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const { ok, call } = await client(t, 'browser')
  const setup = parse(await ok('browser_connect'))
  const file = join(setup.extension, 'alcove-connect.json')
  const { popup } = await openFixture(t, setup.extension, 'http://127.0.0.1:' + server.address().port)
  const button = popup.locator('#connect')
  await button.waitFor({ state: 'visible', timeout: 5000 })
  await popup.locator('#single').check()
  await ok('browser_disconnect')
  await ok('browser_connect')
  await button.click()
  await popup.getByText(/连接请求已失效/).waitFor({ state: 'visible', timeout: 4000 })
  assert.equal((await call('browser_tabs')).isError, true)
  const request = JSON.parse(readFileSync(file, 'utf8'))
  const status = await popup.evaluate(() => chrome.runtime.sendMessage({ kind: 'status' }))
  assert.equal(status.requestId, request.id)
  assert.equal(status.token, undefined)
  assert.equal(status.proof, undefined)
  writeFileSync(file, JSON.stringify({ ...request, expires: Date.now() - 1 }))
  await button.click()
  await popup.getByRole('button', { name: '连接 Alcove' }).waitFor({ state: 'visible', timeout: 4000 })
  assert.equal((await call('browser_tabs')).isError, true)
  await ok('browser_disconnect')
  await ok('browser_connect')
  await button.waitFor({ state: 'visible', timeout: 5000 })
  await popup.locator('#single').check()
  await button.click()
  await popup.locator('#stop').waitFor({ state: 'visible', timeout: 4000 })
  assert.equal(existsSync(file), false)
  assert.equal(parse(await ok('browser_connect')).scope, 'tabs')
  assert.match((await ok('browser_snapshot')).content[1].text, /Approval/)
})

function prepareBrowser (profile) {
  const result = spawnSync(process.execPath, [join(plugins, 'browser/install-extension.mjs'), 'prepare'], {
    env: { ...process.env, ...profile, ALCOVE_READ_ONLY: '0' }, encoding: 'utf8'
  })
  assert.equal(result.status, 0, result.stderr)
  return JSON.parse(result.stdout).extension
}

test('toolbar connects before any task and the first browser call automatically uses the saved scope', { timeout: 30000 }, async t => {
  const profile = setupEnv(t)
  const stop = await startSettings(t, profile)
  const extension = prepareBrowser(profile)
  const record = join(extension, '..', 'remembered-browser.json')
  const pending = join(extension, 'alcove-connect.json')
  const server = createServer((req, res) => res.end('<title>Ready</title><h1>Direct connection</h1>'))
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const url = 'http://127.0.0.1:' + server.address().port
  const { popup, restart } = await openFixture(t, extension, url, 'browser')
  const button = popup.getByRole('button', { name: '连接 Alcove' })
  await button.waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(await popup.locator('#connect').isVisible(), false)
  assert.equal(existsSync(pending), false)
  assert.equal(existsSync(record), false)
  assert.equal(await popup.getByRole('textbox').count(), 0)
  await button.click()
  await popup.getByText('已连接', { exact: true }).waitFor({ state: 'visible', timeout: 5000 })
  const status = await popup.evaluate(() => chrome.runtime.sendMessage({ kind: 'status' }))
  assert.equal(status.remembered, true)
  assert.equal(status.wide, true)
  assert.equal(status.connected, false)
  assert.equal(status.count, 0)
  assert.equal(status.key, undefined)
  assert.equal(existsSync(record), true)
  assert.equal(existsSync(pending), false)
  // No MCP exists until this point.
  const { ok } = await client(t, 'browser', false, profile)
  const tabs = parse(await ok('browser_tabs'))
  assert.equal(tabs.length, 1)
  assert.match((await ok('browser_snapshot', { tab: tabs[0].tab })).content[1].text, /Direct connection/)
  assert.equal(parse(await ok('browser_connect')).automatic, true)
  await ok('browser_disconnect')
  await stop()
  await startSettings(t, profile)
  const next = await restart()
  await next.popup.locator('#forget').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(parse(await ok('browser_connect')).scope, 'browser')
  await next.popup.locator('#forget').click()
  await next.popup.locator('#pair').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(existsSync(record), false)
})

test('toolbar retries when Alcove starts and supports selected tabs without sharing the current page', { timeout: 25000 }, async t => {
  const profile = setupEnv(t)
  const extension = prepareBrowser(profile)
  const server = createServer((req, res) => res.end('<h1>Share only after approval</h1>'))
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const { popup } = await openFixture(t, extension, 'http://127.0.0.1:' + server.address().port)
  const button = popup.locator('#pair')
  await popup.locator('#single').check({ timeout: 5000 })
  await button.click()
  await popup.locator('#message').getByText(/请打开 Alcove/).waitFor({ state: 'visible', timeout: 4000 })
  assert.equal(existsSync(join(extension, '..', 'remembered-browser.json')), false)
  const stop = await startSettings(t, profile)
  await button.click()
  await popup.locator('#forget').waitFor({ state: 'visible', timeout: 5000 })
  const { ok } = await client(t, 'browser', false, profile)
  assert.deepEqual(parse(await ok('browser_tabs')), [])
  await popup.locator('#share').click({ timeout: 4000 })
  await popup.getByText('已共享 1 页。', { exact: true }).waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(parse(await ok('browser_tabs')).length, 1)
  await popup.locator('#forget').click()
  await button.waitFor({ state: 'visible', timeout: 4000 })
  await stop()
  await button.click()
  await popup.getByText(/未连接到本机 Alcove/).waitFor({ state: 'visible', timeout: 4000 })
  assert.equal(existsSync(join(extension, '..', 'remembered-browser.json')), false)
})

test('browser-wide grant covers existing and new web tabs across windows, survives reconnect and can be revoked', { timeout: 45000 }, async t => {
  const profile = setupEnv(t)
  await startSettings(t, profile)
  const server = createServer((req, res) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8')
    res.end('<title>Test page</title><h1>' + req.url + '</h1><input aria-label="Test input">')
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const url = 'http://127.0.0.1:' + server.address().port
  const { ok, end, call } = await client(t, 'browser', false, profile)
  const manual = parse(await ok('browser_connect'))
  const { tab, extraPage, restart, otherWindow, worker, popup: control } = await pair(t, manual, url, true, 'browser')
  assert.equal(parse(await ok('browser_connect')).scope, 'browser')
  const { extra } = await extraPage()
  const other = await otherWindow()
  await worker.evaluate(async id => {
    for (let retry = 0; retry < 100; retry++) {
      const tab = await chrome.tabs.get(id)
      if (tab.status === 'complete' && tab.url?.endsWith('/another-window')) return
      await new Promise(resolve => setTimeout(resolve, 50))
    }
    throw new Error('second window did not load')
  }, other)
  const tabs = parse(await ok('browser_tabs'))
  assert.equal(tabs.length, 3)
  assert.equal(new Set(tabs.map(t => t.window)).size, 2)
  assert.ok(tabs.every(t => t.url.startsWith(url) && !t.created && t.title === 'Test page'))
  // Playwright attaches its own debugger to each page. Ask the extension
  // itself how many pages it controls, independent of the test runner.
  const attached = () => control.evaluate(async () => (await chrome.runtime.sendMessage({ kind: 'status' })).count)
  assert.equal(await attached(), 0)
  const existing = tabs.find(t => t.url.endsWith('/existing')).tab
  assert.match((await ok('browser_switch', { tab: other })).content[1].text, /another-window/)
  assert.match((await ok('browser_snapshot', { tab: existing })).content[1].text, /existing/)
  assert.equal(await attached(), 2)
  assert.equal(parse(await ok('browser_close', { tab: existing })).closed, false)
  assert.equal(extra.isClosed(), false)
  assert.equal(parse(await ok('browser_tabs')).length, 2)
  end('task-A', 'completed')
  const fresh = parse(await ok('browser_tabs', {}, 'task-B'))
  assert.equal(fresh.length, 3)
  assert.match((await ok('browser_snapshot', { tab: existing }, 'task-B')).content[1].text, /existing/)
  assert.equal(tab.isClosed(), false)
  await ok('browser_disconnect', {}, 'task-B')
  const { popup } = await restart()
  await popup.locator('#revoke').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(parse(await ok('browser_connect')).scope, 'browser')
  await popup.locator('#revoke').click()
  await popup.locator('#enable').waitFor({ state: 'visible' })
  assert.equal(parse(await ok('browser_connect')).scope, 'tabs')
  assert.deepEqual(parse(await ok('browser_tabs')), [])
  assert.equal((await call('browser_switch', { tab: existing })).isError, true)
  await popup.locator('#enable').click()
  await popup.locator('#revoke').waitFor({ state: 'visible' })
  assert.equal(parse(await ok('browser_connect')).scope, 'browser')
})

test('Cua desktop binds the grant, tokens, diffs and image coordinates to one window', async t => {
  let now = 1
  let approved = false
  let stopped = 0
  let snapshot = 0
  const requests = []
  const runtime = desktop(async () => ({ approved, pid: 101 }), (_, onExit) => ({
    async start () {},
    close () { ++stopped; onExit() },
    async call (name, args) {
      if (name === 'list_windows') return { data: { windows: [{ pid: 101, window_id: 4, title: 'one' },
        { pid: 101, window_id: 5, title: 'two' }, { pid: 77, window_id: 6, title: 'foreign' }] } }
      if (name === 'get_window_state') {
        const id = 's' + (++snapshot)
        return { data: { ...args, snapshot_id: id, capture_id: 'capture-' + snapshot, ui_tree_revision: snapshot,
          screenshot_width: 640, screenshot_height: 360,
          tree_markdown: '[0] ' + 'unchanged '.repeat(20) + '\n[1] Field ' + snapshot,
          elements: [{ element_token: id + ':1' }] },
        images: args.include_screenshot ? [{ mimeType: 'image/jpeg', data: '/9j/' }] : [] }
      }
      requests.push({ name, args })
      return { data: {}, effect: name === 'click' ? 'unverifiable' : 'confirmed' }
    }
  }), () => now)
  t.after(runtime.close)
  const call = async (name, args = {}, session = 'a') => {
    validate(tools.find(t => t.name === name).inputSchema, args)
    const content = await runtime.execute(name, args, { session, signal: new AbortController().signal })
    if (name === 'computer_stop') return { content }
    return { ...JSON.parse(content[0].text), content }
  }
  const start = () => call('computer_start', { app: 'test' })
  await assert.rejects(start(), /未同意/)
  approved = true
  assert.equal((await start()).windows.length, 2)
  await assert.rejects(call('computer_snapshot', { window: 6 }), /授权窗口/)
  await assert.rejects(call('computer_snapshot', { window: 4 }, 'b'), /另一个会话/)
  const a = await call('computer_snapshot', { window: 4 })
  assert.equal(a.mode, 'full')
  await assert.rejects(call('computer_click', { frame: a.frame, x: 10, y: 20 }), /范围/)
  const b = await call('computer_screenshot', { window: 5 })
  assert.equal(b.mode, 'full')
  assert.equal(b.content[1].mimeType, 'image/jpeg')
  await assert.rejects(call('computer_click', { frame: a.frame, ref: 'e1' }), /失效/)
  await assert.rejects(call('computer_click', { frame: b.frame, x: 640, y: 0 }), /范围/)
  const result = await call('computer_click', { frame: b.frame, x: 639, y: 35 })
  assert.equal(requests[0].args.capture_id, 'capture-2')
  assert.deepEqual(requests[0].args.target, { kind: 'window', pid: 101, window_id: 5 })
  assert.equal(requests[0].args.delivery_mode, 'background')
  assert.equal(requests[0].args.x, 639)
  await assert.rejects(call('computer_click', { frame: b.frame, ref: 'e1' }), /失效/)
  const c = JSON.parse(result.content[1].text)
  assert.equal(c.mode, 'diff')
  assert.deepEqual(c.insert, ['[1] Field 3'])
  const steps = [{ action: 'fill', ref: 'e1', text: 'Alcove 你好' }, { action: 'click', ref: 'e1' }, { action: 'press', key: 'Enter' }]
  await assert.rejects(call('cua_computer', { frame: c.frame, steps: [...steps, { action: 'click', ref: 'e9' }] }), /ref/)
  assert.equal(requests.length, 1)
  const batch = await call('cua_computer', { frame: c.frame, steps })
  assert.equal(batch.remaining, 1)
  assert.deepEqual(requests.map(r => r.name), ['click', 'set_value', 'click'])
  assert.equal(requests[1].args.element_token, 's3:1')
  assert.equal(requests[1].args.window_id, 5)
  assert.equal(requests[2].args.ui_tree_revision, 3)
  now += 60001
  await assert.rejects(call('computer_key', { frame: JSON.parse(batch.content[1].text).frame, key: 'Tab' }), /失效/)
  runtime.endTurn('b')
  assert.equal(stopped, 0)
  runtime.endTurn('a')
  assert.equal(stopped, 1)
  await start()
  now += 300001
  await assert.rejects(call('computer_snapshot', { window: 4 }), /授权/)
  assert.equal(stopped, 2)
  const cua = createCua(call)
  const app = await cua.getApp('test')
  const view = app.getWindow(5)
  const base = await view.getAXState()
  assert.match(base.tree, /Field/)
  const next = await view.setValue('e1', 'ok')
  assert.equal(next.mode, 'diff')
  assert.match(next.tree, new RegExp('Field ' + snapshot))
  await app.stop()
  await assert.rejects(view.getAXState(), /授权已更换/)
})

test('bundled Cua driver enforces app and tool restrictions without reading user windows', async () => {
  const fixture = { pid: 2147483640, ...(process.platform === 'darwin'
    ? { bundle_id: 'com.example.AlcoveFixture' } : { executable: process.execPath }) }
  const signal = AbortSignal.timeout(15000)
  const worker = openDriver(fixture, () => {})
  try {
    const info = await worker.start(signal)
    assert.equal(info.version, '0.73.7')
    await assert.rejects(worker.call('list_apps', {}, signal), /越过授权/)
    await assert.rejects(worker.call('list_windows', { pid: 1 }, signal), /越过授权/)
    await assert.rejects(worker.call('get_window_state', { pid: fixture.pid, window_id: 5 }, signal), /outside|refused|denied|not_found|not found/i)
  } finally { worker.close() }
})

test('native worker terminates on interruption, without asking for desktop access', async () => {
  let closed = false
  const worker = openDriver({ bundle_id: 'com.example.AlcoveFixture', executable: process.execPath, pid: 42 }, () => { closed = true })
  const controller = new AbortController()
  const task = worker.start(controller.signal)
  controller.abort()
  await assert.rejects(task)
  assert.equal(closed, true)
})
