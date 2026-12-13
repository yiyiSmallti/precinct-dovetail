import { command, webURL } from './page.js'

let link
function status (tab) {
  return { connected: !!link?.ready, count: link?.pages.size || 0, shared: link?.pages.has(tab) || false }
}

function badge () {
  chrome.action.setBadgeBackgroundColor({ color: '#146852' })
  chrome.action.setBadgeText({ text: link?.ready ? String(link.pages.size) : '' })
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
  chrome.runtime.sendMessage({ kind: 'disconnected' }).catch(() => {})
}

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
  if (!link.pages.size) void stop(link)
  else badge()
}

chrome.tabs.onRemoved.addListener(removed)
chrome.debugger.onDetach.addListener(({ tabId }, reason) => {
  if (reason === 'canceled_by_user' && link?.pages.has(tabId)) void stop(link)
  else removed(tabId)
})
chrome.tabs.onUpdated.addListener((tabId, change) => {
  if (change.status === 'loading') link?.pages.get(tabId)?.refs.clear()
})

function enqueue (state, msg) {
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
    const result = await command(state, msg.name, msg.args, signal, attach)
    respond(result)
    if (result.release !== undefined) {
      const id = result.release
      state.pages.delete(id)
      if (state.active === id) state.active = state.pages.keys().next().value
      await chrome.debugger.detach({ tabId: id }).catch(() => {})
      if (result.close) await chrome.tabs.remove(id).catch(() => {})
      if (!state.pages.size) await stop(state)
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
  if (!current.active || webURL(current.url).origin !== origin) throw new Error('当前页面已改变，请重新打开扩展')
}

async function share ({ tab, origin }) {
  const state = link
  if (!state?.ready) throw new Error('连接已关闭')
  await check(tab, origin)
  if (!state.pages.has(tab)) await attach(state, tab, false)
}

async function connect ({ tab, code, origin }) {
  if (link) throw new Error('已有连接，请先停止共享')
  const match = /^(\d{4,5})-([A-Za-z0-9_-]{16})$/.exec(code)
  if (!match || Number(match[1]) > 65535) throw new Error('配对码格式不正确')
  await check(tab, origin)
  if (link) throw new Error('已有连接')
  const socket = new WebSocket('ws://127.0.0.1:' + match[1] + '/alcove')
  const state = { socket, pages: new Map(), nextRef: 1, tasks: new Map(), queue: Promise.resolve() }
  link = state
  try {
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('连接超时')), 6000)
      socket.onopen = () => socket.send(JSON.stringify({ token: match[2] }))
      socket.onclose = () => {
        clearTimeout(timer)
        void stop(state)
        reject(new Error('配对失败，请检查任务及配对码'))
      }
      socket.onmessage = event => {
        const msg = JSON.parse(event.data)
        if (msg.connected === true) {
          clearTimeout(timer)
          resolve()
        } else enqueue(state, msg)
      }
    })
    await check(tab, origin)
    await attach(state, tab, false)
    state.ready = true
    socket.send(JSON.stringify({ ready: true, version: chrome.runtime.getManifest().version }))
    state.heartbeat = setInterval(() => {
      if (socket.readyState === WebSocket.OPEN) socket.send('{}')
    }, 20000)
    badge()
  } catch (err) {
    await stop(state)
    throw err
  }
}

chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  if (sender.id !== chrome.runtime.id || sender.url !== chrome.runtime.getURL('popup.html')) return
  const actions = { connect, share, stop: () => stop(link) }
  const task = Object.hasOwn(actions, msg.kind) ? actions[msg.kind](msg) : Promise.resolve()
  task.then(() => reply(status(msg.tab)), err => reply({ ...status(msg.tab), error: err.message }))
  return true
})
