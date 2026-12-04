// Failure modes: Index filename or seq drift, filtered events echoed, tool calls detached from results,
// or a model-visible reply that dsh can fold in memory but refuses when reopening its persisted v4 log.
import { it, expect } from 'vitest'
import { appendFile, mkdtemp, readdir, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { foldSurface, KNOWN_SESSION_EVENT_TYPES, Session } from '@deepseek-ai/dsh-session'
import { validateStoredEvents } from '@deepseek-ai/dsh-session-persistence'
import { restoreReleasedV4Artifact } from '@deepseek-ai/dsh-session-format-v3-to-v4'
import { DshSessionStore } from '../src/dsh/session-store.ts'
import { IndexSessionStore } from '../src/standalone/session-store.ts'
import { SessionLog } from '../src/app/session-log.ts'
import { Store } from '../src/app/store.ts'
import type { LogEvent, SessionStore } from '../src/app/agents.ts'

it('reopens the shared dsh prefix and the new Index reply as a single cloud conversation', async () => {
  const home = await mkdtemp(join(tmpdir(), 'daily-log-'))
  const deviceKV = new Store(join(home, 'device.sqlite'))
  const cloudKV = new Store(join(home, 'cloud.sqlite'))
  const logs = new IndexSessionStore(async () => home)
  const time = Date.now()
  // Match the observed handover offsets: the cloud knows 48 events while sync has 89.
  const history: LogEvent[] = Array.from({length:8}, (_,i) => {
    const turn = i + 1
    return [
      {type:'turn/start', data:{turn}},
      {type:'user/message', data:{id:'u'+turn, role:'user', source:{kind:'dsh-superagent'}, content:[{type:'text',text:'周五交付'}]}, surfaceOp:'append'},
      {type:'step/start', data:{turn, step:1}},
      {type:'assistant/message', data:{turn, step:1, stream:[], message:{id:'a'+turn,role:'assistant',source:{kind:'model',provider:'cloud',model:'test'},content:[{type:'reasoning',text:'private'},{type:'text',text:'收到'}]}}, surfaceOp:'append'},
      {type:'step/end', data:{turn,step:1}},
      {type:'turn/end', data:{turn,reason:{kind:'completed'}}}
    ]
  }).flat().map((event, seq) => ({...event, time, seq}))
  const wire: LogEvent[] = []
  const send = async (offset: number, events: readonly unknown[]) => {
    expect(offset).toBe(wire.length)
    wire.push(...JSON.parse(JSON.stringify(events)))
    return {ok:true,length:wire.length}
  }
  const pull = async (offset: number) => ({events:wire.slice(offset, offset + 2),length:wire.length})
  const replica = (store: Store, logs: SessionStore) => {
    let master = 'org:main'
    return new SessionLog({logs, store, get masterId(){return master}, switchMaster:async id => {master=id},
      watch:() => () => {}, running:() => false, warn:message => {throw new Error(message)}})
  }
  let restored: LogEvent[] = history
  const cloud = replica(cloudKV, {
    kind:'dsh', appendForeign:DshSessionStore.prototype.appendForeign,
    length:async () => restored.length, read:async (_,offset,limit) => restored.slice(offset,limit === undefined ? undefined : offset + limit),
    create:async (id, events) => {
      const header = {id, version:4, createdAt:time, isSeeded:false, delegationDepth:0}
      restoreReleasedV4Artifact({header, events, inheritedEventCount:0} as never, KNOWN_SESSION_EVENT_TYPES)
      validateStoredEvents(header as never, events as never)
      Session.fromRestore(id as never, events as never, header as never, 0, 'detached')
      restored = events
    }, remove:async () => true
  })
  const device = replica(deviceKV, logs)
  try {
    await cloud.push(send)
    await device.catchUp(pull)
    const [name] = await readdir(join(home,'sessions'))
    expect(name).toMatch(/^org%3Amain-r/)
    const file = join(home,'sessions',name!, 'events.jsonl')
    const imported = (await readFile(file,'utf8')).trim().split('\n').map(line => JSON.parse(line))
    expect(imported.map(e => e.seq)).toEqual(Array.from({length:16}, (_,i) => i + 1))
    expect(imported[1].data.message.content).toEqual([{type:'text',text:'收到'}])
    await device.push(async () => {throw Error('echoed adopted history')})

    const replyArgs = JSON.stringify({text:'收到：回个电话'})
    const steps = Array.from({length:12}, (_,i) => {
      const name = i === 0 ? 'orchestrator_reply' : 'memory_read'
      const id = 'call_' + i
      const args = i === 0 ? replyArgs : '{}'
      return [
        {type:'assistant/message',data:{turn:9,step:i+1,message:{role:'assistant',content:[{type:'tool-call', id, name, arguments:args}]}}},
        {type:'tool/call',data:{callId:id,name,arguments:args}},
        {type:'tool/result',data:{message:{role:'tool',toolCallId:id,isError:false,content:[{type:'text',text:'ok'}]}}}
      ]
    })
    const next = [
      {type:'session/agent',data:{model:'default'}},
      {type:'user/message',data:{role:'user',id:'relay',source:{kind:'plugin',plugin:'dsh-superagent'},content:[{type:'text',text:'回个电话'}]}},
      {type:'session/title',data:{title:'电话'}},
      ...steps.flat(),
      {type:'assistant/message',data:{turn:9,step:13,message:{role:'assistant',content:[{type:'text',text:'好了'}]}}},
      {type:'turn/end',data:{reason:{kind:'completed'}}}
    ].map((e,i) => ({...e,seq:imported.length+1+i,time:new Date(time).toISOString()}))
    await appendFile(file,next.map(e => JSON.stringify(e)+'\n').join(''))
    await device.push(send)
    expect(wire.slice(history.length)).toEqual(next.map((e,i) => ({...e,seq:history.length+i,runtime:'index'})))
    expect(cloud.known).toBe(48)
    expect(wire).toHaveLength(89)
    restored = [...history, {type:'model/selection', time, seq:48, data:{provider:'stale',model:'old'}}]
    await cloud.catchUp(pull)
    expect(restored.slice(0,history.length)).toEqual(history)
    const surfaces = foldSurface(restored as never).nodes
    expect(surfaces).toHaveLength(42)
    const reply = restored.find(e => e.type === 'assistant/message' && e.data.message.content[0]?.id === 'call_0')!
    expect(reply.data).toMatchObject({turn:9,step:1,message:{content:[{name:'orchestrator_reply',arguments:replyArgs}]}})
    expect(restored.find(e => e.type === 'tool/result')!.data).toMatchObject({turn:9,step:1,message:{source:{kind:'tool',callId:'call_0'}}})
    expect(cloud.known).toBe(wire.length)
    expect(restored.length).toBeGreaterThan(89)
    await cloud.push(async () => {throw Error('echoed synthesized lifecycle')})
    restored.push({type:'model/selection',seq:restored.length,time,data:{provider:'cloud',model:'next'}})
    await cloud.push(send)
    expect(wire.slice(89)).toEqual([{type:'model/selection',seq:89,time,data:{provider:'cloud',model:'next'}}])
  } finally {
    deviceKV.close()
    cloudKV.close()
    await rm(home,{recursive:true,force:true})
  }
})
