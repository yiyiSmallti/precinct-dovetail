import { readFile } from 'node:fs/promises'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { HostLink } from '../sources/host-link.ts'

const file = join(process.env.ALCOVE_WORKSPACE_DIR || process.cwd(), '.engine', 'mcp.json')
const send = (frame: object) => process.stdout.write(JSON.stringify({jsonrpc:'2.0', ...frame}) + '\n')
let current: {descriptor: string; link: HostLink; ready: Promise<unknown>} | undefined
async function connect() {
  const descriptor = await readFile(file, 'utf8')
  if (closed) throw new Error('MCP input closed')
  if (current?.descriptor !== descriptor) {
    current?.link.close()
    const {endpoint,token} = JSON.parse(descriptor)
    const link = new HostLink().handle('tools.changed', () => { send({method:'notifications/tools/list_changed'}) })
    link.onClose = () => { if (current?.link === link) current = undefined }
    current = {descriptor, link, ready:link.attach(endpoint,token,{version:'1',schemaVersion:1},{protocol:'daily-tools-mcp/1'})}
  }
  const connection = current
  await connection.ready
  return connection.link
}
let closed = false
const input = createInterface({input:process.stdin})
input.on('line', async line => {
  let id, method
  try {
    const frame = JSON.parse(line)
    id = frame.id; method = frame.method
    const p = frame.params ?? {}
    let result
    if (method === 'initialize') result = {protocolVersion:p.protocolVersion, capabilities:{tools:{listChanged:true}}, serverInfo:{name:'daily-tools', version:'1'}}
    else if (method === 'tools/list') result = await (await connect()).request('tools.list', {})
    else if (method === 'tools/call') result = await (await connect()).request('tools.call', {requestId:id, sessionId:p._meta?.['alcove/sessionId'], name:p.name, arguments:p.arguments ?? {}})
    else if (method === 'notifications/cancelled') (await connect()).notify('tools.cancel', {requestId:p.requestId})
    else if (method === 'ping') result = {}
    else if (id !== undefined) { send({id,error:{code:-32601,message:'Unknown method'}}); return }
    if (id !== undefined) send({id,result})
  } catch (error) {
    if (id !== undefined) send(method === 'tools/call' ? {id,result:{isError:true,content:[{type:'text',text:String(error)}]}} : {id,error:{code:-32603,message:String(error)}})
  }
})
input.on('close', () => { closed = true; current?.link.close() })
