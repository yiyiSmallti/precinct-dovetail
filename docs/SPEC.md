# Dovetail 首期执行 Spec

版本 0.3 · 对应 PRD 0.3（0.2 新增第 9 节项目 Issue 与交付单、M7；0.3 按 [ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md) 三层协作补第 3、5、9 节和 M8，标「ADR 0008」的部分是设计，未实现）

## 1. 仓库结构

```
registry/
  schema/index.schema.json       索引：schemaVersion, plugins[]{ name, versions[]{ version, engines.dsh, alcove.host, requires, sha256, size, url(.tgz), sigUrl(.tgz.sig) } }, signedAt, signature
  cli/                           Go：dovetail pack（调 pnpm pack）| sign | publish | mirror | verify
plugins/                         每个目录都是一个 npm 包（package.json 含 engines.dsh、组合包 patch、alcove 字段），边车 Go 源码在 sidecar/
  alcove/dovetail/               市场视图；空组合包 patch + Go 边车
  alcove/daily/                  日常 bot；dependencies: daily-tools；alcove.profiles: [daily]；Go 边车
  alcove/cloister/               组织功能；dependencies: platform-core, org-tools；alcove.requires: daily；alcove.profiles: [worker]；Go 边车
  gatehouse/cloister/            Gatehouse AuthPolicy + AuditSink；npm 包形态，gatehouse 字段 + Go 可执行文件
bundles/
  daily-tools/                   TS；引擎（原型改造）+ 记忆/日程/任务工具；pnpm；engines.dsh 锁范围
  platform-core/                 TS；接收注入的归属与令牌、provider 切换、org-tools 挂载、跨归属复制拦截、禁 session-log 上传
  org-tools/                     TS；日历、通讯录、组织知识、投递；凭据不入环境，调用经 Cloister API 的短时效 business_token
profiles/
  daily/cordis.patch.yml         禁用文件、shell、MCP、子代理；只加载 daily-tools（+ platform-core 当组织）
  worker/cordis.patch.yml        完整工具 + platform-core + org-tools
sdk/
  alcove-plugin-go/              Alcove 宿主扩展协议 v1（边车）的 Go 封装（从 Alcove 仓库的协议文档实现，不引用其源码）
  gatehouse-plugin-go/           Gatehouse 插件接口 v1 的 Go 封装（同上）
e2e/
```

两份 SDK 只是对两个宿主公开协议的实现，不共享宿主源码，符合"不共享代码库"原则。

## 2. 包格式与签名

- 包：`<name>-<version>.tgz`，即 `pnpm pack` 产出的标准 npm 包，遵循 dsh 官方插件协议（`engines.dsh`、组合包 patch、`dependencies`），宿主侧能力写在 `package.json` 的 `alcove` 或 `gatehouse` 字段，边车可执行文件在包内 `bin/`。字段定义见 Alcove SPEC 3.2。首期 Windows 一个平台，不做按平台分包。
- 包内不得有 install/postinstall 等脚本；`dovetail verify` 检查这一条并跑 `dsh plugin --profile <临时> add <tgz>` 与 `--dump-config`。
- 签名：Ed25519，对 `.tgz` 的 sha256 签名，产出 `<name>-<version>.tgz.sig`；索引整体再签一次。dsh/pnpm 不验发布者签名，由 Alcove/Gatehouse 校验。公钥分发：第一方公钥内置在 Alcove/Gatehouse，组织公钥由 Cloister 策略下发。
- 字段级格式（`.sig` 为一行 base64 的 Ed25519 签名、索引签名前缀与规范 JSON、公钥文本格式、宿主校验顺序）见 [`registry/README.md`](../registry/README.md) 与 [`registry/schema/index.schema.json`](../registry/schema/index.schema.json)。第一方包名统一用 `@precinct/` scope（`@precinct/daily`、`@precinct/daily-tools` 等）。
- `daily-tools`、`platform-core`、`org-tools` 本身也是 dsh 包，作为插件包的依赖一起出现在索引与镜像里；组织的 npm 内网镜像（策略 `dsh_bundles.registry`）可直接托管它们。
- 镜像：`dovetail mirror <index_url> <dir>` 下载索引与全部包并校验，组织放到内网静态站；Alcove 策略 `alcove_plugins.registry` 指过去。

## 3. `daily-tools` 引擎改造计划（对 dsh-superagent-prototype）

保留：Engine（同步、单事务命令、定时 pass）、Store（SQLite 表结构：trigger/disposition/trigger_thread/thread/ticket/decision/effect/outbox/kv）、Effects 与重试、Outbox、Policy/Mandate/Subscription、orchestrator 工具（eval/route/report）、router 与 worker 两类 preset 的提示词骨架。

去掉：GitHub 与 Feishu Source、面板 Web UI、tmux 服务脚本、`gh`/`lark-cli` 包装器。

改造：

