import { randomBytes, randomUUID } from 'node:crypto'
import { mkdir, chmod, writeFile, rename, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createServer, type Socket } from 'node:net'
import { createInterface } from 'node:readline'
import { z } from 'zod'
import type { ToolSurface } from '../app/agents.ts'

/** Authenticated local channel shared by MCP clients for this bot incarnation. */
export async function serveTools(cwd: string, surface: ToolSurface) {
  const dir = join(cwd, '.engine')
  await mkdir(dir, {recursive:true, mode:0o700})
  const token = randomBytes(32).toString('hex')
  const name = 'daily-' + randomUUID()
  const endpoint = process.platform === 'win32' ? '\\\\.\\pipe\\' + name : join(tmpdir(), name + '.sock')
  const clients = new Set<Socket>()
  const server = createServer(socket => {
    let authorized = false
    const calls = new Map<string | number, AbortController>()
    const reader = createInterface({input:socket})
    reader.on('error', () => socket.destroy())
    socket.on('error', () => socket.destroy())
    socket.on('close', () => { clients.delete(socket); for (const c of calls.values()) c.abort() })
    reader.on('line', async line => {
      let id
      try {
        const frame = JSON.parse(line)
        id = frame.id
        const p = frame.params ?? {}
        let result
        if (!authorized) {
          if (frame.method !== 'host.hello' || p.protocol !== 'daily-tools-mcp/1' || p.token !== token) { socket.destroy(); return }
          authorized = true; clients.add(socket); result = {}
        } else if (frame.method === 'tools.list') {
          const all = [...surface.tools(surface.masterId), ...surface.tools('housekeeping-list')]
          result = {tools:[...new Map(all.map(t => [t.name,t])).values()].map(t => ({name:t.name, description:t.description, inputSchema:z.toJSONSchema(t.schema, {io:'input'})}))}
        } else if (frame.method === 'tools.call') {
          const c = new AbortController()
          calls.set(p.requestId, c)
          try {
            if (typeof p.sessionId !== 'string' || !p.sessionId) throw new Error('Missing agent session')
            const t = surface.tools(p.sessionId).find(t => t.name === p.name)
            if (!t) throw new Error('Tool unavailable for this session')
            const value = await t.execute(t.schema.parse(p.arguments), c.signal)
            const content: object[] = [{type:'text', text:JSON.stringify(value) ?? ''}]
            if (value && typeof value === 'object' && 'image' in value) {
              const img = value.image as {data?: string; mimeType?: string}
              if (img?.data && img.mimeType) {
                const {image, ...metadata} = value
                content[0] = {type:'text', text:JSON.stringify(metadata)}
                content.push({type:'image', data:img.data, mimeType:img.mimeType})
              }
            }
            result = {content}
          } finally { calls.delete(p.requestId) }
        } else if (frame.method === 'tools.cancel') { calls.get(p.requestId)?.abort(); result = {} }
        else throw new Error('Unknown method')
        if (id !== undefined) socket.write(JSON.stringify({jsonrpc:'2.0', id, result}) + '\n')
      } catch (error) {
        if (id !== undefined) socket.write(JSON.stringify({jsonrpc:'2.0', id, error:{code:-32602, message:String(error)}}) + '\n')
      }
    })
  })
  await new Promise<void>((resolve, reject) => { server.once('error', reject); server.listen(endpoint, resolve) })
  const file = join(dir, 'mcp.json')
  try {
    if (process.platform !== 'win32') await chmod(endpoint, 0o600)
    const temp = join(dir,name)
    await writeFile(temp, JSON.stringify({endpoint,token}), {flag:'wx',mode:0o600})
    await rename(temp,file)
  } catch (error) { server.close(); throw error }
  return {
    changed() { for (const s of clients) s.write('{"jsonrpc":"2.0","method":"tools.changed","params":{}}\n') },
    async close() { for (const s of clients) s.destroy(); server.close(); await rm(file,{force:true}) }
  }
}
