// The popup can request enrollment, pause or revocation. It never receives
// the pairing key. No tab IDs, origins or task history survive a worker restart.
const storage = chrome.storage.local
const alarm = 'alcove-reconnect'
const bytes = value => Uint8Array.from(atob(value), c => c.charCodeAt(0))
let current, socket, retry, onInvite, onOnline, onStatus
let lastPacket

export const preference = () => ({
  remembered: !!current, paused: !!current?.paused, wide: current?.wide === true,
  online: socket?.readyState === WebSocket.OPEN
})

export async function saveScope (wide) {
  if (!current || !!current.wide === wide) return
  current = { ...current, wide }
  await storage.set({ browser: current })
}

async function receive (ws, packet) {
  if (ws !== socket || typeof packet !== 'string' || packet.length > 512 || packet === lastPacket) return
  const data = bytes(packet)
  const key = await crypto.subtle.importKey('raw', bytes(current.key), 'AES-GCM', false, ['decrypt'])
  const clear = await crypto.subtle.decrypt({ name: 'AES-GCM', iv: data.slice(0, 12) }, key, data.slice(12))
  const invitation = JSON.parse(new TextDecoder().decode(clear))
  if (ws !== socket || packet === lastPacket || current.paused || invitation.expires < Date.now()) return
  if (await onInvite(invitation, () => ws === socket && !current?.paused)) lastPacket = packet
}

function listen () {
  if (!current || current.paused || socket) return
  clearTimeout(retry)
  const ws = new WebSocket('ws://127.0.0.1:' + current.port + '/extension')
  socket = ws
  ws.onopen = () => { onOnline(); onStatus() }
  const timer = setInterval(() => {
    if (ws.readyState === WebSocket.OPEN) ws.send('{}')
  }, 20000)
  ws.onmessage = e => receive(ws, e.data).catch(() => {})
  ws.onclose = () => {
    clearInterval(timer)
    if (socket !== ws) return
    socket = undefined
    onStatus()
    retry = setTimeout(listen, 1500)
  }
}

function reset () {
  clearTimeout(retry)
  socket?.close()
  socket = undefined
  lastPacket = undefined
  if (current && !current.paused) {
    listen()
    return chrome.alarms.create(alarm, { periodInMinutes: 1 })
  }
  return chrome.alarms.clear(alarm)
}

export function standby (handler, online, status) {
  onInvite = handler
  onOnline = online
  onStatus = status
  chrome.runtime.onStartup.addListener(listen)
  chrome.alarms.onAlarm.addListener(event => { if (event.name === alarm) listen() })
  return storage.setAccessLevel({ accessLevel: 'TRUSTED_CONTEXTS' }).then(async () => {
    current = (await storage.get('browser')).browser
    await reset()
  })
}

export async function register (registration, wide) {
  if (!Number.isInteger(registration?.port) || registration.port < 1024 || registration.port > 65535 ||
      typeof registration.key !== 'string' || bytes(registration.key).length !== 32) {
    throw new Error('本次已连接。请在 Alcove 中启用浏览器控制插件后重新配对，以记住此浏览器。')
  }
  const saved = { port: registration.port, key: registration.key, wide }
  await storage.set({ browser: saved })
  current = saved
  await reset()
}

async function sync (saved, action) {
  const at = Date.now()
  const key = await crypto.subtle.importKey('raw', bytes(saved.key), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  const signature = await crypto.subtle.sign('HMAC', key, new TextEncoder().encode(action + ':' + at))
  const mac = btoa(String.fromCharCode(...new Uint8Array(signature)))
  await new Promise(resolve => {
    const ws = new WebSocket('ws://127.0.0.1:' + saved.port + '/extension')
    const timer = setTimeout(() => { ws.close(); resolve() }, 800)
    ws.onopen = () => {
      ws.send(JSON.stringify({ action, at, mac }))
      ws.close()
    }
    ws.onclose = () => { clearTimeout(timer); resolve() }
  })
}

export async function change (action) {
  if (!current) return
  const saved = current
  current = action === 'forget' ? undefined : { ...current, paused: action === 'pause' }
  const done = reset()
  if (current) await storage.set({ browser: current })
  else await storage.remove('browser')
  await Promise.all([done, sync(saved, action)])
}