1. Source 接口外置：引擎不再内置任何 Source。宿主与引擎之间走 [`daily-tools` 宿主接口 v1](../bundles/daily-tools/HOST-INTERFACE.md)：引擎启动后经本机 IPC（Windows 命名管道 / Unix 套接字）连宿主，宿主用 `source.deliver(trigger)` 送 Trigger，引擎用 `channel.send(message)` 交 Outbox 消息，另有日程同步、本机任务、空闲退出三组方法。dsh 的 SDK JSON-RPC 方法集固定，不能挂这些方法，所以是独立连接。宿主（Alcove `daily` 边车或 Cloister bot 宿主）实现宿主端。
2. 状态目录：`stateDir` 固定为 bot 工作区目录（cwd），SQLite 文件名不变，便于同步。
3. 回合进程非常驻：引擎在进程启动时恢复、收到 `engine.idle` 时把未完成 Effect 落库并退出；宿主负责在新 Trigger 到来时拉起进程并重放 `source.deliver`（按 Trigger id 幂等）。未发的 Outbox 消息由引擎在下次握手后重发，宿主不读引擎 SQLite。
4. 新工具：`memory.read/write/forget`（append-only 记录表 `memory`）、`schedule.create/list/cancel`（表 `schedule`，到点由宿主程序化层触发，不经模型）、`task.launch({executor: local|cloud, workspace, prompt})`（本地：宿主拉起 worker；云端：由 `platform-core` 注入的实现调 Cloister API）。这里的 `executor: local|cloud` 只是早期草图，宿主接口里没有这个参数：本机还是云端由宿主声明的能力和 `origin` 决定（宿主接口 4.2）。ADR 0008 起 `task.launch` 加可选 `executor`（具体执行者）和 `worktree`，由 Router 逐个 Ticket 选择，见第 9.2 节。
5. Worker 侧：`worker` profile 下的 dsh 会话通过 `orchestrator.report` 向引擎报告；本机交互式任务的审批直接呈现（Alcove 原生能力），云端任务的审批经报告转达。
6. 多租户无关：引擎永远单租户（一个 bot 工作区一个实例），多租户在宿主。

依赖锁定：`engines.dsh` 与 Alcove 随包的 dsh 版本一致；每次 dsh 升级重跑 D2、D3。

## 4. `platform-core` 与 `org-tools`

- `platform-core`：启动时读宿主注入的环境（归属、gateway_token、Cloister API 地址、business_token 获取方式）；按归属切 provider（个人直连，组织走 Gatehouse）；禁 `session-log-deepseek`；在文件工具层拦截跨归属路径（源与目标工作区归属不同即拦截并要求确认、记审计）；为 `daily-tools` 注入 `task.launch(cloud)` 实现。
  - 实现现状（2026-11-02）：provider 切换与禁 session-log 已做，形式是 `plugins/alcove/cloister/cordis.patch.yml`（纯 patch，`!!js` 读环境变量给 pi-ai 加 `precinct-gateway` 路由），随 Alcove `workspace.attach` 装进组织工作区 profile；宿主侧由启动钩子返回 `provider` 选路由、不注入个人凭据（precinct-alcove#21）。跨归属拦截、`org-tools`、`task.launch(cloud)` 注入待做，届时再拆成独立包。
- `org-tools`：日历、通讯录、组织知识、投递四组工具，全部调用 Cloister API，凭据为短时效 business_token，由宿主在拉起时注入，不进 env 的持久部分；工具描述可被 Gatehouse 脱敏。

## 5. Alcove 侧插件（Go）

