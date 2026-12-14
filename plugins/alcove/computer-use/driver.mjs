import { spawn } from 'node:child_process'
import { mkdtempSync, writeFileSync, rmSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'

const operations = ['list_windows', 'get_window_state', 'click', 'set_value', 'type_text',
  'press_key', 'hotkey', 'scroll', 'move_cursor', 'drag']
const platform = process.platform === 'darwin' ? 'darwin' : process.platform + '-' + process.arch
const program = fileURLToPath(new URL('./cua/' + platform + '/cua-driver' +
  (process.platform === 'win32' ? '.exe' : ''), import.meta.url))
export const supported = existsSync(program)

// Each user-approved app gets its own private stdio transport. The process
// and the bounded manifest have the same lifetime as the enclosing grant.
export function openDriver ({ pid, bundle_id, executable }, onExit) {
  if (!supported) throw new Error('插件未包含当前平台的 Cua Driver')
  const app = process.platform === 'darwin' ? { bundle_id } : { executable }
  if (!(process.platform === 'darwin' ? bundle_id : executable)) throw new Error('缺少应用身份')
  const dir = mkdtempSync(join(tmpdir(), 'alcove-cua-'))
  const path = join(dir, 'session.yaml')
  let child
  try {
    writeFileSync(path, JSON.stringify({
      version: 3, expires_after: '5m', idle_timeout: '5m',
      allow: { tools: operations }, resources: { apps: [{ ...app, windows: 'all' }] }
    }), { mode: 0o600 })
    const env = Object.fromEntries(Object.entries(process.env).filter(([k]) =>
      !/^(CUA_|ALCOVE_|NODE_)/i.test(k)))
    child = spawn(program, ['mcp', '--direct'], {
      windowsHide: true, stdio: ['pipe', 'pipe', 'ignore'],
      env: {
        ...env, DO_NOT_TRACK: '1', CUA_DRIVER_PERMISSION_MODE: 'bounded',
        CUA_DRIVER_CAPABILITY_MANIFEST_FILE: path, CUA_DRIVER_CAPABILITY_MANIFEST_APPROVED: '1'
      }
    })
  } catch (err) {
    rmSync(dir, { recursive: true, force: true })
    throw err
  }
  let pending
  let sequence = 0
  let closed = false
  function close () {
    if (closed) return
    closed = true
    pending?.reject(new Error('Cua 驱动已停止或超时，请重新授权并检查窗口状态'))
    if (pending) child.kill('SIGKILL')
    else {
      child.stdin.end()
      const timer = setTimeout(() => child.kill('SIGKILL'), 1200)
      timer.unref()
      child.once('exit', () => clearTimeout(timer))
    }
    rmSync(dir, { recursive: true, force: true, maxRetries: 2 })
    onExit()
  }
  child.once('exit', close)
  child.once('error', close)
  child.stdin.on('error', close)
  child.stdout.on('error', close)
  createInterface({ input: child.stdout }).on('line', line => {
    let msg
    try { msg = JSON.parse(line) } catch { return close() }
    if (!pending || msg.id !== pending.id) return
    if (msg.error) pending.reject(new Error(msg.error.message))
    else pending.resolve(msg.result)
  })
  function send (frame) {
    child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n')
  }
  async function request (method, params, signal) {
    signal.throwIfAborted()
    if (closed || pending) throw new Error('Cua 驱动不可用')
    const timeout = setTimeout(close, 20000)
    signal.addEventListener('abort', close, { once: true })
    try {
      const id = ++sequence
      return await new Promise((resolve, reject) => {
        pending = { id, resolve, reject }
        send({ id, method, params })
      })
    } finally {
      clearTimeout(timeout)
      signal.removeEventListener('abort', close)
      pending = undefined
    }
  }
  async function start (signal) {
    const result = await request('initialize', {
      protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'alcove', version: '0.2.1' }
    }, signal)
    if (result?.serverInfo?.name !== 'cua-driver' || !result.capabilities?.tools) throw new Error('Cua 驱动初始化失败')
    send({ method: 'notifications/initialized', params: {} })
    return result.serverInfo
  }
  async function call (name, args, signal) {
    const target = args.target ?? args
    if (!operations.includes(name) || target.pid !== pid || (args.target && target.kind !== 'window')) {
      throw new Error('越过授权应用范围')
    }
    const result = await request('tools/call', { name, arguments: args }, signal)
    const data = result.structuredContent ?? {}
    if (result.isError) {
      const reason = result.content?.find(block => block.type === 'text')?.text
      const error = new Error((reason || data.refusal?.code || 'Cua 操作被拒绝').slice(0, 500))
      if (data.refusal) error.effect = 'refused'
      throw error
    }
    const images = result.content?.filter(block => block.type === 'image') ?? []
    return { data, images, effect: data.action?.effect ?? data.effect }
  }
  return { start, call, close }
}
