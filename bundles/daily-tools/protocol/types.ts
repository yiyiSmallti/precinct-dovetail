/**
 * daily-tools 宿主接口 v1 的 TypeScript 类型。权威定义见 ../HOST-INTERFACE.md 与 host-interface.schema.json。
 * 引擎（daily-tools）与 TS 宿主（Cloister bot 宿主、测试宿主）直接引用本文件；Go 宿主按 schema 生成或手写。
 */

export const HOST_PROTOCOL = 'daily-tools-host/1' as const
export const HOST_PROTOCOL_VERSION = '1.5.0-draft' as const

/** 环境变量：宿主拉起引擎时设置。 */
export const ENV_ENDPOINT = 'DAILY_TOOLS_HOST', ENV_TOKEN = 'DAILY_TOOLS_HOST_TOKEN'

export const ErrorCode = {
  alreadyAttached: -32010,
  protocolMismatch: -32011,
  unauthorized: -32012,
  notReady: -32013,
  retryLater: -32020,
  unsupported: -32021,
} as const

export type KnownSource = 'chat' | 'schedule' | 'task' | 'wecom' | 'org' | 'lark'

export interface ActorRef { source: string; id: string; name?: string }
export interface ThreadRef { source: string; id: string }
export interface ChannelRef { source: string; thread: string; address: Record<string, string> }
export interface Attachment { name: string; mime: string; path: string }
export type Deliverable =
  | { kind: 'file'; paths: string[]; note?: string; revision?: string }
  | { kind: 'code'; repo: string; branch: string; pr?: number; url?: string }
  | { kind: 'answer'; text: string; sources?: string[] }

/**
 * 宿主的一个执行者（9.1）。`repos` 只在组织允许成员的 bot 接代码 Issue 时由组织 bot 的宿主给（`kind: 'bot'`、`id: 'bot:<id>'`）：
 * 它接的仓库模式，按 Go `path.Match`，不含 `/` 的对仓库名（`owner/` 之后），含 `/` 的对 `owner/name`。仓库匹配的代码 Issue 只交给它，
 * 不匹配的不交给它。
 */
export interface ExecutorInfo { id: string; label: string; kind: string; mode?: 'managed' | 'native'; repos?: string[] }

export interface Trigger {
  id: string
  source: KnownSource | (string & {})
  /** 至少一个；第一个是主会话。 */
  threads: ThreadRef[]
  actor: ActorRef
  human: boolean
  addressed?: 'mention' | 'direct'
  at: string
  /** 不可信外部数据。 */
  text: string
  channel?: ChannelRef
  /** 原始消息的链接（有的话）。 */
  url?: string
  attachments?: Attachment[]
  /** 接受后以 own 跟随起始 Trigger 的主 Thread，等宿主关闭。 */
  review?: true
  /** ready 时须报告的交付物种类。 */
  deliverable?: Deliverable['kind']
  meta: Record<string, unknown>
}

/** 消息上的快捷按钮。confirm/reject/later 由宿主程序化落账，不唤醒引擎；deeplink 打开 Alcove，须带 url。 */
export interface MessageAction { id: string; kind: 'confirm' | 'reject' | 'later' | 'deeplink'; label: string; url?: string }

export interface OutboxMessage {
  id: string
  channel: ChannelRef
  text: string
  kind: 'acknowledgement' | 'reply' | 'notice'
  ticketId?: string
  at: string
  /** 限频类（架构文档 5.2）；省略时按 kind 推导：acknowledgement→acknowledgement，reply→answer，notice→attention。 */
  purpose?: 'acknowledgement' | 'answer' | 'result' | 'attention'
  actions?: MessageAction[]
  /** `report`：人点了哪个按钮，宿主落账后用 `action.settled` 告诉引擎（引擎不在就拉起它）。只在 `confirmSources` 里的 Source 上有效。 */
  settlement?: 'report'
}

export type ScheduleAction =
  | { kind: 'notify'; text: string; channel: ChannelRef }
  | { kind: 'trigger'; text: string; channel?: ChannelRef }

export interface Schedule {
  id: string
  /** 首次到点时间，ISO 8601。 */
  at: string
  /** RFC 5545 RRULE 子集：FREQ=DAILY|WEEKLY|MONTHLY、INTERVAL、BYDAY、UNTIL、COUNT。 */
  recurrence?: string
  /** IANA 时区，例如 Asia/Shanghai。 */
  timezone: string
  action: ScheduleAction
  createdBy: ActorRef
  note?: string
}