- `daily`：边车子进程；能力 `settings_page, inbox, runtime_launch_hook, background, workspace_hook`。职责：bot 工作区目录（`%LOCALAPPDATA%\Alcove\bot\`）；本地 Source（对话视图输入、定时器到点、本地任务事件）；程序化过滤（去重、到点提醒直接投递）；需要 Eval 的 Trigger → 确保 daily 回合进程在跑（经 Alcove `runtime` RPC 拉起，cwd = bot 工作区，profile daily）→ `source.deliver`；接 `channel.send` → `inbox.post` 到对话视图；Outbox 补发。ADR 0008（设计，未实现）：`daily` 另声明 `task_source`，Alcove 任务面板的内容由它提供：把成员的 bot（个人的 `bot/` 引擎，成员加入组织后的 `bot-org/` 引擎）手上的 Ticket、子任务和各自的执行者，据引擎的 `ticket.changed` 通知（9.2 第 9 条）经 `tasks.upsert({ id, parentId?, title, state, origin, workspaceId?, worktree?, executor?, deliverable?, actions? })` 推进面板，`tasks.remove({ id })` 撤下；`actions` 是面板上显示的按钮 `[{ id, label, style? }]`。用户在面板上改计划（换执行者、取消子任务、调顺序），宿主回调推送这条任务的边车的 `onTaskEdit({ id, change })`，`daily` 边车把它转成宿主 → 引擎的新请求 `plan.update`；点按钮时 `change` 为 `{ action: <按钮 id> }`。计划以引擎为准，面板不自存一份。`daily_bot.default_primary` 默认值改为 `device`：成员有一台已批准的设备时，首次就把它注册成主力；只影响没有显式设置这一项的组织和新加入的成员，已显式写 `cloud` 的组织、已在云端激活的成员不自动迁移，设备离线时的排队与切回云端不变。
- `cloister`：边车子进程；能力全部（含 `workspace_session`：本机任务在组织工作区里跑会话）。职责见 PRD F4；与 Cloister 的通信全部 HTTPS + org_token；同步引擎（内容寻址文件、JSONL 追加、SQLite 变更流）；租约；加解密（组织密钥，AES-GCM，密钥随 org_token 刷新）；主力环境切换 UI（设置页 + 卡片）；没有自己的对话视图，组织 bot 不直接和用户对话，通知和卡片经 org link 交给 `daily` 显示在日常助手的对话里；`local_task_request` 确认卡（插件 README「本机任务」）；企微深链处理。
  - 三层协作下的职责（[ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md)，设计，未实现）：`cloister` 插件不收派单，也不另开收件通路。项目 Issue 仍按 Cloister SPEC 3.7 以 `issue.assigned` Trigger 送给成员的 bot，主力在本机时经 `bot.turn` 与 org link 到设备上的引擎；评审、返工和 `thread.closed` 照第 9.5 节；引擎写的 `ticket` 行（报告、交付物、`executors`）经 bot 工作区复制进变更流，`services/project` 照 3.7 读取，不需要新的回报接口。插件只多做三件事：
    - 看板页（第 9.3 节），不变。
    - 把现有的 `local_task` 确认卡从日常助手的对话挪进 Alcove 任务面板，经 `task_source` 推送，按钮用 `tasks.upsert` 的 `actions` 表达；点按钮时宿主调插件边车的 `onTaskEdit({ id, change: { action } })`，插件再调现有的 `POST /v1/bot/local-tasks/{id}/answer`。
    - 本机执行的交付（已实现）：代码类在成员对应好的仓库代码工作区里跑（`cloister` 插件以所有者身份 `task.start`），结束后提交并用成员自己本机的 git 凭据推本代分支（`issue-<id>` 前缀，分支名由 Cloister 给），推上去后插件用同一个成员 Gitea 凭据开 PR（作者是成员本人，同一分支已有开着的 PR 就沿用；2026-12-19 用户决定由 bot 自己开），webhook 按分支认领后建交付单（连廊仍不持 Gitea 写凭据，与 Cloister #36 一致）；文件类在成员设为该项目「文件工作区」的空文件夹（不是 git 仓库，挂到本插件）里跑：launch 时插件把项目工作区的最新 revision 只读拉成这份副本（`GET /v1/sync/projects/{p}/workspaces/{p}/revisions/latest` 与 `…/file`，记下基线版本），再以所有者身份 `task.start`（不带 worktree）；每轮结束把副本与基线比对，结果里的 blob 以成员身份传到 sync（`/v1/sync/blobs/missing`、`PUT /v1/sync/blobs/{sha}`），再 `POST /v1/projects/{p}/issues/{id}/file-delivery`（`entries` 为副本的完整清单，`parent` 为基线版本）提交成待定 revision，报 `{ kind: "file", paths, revision }`（`revision` 是 Cloister 回的提议 id）；提交失败在任务面板上给「重试提交」。项目工作区本身不被改写，一个文件工作区同时只跑一个没交付完的任务。令牌只在插件里，不进执行者的环境。成员还要在插件里把项目绑定的仓库对应到本机的一个组织工作区（一份 clone），文件类则把项目对应到一个空文件夹。
  - Cloister 的成员收件端（`services/agent-inbox`）降为兜底，只供没装 Alcove 的成员使用，它的规则不变；装了 Alcove 的成员不经它收单。
- `dovetail`：边车子进程；能力 `settings_page, sidebar_item, plugin_install`。插件市场：侧栏入口（有更新时标数量，直接打开市场页）+ 设置页（索引地址一行，每个包一张卡片）；读签名索引（URL 或离线镜像目录，设置里填），按 `engines.alcove` 与已装版本列出可装、可更新的包；下载后先对索引里的 sha256、大小，再用宿主给的信任公钥（`plugins.trustedKeys`）验签，最后交 Alcove `plugins.install`：宿主自己再验一遍签名、跑预检，每次安装或更新都由用户在 Alcove 里确认。Alcove 安装包内置一份签好的 dovetail，首次启动预装；用户卸载后不再自动装回。

## 6. 里程碑

- M1 市场（1.5 周）：schema、CLI（pnpm pack + 签名 + verify 里的 dsh 安装校验）、镜像；`dovetail` 插件。验收 D1。
- M2 引擎改造（3 周）：按第 3 节 1–4；stdin Source 测试宿主；验收 D3。
- M3 `daily` 插件（2 周）：宿主侧 + profile；验收 D2。
- M4 `platform-core`/`org-tools`/`worker` profile（2 周）。
- M5 `cloister` 插件（3 周，与 Cloister 后端并行，依赖其 API 稳定）；验收 D4。
- M6 `gatehouse-cloister`（1 周）；验收 D5（已完成：`e2e/d5-gatehouse-cloister.sh` 对 Cloister 假端点通过，报告由 [e2e 工作流](../.github/workflows/e2e.yml) 上传到 `e2e-report-d4-d5` 工件；部门用 Cloister 假端点签发令牌时指定的值验证）。
- M7 项目 Issue 与交付单（2.5 周）：引擎改动约 1 周，Alcove 看板页约 1.5 周（第 9 节）；验收 D6。依赖 Cloister `services/project`（Cloister M7）。
- M8 三层协作（约 7.25 周，ADR 0008；已实现，D7 通过）：引擎是大头，约 3 周（Router 选执行者、子 Ticket 与 `parent`、沿用 worktree、`task.launch` 新字段、`ticket.changed`、`plan.update`、开工确认、`executors` 报告、本机版 Worker 提示词）；`daily` 边车的 `task_source` 推送与 `onTaskEdit` 转 `plan.update` 约 1 周；`cloister` 插件的 `local_task` 卡进面板、仓库与本机工作区对应、git 令牌推送与开 PR、文件类待定 revision 约 1.5 周；总 bot 的三项能力和两个新 Source 在引擎与宿主接口一侧约 0.75 周；验收 D7 约 1 周（第 9.6 节）。依赖 Alcove 的 `task_source` 与 worktree 管理、Cloister 的总 bot Source、`org:knowledge` 和桌面 git 令牌；这些接口先定下来，边车和引擎用假 Alcove、假 Cloister 推进，不等后端。
- 合计约 15 周（M1–M7），M2/M3 与 M4/M5 可两人并行压到 10 周；M8 另加约 7.25 周，不在这个合计里。

## 7. 测试策略

端到端为唯一机制：`e2e/` 用 Go 驱动真实 Alcove 测试构建 + 真实 Gatehouse + Cloister 的 e2e 环境（或其假端点），跑 D1–D5，报告与截图到 `e2e/report/`。引擎的 D3 用 stdin Source 宿主，报告附 SQLite 各表的前后快照作为工件。不写单元测试。

## 8. 风险

- 原型是研究代码，Engine 与 Session 管理的耦合可能比文档显示的深：验证周第 6 项先量改动量。
- 两份 Go SDK 要跟随宿主协议演进：协议版本号握手，SDK 按主版本分支。
- `cloister` 插件体量最大且依赖后端：先用 Cloister 的契约 schema 搭假端点推进，不等后端。

## 9. 项目 Issue 与交付单

对接 Cloister SPEC 3.7（precinct-cloister#32）：人在项目里开的 Issue 送到负责人的 bot，Worker 做完交出交付物，人评审，要求修改时回到同一个 Ticket。Issue、交付单、看板的状态都在 Cloister 的 `services/project`；Dovetail 这边只让引擎能「交了等评审、评审完才结束」，并把交付物报出来。

[ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md)（设计，未实现）把这条链按三层重新定了，但不另开通路：Issue 仍按 3.7 以 `issue.assigned` Trigger 送给负责人的 bot，那就是第 2 层的 Index（成员的 bot，即 Router，默认在本机；成员加入组织后是 `bot-org/` 下的引擎）。Cloister 不指定执行者，由负责人的 Index 逐个 Ticket 选；执行者在第 3 层（本机 dsh、Index 运行时、Pi、Codex、Claude Code，或 Cloister 云沙盒），不与 Cloister 往来；第 1 层是总 bot，只多三项能力，仍不派单。9.1、9.5 不变，9.2 到 9.4、9.6 里标「ADR 0008」的是增补。

### 9.1 引擎里已有、直接用的

- **Ticket 订阅来源 Thread。** 从一条 Trigger 接受的 Ticket 自动订阅它的全部 Thread（`Tickets.create`）。Cloister 把 Issue 的 Trigger 放在 Thread `issue:<id>` 上，之后这个 Thread 上的评论、评审意见、CI 结果都按 Subscription 直接到这个 Ticket，不再经 Eval。
- **对应关系已在变更流里。** `thread` 表整行复制（宿主接口 4.3），行里有 `subscriptions`；Cloister 读 `issue:*` 的 `thread` 行就知道是哪个 Ticket，再读 `ticket` 行拿最近的报告。引擎不用另报。
- **跟随 Thread 的 Ticket 交了不结束。** 原型给 GitHub PR 做的 `follows`：Ticket 以 `own` 方式跟随一个 Thread 时，`ready` 报告不结束 Ticket，要等这个 Thread 关闭（`Tickets.threadClosed`，结局 `merged` / `closed`）；关闭之前又有活、活还没完的，等它下一次 `ready` 再结束。
- **「等评审」阶段。** 最近报告是 `ready` 的 Ticket 处在 `person / review`（`003-execution.md`），Worker 交还名额，后台 shell 可以继续跑；Thread 上来了新消息，Worker 在原会话里接着做。

### 9.2 引擎与宿主协议

1. **Trigger 加两个可选字段**（宿主接口次版本，未知字段照旧忽略）：
   - `review: true`：从这条 Trigger 接受的 Ticket 在创建时、同一事务里以 `own` 方式跟随它的主 Thread（`threads[0]`）。效果同 GitHub PR：`ready` 不结束 Ticket，等宿主说这个 Thread 关了。同代派单和评论同时进入 Eval 时，权限仍由 Eval 判定，Ticket 从匹配且获得显式准入的派单读取交付要求。
   - `deliverable: "file" | "code" | "answer"`：这个 Ticket 的 `ready` 报告必须带同类的交付物，否则 `orchestrator_report` 报错，Worker 补上再报。
   这两项进核心的 `Trigger` 模型，不放 `meta`：`meta` 归 Source 私有，核心不解释。
2. **`ready` 报告带交付物。** `orchestrator_report` 加参数 `deliverable`（只能和 `state: "ready"` 一起出现），存进 `Assignment.report.deliverable`，随 `ticket` 行进变更流：
   - `{ kind: "file", paths: string[], note? }`：改动文件相对于工作区的路径。编排器在发布文件报告前固化当次文件清单。引擎复制的 `Assignment.report.sourceEventId` 对应宿主任务事件，供 Project 绑定本轮评审版本。
   - `{ kind: "code", repo, branch, pr }`：Gitea 上的仓库（`<owner>/<name>`）、分支、PR 编号。
   - `{ kind: "answer", text, sources?: string[] }`：答复正文和出处（网址或工作区路径）。
   本机 worker 经 `task.update` 的 `report` 事件同样可以带 `deliverable`。
   现有的 `pr_number` 参数只给内置的 GitHub Source 用，不动。
3. **宿主 → 引擎两个新请求：**
   - `thread.closed { thread, outcome: "merged" | "closed", at }`：调 `Engine.threadClosed`。批准并写回、PR 合并、答复被采纳时为 `merged`；拒绝交付、PR 未合并就关闭时为 `closed`。按 `(thread, outcome, at)` 幂等。结果 `{ ended: string[] }`，列出因此结束的 Ticket。
   - `thread.stop { thread, reason }`：Issue 改派、撤回或不做了。结束所有订阅这个 Thread 的开着的 Ticket，结束方 `human`、结局 `stopped`，停掉在跑的 Assignment；`reason` 进 Ticket 的结束记录。和 `thread.closed` 不同，不等 Worker 把手上的活做完。
4. **Worker 提示词**（`prompts/worker.md` 及交接相关段落）：说明三种交付物各交什么；代码类通过 `cloister-cli branch` 读取本次派单的分支，在该分支上提交，用 `git push` 和 `cloister-cli pr open` 推送、开 PR（都由 Cloister 的沙盒提供，Worker 手里没有 Gitea 凭据）；交了之后进入等评审，评审意见会作为新消息到达，按意见改完再报 `ready`，不要自己结束。
5. **宿主接口文档**：`HOST-INTERFACE.md` 补 Trigger 的两个字段、4.1 的两个请求、`task.update` 的 `deliverable`；`dailyTools.hostProtocolVersion` 升一个次版本。

**ADR 0008 增补**（设计，未实现）。下面都只增可选字段或可选方法，是对 `daily-tools` 宿主接口 v1 的增补：旧宿主和旧引擎按「未知字段忽略、未知方法回 `-32601`」照旧工作，不给新字段时行为和现在一样。字段级定义见 `HOST-INTERFACE.md` 第 9 节。

6. **握手加执行者清单。** `host.hello` 结果加可选字段 `executors: { id, label, kind, mode? }[]`：`kind` 是运行时的 `kind`（`dsh`、`index`、`pi`、`codex`、`claude-code`，本机模式另有自己的 `kind`，如 `codex-native`，以及 `cloud-sandbox`），`mode` 取 `managed | native`，取值同 Alcove `runtime.register`。清单是宿主已登记、当前可用的执行者，组织任务也一样，不设白名单（ADR 0008 决定 8）；策略里的总开关 `executors.local.enabled` 关掉时本机执行者不可用，清单里不含它们。主力在云端时清单只含云沙盒，派本机执行者仍走现有的 `local_task` 确认卡（要有设备在线、有人接下），`task.launch` 不带 `executor`，由接下卡片的设备按默认运行时执行（第 15 条）。不给这个字段时引擎不选执行者。
7. **Router 逐个 Ticket 选执行者。** `orchestrator_route` 的 `accept` 项加可选 `executor`（取自清单的 `id`），创建 Ticket 时记下；不给就由宿主按设置取默认值，和现在一样。清单连同每项的 `kind`、`mode` 写进 Router 提示词。Ticket 内的 Assignment 仍按顺序执行，每次 `task.launch` 都用 Ticket 上记的执行者。`task.launch` 加两个可选字段：
   - `executor`：执行者 id。
   - `worktree`：worktree 的名字，worktree 由宿主建；暂定保留 `{ name, reuse? }` 的形状。`name` 是 Router 在 `accept` 里已经起的 `worktree_name`；`reuse` 是要沿用其 worktree 的 Ticket id（第 8 条）。要不要新建 worktree、工作区不是 git 仓库时怎么办归宿主（ADR 0008 设计第 4 节），引擎不指定。ADR 0008 定的是「名字」，`{ name, reuse? }` 是这里暂定的形状。

   `task.launch` 由 `daily` 边车落到 Alcove 宿主的 `task.start`，`executor`、`worktree` 随之带过去。同一个 Ticket 第一次拉起时由用户确认工作区，它的子 Ticket 沿用，不再逐个确认（宿主从 `ticket.changed` 的 `parent` 知道亲缘）。

   宿主只核对两件事：执行者是否已登记，能否满足当前工作区的只读要求（工作区只读期间，做不到只读的执行者不在组织工作区里拉起）。做不到时回 `{ accepted: false, reason }`，引擎把失败记在 Ticket 上交给 Router，Router 换一个执行者或请人决定，引擎自己不换。换执行者与第 9 条面板上的改派是同一条引擎命令，Router 一侧的工具形态待定。Ticket 记了本机执行者时，`origin: "project"` 的派工由宿主在本机跑，`triggerId` 仍必填，引擎不再因为没声明 `task.project` 就让它排队，只要所选执行者可用。
8. **并行用子 Ticket。** 需要并行时，Router 为每个子任务建一个子 Ticket：`accept` 项加可选 `parent`（父 Ticket id，暂定的表达），Ticket 模型加 `parent`，随 `ticket` 行进变更流；子 Ticket 各有自己的执行者和 worktree。依赖用先后表达：后一个子 Ticket 等前一个结束再启动，`worktree.reuse` 指向前一个，宿主让它在同一个 worktree 里接着干。全部子 Ticket 结束后父 Ticket 汇总，报告带第 11 条的 `executors`。这里的 `parent` 只是引擎里的拆分，和 Cloister Issue 的 `parent`、`blocked_by`（跨人的依赖）是两回事。
9. **`ticket.changed` 与 `plan.update`：引擎和面板之间。** 两个新方法，都经 `daily` 边车：
    - `ticket.changed`（引擎 → 宿主，通知）：Ticket、子 Ticket、Assignment 有变化时发给 `daily` 边车，边车据此调 `tasks.upsert`；`plan.update` 被采纳后也发。宿主不读引擎的 SQLite，个人 bot 的工作区又不复制，面板只能靠这条通知。参数暂定 `{ ticket: { id, parent?, title, state, executor?, worktree?, workspace?, assignment?: { id, state }, deliverable?, at } }`；宿主在握手的 `capabilities` 里声明 `tickets`（暂定）才发，握手后重发全部未结束的 Ticket 一次（同 `todo.sync` 的做法），之后每次变化一条。
    - `plan.update { id, change }`（宿主 → 引擎，请求）：`id` 是 Ticket id，`change` 暂定五种：换执行者、取消子任务、调顺序（ADR 0008 设计第 1 节），以及开工、退回（第 13 条）；结果 `{ applied: boolean, reason? }`。引擎采纳后照常写变更流并发 `ticket.changed`；改派执行者的做法是停掉在跑的 Assignment，按新执行者重新 `task.launch`（ADR 0008 验收 1）。Ticket 已结束、执行者未登记或满足不了只读要求时回 `applied: false` 与原因。面板上的修改经 Alcove 宿主的 `onTaskEdit({ id, change })` 到推送这条任务的边车，`daily` 边车把它转成 `plan.update`（第 5 节）。计划以引擎为准。
    - 点按钮（`change` 为 `{ action }`）由推送这条任务的边车处理：`local_task` 卡的按钮由 `cloister` 插件调现有的回答接口；Ticket 卡上的「开工」「退回」由 `daily` 边车转成 `plan.update`（第 13 条）；子 Issue 提议的确认见第 15 条。
10. **本机执行者的交付。** 本机执行者没有 Gitea 凭据，令牌也不进执行者的环境（ADR 0008 决定 2）。Ticket 记了本机执行者时，Worker 提示词里代码类的做法改为：在自己的 worktree 和分支上提交（分支以 `issue-<id>` 为前缀，重新分派时按 Cloister SPEC 3.7 另起新一代分支），不 push、不开 PR。推送由 `cloister` 插件做（第 5 节）；执行者结束后，宿主再经既有的 `task.update` `report` 事件把 `deliverable` 交给引擎，作为这条 `ready` 报告的一部分，形状同第 2 条：
    - 代码类：代码类在成员对应好的仓库代码工作区里跑（`cloister` 插件以所有者身份 `task.start`），结束后提交并用成员自己本机的 git 凭据推本代分支（`issue-<id>` 前缀，分支名由 Cloister 给），推上去后插件用同一个成员 Gitea 凭据开 PR（作者是成员本人，同一分支已有开着的 PR 就沿用；2026-12-19 用户决定由 bot 自己开），webhook 按分支认领后建交付单（连廊仍不持 Gitea 写凭据，与 Cloister #36 一致）；报 `{ kind: "code", repo, branch, pr, url }`（`url` 是 PR；PR 开不了时没有 `pr`，`url` 是 compare 页面，报告正文写明原因）。
    - 文件类：项目工作区以只读方式拉到本机，Worker 改的是一份副本；`cloister` 插件把它提交为待定 revision，报 `{ kind: "file", paths, revision }`（第 5 节）。

    引擎这边只是不再要求 Worker 自己 push，交付物的类型校验、`ready` 后等评审、评审意见与返工回到同一个 Ticket 都不变。这一项原列在 9.4 首期外。
11. **`executors` 执行摘要。** `orchestrator_report` 加可选参数 `executors`，和 `deliverable` 一样存进 `Assignment.report`，随 `ticket` 行进变更流：`{ executor, summary }[]`，写明用了哪些执行者、各做了什么，形状暂定。`services/project` 读 `ticket` 行时把它写进 Issue 时间线，只作为说明，引擎和 Cloister 都不据此做判断。字段不叫 `execution`，避开引擎已有的 `Ticket.execution`（工作目录与派工说明）。主力在本机时这一行经 bot 工作区复制交出，不另开回报接口。
12. **总 bot 的三项能力与两个新 Source。** 总 bot 现在握手只声明 `decisions`，`acceptMode` 固定 `observe`，Source 只有企微群（Cloister SPEC 3.3）。ADR 0008 决定 5 让 bothost 在握手里按能力再授予三项，互相独立，没声明就没有。能力名是 ADR 定的，工具名暂定：

    | 能力 | 引擎工具 | 宿主方法 | 说明 |
    |---|---|---|---|
    | `project.read` | `project_read` | 引擎 → 宿主 `project.read { view, project?, cursor?, limit? }` → `{ items, cursor? }` | 只读组织内全部项目（项目不能退出，没有可读范围的限制），`project` 省略时跨项目。`view` 取 `issues`、`deliveries`、`reviews`、`ci`、`signals`（Issue、交付单、评审、CI 结果、watchdog 信号）。`items` 的字段归 Cloister `services/project` 的契约，引擎不解释，内容按不可信外部数据交给模型 |
    | `knowledge.write` | `knowledge_write` | 引擎 → 宿主 `knowledge.write { id, target, content, reason }` → `{ revision }` | `target` 是伪用户 `org:knowledge` 命名空间里的条目。一律提交为待定 revision，由有知识评审权限的成员在连廊看板的「知识」页签里批准后生效，没有免审，宿主不得跳过评审；首期不分级、不分类，引擎写入前也不调用模型。权限由管理员在目录里授予。`id` 幂等。`content` 是整份还是增量，等 Cloister 定 |
    | `notify` | `notify` | 没有新方法 | 引擎照常写 Outbox：`channel` 为 `{ source: "org", thread, address: { member } }`，`kind: "notice"`，`purpose: "attention"`（沿用限频），经 `channel.send` 交宿主。宿主在总 bot 声明了 `notify` 时转 Cloister 的 Outbox 发给 `address.member`，并核对这个人与事相关；没声明就像现在一样丢弃 |

    没声明某项能力时，对应工具报错（同缺 `schedule` 时的 `schedule_create`），宿主对方法回 `-32021 unsupported`。这三项不复用成员引擎的 `org-tools`，所以总 bot 的引擎里没有组织凭据。派单、执行、改 Issue 状态、批准交付仍然没有对应工具，宿主也一律返回 403。驱动它的 Source 在企微群之外加两个：项目变更（`services/project` 的事件）和定时巡检（bothost 的 schedule，过去总 bot 不支持）。两个 Source 的 Trigger 由宿主在握手的 `trustedSources` 里声明、`human: false`（这一点是暂定的），名称与 Trigger 形状归 Cloister 契约。「形成提议」不变：沿用 Decision 的 would accept 加看板转提议（Cloister SPEC 3.7）。
13. **开工须本人确认。** 每个项目 Issue（`issue.assigned` Trigger 建的 Ticket）都要过这一关，设置里关不掉；个人请求不经这一关（ADR 0008 决定 3）。Router 接受并做完计划（子 Ticket、各自的执行者）后，Ticket 停在「待确认」（引擎里的阶段名暂定），引擎不派任何 Assignment、不调 `task.launch`；待确认期间到达的评论等消息照常记进 Ticket，开工后一并交给 Worker，`thread.stop` 照常结束它。
    - 主力在本机：`ticket.changed` 带「待确认」，`daily` 边车推的面板卡带 `actions`「开工」「退回」。本人点了，宿主调边车的 `onTaskEdit({ id, change: { action } })`，边车转成 `plan.update` 的 `{ kind: "start" }` 或 `{ kind: "return", reason? }`（用 `plan.update` 的两种 `change`，不另开方法，暂定）。本人也可以先用 `plan.update` 改计划再开工。
    - 主力在云端：没有面板，引擎写一条带 `settlement: "report"` 的 Outbox 消息，正文是计划，`actions` 为 `confirm`（开工）、`reject`（退回）、`later`，发到成员的客户端或企微会话（Source 须在握手的 `confirmSources` 里，Cloister bot 宿主已给 `["org", "wecom"]`）。点击由宿主落账后用 `action.settled` 告诉引擎：`confirm` 开工，`reject` 退回，`later` 仍待确认。这是 `action.settled` 的新用途，此前只用于设置与提示词的提议。
    - 开工：引擎开始派 Assignment（含子 Ticket）。退回：引擎结束这个 Ticket 和它的子 Ticket，按 Router 不接处理，写一条结论为 `ignore` 的 Decision、理由带上，Cloister 照 SPEC 3.7 读 `decision` 表把 Issue 退回待分派。具体是 `stop` 还是新写 `ignore`，对照引擎的 Decision 模型定，暂定。
14. **宿主接口文档（增补）**：`HOST-INTERFACE.md` 加第 9 节「增补（ADR 0008，设计未实现）」，写第 6 到 13 条；实现时 `dailyTools.hostProtocolVersion` 再升一个次版本，`protocol/host-interface.schema.json`、`protocol/types.ts` 的 `HostCapability` 同步。
15. **待定（ADR 0008 没写或只写了一半，要与 Alcove、Cloister 两边定）：**
    - 建子 Ticket 的工具形态（`accept` 加 `parent` 只是暂定）；父 Ticket 自己有没有 Assignment、谁来汇总并报 `executors`。
    - 主力在云端时：Cloister 不登记设备上的执行者，云端的 Router 不知道设备上有什么，`local_task` 卡现在也没有执行者字段；云端能否在卡上指定本机执行者。
    - Index 把子任务升级成子 Issue：落在「提议」，由本人在面板或看板上确认，确认按钮用 `tasks.upsert` 的 `actions`（已定）。引擎用什么工具、经哪条接口建这个子 Issue，待定。
    - 总 bot 在 `observe` 下，三个工具挂在哪个 Session、两个新 Source 的 Trigger 怎样驱动它们，`acceptMode` 是否保持 `observe`。
    - 云端的开工确认卡沿用 `settlement` 通道，而这条通道的卡 24 小时过期，开工要等到本人点：过期后重发还是续签。
    - 知识分级与按分类免审列为以后再定（ADR 0008）；首期所有知识写入都要人审。
    - 设备上交付：`cloister` 插件怎样把结果交给 `daily` 边车、转成 `task.update`（org link `daily-org/1` 要加方法）；文件类的待定 revision 怎样让 `services/project` 找到它（现在靠云任务的 `sourceEventId` 定位归档，`deliverable` 的 file 形状里没有 revision）。

### 9.3 Alcove 里的看板（`cloister` 插件）

Cloister SPEC 3.7 定了看板首期做在 Alcove 里。`cloister` 边车加一页「项目」：按项目列出各列 Issue、交付单（差异、PR 与 CI 状态、答复正文）和成员 bot 的负载；在页上新建 Issue、评论、评审（批准 / 要求修改 / 拒绝），全部调 Cloister 的 `services/project` 接口，用 org_token；状态变化跟客户端长连接上的 `project.changed` 刷新。文件类的 Word / Excel 差异先并排给两版，用 Quire 的预览打开。

**三层协作下的看板页（ADR 0008，设计，未实现）。** 看板页仍在 `cloister` 插件里，上面的功能不变，派给本人的 Issue 也不另开收件通路：它按 3.7 以 `issue.assigned` Trigger 到成员的 bot，主力在本机时经 `bot.turn` 到设备引擎，评审和返工照 9.5。新增的只有：
- `local_task` 确认卡从日常助手的对话挪进 Alcove 任务面板，回答仍走现有接口（插件 README「本机任务」）。
- 项目绑定的仓库可以对应到本机的一个组织工作区（一份 clone），代码类 Issue 的 Worker 在其中以 `issue-<id>` 为前缀的分支和 worktree 上干活。
- Index 把子任务升级成子 Issue 时，子 Issue 落在看板的「提议」列，创建人记为确认的人，由成员本人在面板或看板上确认后才派出（bot 发不出 explicit 请求，PRD F9）。
- Issue 时间线里多一条执行摘要（`executors`，来自 `ticket` 行，由 `services/project` 写进时间线，插件照显示）。
- 看板多一列「待确认」（Issue 状态机在已分派和进行中之间加的，Cloister 一侧）。开工在 Alcove 面板（主力在云端时在客户端或企微的卡片）上点，见 9.2 第 13 条。

### 9.4 首期外

- 引擎自己判断交付物合不合格；首期只查类型对不对。
- 已提前、不再首期外（ADR 0008，已实现）：本机执行的代码类和文件类 Issue。代码类见第 5 节（成员自己推送）；文件类在本机提交为待定 revision。Worker 不拿令牌，见 9.2 第 10 条。

### 9.5 同一 Ticket 上的返工

- V1 验证等评审时到达的 CI 失败消息（`human: false`）能通过主 Thread 的订阅送回原 Worker。
- V2 验证其他项目成员发出的评审意见保留其 actor，并送回同一 Assignment。[D6 运行入口](../e2e/d6.sh)和 [Bothost 联调入口](../e2e/d6-bothost.sh)均检查评审意见的实际去向。

### 9.6 工作量与验收

引擎（Trigger 字段与创建时跟随、交付物、两个宿主请求、提示词、接口文档）约 1 周；看板页约 1.5 周，依赖 Cloister `services/project` 的接口先定下来。

D6 用 stdin Source 宿主驱动引擎：送一条带 `review: true`、`deliverable: "file"` 的 Trigger → Eval accept → Ticket 订阅 `issue:<id>` 并以 `own` 跟随 → Worker 不带交付物报 `ready` 被拒、带上后成功 → Ticket 仍开着、处在等评审 → 送一条评审人的消息 → Worker 接着做、再报 `ready` → `thread.closed merged` → Ticket 以 `merged` 结束。另跑一次 `thread.stop`：在跑的 Ticket 立即以 `stopped` 结束。报告附 `thread`、`ticket` 两表的前后快照和 `replica_log` 里对应的变更，作为 Cloister 读法的依据。

**ADR 0008 增补的工作量与验收。** 工作量见第 6 节 M8，约 7.25 周。D7 对应 ADR 0008 验收第 1、2、3、5 项里属于 Dovetail 的部分，全用假端点，不需要 Cloister 后端。[D7 验收记录](../bundles/daily-tools/e2e/report/D7-three-tier.md) 对应以下四段：
- 引擎：用 stdin Source 宿主握手，`executors` 列已登记的 `dsh`、`codex-native`、`claude-code-native` → 个人请求被 Router `accept` 成两个并行的子 Ticket（带 `parent`，各选执行者）→ 两个 `task.launch` 带 `executor`、`worktree` → 宿主对未登记的执行者、以及工作区只读期间做不到只读的执行者回 `accepted: false`，Router 改选 → `plan.update` 把一个子 Ticket 改派，引擎停掉在跑的 Assignment 并按新执行者重新 `task.launch` → 有依赖的后一个子 Ticket 带 `worktree.reuse` → 父 Ticket 汇总，报告带 `executors`，`ticket` 表快照和 `replica_log` 里都有。再送一条 `deliverable: "code"` 的 Trigger：Ticket 记本机执行者，没声明 `task.project` 也不排队，宿主带 `deliverable` 报 `ready`，评审意见回到同一个 Ticket。
- 开工确认：送一条 `issue.assigned` Trigger → Router `accept` 并做完计划后 Ticket 停在待确认，没有 `task.launch`，期间到达的评论记进 Ticket → `plan.update` 的开工之后才派，评论一并交给 Worker；另一条 Issue 用退回，Ticket 结束，`decision` 表里有 `ignore`。云端形态下带 `settlement: "report"` 的卡片，经 `action.settled` 的 `confirm` 开工、`reject` 退回。
- 总 bot 形态的引擎（`acceptMode: observe`）：只声明 `decisions` 时三个新工具都报错；加上三项能力后，`project_read` 返回宿主给的行，`knowledge_write` 回待定 revision（没有免审，没有直接生效的写入），`notify` 经 `channel.send` 到成员地址；定时巡检 Source 的 Trigger 进来后记下 would accept；全程没有派单、改状态、批准的工具可调。
- `daily` 边车与 `cloister` 插件（假 Alcove、假 Cloister）：边车据引擎的 `ticket.changed` 把 Ticket 推成 `tasks.upsert`（含 `parentId`、`executor`），面板上的 `onTaskEdit` 转成 `plan.update`，采纳后又来一条 `ticket.changed`；`cloister` 插件把 `local_task` 卡推进面板，点 `actions` 里的按钮经 `onTaskEdit` 的 `{ action }` 到它；代码类经 git 代理推本代分支（`issue-<id>` 前缀）并开 PR，抓包核对执行者的环境里没有组织令牌。
