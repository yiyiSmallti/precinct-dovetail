import { command, webURL } from './page.js'
import { standby, preference, register, change, saveScope } from './remember.js'
import { watchUpdates } from './update.js'
import { isRelay, isRequest, relayFile, requestFile, requestTTL } from './request.js'

const sites = { origins: chrome.runtime.getManifest().optional_host_permissions }
const hasSites = () => chrome.permissions.contains(sites)

let link
let changing = 0
const checkUpdate = watchUpdates(() => !link && !changing)

async function localFile (file) {
  try {
    const response = await fetch(chrome.runtime.getURL(file), { cache: 'no-store' })
    if (response.ok) return await response.json()
  } catch {} // No task is waiting, or the directory is being upgraded.
}

async function pendingRequest (type = 'alcove-connect-v1') {
  const request = await localFile(requestFile)
  const now = Date.now()
  if (isRequest(request) && request.type === type && request.expires > now && request.expires <= now + requestTTL) return request
}

async function status (tab) {
  const request = !link && !preference().remembered ? await pendingRequest() : null
  return {
    ...preference(), directSetup: true, requestId: request?.id ?? null, requestExpires: request?.expires,
    version: chrome.runtime.getManifest().version, wide: link?.wide ?? preference().wide,
    connected: !!link?.ready, count: link?.pages.size || 0, shared: link?.pages.has(tab) || false
  }
}

function notify () {
  chrome.runtime.sendMessage({ kind: 'changed' }).catch(() => {})
}

function badge () {
  chrome.action.setBadgeBackgroundColor({ color: '#146852' })
  chrome.action.setBadgeText({ text: link?.ready ? (link.wide ? 'ALL' : String(link.pages.size)) : '' })
}

async function stop (state) {
  if (!state || link !== state) return
  link = undefined
  clearInterval(state.heartbeat)
  for (const task of state.tasks.values()) task.abort()
  state.socket.close()
  badge()
  await Promise.allSettled([...state.pages.keys()].map(tabId => chrome.debugger.detach({ tabId })))
  state.pages.clear()
  notify()
  void checkUpdate()
}

async function halt (action) {
  changing++
  try {
    await Promise.all([change(action), stop(link)])
    if (action === 'forget') await chrome.permissions.remove(sites).catch(() => {})
    notify()
  } finally {
    changing--
    void checkUpdate()
  }
}

// Only a user gesture in the extension can grant the wider scope. Never
// infer consent from existing host permissions or a legacy pairing.
async function enable () {
  if (!await hasSites()) throw new Error('请先允许访问所有网站')
  if (!preference().remembered && !link?.ready) throw new Error('请先连接浏览器')
  await saveScope(true)
  if (link?.ready) {
    link.wide = true
    link.socket.send(JSON.stringify({ scope: 'browser' }))
    badge()
  }
  notify()
}

async function restrict () {
  await Promise.all([saveScope(false), link?.wide && stop(link)])
  notify()
}

async function revoke () {
  await restrict()
  await chrome.permissions.remove(sites).catch(() => {})
}

chrome.permissions.onRemoved.addListener(permissions => {
  if (permissions.origins?.length) void restrict()
})

async function attach (state, tabId, created) {
  if (link !== state) throw new Error('共享已结束')
  await chrome.debugger.attach({ tabId }, '1.3')
  if (link !== state) {
    await chrome.debugger.detach({ tabId })
    throw new Error('共享已结束')
  }
  const page = { id: tabId, refs: new Map(), created }
  state.pages.set(tabId, page)
  state.active = tabId
  badge()
  return page
}

function removed (tabId) {
  if (!link?.pages.delete(tabId)) return
  if (link.active === tabId) link.active = link.pages.keys().next().value
  if (!link.pages.size && !link.wide) void stop(link)
  else badge()
}

chrome.tabs.onRemoved.addListener(removed)
chrome.debugger.onDetach.addListener(({ tabId }, reason) => {
  if (reason === 'canceled_by_user' && link?.pages.has(tabId)) void halt('pause')
  else removed(tabId)
})
chrome.tabs.onUpdated.addListener((tabId, change) => {
  if (change.status === 'loading') link?.pages.get(tabId)?.refs.clear()
})