export type HostCapability = 'agents' | 'task.local' | 'task.resume' | 'task.project' | 'schedule' | 'memory' | 'todo' | 'tidy' | 'decisions' | 'learn'
  | 'tickets' | 'project.read' | 'knowledge.write' | 'notify' | 'issues.propose' | 'issues.draft' | 'cloister.capabilities' | 'cards' | 'botmaker'
  | 'workspaces' | 'code' | 'worktree'
/** 接受模式（架构文档 5.2）：不评估、评估但只记下会接受什么、评估并接受。 */
export type AcceptMode = 'off' | 'observe' | 'auto'
/** 一次 Eval 的结论，报给宿主展示（宿主声明 `decisions` 时）。 */
export interface DecisionReport {
  id: string
  /** 这次结论针对的 Trigger；`triggerIds` 是整批。 */
  triggerId: string
  triggerIds: string[]
  kind: 'ignore' | 'accept' | 'reopen' | 'stop' | 'unavailable'
  /** observe 模式下本来会接受的 ignore。 */
  wouldAccept?: boolean
  /** 给人看的一句话。 */
  reason?: string
  at: string
}

/** 整理记忆的一项：几条合并成新的一条（`memory` 是新记忆的 id），或删掉一条；`from` 是改动前的记忆。 */
export type TidyItem =
  | { id: string; kind: 'merge'; label: string; text: string; memory: string; from: { id: string; label: string; text: string }[] }
  | { id: string; kind: 'drop'; reason: string; from: { id: string; label: string; text: string }[] }

/**
 * 用户画像的一条（宿主声明 `learn` 时）：个人工作区里的 Agent 应该知道的工作偏好与习惯，由模型从对话里学到、自动生效。
 * `removedAt` 是它被拿掉的时间（模型或用户），拿掉的保留 7 天，宿主可用 `profile.set` 恢复。
 */
export interface ProfileItem { id: string; at: string; text: string; why: string; removedAt?: string; removedBy?: string }

/** 待办；`due` 是截止时间，`doneAt` 是完成时间。 */
export interface Todo { id: string; at: string; text: string; due?: string; note?: string; doneAt?: string }

export type TaskEvent =
  | { id: string; kind: 'started'; sessionRef?: string }
  /**
   * `state` is the worker's report state; without it `final` means `ready` and otherwise `progress`. `question` asks a person
   * (`null` clears the open question), and `answers` names the person's message (Trigger id) the report answers.
   */
  | { id: string; kind: 'report'; text: string; final: boolean; state?: 'progress' | 'waiting' | 'ready' | 'blocked' | 'failed' | 'dropped'; question?: string | null; answers?: string; deliverable?: Deliverable }
  /** `told`：宿主已把这次失败和原因显示给用户，主 Session 不必再说一遍。 */
  | { id: string; kind: 'failed'; reason: string; told?: boolean }
  | { id: string; kind: 'ended'; reason: string }
  /** A coding task's lead session was taken into a terminal by the person, or given back (ADR 0011 设计 6). */
  | { id: string; kind: 'handover'; state: 'terminal' | 'returned'; terminal?: string }

