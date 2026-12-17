// Shared by the two standalone packages. The build copies this file next to
// the server so neither plugin depends on a sibling checkout at runtime.
import { readFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

export const string = (maxLength, minLength = 1) => ({ type: 'string', minLength, maxLength })
export const integer = (minimum, maximum) => ({ type: 'integer', minimum, maximum })
export const choice = (...values) => ({ type: 'string', enum: values })
export const text = value => ({ type: 'text', text: typeof value === 'string' ? value : JSON.stringify(value) })
export const image = bytes => ({ type: 'image', mimeType: 'image/jpeg', data: bytes.toString('base64') })

export function tool (name, description, properties, required = [], readOnlyHint = false) {
  return {
    name, description, annotations: { readOnlyHint },
    inputSchema: { type: 'object', properties, required, additionalProperties: false }
  }
}

// Match the JSON schemas we advertise, including clients which
// forward model arguments without validating them.
export function validate ({ properties, required }, args) {
  if (!args || typeof args !== 'object' || Array.isArray(args)) throw new Error('需要参数对象')
  for (const key of required) {
    if (!Object.hasOwn(args, key)) throw new Error('缺少参数 ' + key)
  }
  for (const [key, value] of Object.entries(args)) {
    if (!Object.hasOwn(properties, key)) throw new Error('未知参数 ' + key)
    const s = properties[key]
    if (s.type === 'array') {
      if (!Array.isArray(value) || value.length < s.minItems || value.length > s.maxItems) throw new Error('步骤数不符合要求')
      for (const item of value) validate(s.items, item)
      continue
    }
    const valid = s.type === 'integer'
      ? Number.isSafeInteger(value) && value >= s.minimum && value <= s.maximum
      : s.type === 'boolean'
        ? typeof value === 'boolean'
        : typeof value === 'string' && (s.enum ? s.enum.includes(value) : value.length >= s.minLength && value.length <= s.maxLength)
    if (!valid) throw new Error('参数不符合要求 ' + key)
  }
}

export function serve (tools, execute, dispose = async () => {}, endTurn) {
  const { name, version } = JSON.parse(readFileSync(new URL('../package.json', import.meta.url)))
  const allowed = tools.filter(t => process.env.ALCOVE_READ_ONLY !== '1' || t.annotations.readOnlyHint)
  const pending = new Map()
  let queue = Promise.resolve()
  let closing = false
  function send (id, frame) {
    if (!closing) process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, ...frame }) + '\n')
  }
  function fail (id, code, message) { send(id, { error: { code, message } }) }

  const input = createInterface({ input: process.stdin })
  input.on('line', line => {
    let msg
    try { msg = JSON.parse(line) } catch { return fail(null, -32700, 'Parse error') }
    if (msg?.jsonrpc !== '2.0' || typeof msg.method !== 'string') return fail(null, -32600, 'Invalid request')
    const { id, method, params } = msg
    if (method === 'notifications/cancelled') return pending.get(params?.requestId)?.abort()
    if (id === undefined) {
      if (method === 'notifications/alcove/turnEnded' && endTurn && typeof params?.sessionId === 'string') {
        queue = queue.then(() => endTurn(params.sessionId, params.reason)).catch(() => dispose())
      }
      return
    }
    if (method === 'initialize') {
      return send(id, { result: { protocolVersion: '2025-06-18', capabilities: { tools: {}, experimental: endTurn ? { 'alcove/turnEnded': {} } : {} }, serverInfo: { name, version } } })
    }
    if (method === 'ping') return send(id, { result: {} })
    if (method === 'tools/list') return send(id, { result: { tools: allowed } })
    if (method !== 'tools/call') return fail(id, -32601, 'Method not found')
    const entry = allowed.find(t => t.name === params?.name)
    if (!entry || pending.has(id)) return fail(id, -32602, 'Unknown or disabled tool, or repeated request ID')
    const controller = new AbortController()
    pending.set(id, controller)
    const { signal } = controller
    // Index multiplexes conversations on one connection. Other MCP clients
    // may supply no session metadata and then have one session per process.
    const session = params._meta?.['alcove/sessionId'] ?? null
    queue = queue.then(async () => {
      try {
        signal.throwIfAborted()
        if (session !== null && (typeof session !== 'string' || !session)) throw new Error('会话标识无效')
        const args = params.arguments === undefined ? {} : params.arguments
        validate(entry.inputSchema, args)
        const content = await execute(entry.name, args, { session, signal })
        signal.throwIfAborted()
        send(id, { result: { content } })
      } catch (err) {
        send(id, { result: { isError: true, content: [text(signal.aborted ? '操作已取消' : err.message)] } })
      } finally {
        pending.delete(id)
      }
    })
  })
  async function stop () {
    if (closing) return
    closing = true
    for (const controller of pending.values()) controller.abort()
    await queue
    await dispose()
    process.exit(0)
  }
  input.on('close', stop)
  process.on('SIGTERM', stop)
  process.on('SIGINT', stop)
}
