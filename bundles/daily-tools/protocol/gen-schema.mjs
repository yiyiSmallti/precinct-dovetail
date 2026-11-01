// 生成 host-interface.schema.json：node gen-schema.mjs > host-interface.schema.json
const str = { type: 'string' }, iso = { type: 'string', format: 'date-time' }, ref = n => ({ $ref: `#/$defs/${n}` })
const obj = (props, required = Object.keys(props), extra = {}) => ({ type: 'object', properties: props, required, ...extra })
const defs = {
  ActorRef: obj({ source: str, id: str, name: str }, ['source', 'id']),
  ThreadRef: obj({ source: str, id: str }),
  ChannelRef: obj({ source: str, thread: str, address: { type: 'object', additionalProperties: str } }),
  Attachment: obj({ name: str, mime: str, path: str }),
  Trigger: obj({
    id: str, source: str, threads: { type: 'array', items: ref('ThreadRef'), minItems: 1 }, actor: ref('ActorRef'),
    human: { type: 'boolean' }, addressed: { enum: ['mention', 'direct'] }, at: iso, text: str, channel: ref('ChannelRef'),
    url: str, attachments: { type: 'array', items: ref('Attachment') }, meta: { type: 'object' },
  }, ['id', 'source', 'threads', 'actor', 'human', 'at', 'text', 'meta']),
  MessageAction: obj({ id: str, kind: { enum: ['confirm', 'reject', 'later', 'deeplink'] }, label: str, url: str }, ['id', 'kind', 'label']),
  OutboxMessage: obj({ id: str, channel: ref('ChannelRef'), text: str, kind: { enum: ['acknowledgement', 'reply', 'notice'] }, ticketId: str, at: iso,
    purpose: { enum: ['acknowledgement', 'answer', 'result', 'attention'] }, actions: { type: 'array', items: ref('MessageAction') } },
    ['id', 'channel', 'text', 'kind', 'at']),
  ScheduleAction: { oneOf: [
    obj({ kind: { const: 'notify' }, text: str, channel: ref('ChannelRef') }),
    obj({ kind: { const: 'trigger' }, text: str, channel: ref('ChannelRef') }, ['kind', 'text']),
  ] },
  Schedule: obj({ id: str, at: iso, recurrence: str, timezone: str, action: ref('ScheduleAction'), createdBy: ref('ActorRef'), note: str },
    ['id', 'at', 'timezone', 'action', 'createdBy']),
  TaskEvent: { oneOf: [
    obj({ id: str, kind: { const: 'started' }, sessionRef: str }, ['id', 'kind']),
    obj({ id: str, kind: { const: 'report' }, text: str, final: { type: 'boolean' },
      state: { enum: ['progress', 'ready', 'blocked', 'failed', 'dropped'] }, question: { type: ['string', 'null'] }, answers: str },
      ['id', 'kind', 'text', 'final']),
    obj({ id: str, kind: { const: 'failed' }, reason: str }),
    obj({ id: str, kind: { const: 'ended' }, reason: str }),
  ] },
}
const m = (direction, kind, params, result) => ({ direction, kind, params, ...(result ? { result } : {}) })
const methods = {
  'host.hello': m('engine->host', 'request',
    obj({ protocol: { const: 'daily-tools-host/1' }, token: str, engine: obj({ version: str, schemaVersion: { type: 'integer' } }) }),
    obj({ host: obj({ name: str, version: str }), mode: { enum: ['personal', 'org'] },
      capabilities: { type: 'array', items: { enum: ['task.local', 'schedule'] } }, now: iso, owner: ref('ActorRef'), trustedSources: { type: 'array', items: str } },
      ['host', 'mode', 'capabilities', 'now'])),
  'channel.send': m('engine->host', 'request', obj({ message: ref('OutboxMessage') }),
    obj({ status: { enum: ['sent', 'dropped'] }, reason: str }, ['status'])),
  'schedule.sync': m('engine->host', 'notification', obj({ schedules: { type: 'array', items: ref('Schedule') } })),
  'schedule.set': m('engine->host', 'request', obj({ schedule: ref('Schedule') }), obj({ ok: { const: true } })),
  'schedule.cancel': m('engine->host', 'request', obj({ id: str }), obj({ ok: { const: true } })),
  'task.launch': m('engine->host', 'request',
    obj({ taskId: str, ticketId: str, assignmentId: str, workspace: str, prompt: str, title: str }, ['taskId', 'ticketId', 'assignmentId', 'prompt', 'title']),
    obj({ accepted: { type: 'boolean' }, reason: str }, ['accepted'])),
  'task.input': m('engine->host', 'request', obj({ taskId: str, inputId: str, text: str }), obj({ delivered: { type: 'boolean' } })),
  'task.stop': m('engine->host', 'request', obj({ taskId: str, reason: str }), obj({ ok: { const: true } })),
  'source.deliver': m('host->engine', 'request', obj({ trigger: ref('Trigger') }),
    obj({ accepted: { type: 'boolean' }, duplicate: { type: 'boolean' }, reason: str }, ['accepted', 'duplicate'])),
  'schedule.fired': m('host->engine', 'request', obj({ id: str, at: iso }), obj({ ok: { const: true } })),
  'task.update': m('host->engine', 'request', obj({ taskId: str, ticketId: str, event: ref('TaskEvent') }), obj({ ok: { const: true } })),
  'engine.idle': m('host->engine', 'request', obj({}, []),
    obj({ quiescent: { type: 'boolean' }, pendingOutbox: { type: 'integer' }, retryAfterMs: { type: 'integer' } }, ['quiescent'])),
}
console.log(JSON.stringify({
  $schema: 'https://json-schema.org/draft/2020-12/schema',
  $id: 'https://github.com/yiyiSmallti/precinct-dovetail/bundles/daily-tools/protocol/host-interface.schema.json',
  title: 'daily-tools host interface',
  protocol: 'daily-tools-host/1', version: '1.0.0-draft',
  transport: { framing: 'JSON-RPC 2.0, one frame per line', env: { endpoint: 'DAILY_TOOLS_HOST', token: 'DAILY_TOOLS_HOST_TOKEN' } },
  errors: { already_attached: -32010, protocol_mismatch: -32011, unauthorized: -32012, not_ready: -32013, retry_later: -32020, unsupported: -32021 },
  methods, $defs: defs,
}, null, 2))