/** 引擎 → 宿主 */
export interface HostMethods {
  'host.hello': {
    /** `replica.applied`：引擎已回放到的变更流位置（没开过复制时为 0），复制 bot 工作区的宿主从这里往后回放。 */
    params: { protocol: string; token: string; engine: { version: string; schemaVersion: number }; replica?: { applied: number } }
    result: {
      host: { name: string; version: string }; mode: 'personal' | 'org'; capabilities: HostCapability[]; now: string
      agents?: {kind: 'index'; models: ('default' | 'tool')[]}
      owner?: ActorRef; trustedSources?: string[]; persona?: string
      /** 宿主只是转来、并没有替引擎准入的 Source：谁说的都只当推断出来的候选去评估，不当显式请求。 */
      observedSources?: string[]
      /** 宿主会在这些 Source 的会话里显示消息的按钮，并把人的点击用 `action.settled` 回报。改设置、改提示词只在这些会话里能提议。 */
      confirmSources?: string[]
      /** 宿主允许的最高接受模式；引擎取它与自己设置里的较低者。不给表示不限制。 */
      acceptMode?: AcceptMode
      /** 复制 bot 工作区的宿主给：引擎自己的变更在变更流里记成来自 `origin`。给了就开复制，引擎在第一次 `replica.apply`（`done: true`）之前什么也不做。 */
      replica?: { origin: string }
      /** 宿主这一刻能用的执行者（ADR 0008）：`id` 由宿主定，`kind` 是运行时的 kind（`dsh`、`index`、`pi`、`codex`、`claude-code`、本机模式另有 `codex-native` 等、云端 `cloud-sandbox`），`mode` 同 Alcove `runtime.register`。不给表示宿主不让引擎选执行者。 */
      executors?: ExecutorInfo[]
      /** 主力的形态：在本机设备上（device，有任务面板）还是云端（cloud，开工确认走 Outbox 卡片）。省略按 device。 */
      primary?: 'device' | 'cloud'
      /** ADR 0012：这个 bot 能派卡片给的联系人（别的 bot），主 Session 提示词里列出；不给或为空表示没有。 */
      contacts?: Contact[]
      /** 这个 bot 所在的群（`bots.list` 的 `rooms`，T19）：在群里它能用 `card.create { for, blocks }` 把手上卡片的活派给同伴。旧宿主不给；变化走 `rooms.changed`。 */
      rooms?: Room[]
    }
  }
  'agent.ensure': {params: Record<string, never>; result: {runtimeId: string; home: string}}
  'agent.prompt': {params: {sessionId: string; messageId: string; text: string; mode: 'queue' | 'steer' | 'inject'; agent: {systemPrompt:string; tools:string[]; model:'default' | 'tool'}}; result:{messageId:string; duplicate:boolean; running:boolean}}
  'agent.cancel': {params:{sessionId:string}; result:{cancelled:boolean}}
  'channel.send': { params: { message: OutboxMessage }; result: { status: 'sent' | 'dropped'; reason?: string } }
  'schedule.set': { params: { schedule: Schedule }; result: { ok: true } }
  'schedule.cancel': { params: { id: string }; result: { ok: true } }
  'task.launch': {
    params: { taskId: string; ticketId: string; assignmentId: string; prompt: string; title: string
      /** 执行者 id，须在握手 `executors` 里；省略由宿主按设置取默认值。宿主只核对登记与只读要求，做不到回 accepted:false。 */
      executor?: string
      /** 子 Ticket 的父 Ticket：宿主据此让整棵 Ticket 树只确认一次工作区。 */
      parent?: string
      /** worktree 名字（宿主来建）；`reuse` 是沿用其 worktree 的子 Ticket id。 */
      worktree?: { name: string; reuse?: string }
      /** ADR 0016：这是这张 Ticket 的第几次执行（从 1 起），`retryOf` 是它替换的上一次的 Assignment id；只供宿主显示。 */
      attempt?: number
      retryOf?: string
      /** 同一派单收到补充，接续前一个任务的空闲会话。仅 task.resume 宿主支持。 */
      resumeOf?: string
      /** 编码任务的看板卡片（ADR 0012 B6）：宿主在卡片绑定的工作区所在的设备上起执行者，不再问工作区。 */
      cardId?: string } & (
      | { origin?: 'daily' | 'schedule'; workspace?: string }
      | { origin: 'project'; triggerId: string
          /** 本机执行者的项目派工（ADR 0008）：设备宿主据此定位组织工作区、建 worktree 并在结束后推送。云端派工不带。 */
          project?: { projectId: string; issueId: string; generation: number; deliverable?: 'file' | 'code' } })
    /** `awaits`：已接下但还没开始，在等用户选工作区（`workspace`）或等执行者起来（`start`）；之后由 `started` 或 `failed` 事件说明。 */
    result: { accepted: true; awaits?: 'workspace' | 'start' } | { accepted: false; reason: string }
  }
  'task.input': { params: { taskId: string; inputId: string; text: string }; result: { delivered: boolean } }
  'task.stop': { params: { taskId: string; reason: string }; result: { ok: true } }
  /** 宿主声明 `decisions` 时，每次 Eval 出结论后发一次。尽力而为：引擎不为它排队重发。 */
  'decision.recorded': { params: { decision: DecisionReport }; result: { ok: true } }
  /** 总 bot（能力 `project.read`）：只读组织内项目视图。`view` 取 issues/deliveries/reviews/ci/signals；items 的字段归 Cloister 契约，引擎不解释。 */
  'project.read': { params: { view: 'issues' | 'deliveries' | 'reviews' | 'ci' | 'signals'; project?: string; cursor?: string; limit?: number }; result: { items: object[]; cursor?: string } }
  /** 总 bot（能力 `knowledge.write`）：组织知识写入，一律提交为待定 revision，没有人审不生效。`id` 幂等；`content` 是整份新内容。 */
  'knowledge.write': { params: { id: string; target: string; content: string; reason: string }; result: { revision: string } }
  /**
   * 能力 `cards`（ADR 0012）：在宿主看板上建一张卡片交给 `assignee`（联系人 id）。看板规则不允许时（深度、派给谁）回 -32602，消息写明原因。`card` 至少有 `id`、`state`。
   * `for` 是手上正在做的卡片（只有 `by: bot:<id>` 能带）：群、项目由宿主从它得出，不能再带 `parent`、`workspace`、`needs`；`blocks` 为 true 时原卡片等新卡片做完才继续，
   * 两者的结果都以 `onCardAnswer`（id 以 `h-` 开头，宿主写的说明）回到原卡片。`reused` 为 true 表示群里有同样的、没做完的卡片，没有新建。
   */
  'card.create': { params: { title: string; body?: string; assignee: string; parent?: string; doneMeans?: string; userWords?: string; needs?: string[]; for?: string; blocks?: boolean };
    result: { card: { id: string; state: string } & Record<string, unknown>; reused?: boolean } }
  /** 能力 `cards`：验收人（`by` 由宿主按当前 bot 填）对交给自己验收的卡片给出结论。 */
  'card.check': { params: { cardId: string; verdict: 'pass' | 'return' | 'ask'; note: string }; result: Record<string, unknown> }
  /** 能力 `tickets`（ADR 0012 B6）：卡片上的编码任务的阶段（计划、待开工、进行中、等你、结束），写到那张卡片上。卡片已不归这个 bot 时回 -32602。 */
  'card.update': { params: { cardId: string; state: 'planning' | 'awaiting_start' | 'running' | 'waiting' | 'done' | 'failed' | 'cancelled'; question?: string; deliverable?: Deliverable; note?: string }; result: { ok: true } }
  /**
   * 能力 `botmaker`（ADR 0012 第 7 节，只给第一方「造 bot」）：造 bot 的一步。`op` 取 tools（能复用的工具）、ask（访谈提问卡）、
   * spec（规格书草稿与待确认）、open（改已有的 bot）、generate（生成、检查、试跑）、status；其余字段随 op 原样交给宿主，结果由宿主定。
   */
  'bot.make': { params: { op: 'tools' | 'ask' | 'spec' | 'open' | 'generate' | 'status' } & Record<string, unknown>; result: Record<string, unknown> }
  /** 能力 `issues.draft`：将成员当前对话起草为独立 Issue，不派发。 */
  'project.capability': { params: { operation: string; arguments?: Record<string, unknown> | null; trigger_id: string }; result: Record<string, unknown> }
  'issue.draft': { params: { trigger_id: string; project?: string | null; title: string; body: string; assignee: string; kind?: 'answer' | 'file' | 'code' | null; repo?: string | null }; result: { id: string; project_id: string; state: string; created: boolean } }
  /** 能力 `issues.propose`：把子任务升级成子 Issue 的提议，落在看板「提议」列等本人确认。 */
  'issue.propose': { params: { ticketId: string; title: string; body: string; assignee?: string }; result: { proposalId: string } }
  /** 开了复制时，引擎记下的行变更，按 `n` 从旧到新；宿主转进变更流后才应答，引擎随后从日志里删掉。 */
  'replica.push': { params: { changes: ReplicaChange[] }; result: { ok: true; restore?: ReplicaRestore[] } }
  /**
   * 开了复制时，主 Session 的会话记录从 `offset` 起的一段，接在跟着 bot 走的那份日志后面；`offset` 必须等于日志现在的长度。
   * `ok: false` 表示日志在别处已经变了（bot 在别处跑过），`length` 是它现在的长度，引擎这次运行不再推。
   */
  'replica.log.push': { params: { offset: number; events: LogEvent[] }; result: { ok: boolean; length?: number } }
  /** 开了复制时，读那份日志从 `offset` 起的事件（至多 `limit` 条，宿主还按大小截断）和它现在的长度。 */
  'replica.log.pull': { params: { offset: number; limit?: number }; result: { events: LogEvent[]; length: number } }
}

