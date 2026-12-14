import { randomBytes } from 'node:crypto'
import { WebSocketServer, WebSocket } from 'ws'
import { invite, remember } from '../relay.mjs'
import { extensionId, extensionVersion, installExtension, offerConnection, targets } from '../install-extension.mjs'
import { surface, runSteps, treeUpdate } from './cua.mjs'
import { serve, tool, choice, integer, string, text } from './stdio.mjs'

const ref = { ...string(32), description: '当前标签页最近一次快照里的 ref，例如 e4' }
const tab = integer(1, Number.MAX_SAFE_INTEGER)
const tools = [
  tool('browser_connect', '自动连接已记住的浏览器。首次使用时，用户在浏览器工具栏的 Alcove 扩展中点击授权即可，无需输入。scope=browser 表示可跨窗口操作普通网页，scope=tabs 仅限指定页。仅用户要求安装时传 install。', {
    install: { ...choice(...targets), description: 'auto 自动选择，chrome / edge 打开扩展页和文件夹，chromium 以独立配置加载扩展。省略或 prepare 仅同步文件。' }
  }),
  tool('browser_disconnect', '停止本次共享，保留浏览器及所有标签页。', {}),
  tool('browser_open', '需要访问网址时直接调用，会自动连接已记住的浏览器并新开任务标签页。仅在明确要求时传 newTab=false 覆盖当前共享页。', {
    url: string(8192), newTab: { type: 'boolean' }
  }, ['url']),
  tool('browser_snapshot', '读取当前页的无障碍树及元素引用。长页面按返回的 offset 继续读取。diff=true 请求增量。', { tab, offset: integer(0, 10000000), diff: { type: 'boolean' } }, [], true),
  tool('browser_screenshot', '截取共享网页可视区域。', { tab }, [], true),
  tool('browser_click', '点击快照中的元素。打开新标签时用 browser_tabs 查看。', { ref }, ['ref']),
  tool('browser_fill', '替换输入框的文字，空字符串为清空。', { ref, text: string(16000, 0) }, ['ref', 'text']),
  tool('browser_select', '按可见标签选中下拉菜单项。', { ref, label: string(512) }, ['ref', 'label']),
  tool('browser_press', '在指定元素或当前焦点按键，例如 Enter、Tab、Shift+Tab。', { ref, key: string(64) }, ['key']),
  tool('browser_scroll', '在可视区域中央滚动，单位为像素，正值向下。', { deltaY: integer(-4000, 4000) }, ['deltaY']),
  tool('browser_wait', '等待指定的可见文字出现，最长 10 秒，然后读取快照。', { text: string(512) }, ['text']),
  tool('browser_history', '后退、前进或刷新当前标签页。', { action: choice('back', 'forward', 'reload') }, ['action']),
  tool('browser_tabs', '自动连接已记住的浏览器。授权整个浏览器后列出各窗口的普通网页，包括已打开和新开的标签页。仅指定页模式列出已共享页。', {}, [], true),
  tool('browser_switch', '切换到指定标签页并读取快照。', { tab }, ['tab']),
  tool('browser_close', '关闭当前或指定的任务新建页。用户原有页面只取消共享。all=true 结束共享，保留页面。', { tab, all: { type: 'boolean' } })
]

const batch = surface('browser', Object.fromEntries(['click', 'fill', 'select', 'press', 'scroll'].map(action =>
  [action, tools.find(t => t.name === 'browser_' + action)])), { tab }, ['tab'])
tools.push(batch.entry)

const origin = 'chrome-extension://' + extensionId

// One user-approved extension connection belongs to just one Index conversation.
// The invitation and the port are ephemeral. Never put a code in a URL or log.
let link
function disconnect (state) {
  if (!state || link !== state) return
  link = undefined
  state.request?.clear()
  state.wake?.()
  clearTimeout(state.timer)
  state.pending?.reject(new Error('浏览器已断开，请重试连接'))
  for (const peer of state.server.clients) peer.terminate()
  state.server.close()
}

function expire (state, ms) {
  clearTimeout(state.timer)
  state.timer = setTimeout(() => disconnect(state), ms)
}

function status (state) {
  const updatePending = !!state.ready && !!state.version && state.version.localeCompare(extensionVersion, 'en', { numeric: true }) < 0
  return [text({
    connected: !!state.ready, pairing: !state.ready, version: state.version,
    remembered: !!state.remembered, automatic: !!state.automatic,
    scope: state.scope,
    updatePending, openExtensionOnce: updatePending && !state.autoUpdate,
    reloadRecommended: !!state.ready && !state.version
  })]
}

