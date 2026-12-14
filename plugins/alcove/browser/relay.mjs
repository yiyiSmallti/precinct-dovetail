// A local rendezvous for the desktop sidecar, extension and short-lived MCPs.
// Only sealed, single-use invitations travel through it. Task traffic uses
// its own socket, and the relay has no browser commands or tab information.
import { createCipheriv, createHmac, randomBytes, timingSafeEqual } from 'node:crypto'
import { lstatSync, mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { WebSocket, WebSocketServer } from 'ws'
import { dataRoot, extensionId, startRememberedBrowser } from './install-extension.mjs'

const host = '127.0.0.1'
const origin = 'chrome-extension://' + extensionId
const record = 'remembered-browser.json'
const file = name => join(dataRoot(), name)

function read (name) {
  try {
    if (lstatSync(file(name)).isFile()) return JSON.parse(readFileSync(file(name), 'utf8'))
  } catch {}
}

function write (name, value) {
  const tmp = file('.pair-' + randomBytes(12).toString('hex'))
  writeFileSync(tmp, JSON.stringify(value), { flag: 'wx', mode: 0o600 })
  renameSync(tmp, file(name))
}

function portNumber () {
  const port = read('relay-port')
  return Number.isInteger(port) && port >= 1024 && port <= 65535 ? port : 0
}

// The extension remains authoritative when Alcove is offline. Mirror the
// preference when online so a paused browser won't be launched by a task.
function preference (data) {
  const { action, at, mac } = JSON.parse(data)
  const saved = read(record)
  if (!saved || !['pause', 'resume', 'forget'].includes(action) || !Number.isSafeInteger(at) ||
      at <= (saved.at || 0) || Math.abs(Date.now() - at) > 10000) return
  const signature = createHmac('sha256', Buffer.from(saved.key, 'base64')).update(action + ':' + at).digest()
  if (!timingSafeEqual(signature, Buffer.from(mac, 'base64'))) return
  if (action === 'forget') unlinkSync(file(record))
  else write(record, { ...saved, paused: action === 'pause', at })
}

export async function startRelay () {
  if (process.env.ALCOVE_READ_ONLY === '1') return
  mkdirSync(dataRoot(), { recursive: true, mode: 0o700 })
  if (!lstatSync(dataRoot()).isDirectory()) return
  const port = portNumber()
  const extensions = new Set()
  const server = new WebSocketServer({
    host, port, maxPayload: 1024,
    verifyClient: ({ req }) => req.headers.host === host + ':' + server.address().port &&
      ((req.url === '/extension' && req.headers.origin === origin) ||
       (req.url === '/request' && !req.headers.origin))
  })
  const close = () => {
    for (const peer of server.clients) peer.terminate()
    server.close()
  }
  server.on('connection', (peer, req) => {
    peer.on('error', () => peer.terminate())
    if (req.url === '/extension') {
      extensions.add(peer)
      peer.on('message', data => {
        if (data.length > 2) {
          try { preference(data) } catch {}
        }
      })
      peer.on('close', () => extensions.delete(peer))
    } else {
      const timer = setTimeout(() => peer.terminate(), 10000)
      peer.on('close', () => clearTimeout(timer))
      peer.on('message', (data, binary) => {
        if (binary || data.length > 512) return peer.terminate()
        for (const ext of extensions) {
          if (ext.readyState === WebSocket.OPEN && ext.bufferedAmount < 4096) ext.send(data.toString())
        }
      })
    }
  })
  await new Promise((resolve, reject) => {
    server.once('listening', resolve)
    server.on('error', reject)
  })
  try {
    if (!port) write('relay-port', server.address().port)
    return close
  } catch (err) {
    close()
    throw err
  }
}

// Called only from the already paired extension's explicit opt-in.
export function remember (browser) {
  const port = portNumber()
  if (!port || process.env.ALCOVE_READ_ONLY === '1') return
  const key = randomBytes(32).toString('base64')
  write(record, { key, browser: ['edge', 'chrome'].includes(browser) ? browser : undefined })
  return { port, key }
}

export function invite (code, proof, signal) {
  const port = portNumber()
  const { key, browser, paused } = read(record) || {}
  if (!port || typeof key !== 'string' || Buffer.from(key, 'base64').length !== 32) return
  const nonce = randomBytes(12)
  const cipher = createCipheriv('aes-256-gcm', Buffer.from(key, 'base64'), nonce)
  const cold = !!browser && !paused
  const timeout = cold ? 8500 : paused ? 600 : 3500
  const payload = JSON.stringify({ code, proof, expires: Date.now() + timeout })
  const packet = Buffer.concat([nonce, cipher.update(payload), cipher.final(), cipher.getAuthTag()]).toString('base64')
  const socket = new WebSocket('ws://' + host + ':' + port + '/request', { maxPayload: 1024, handshakeTimeout: 1000 })
  let interval, launch
  const send = () => { if (socket.readyState === WebSocket.OPEN) socket.send(packet) }
  socket.on('open', () => {
    send()
    interval = setInterval(send, 300)
    if (cold) launch = setTimeout(() => {
      const saved = read(record)
      if (!signal.aborted && saved?.key === key && !saved.paused) void startRememberedBrowser(browser).catch(() => {})
    }, 1800)
  })
  socket.on('error', () => socket.terminate())
  const clear = () => { clearTimeout(launch); clearInterval(interval) }
  socket.on('close', clear)
  const stop = () => { clear(); socket.terminate() }
  signal.addEventListener('abort', stop, { once: true })
  function cancel () {
    signal.removeEventListener('abort', stop)
    stop()
  }
  return { cancel, timeout, paused }
}