/** 引擎 → 宿主的通知（无响应）。 */
export interface HostNotifications {
  'schedule.sync': { schedules: Schedule[] }
  /** 宿主声明 `memory` 时，握手后与每次记忆变化后发一次：当前全部记忆（最新的在前，最多 200 条）。 */
  'memory.sync': { memories: { id: string; at: string; label: string; text: string }[] }
  'backfill.progress': { day?: string; done: number; total: number; state: 'running' | 'paused' | 'done'; at?: string }
  /** 宿主声明 `todo` 时，握手后与每次待办变化后发一次：未完成的（按截止时间）在前，再是一周内完成的，最多 200 条。 */
  'todo.sync': { todos: Todo[] }
  /** 宿主声明 `tidy` 时，`memory_tidy` 每次改动后发一次：每项是一组合并或一条删除，`from` 是改动前的记忆，宿主按 `id` 撤销（`memory.untidy`）。 */
  'memory.tidied': { items: TidyItem[] }
  /** 宿主声明 `tidy` 时，`skill_propose` 起草的技能：宿主问用户收不收，收下才写进技能目录。 */
  'skill.proposed': { name: string; description: string; body: string; why: string }
  /** 宿主声明 `learn` 时，握手后与每次画像变化后发一次：在用的条目（旧的在前，最多 60 条），再接 7 天内拿掉的。宿主据此改写个人上下文的「关于我」。 */
  'profile.sync': { items: ProfileItem[] }
  /** 宿主声明 `learn` 时，`persona_propose` 起草的一条沟通风格调整：宿主问用户收不收，收下才写进人设。 */
  'persona.proposed': { id: string; change: string; why: string }
  /** 宿主声明 `learn` 时，`automation_propose` 起草的定时任务：宿主问用户收不收，收下用 `automation.accept` 交回引擎建成日程。 */
  'automation.proposed': { id: string; text: string; at: string; timezone: string; recurrence?: string; why: string }
  /** 宿主声明 `tickets` 时：Ticket、子 Ticket、Assignment 有变化时发一条；握手后先重发全部未终结的。state 用 Alcove 面板枚举。 */
  'ticket.changed': { ticket: TicketChanged }
}