function awaitingApproval (state) {
  return [text({
    ...state.setup, connected: false, pairing: true,
    expiresInSeconds: Math.ceil((state.request.expires - Date.now()) / 1000),
    approval: '请在两分钟内打开浏览器工具栏里的 Alcove 扩展，选择范围并点击授权。勾选「记住此浏览器」可在以后自动连接。'
  })]
}

async function connect (session, install, signal, autoOnly = false) {
  if (link?.peer) return status(link)
  if (!install && link?.request?.expires > Date.now()) return awaitingApproval(link)
  let setup, setupError
  try {
    if (!autoOnly) setup = await installExtension(install ?? 'prepare')
  } catch (err) {
    // A read-only data directory must not prevent an existing extension pairing.
    if (install) throw err
    setupError = err
  }
  signal.throwIfAborted()
  disconnect(link)
  const server = new WebSocketServer({
    host: '127.0.0.1', port: 0, path: '/alcove', maxPayload: 12 * 1024 * 1024,
    verifyClient: ({ req }) => req.headers.origin === origin &&
      req.headers.host === '127.0.0.1:' + server.address().port
  })
  const state = { session, server, trees: new Map(), next: 0, token: randomBytes(12).toString('base64url') }
  link = state
  await new Promise((resolve, reject) => {
    server.once('listening', resolve)
    server.on('error', err => { disconnect(state); reject(err) })
  })
  expire(state, 120000)
  server.on('connection', peer => {
    peer.on('error', () => peer.terminate())
    const timer = setTimeout(() => peer.terminate(), 4000)
    peer.on('close', () => {
      clearTimeout(timer)
      if (state.peer === peer) disconnect(state)
    })
    peer.on('message', (bytes, binary) => {
      if (link !== state || binary) return peer.terminate()
      let msg
      try { msg = JSON.parse(bytes) } catch { return peer.terminate() }
      if (!state.peer) {
        if (msg?.token !== state.token || (state.request && state.request.expires <= Date.now())) return peer.terminate()
        clearTimeout(timer)
        state.request?.clear()
        state.request = undefined
        state.token = null
        state.peer = peer
        expire(state, 10000)
        return peer.send(JSON.stringify({ connected: true, proof: state.proof }))
      }
      if (peer !== state.peer) return peer.terminate()
      if (!state.ready) {
        if (msg?.ready !== true) return peer.terminate()
        state.scope = msg.scope === 'browser' ? 'browser' : 'tabs'
        state.autoUpdate = msg.autoUpdate === true
        if (typeof msg.version === 'string' && /^\d+(?:\.\d+){1,3}$/.test(msg.version)) state.version = msg.version
        if (!state.automatic && msg.remember === true) {
          let registration
          try { registration = remember(msg.browser) } catch {}
          state.remembered = !!registration
          peer.send(JSON.stringify({ registration: registration || null }))
        }
        state.ready = true
        state.wake?.()
        expire(state, 15 * 60000)
        return
      }
      if (msg?.scope === 'browser') state.scope = 'browser'
      if (!state.pending || msg?.id !== state.pending.id) return
      if (msg.error) return state.pending.reject(new Error(String(msg.error).slice(0, 512)))
      if (typeof msg.jpeg === 'string' && msg.jpeg.startsWith('/9j/')) {
        return state.pending.resolve([{ type: 'image', mimeType: 'image/jpeg', data: msg.jpeg }])
      }
      if (msg.value === undefined) return state.pending.reject(new Error('扩展返回了无效结果'))
      const { tab, url, nextOffset } = msg.value
      if (msg.value.released) state.trees.delete(msg.value.released)
      if (typeof msg.tree !== 'string') return state.pending.resolve([text(msg.value)])
      const prev = state.trees.get(tab)
      const complete = !nextOffset && !state.pending.offset
      const update = treeUpdate(state.pending.diff && complete && prev?.url === url ? prev.tree : undefined, msg.tree)
      if (complete) state.trees.set(tab, { url, tree: msg.tree })
      else state.trees.delete(tab)
      if (update.mode === 'diff') return state.pending.resolve([text({ ...msg.value, ...update })])
      state.pending.resolve([text({ ...msg.value, mode: 'full', revision: update.revision }), text(msg.tree)])
    })
  })
  const code = () => server.address().port + '-' + state.token
  if (!install && process.env.ALCOVE_READ_ONLY !== '1') {
    state.proof = randomBytes(24).toString('base64url')
    const invitation = invite(code(), state.proof, signal)
    if (invitation) {
      state.automatic = state.remembered = true
      let timer
      try {
        await new Promise(resolve => {
          state.wake = resolve
          timer = setTimeout(resolve, invitation.timeout)
          signal.addEventListener('abort', resolve, { once: true })
        })
      } finally {
        clearTimeout(timer)
        signal.removeEventListener('abort', state.wake)
        state.wake = undefined
        invitation.cancel()
      }
      if (signal.aborted || link !== state || (state.peer && !state.ready)) {
        disconnect(state)
        throw new Error('自动连接中断，请重试')
      }
      if (state.ready) return status(state)
      if (invitation.paused) {
        disconnect(state)
        const next = '自动连接已暂停，请在浏览器扩展中点击「恢复自动连接」。'
        if (autoOnly) throw new Error(next)
        return [text({ connected: false, paused: true, next })]
      }
      // Never reuse an automatic invitation for first-time approval.
      state.token = randomBytes(12).toString('base64url')
      state.automatic = state.remembered = false
    }
    state.proof = undefined
  }
  if (autoOnly) {
    disconnect(state)
    throw new Error('未能自动连接，请打开已记住的浏览器并检查扩展是否暂停。首次使用请调用 browser_connect。')
  }
  try {
    signal.throwIfAborted()
    if (setupError) throw setupError
    state.proof = randomBytes(24).toString('base64url')
    state.setup = setup
    state.request = offerConnection(setup.extension, { port: server.address().port, token: state.token, proof: state.proof })
    expire(state, state.request.expires - Date.now())
    return awaitingApproval(state)
  } catch (err) {
    disconnect(state)
    throw err
  }
}