function enqueue (state, msg) {
  if (typeof msg.parked === 'boolean') {
    state.parked = msg.parked
    return
  }
  if (msg.cancel !== undefined) {
    state.tasks.get(msg.cancel)?.abort()
    return
  }
  if (!Number.isSafeInteger(msg.id) || !state.ready) return
  const controller = new AbortController()
  state.tasks.set(msg.id, controller)
  state.queue = state.queue.then(() => handle(state, msg, controller.signal))
}

async function handle (state, msg, signal) {
  const respond = data => {
    if (link === state && state.socket.readyState === WebSocket.OPEN) state.socket.send(JSON.stringify({ id: msg.id, ...data }))
  }
  try {
    signal.throwIfAborted()
    if (state.wide && !await hasSites()) return restrict()
    const result = await command(state, msg.name, msg.args, signal, attach)
    respond(result)
    if (result.release !== undefined) {
      const id = result.release
      if (state.wide && !result.close) state.excluded.add(id)
      state.pages.delete(id)
      if (state.active === id) state.active = state.pages.keys().next().value
      await chrome.debugger.detach({ tabId: id }).catch(() => {})
      if (result.close) await chrome.tabs.remove(id).catch(() => {})
      if (!state.pages.size && !state.wide) await stop(state)
      else badge()
    }
  } catch (err) {
    respond({ error: err.message || '操作未完成，请检查网页' })
  } finally {
    state.tasks.delete(msg.id)
  }
}

async function check (tab, origin) {
  const current = await chrome.tabs.get(tab)
  if (current.incognito || !current.active || webURL(current.url).origin !== origin) throw new Error('请在普通浏览器窗口重新打开扩展')
}

async function share ({ tab, origin }) {
  const state = link
  if (!state?.ready) throw new Error('连接已关闭')
  await check(tab, origin)
  if (!state.pages.has(tab)) await attach(state, tab, false)
}

function browserName () {
  const brands = navigator.userAgentData?.brands.map(item => item.brand) || []
  return brands.includes('Microsoft Edge') ? 'edge' : brands.includes('Google Chrome') ? 'chrome' : undefined
}

// This socket only registers the browser. It never attaches a debugger,
// enumerates tabs or accepts task operations.
function enroll (port) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket('ws://127.0.0.1:' + port + '/enroll')
    let sent = false
    const timer = setTimeout(() => ws.close(), 6500)
    ws.onclose = event => {
      clearTimeout(timer)
      reject(new Error(event.code === 1008 ? '已有连接请求或扩展目录不可写，请检查后重试。' :
        '未连接到本机 Alcove。请打开客户端并启用「浏览器控制」，再点一次连接。'))
    }
    ws.onmessage = async event => {
      try {
        const message = JSON.parse(event.data)
        if (sent) {
          if (message.registration?.port !== port) throw new Error('连接确认失败，请重试')
          resolve(message.registration)
          return ws.close()
        }
        const offer = await pendingRequest('alcove-enroll-v1')
        if (!offer || offer.port !== port || offer.proof !== message.proof) throw new Error('无法确认本机 Alcove，请重试')
        if (ws.readyState !== WebSocket.OPEN || sent) return
        sent = true
        ws.send(JSON.stringify({ token: offer.token, browser: browserName() }))
      } catch (err) {
        reject(err)
        ws.close()
      }
    }
  })
}

async function pairBrowser ({ wide }) {
  if (link || changing || preference().remembered) throw new Error('已有连接，请检查当前授权')
  changing++
  try {
    const relay = await localFile(relayFile)
    if (!isRelay(relay)) throw new Error('请打开 Alcove，确认已启用「浏览器控制」，并加载插件提供的扩展文件夹。')
    if (await pendingRequest()) throw new Error('已有任务请求连接，请核对后授权。')
    if (wide && !await hasSites()) throw new Error('未授权访问所有网站')
    const registration = await enroll(relay.port)
    await register(registration, wide === true && await hasSites())
    notify()
  } finally {
    changing--
    void checkUpdate()
  }
}