/** `ticket.changed` 的票快照；`workspace` 由边车从自己状态补，引擎不带。 */
export interface TicketChanged {
  startPlan?: string
  /** What counts as done, and the person's original words (ADR 0012 cards.adopt). */
  doneMeans?: string
  userWords?: string
  id: string
  parent?: string
  /** 兄弟子票之间的顺序（拆分时的下标）。 */
  order?: number
  title: string
  state: 'proposed' | 'planning' | 'awaiting_start' | 'queued' | 'running' | 'waiting' | 'done' | 'failed' | 'cancelled'
  executor?: string
  worktree?: { name: string; reuse?: string }
  workspace?: string
  assignment?: { id: string; state: string }
  deliverable?: Deliverable
  at: string
  /** ADR 0012：Ticket 的起始 Trigger（`origin.triggerId`），子 Ticket 与父相同。 */
  trigger?: string
  /** ADR 0012：Ticket 上等人回答的问题（`attention`），没有时不带。 */
  question?: string
  /** ADR 0016：各次执行，旧的在前。`endedReason` 取 `retried`、`reassigned`、`hostRestarted`、`split`、`cancelled` 等。 */
  attempts?: TicketAttempt[]
  /** ADR 0016：决策闸，未答与已答的都带；答复经 `gate.answer`。 */
  gates?: TicketGate[]
}
/** ADR 0016：一次执行。 */
export interface TicketAttempt { id: string; attempt: number; retryOf?: string; state: 'pending' | 'running' | 'ended'; executor?: string
  startedAt?: string; endedAt?: string; endedReason?: string; report?: { state: string; summary: string; at: string } }
/** ADR 0016：一个决策闸。`askedBy` 是开闸那次执行的 Assignment id（或 `engine`），`attempt` 是它的序号。 */
export interface TicketGate { id: string; question: string; options?: string[]; askedBy: string; attempt?: number
  state: 'open' | 'answered' | 'withdrawn'; at: string; answer?: string; answeredBy?: string; answeredAt?: string }

