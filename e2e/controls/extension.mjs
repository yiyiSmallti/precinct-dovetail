// Test-only driver. The installed MCP package ships no automation library.
import { chromium } from 'playwright-core'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { tmpdir } from 'node:os'
import assert from 'node:assert/strict'

// Use the installer arguments and the unchanged packaged manifest. Playwright
// supplies its own user-data-dir flag and disables extensions by default.
export async function checkAutoLoad ({ extension, extensionId, version }, [profile, ...args]) {
  const data = join(dirname(extension), 'Chromium')
  assert.equal(profile, '--user-data-dir=' + data)
  assert.ok(args.includes('--load-extension=' + extension))
  const ctx = await chromium.launchPersistentContext(data, {
    executablePath: chromium.executablePath(), headless: true, chromiumSandbox: true,
    ignoreDefaultArgs: ['--disable-extensions'], args
  })
  try {
    const worker = ctx.serviceWorkers()[0] || await ctx.waitForEvent('serviceworker', { timeout: 8000 })
    assert.equal(worker.url(), 'chrome-extension://' + extensionId + '/background.js')
    assert.equal(await worker.evaluate(() => chrome.runtime.getManifest().version), version)
  } finally { await ctx.close() }
}

export async function openFixture (t, dir, url, scope = 'tabs', upgradeFrom) {
  // Use the actual disposable installation. Copying it would also copy
  // stale requests and hide the effects of cancellation and consumption.
  const file = join(dir, 'manifest.json')
  const manifest = JSON.parse(readFileSync(file))
  if (upgradeFrom) manifest.version = upgradeFrom
  assert.deepEqual(manifest.permissions, ['activeTab', 'debugger', 'storage', 'alarms'])
  assert.equal(manifest.host_permissions, undefined)
  assert.equal(manifest.web_accessible_resources, undefined)
  assert.deepEqual(manifest.optional_host_permissions, ['http://*/*', 'https://*/*'])
  // A headless browser cannot click the toolbar to issue activeTab. Grant
  // the loopback test origin to the disposable install; run the original JS.
  // A separate, temporary browser profile models the already-approved
  // permission dialog for broad scope. All test pages still use loopback.
  manifest.host_permissions = scope === 'tabs' ? ['http://127.0.0.1/*'] : manifest.optional_host_permissions
  writeFileSync(file, JSON.stringify(manifest))
  const profile = mkdtempSync(join(tmpdir(), 'alcove-profile-'))
  const launch = () => chromium.launchPersistentContext(profile, {
    executablePath: chromium.executablePath(), headless: true, chromiumSandbox: true,
    args: ['--load-extension=' + dir, '--disable-extensions-except=' + dir]
  })
  let ctx = await launch()
  t.after(async () => {
    await ctx.close()
    rmSync(profile, { recursive: true, force: true, maxRetries: 3 })
  })
  const worker = ctx.serviceWorkers()[0] || await ctx.waitForEvent('serviceworker', { timeout: 5000 })
  const tab = ctx.pages()[0]
  if (upgradeFrom) {
    // The command-line test loader alone does not model user installation.
    // Chromium requires developer mode for unpacked extensions to reload.
    await tab.goto('chrome://extensions/')
    const dev = tab.getByRole('switch', { name: /Developer mode|开发者模式/i }).first()
    if (await dev.getAttribute('aria-checked', { timeout: 8000 }) !== 'true') await dev.click({ timeout: 5000 })
    assert.equal(await dev.getAttribute('aria-checked'), 'true')
  }
  await tab.goto(url)
  const popup = await showPopup(ctx, worker)
  assert.equal(await popup.locator('#code').count(), 0)
  async function extraPage () {
    const extra = await ctx.newPage()
    await extra.goto(url + '/existing')
    return { extra, control: await showPopup(ctx, worker) }
  }
  async function restart () {
    await ctx.close()
    ctx = await launch()
    const worker = ctx.serviceWorkers()[0] || await ctx.waitForEvent('serviceworker', { timeout: 8000 })
    return { worker, popup: await showPopup(ctx, worker) }
  }
  async function otherWindow () {
    return worker.evaluate(async url => {
      const win = await chrome.windows.create({ url, focused: false })
      const [tab] = await chrome.tabs.query({ windowId: win.id })
      return tab.id
    }, url + '/another-window')
  }
  return { popup, tab, extraPage, restart, otherWindow, worker, ctx }
}

export async function pair (t, { extension, pairing, code }, url, remember = false, scope = 'tabs', upgradeFrom) {
  assert.equal(pairing, true)
  assert.equal(code, undefined)
  const fixture = await openFixture(t, extension, url, scope, upgradeFrom)
  const { popup } = fixture
  await popup.locator('#connect').waitFor({ state: 'visible', timeout: 5000 })
  assert.equal(await popup.locator('#wide').isChecked(), true)
  if (scope !== 'browser') await popup.locator('#single').check()
  assert.equal(await popup.locator('#remember').isChecked(), false)
  if (remember) await popup.locator('#remember').check()
  await popup.locator('#connect').click({ timeout: 3000 })
  await popup.waitForFunction(() => !document.querySelector('#stop').hidden ||
    (document.querySelector('#message').textContent && !document.querySelector('#connect').disabled), undefined, { timeout: 9000 })
  assert.ok(await popup.locator('#stop').isVisible(), await popup.locator('#message').textContent())
  return fixture
}

async function showPopup (ctx, worker) {
  const opened = ctx.waitForEvent('page', { timeout: 5000 })
  await worker.evaluate(async () => { await chrome.tabs.create({ url: chrome.runtime.getURL('popup.html'), active: false }) })
  const popup = await opened
  await popup.waitForLoadState()
  return popup
}