async function execute (name, args, { session, signal }) {
  if (name === 'browser_open') {
    let url
    try { url = new URL(args.url) } catch {}
    if (!url || !['http:', 'https:'].includes(url.protocol) || url.username || url.password) throw new Error('请提供不含登录凭据的 HTTP(S) 网址')
    args.url = url.href
  }
  const mayStart = process.env.ALCOVE_READ_ONLY !== '1' &&
    ['browser_connect', 'browser_open', 'browser_tabs', 'browser_switch', 'browser_snapshot', 'browser_screenshot'].includes(name)
  if (link && link.session !== session) {
    if (!link.parked || !mayStart) throw new Error('另一个会话正在连接浏览器，请稍后重试')
    disconnect(link)
  }
  if (link?.parked) {
    link.parked = false
    link.peer.send(JSON.stringify({ parked: false }))
  }
  if (name === 'browser_connect') return connect(session, args.install, signal)
  if (!link && mayStart) await connect(session, undefined, signal, true)
  const state = link
  if (name === 'browser_disconnect' || (name === 'browser_close' && args.all)) {
    disconnect(state)
    return [text('已停止共享，原有标签页已保留')]
  }
  if (!state?.ready || state.peer.readyState !== WebSocket.OPEN) throw new Error('尚未共享网页。先调用 browser_connect，再请用户在扩展中确认。')
  state.used = true
  if (name === batch.entry.name) {
    const steps = batch.prepare(args)
    return runSteps(steps, async step => {
      const [response] = await dispatch(state, step.name, step.args, signal)
      const { effect } = JSON.parse(response.text)
      return { name: step.name, effect: effect ?? 'unverifiable' }
    }, () => dispatch(state, 'browser_snapshot', { tab: args.tab, diff: true }, signal), signal)
  }
  return dispatch(state, name, args, signal)
}

async function dispatch (state, name, args, signal) {
  signal.throwIfAborted()
  if (link !== state) throw new Error('共享已结束')
  expire(state, 15 * 60000)
  const id = ++state.next
  let timer
  function cancel () {
    if (state.peer.readyState === WebSocket.OPEN) state.peer.send(JSON.stringify({ cancel: id }))
    state.pending?.reject(new Error('调用取消或超时。请检查页面状态后再继续。'))
  }
  try {
    return await new Promise((resolve, reject) => {
      state.pending = { id, resolve, reject, diff: args.diff, offset: args.offset }
      timer = setTimeout(cancel, 20000)
      signal.addEventListener('abort', cancel, { once: true })
      state.peer.send(JSON.stringify({ id, name, args }))
    })
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', cancel)
    state.pending = undefined
  }
}

serve(tools, execute, () => disconnect(link), (session, reason) => {
  if (link?.session !== session) return
  if (reason !== 'completed') return disconnect(link)
  // A remembered conversation can continue, but a new one must start empty.
  if (link.ready && link.remembered) {
    link.parked = true
    link.peer.send(JSON.stringify({ parked: true }))
  } else if (link.used) disconnect(link)
})
