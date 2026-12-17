import { describe, expect, it, vi } from 'vitest'
import { mainTools, type MainToolsHost } from '../src/app/tools/main.ts'

const args = { trigger_id: 'owner-message', project: 'Demo Project', title: 'Mock feature', body: 'Draft a plan only', assignee: 'receiver', kind: 'answer' }
const signal = new AbortController().signal
function fixture(capability: boolean, explicit: boolean, projectEvent = false) {
  const callHost = vi.fn(async () => ({ id: 'draft-id', state: 'proposed', created: true }))
  const host = {
    resources: {},
    store: { triggers: { get: () => projectEvent
      ? { human: true, addressed: 'direct', source: 'org', meta: { cloisterSource: 'project', kind: 'issue.assigned' } }
      : { human: true, addressed: 'direct', source: 'chat', meta: { inputId: 'user-1' } } } },
    hostCapabilities: () => new Set(capability ? ['issues.draft'] : []),
    engine: { explicitRequest: () => explicit },
    callHost,
  } as unknown as MainToolsHost
  const tool = mainTools(host, { id: 'main' }).find(t => t.name === 'project_issue_draft')!
  return { callHost, tool }
}

describe('Index standalone project drafts', () => {
  it('forwards one explicitly requested draft and leaves approval to the board', async () => {
    const { callHost, tool } = fixture(true, true)
    expect(await tool.execute(tool.schema.parse(args), signal)).toMatchObject({ state: 'proposed' })
    expect(callHost).toHaveBeenCalledExactlyOnceWith('issue.draft', args)
  })

  it('refuses unsupported hosts, non-human/replayed requests and caller-forged fields', async () => {
    for (const [capability, explicit] of [[false, true], [true, false]] as const) {
      const { callHost, tool } = fixture(capability, explicit)
      expect(await tool.execute(tool.schema.parse(args), signal)).toHaveProperty('error')
      expect(callHost).not.toHaveBeenCalled()
    }
    const event = fixture(true, true, true)
    expect(await event.tool.execute(event.tool.schema.parse(args), signal)).toHaveProperty('error')
    expect(event.callHost).not.toHaveBeenCalled()
    const { tool } = fixture(true, true)
    expect(tool.schema.safeParse({ ...args, org_user_id: 'someone-else' }).success).toBe(false)
    expect(tool.schema.safeParse({ ...args, assignee: '' }).success).toBe(false)
  })
})

it('exposes only the bounded Cloister broker and refuses old messages for confirmations', async () => {
  const callHost=vi.fn(async()=>({mode:'confirm',state:'pending',url:'/board/#/index-action/pending'}))
  const direct={human:true,addressed:'direct',source:'org',meta:{cloisterSource:'client',client_msg_id:'message'}}
  const host={
    resources:{}, store:{triggers:{get:()=>direct}}, engine:{explicitRequest:(id:string)=>id==='current'},
    hostCapabilities:()=>new Set(['cloister.capabilities']), callHost,
  } as unknown as MainToolsHost
  const tool=mainTools(host,{id:'main'}).find(t=>t.name==='cloister')!
  expect(tool.schema.safeParse({operation:'projects',url:'https://any.example'}).success).toBe(false)
  expect(await tool.execute(tool.schema.parse({operation:'create_project',trigger_id:'old',arguments:{name:'demo'}}),signal)).toHaveProperty('error')
  expect(callHost).not.toHaveBeenCalled()
  const input={operation:'create_project',trigger_id:'current',arguments:{name:'demo'}}
  expect(await tool.execute(tool.schema.parse(input),signal)).toMatchObject({state:'pending'})
  expect(callHost).toHaveBeenCalledExactlyOnceWith('project.capability',input)
})