// Re-read after the click (and any permission dialog). An expired, cancelled
// or superseded request must not silently approve a different task.
async function approve ({ tab, origin, remember, wide, requestId }) {
  if (changing || preference().remembered) throw new Error('请先检查已记住的浏览器连接')
  const request = await pendingRequest()
  if (!request || request.id !== requestId) throw new Error('连接请求已失效，请重新确认。')
  const { port, token, proof } = request
  return connect({ tab, origin, remember, wide, port, token, proof })
}

async function connect ({ tab, port, token, proof, origin, remember, wide = false }, automatic) {
  if (link) throw new Error('已有连接，请先停止共享')
  if (automatic) wide = preference().wide
  if (wide && !await hasSites()) {
    await saveScope(false)
    if (!automatic) throw new Error('未授权访问所有网站')
    wide = false
  }
  if (!automatic && !wide) await check(tab, origin)
  if (link) throw new Error('已有连接')
  const socket = new WebSocket('ws://127.0.0.1:' + port + '/alcove')
  const state = { socket, wide, excluded: new Set(), pages: new Map(), nextRef: 1, tasks: new Map(), queue: Promise.resolve() }
  link = state
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('连接超时')), 6000)
      socket.onopen = () => socket.send(JSON.stringify({ token }))
      socket.onclose = () => {
        clearTimeout(timer)
        void stop(state)
        reject(new Error('连接失败，请在 Alcove 中重新发起连接'))
      }
      socket.onmessage = event => {
        const msg = JSON.parse(event.data)
        if (msg.connected === true) {
          if (msg.proof !== proof) return reject(new Error('无法确认本机任务'))
          clearTimeout(timer)
          resolve()
        } else if (state.enroll && Object.hasOwn(msg, 'registration')) {
          state.enroll(msg.registration)
          state.enroll = undefined
        } else enqueue(state, msg)
      }
    })
    if (automatic) {
      if (!automatic.valid() || link !== state) throw new Error('自动连接已暂停')
    } else if (!wide) {
      await check(tab, origin)
      await attach(state, tab, false)
    }
    state.ready = true
    const enroll = !automatic && remember === true
    const registration = enroll && new Promise(resolve => {
      const timeout = setTimeout(() => resolve(null), 3000)
      state.enroll = data => { clearTimeout(timeout); resolve(data) }
    })
    const browser = browserName()
    socket.send(JSON.stringify({ ready: true, autoUpdate: true, scope: wide ? 'browser' : 'tabs', remember: enroll, browser, version: chrome.runtime.getManifest().version }))
    state.heartbeat = setInterval(() => {
      if (socket.readyState === WebSocket.OPEN) socket.send('{}')
    }, 20000)
    badge()
    if (registration) {
      const result = await registration
      if (link === state) {
        try { await register(result, state.wide) } catch (err) { return err.message }
      }
    }
    notify()
  } catch (err) {
    await stop(state)
    throw err
  }
}

const restored = standby(async ({ code, proof }, valid) => {
  // Keep the encrypted invitation format used by previously enrolled browsers.
  const match = /^(\d{4,5})-([A-Za-z0-9_-]{16})$/.exec(code)
  if (!match || Number(match[1]) < 1024 || Number(match[1]) > 65535 || !proof) return false
  if (link?.parked && !link.tasks.size) await stop(link)
  if (link || !valid()) return false
  await connect({ port: Number(match[1]), token: match[2], proof }, { valid })
  return true
}, checkUpdate, notify)

chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  if (sender.id !== chrome.runtime.id || sender.url !== chrome.runtime.getURL('popup.html')) return
  const actions = { pairBrowser, connect: approve, share, enable, revoke, stop: () => halt('pause'), resume: () => change('resume'), forget: () => halt('forget') }
  restored.then(() => Object.hasOwn(actions, msg.kind) ? actions[msg.kind](msg) : undefined)
    .catch(err => err.message)
    .then(async error => reply({ ...await status(msg.tab), error }))
  return true
})