/** ADR 0012：握手 `contacts` 的一项。 */
export interface Contact { id: string; name: string; signature?: string }
/**
 * T19：bot 所在的一个群（握手 `rooms`、`rooms.changed` 的一项，来自 Alcove `bots.list` 的 `rooms`）。`peers` 是在这个群里能把活派给谁的 bot id
 * （不含它自己和 Index），`names` 是他们的名字（id → 名字；`contacts` 只有主人允许它派给的，不一定有他们）；`hasIndex` 表示 Index 也在群里；`paused` 为 true 时现在不能派。
 */
export interface Room { roomId: string; name: string; goal?: string; paused?: boolean; members: string[]; peers: string[]; hasIndex?: boolean; names?: Record<string, string> }

/** 宿主 → 引擎 */
export interface EngineMethods {
  'source.deliver': { params: { trigger: Trigger }; result: { accepted: boolean; duplicate: boolean; reason?: string } }
  'thread.closed': { params: { thread: ThreadRef; outcome: 'merged' | 'closed'; at: string; expectedTriggerId?: string; expectedTicketId?: string | null }; result: { ended: string[] } }
  /** 项目控制按起始 Trigger 限定分派，expectedTicketId 可再限定 Ticket。ticketId 兼容旧宿主。 */
  'thread.stop': { params: { thread: ThreadRef; reason: string; expectedTriggerId?: string; expectedTicketId?: string | null; ticketId?: string }; result: { ended: string[] } }
  'schedule.fired': { params: { id: string; at: string }; result: { ok: true } }
  /**
   * 人点了一条 `settlement: "report"` 的消息上的按钮。这是提议中的设置修改唯一的生效途径：只能由宿主发出，
   * 任何 Trigger、任何模型写出来的东西都替代不了。同一次点击重发，答复相同。
   */
  'action.settled': { params: { messageId: string; actionId: string; kind: 'confirm' | 'reject' | 'later'; at?: string }; result: { applied: boolean; reason?: string } }
  /** 执行者清单变了（宿主侧登记变化）；全量新清单。通知，无应答。 */
  'executors.changed': { params: { executors: ExecutorInfo[] }; result: { ok: true } }
  /** 这个 bot 所在的群变了（`onBotsChanged` 带来新的 `rooms`，T19）：全量新清单，主 Session 提示词的群一节随之而变。 */
  'rooms.changed': { params: { rooms: Room[] }; result: { ok: true } }
  /** 用户在宿主的界面里删掉一条记忆（宿主声明了 `memory`）。 */
  'memory.forget': { params: { id: string }; result: { forgotten: boolean } }
  /** 用户在宿主的整理记录里撤销一项（宿主声明了 `tidy`）：合并前的记忆回来、合并出的那条删掉，或删掉的那条回来。 */
  'memory.untidy': { params: { item: string }; result: { undone: boolean } }
  /** 用户在宿主的界面里拿掉（`active: false`）或恢复一条画像（宿主声明了 `learn`）；随后发 `profile.sync`。 */
  'profile.set': { params: { id: string; active: boolean }; result: { updated: boolean } }
  /**
   * 宿主声明 `tidy` 时的后台活（闲时整理记忆、学习用户）：引擎在单独的会话 `housekeeping-<id>` 里跑，用部署配置的工具模型
   * （`toolModel`，没配就用主模型），只给整理用的工具，一次跑一个；同一个 `id` 只跑一次，没跑完的重启后接着跑。
   * 会话不进主会话的历史，跑完的在下次启动时删掉。
   */
  'tidy.run': { params: { id: string; text: string }; result: { accepted: boolean } }
  /**
   * 用户收下了一个 `automation.proposed`（宿主声明了 `learn`）：引擎按它建一个 `trigger` 日程，替 `actor` 在 `channel` 里执行，
   * 照常回 `schedule.set`。日程 id 是 `sch-auto-<id>`，同一个提议重发只建一次。
   */
  'automation.accept': {
    params: { id: string; text: string; at: string; timezone: string; recurrence?: string; actor: ActorRef; channel: ChannelRef }
    result: { schedule: Schedule }
  }
  /** 用户在宿主的界面里取消一个日程；引擎照常回 `schedule.cancel`。 */
  'schedule.remove': { params: { id: string }; result: { removed: boolean } }
  /** 用户在宿主的界面里勾掉（或重新打开）一条待办（宿主声明了 `todo`）。 */
  'todo.done': { params: { id: string; done: boolean }; result: { updated: boolean } }
  /** 用户在宿主的界面里加一条待办；`id` 由宿主生成（`todo-` 开头），同 id 重发只加一次。 */
  'todo.add': { params: { id: string; text: string; due?: string }; result: { todo: Todo } }
  /** 用户在宿主的界面里删掉一条待办。 */
  'todo.remove': { params: { id: string }; result: { removed: boolean } }
  /** 用户改了人设与说话风格；下一回合起主 Session 的提示词带上它。 */
  'persona.set': { params: { text: string }; result: { ok: true } }
  'task.update': { params: { taskId: string; ticketId: string; event: TaskEvent; requireReplica?: true }; result: { ok: true; replicated?: true } }
  /**
   * ADR 0016：人在宿主上答了一个决策闸。第一个答复生效；之后相同的答复回 `accepted: true, duplicate: true`，不同的回
   * `accepted: false, reason: "answerConflict"` 并带先答的那一份。只能由宿主按人的点击发出。
   */
  'gate.answer': { params: { ticketId: string; gateId: string; answer: string; by: string }
    result: { accepted: true; duplicate?: true } | { accepted: false; reason: string; conflict?: { answer: string; by: string; at: string } } }
  /** 用户在任务面板上改计划。`change` 恰为五种之一；结果 applied:false 带原因。 */
  'plan.update': { params: { id: string; change: PlanChange }; result: { applied: boolean; reason?: string } }
  /** 变更流里引擎还没见过的变更（`seq` 大于它回放到的位置），按序回放；`done` 表示握手后的追赶完成，引擎这才开始工作。 */
  'replica.apply': { params: { changes: StreamChange[]; done?: boolean }; result: { applied: number } }
  'engine.idle': {
    params: Record<string, never>
    result: { quiescent: true; pendingOutbox: number } | { quiescent: false; retryAfterMs: number }
  }
  /** 宿主交来的工作是否已经了结（Trigger 都有结论、没有进行中的模型回合、Effect 与 Outbox 清空、变更已推完）；不退出。 */
  'engine.settled': { params: Record<string, never>; result: { settled: true } | { settled: false; retryAfterMs: number } }
}

