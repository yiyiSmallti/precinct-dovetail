// 行分隔 JSON-RPC 2.0 双向端点，加上按 host-interface.schema.json 的帧校验。无第三方依赖。
import { readFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

export const schema = JSON.parse(readFileSync(new URL('../protocol/host-interface.schema.json', import.meta.url), 'utf8'))
export class RpcError extends Error { constructor(code, message, data) { super(message); this.code = code; this.data = data } }

/** 按 schema 子集校验；返回错误路径列表，空表示通过。 */
export function validate(value, node, path = '$') {
  if (node.$ref) return validate(value, schema.$defs[node.$ref.split('/').pop()], path)
  if (node.oneOf) {
    const ok = node.oneOf.filter(n => validate(value, n, path).length === 0).length
    return ok === 1 ? [] : [`${path}: matches ${ok} of oneOf`]
  }
  if (node.anyOf && !node.anyOf.some(n => validate(value, n, path).length === 0)) return [`${path}: matches none of anyOf`]
  if ('const' in node) return value === node.const ? [] : [`${path}: expected ${JSON.stringify(node.const)}`]
  if (node.enum) return node.enum.includes(value) ? [] : [`${path}: not in ${node.enum}`]
  const t = node.type
  if (Array.isArray(t)) return t.some(type => validate(value, { ...node, type }, path).length === 0) ? [] : [`${path}: one of ${t}`]
  if (t === 'null') return value === null ? [] : [`${path}: null`]
  if (t === 'string') return typeof value === 'string' && (node.format !== 'date-time' || !isNaN(Date.parse(value))) ? [] : [`${path}: string`]
  if (t === 'boolean') return typeof value === 'boolean' ? [] : [`${path}: boolean`]
  if (t === 'integer') return Number.isInteger(value) ? [] : [`${path}: integer`]
  if (t === 'array') {
    if (!Array.isArray(value)) return [`${path}: array`]
    if (node.minItems && value.length < node.minItems) return [`${path}: minItems ${node.minItems}`]
    return value.flatMap((v, i) => validate(v, node.items, `${path}[${i}]`))
  }
  if (t === 'object') {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return [`${path}: object`]
    const errs = (node.required ?? []).filter(k => !(k in value)).map(k => `${path}.${k}: required`)
    for (const [k, v] of Object.entries(value)) {
      const sub = node.properties?.[k] ?? (typeof node.additionalProperties === 'object' ? node.additionalProperties : null)
      if (sub) errs.push(...validate(v, sub, `${path}.${k}`))
    }
    return errs
  }
  return []
}

/**
 * 一条连接上的对等端。`side` 是本端身份（'host' 或 'engine'），用于校验对方发来的帧方向。
 * `handlers[method](params)` 返回结果或抛 RpcError。
 */
export class Peer {
  constructor(socket, side, handlers, { log = () => {} } = {}) {
    this.socket = socket; this.side = side; this.handlers = handlers; this.log = log
    this.pending = new Map(); this.nextId = 1; this.violations = []
    // 传输错误（如 ECONNRESET）不能让进程崩溃：记下来，交给 close 处理清理。
    createInterface({ input: socket }).on('line', line => this.#receive(line)).on('error', e => this.log(this.side, 'transport error', e.message))
    socket.on('error', e => this.log(this.side, 'transport error', e.message))
    socket.on('close', () => { for (const { reject } of this.pending.values()) reject(new Error('connection closed')); this.pending.clear() })
  }
  #check(method, part, value) {
    const spec = schema.methods[method]
    if (!spec) return
    const errs = validate(value, spec[part])
    if (errs.length) this.violations.push(`${method}.${part}: ${errs.join('; ')}`)
  }
  #write(frame) { this.log(this.side, '→', frame); if (!this.socket.destroyed) this.socket.write(JSON.stringify(frame) + '\n') }
  async #receive(line) {
    if (!line.trim()) return
    let frame
    try { frame = JSON.parse(line) } catch { return this.#write({ jsonrpc: '2.0', id: null, error: { code: -32700, message: 'parse error' } }) }
    if ('method' in frame) {
      const spec = schema.methods[frame.method]
      const expected = this.side === 'host' ? 'engine->host' : 'host->engine'
      if (spec && spec.direction !== expected) this.violations.push(`${frame.method}: wrong direction`)
      this.#check(frame.method, 'params', frame.params)
      const handler = this.handlers[frame.method]
      try {
        if (!handler) throw new RpcError(-32601, `method not found: ${frame.method}`)
        const result = await handler(frame.params ?? {})
        if (frame.id !== undefined) { this.#check(frame.method, 'result', result); this.#write({ jsonrpc: '2.0', id: frame.id, result }) }
      } catch (e) {
        if (frame.id !== undefined) this.#write({ jsonrpc: '2.0', id: frame.id, error: { code: e.code ?? -32603, message: e.message, ...(e.data ? { data: e.data } : {}) } })
      }
      return
    }
    const waiter = this.pending.get(frame.id)
    if (!waiter) return
    this.pending.delete(frame.id)
    if (frame.error) waiter.reject(new RpcError(frame.error.code, frame.error.message, frame.error.data))
    else { this.#check(waiter.method, 'result', frame.result); waiter.resolve(frame.result) }
  }
  request(method, params) {
    this.#check(method, 'params', params)
    const id = this.nextId++
    return new Promise((resolve, reject) => { this.pending.set(id, { resolve, reject, method }); this.#write({ jsonrpc: '2.0', id, method, params }) })
  }
  notify(method, params) { this.#check(method, 'params', params); this.#write({ jsonrpc: '2.0', method, params }) }
}

/** 本机端点地址：Windows 命名管道，其它平台 Unix 域套接字。 */
export const endpointFor = (name, dir) => process.platform === 'win32' ? `\\\\.\\pipe\\${name}` : `${dir}/${name}.sock`
