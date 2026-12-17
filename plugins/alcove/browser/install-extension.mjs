// Standalone CLI and MCP setup. No npm lifecycle hook or browser profile editing.
import { spawn } from 'node:child_process'
import { createHash, randomBytes } from 'node:crypto'
import { copyFileSync, existsSync, linkSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, renameSync, rmSync, unlinkSync, writeFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { dirname, isAbsolute, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { isRelay, isRequest, relayFile, requestFile, requestTTL, validPort } from './extension/request.js'

export const targets = ['auto', 'chrome', 'edge', 'chromium', 'prepare']
export const bundled = fileURLToPath(new URL('./extension/', import.meta.url))
const manifest = dir => JSON.parse(readFileSync(join(dir, 'manifest.json'), 'utf8'))
const { key, version } = manifest(bundled)
export const extensionId = createHash('sha256').update(Buffer.from(key, 'base64')).digest('hex').slice(0, 32)
  .replace(/./g, c => String.fromCharCode(97 + parseInt(c, 16)))
export const extensionVersion = version

export function dataRoot () {
  const home = homedir()
  const base = process.platform === 'darwin' ? join(home, 'Library', 'Application Support')
    : process.platform === 'win32' ? process.env.LOCALAPPDATA || join(home, 'AppData', 'Local')
      : process.env.XDG_DATA_HOME || join(home, '.local', 'share')
  if (!isAbsolute(base)) throw new Error('扩展数据目录需要绝对路径')
  return join(base, 'Alcove', 'BrowserControl')
}

function readRequest (path, validate = isRequest) {
  const stat = lstatSync(path, { throwIfNoEntry: false })
  if (!stat) return
  if (stat.isFile() && stat.size <= 512) {
    let value
    try { value = JSON.parse(readFileSync(path, 'utf8')) } catch {}
    if (validate(value)) return value
  }
  throw new Error('扩展连接文件异常，已保留原文件')
}

// Discovery contains only the loopback port. It cannot authorize a browser.
// Handle both orders: an existing install at startup and an install after startup.
function syncRelayFile (root, extension) {
  const target = join(extension, relayFile)
  const current = readRequest(target, isRelay)
  const port = readRequest(join(root, 'relay-port'), validPort)
  if (!port || port === current?.port) return
  const tmp = join(root, '.relay-' + randomBytes(12).toString('hex'))
  writeFileSync(tmp, JSON.stringify({ type: 'alcove-relay-v1', port }), { flag: 'wx', mode: 0o600 })
  try { renameSync(tmp, target) } finally { if (existsSync(tmp)) unlinkSync(tmp) }
}

// One pending approval per managed installation. Publish a complete, private
// file without replacing another conversation's request. Never write into
// the package itself, including when preparation failed.
export function offerConnection (extension, { port, token, proof, enroll = false }) {
  const root = dataRoot()
  if (process.env.ALCOVE_READ_ONLY === '1' || extension !== join(root, 'Alcove Browser') ||
      !lstatSync(root).isDirectory() || !lstatSync(extension).isDirectory() || manifest(extension).key !== key) {
    throw new Error('请先在浏览器控制插件中准备本机扩展目录')
  }
  const path = join(extension, requestFile)
  const previous = readRequest(path)
  if (previous) {
    if (previous.expires > Date.now()) throw new Error('另一个任务正在等待浏览器授权，请先结束该请求')
    unlinkSync(path)
  }
  const id = randomBytes(12).toString('base64url')
  const expires = Date.now() + (enroll ? 10000 : requestTTL)
  const request = { type: enroll ? 'alcove-enroll-v1' : 'alcove-connect-v1', id, port, token, proof, expires }
  if (!isRequest(request)) throw new Error('无法建立本机连接请求')
  const tmp = join(root, '.connect-' + id)
  writeFileSync(tmp, JSON.stringify(request), { mode: 0o600, flag: 'wx' })
  try {
    linkSync(tmp, path)
  } finally {
    unlinkSync(tmp)
  }
  return {
    expires,
    clear () {
      try {
        if (readRequest(path)?.id === id) unlinkSync(path)
      } catch {} // An expired or replaced request cannot authenticate.
    }
  }
}

// Chrome remembers the directory across upgrades. Copy the complete signed
// payload before replacing the old copy. Never remove an unrelated directory.
function syncFiles (root, extension, upgradeOnly = false) {
  if (upgradeOnly && !lstatSync(extension, { throwIfNoEntry: false })) return
  mkdirSync(root, { recursive: true, mode: 0o700 })
  if (!lstatSync(root).isDirectory()) throw new Error('扩展数据目录不能是链接')
  const files = readdirSync(bundled).sort()
  if (!files.every(f => lstatSync(join(bundled, f)).isFile())) throw new Error('扩展包中有异常文件')
  const current = lstatSync(extension, { throwIfNoEntry: false })
  if (current) {
    if (!current.isDirectory() || readdirSync(extension, { withFileTypes: true }).some(f =>
      !f.isFile() || (f.name !== requestFile && f.name !== relayFile && !files.includes(f.name)))) {
      throw new Error('扩展目录中有其他文件或链接，已保留原目录：' + extension)
    }
    readRequest(join(extension, requestFile)) // Reject unrelated data even under the reserved filename.
    const { key: previousKey, version: previous } = manifest(extension)
    if (previousKey !== key) throw new Error('目标目录属于其他扩展，已保留原目录：' + extension)
    if (typeof previous !== 'string' || !/^\d+(?:\.\d+){0,3}$/.test(previous)) throw new Error('扩展版本无效，已保留原目录')
    if (previous.localeCompare(version, 'en', { numeric: true }) > 0) throw new Error('本机扩展版本更高，请升级 Alcove 浏览器插件')
    readRequest(join(extension, relayFile), isRelay)
    if ((upgradeOnly && previous === version) ||
        files.every(f => existsSync(join(extension, f)) && readFileSync(join(extension, f)).equals(readFileSync(join(bundled, f))))) {
      syncRelayFile(root, extension)
      return 'unchanged'
    }
  }
  if (upgradeOnly && !current) return
  const stage = mkdtempSync(join(root, '.setup-'))
  const next = join(stage, 'next')
  const old = join(stage, 'previous')
  try {
    mkdirSync(next, { mode: 0o700 })
    for (const file of files) copyFileSync(join(bundled, file), join(next, file))
    syncRelayFile(root, next)
    if (current) renameSync(extension, old)
    try {
      // Carry a live invitation through an upgrade without changing its
      // identity, permissions or expiry. The owner still clears the same path.
      const request = join(old, requestFile)
      if (current && readRequest(request)?.expires > Date.now()) linkSync(request, join(next, requestFile))
      renameSync(next, extension)
    } catch (err) {
      if (current) renameSync(old, extension)
      throw err
    }
    if (current) rmSync(old, { recursive: true })
    return current ? 'updated' : 'prepared'
  } finally {
    // If rollback failed, preserve the backup for recovery.
    if (!existsSync(old)) rmSync(stage, { recursive: true, force: true })
  }
}

// Invoked by Alcove on plugin startup, even when no task uses the browser.
// Never bootstrap a new installation, launch a browser or rewrite a profile.
export function updateInstalledExtension () {
  if (process.env.ALCOVE_READ_ONLY === '1') return
  const root = dataRoot()
  return syncFiles(root, join(root, 'Alcove Browser'), true)
}

export function findBrowser (name) {
  let paths
  if (process.platform === 'darwin') {
    const apps = { chrome: ['Google Chrome'], edge: ['Microsoft Edge'], chromium: ['Chromium', 'Google Chrome for Testing'] }
    paths = ['/Applications', join(homedir(), 'Applications')].flatMap(dir =>
      apps[name].map(app => join(dir, app + '.app', 'Contents', 'MacOS', app)))
  } else if (process.platform === 'win32') {
    const dirs = [process.env.ProgramFiles, process.env['ProgramFiles(x86)'], process.env.LOCALAPPDATA]
    const file = { chrome: 'Google/Chrome/Application/chrome.exe', edge: 'Microsoft/Edge/Application/msedge.exe', chromium: 'Chromium/Application/chrome.exe' }[name]
    paths = dirs.filter(d => d && isAbsolute(d)).map(d => join(d, file))
  } else {
    paths = {
      chrome: ['/usr/bin/google-chrome-stable', '/usr/bin/google-chrome'],
      edge: ['/usr/bin/microsoft-edge-stable', '/usr/bin/microsoft-edge'],
      chromium: ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/snap/bin/chromium']
    }[name]
  }
  return paths.find(existsSync)
}

// Only Chromium / Chrome for Testing supports loading an unpacked extension
// this way. Keep its session separate from the user's everyday browser.
export function browserArgs (browser, extension) {
  if (browser === 'chromium') {
    if (extension.includes(',')) throw new Error('Chromium 的扩展路径不能包含逗号')
    return ['--user-data-dir=' + join(dirname(extension), 'Chromium'), '--load-extension=' + extension, '--no-first-run', '--no-default-browser-check']
  }
  return [browser + '://extensions/']
}

function launch (file, args) {
  return new Promise(resolve => {
    const child = spawn(file, args, { detached: true, stdio: 'ignore', shell: false })
    const timer = setTimeout(() => { child.unref(); resolve(true) }, 750)
    child.once('error', () => { clearTimeout(timer); resolve(false) })
    child.once('exit', code => { clearTimeout(timer); resolve(code === 0) })
  })
}

export function reveal (extension) {
  if (process.platform === 'darwin') return launch('/usr/bin/open', ['-R', extension])
  if (process.platform === 'win32') return launch(join(process.env.SystemRoot || 'C:\\Windows', 'explorer.exe'), ['/select,', extension])
  return launch('/usr/bin/xdg-open', [dirname(extension)])
}

// An opted-in cold start only opens the application. The extension must
// authenticate before any URL is sent, even with multiple browser profiles.
export async function startRememberedBrowser (browser) {
  if (process.env.ALCOVE_READ_ONLY === '1' || !['chrome', 'edge'].includes(browser)) return false
  const executable = findBrowser(browser)
  if (!executable) return false
  return process.platform === 'darwin'
    ? launch('/usr/bin/open', ['-a', dirname(dirname(dirname(executable)))])
    : launch(executable, [])
}

export async function installExtension (target = 'auto') {
  if (process.env.ALCOVE_READ_ONLY === '1') throw new Error('只读工作区不能安装扩展')
  if (!targets.includes(target)) throw new Error('请选择 ' + targets.join(' / '))
  const root = dataRoot()
  const extension = join(root, 'Alcove Browser')
  const files = syncFiles(root, extension)
  const result = { extension, extensionId, version, files }
  if (target === 'prepare') return result
  const browser = target === 'auto' ? ['chrome', 'edge', 'chromium'].find(findBrowser) : target
  const executable = browser && findBrowser(browser)
  if (!executable) return { ...result, browser, status: 'not_found', next: '未在常用位置找到浏览器。请在 chrome://extensions/ 或 edge://extensions/ 加载上述目录。' }
  const args = browserArgs(browser, extension)
  // An already-running macOS browser receives URLs through Launch Services.
  const launched = process.platform === 'darwin' && browser !== 'chromium'
    ? await launch('/usr/bin/open', ['-a', dirname(dirname(dirname(executable))), ...args])
    : await launch(executable, args)
  if (browser === 'chromium' && launched) {
    return { ...result, browser, status: 'launch_requested', next: '已请求在独立 Chromium 窗口加载扩展。请打开目标网页并用 Alcove 扩展配对。' }
  }
  const page = browser === 'chromium' ? 'chrome://extensions/' : args[0]
  const revealed = await reveal(extension)
  return {
    ...result, browser, page, launched, revealed, status: 'confirmation_required',
    next: '首次安装请在 ' + page + ' 开启开发者模式，点「加载已解压的扩展程序」并选择上述目录。此后随插件自动更新。'
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    if (process.argv.length > 3) throw new Error('只接受一个浏览器参数')
    const result = await installExtension(process.argv[2])
    console.log(JSON.stringify(result, null, 2))
    if (result.status === 'not_found' || result.launched === false) process.exitCode = 1
  } catch (err) {
    console.error(err.message)
    process.exitCode = 1
  }
}