/** 引擎记下的一行变更：整行内容（`delete` 时为 null），`pk` 是主键列到值。 */
export interface ReplicaChange { n: number; table: string; pk: Record<string, unknown>; op: 'insert' | 'update' | 'delete'; row: Record<string, unknown> | null; at: string }
/** 变更流里的一行变更：`seq` 由变更流编号，`origin_instance` 是推它的那处。 */
export interface StreamChange { seq: number; table: string; pk: Record<string, unknown>; op: 'insert' | 'update' | 'delete'; row?: Record<string, unknown> | null; origin_instance?: string }
/** 主 Session 的一条 dsh 会话事件，原样；`seq` 是它在日志里的位置。宿主不解释其余字段。 */
export interface LogEvent { runtime?: 'index' | 'dsh'; seq: number; [field: string]: unknown }
/** 变更流没收下的一条记录和它在变更流里的版本（`current`，变更流里没有这条时为 null）。 */
export interface ReplicaRestore { table: string; pk: Record<string, unknown>; current: { op: 'insert' | 'update' | 'delete'; row?: Record<string, unknown> | null } | null }

/** `plan.update` 的改动形状。 */
export type PlanChange =
  | { kind: 'retry'; assignmentId: string }
  | { kind: 'start' }
  | { kind: 'return'; reason?: string }
  | { kind: 'executor'; executor: string }
  | { kind: 'cancel' }
  | { kind: 'order'; index: number }
  /** ADR 0018：人在改动上写的评论，合成一条交给当前那次执行。 */
  | { kind: 'review'; text: string }
  /** T11：Index 的验收退回意见（不是用户的话、不带授权），按 returnKey 去重地恢复已结束的 Ticket。 */
  | { kind: 'acceptance-return'; text: string; returnKey?: string }

export interface EngineNotifications {
  'agent.idle': {runtimeId:string; sessionId:string; text:string; error?:string}
}
