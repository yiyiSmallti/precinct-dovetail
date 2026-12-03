# Dovetail 首期 PRD

版本 0.3 · 对应架构文档 v0.18（0.3 的增补对应 v0.22）· 范围：首期（MVP）

0.2 变更（2026-11-30）：配合 Cloister 的项目与任务流转（precinct-cloister#32），引擎支持「交付后等评审」与交付物报告，`cloister` 插件加项目看板页（F6、D6、SPEC 第 9 节）。

0.3 变更（2026-12-02）：按 [ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md) 的三层协作（总 bot、Index、执行者）补范围第 7 项、F7、D7 和 SPEC 的 M8。这一版新增的都是设计，未实现。

## 1. 目标

两件事：一个只上第一方插件的市场（签名索引、包格式、镜像与离线导入），和首期四个插件本身。其中 `daily-tools` 是整个系列的编排引擎，由 dsh-superagent-prototype 改造而来，云端与本机共用。

## 2. 范围

首期内：

1. 市场：索引 schema 与签名；包格式（标准 dsh 插件 npm 包 `.tgz` + `alcove`/`gatehouse` 宿主声明 + 可选边车 + Ed25519 分离签名，见 Charter ADR 0001）；`dovetail` CLI：打包、签名、发布到静态目录、生成镜像、校验；索引可由 GitHub Releases 或任意静态站托管。
2. Alcove 插件 `dovetail`（Go）：市场视图（声明式侧栏项 + 卡片）：浏览索引、安装、更新提示、离线导入；读取 Alcove 策略段里的 registry/allowed/required。
3. Alcove 插件 `daily`（Go 宿主侧）+ dsh bundle `daily-tools`（TS，引擎）+ profile `daily`：本机日常 bot。宿主侧：通用对话视图喂数据、本地 Source（客户端输入、定时器）、程序化过滤与提醒、唤醒 daily 回合进程、Outbox 投递、bot 工作区目录。引擎：改造原型的 Engine/Store/Effects/Outbox 与 orchestrator 工具，加记忆读写、日程、发起任务（本地）三组工具；SQLite 在 bot 工作区；无文件/shell/MCP/子代理。
4. Alcove 插件 `cloister`（Go）+ dsh bundle `platform-core`、`org-tools` + profile `worker`：组织功能全部（加入/退出组织、org_token 与策略快照、工作区归属与迁移、组织密钥加解密、同步与租约、主力环境切换、云端任务派发/事件/结果、本地任务请求确认、企微深链）。依赖 `daily`。
5. Gatehouse 插件 `gatehouse-cloister`（Go）：令牌校验、策略拉取、审计上报，实现 Gatehouse 的 AuthPolicy 与 AuditSink。
6. 每个插件用 `engines.dsh` 声明 dsh 版本范围、`alcove.host` 声明 Alcove 版本范围；每个 Alcove 插件包不经 Alcove 也能用 `dsh plugin add` 装进任意 dsh profile；Cloister 云沙盒使用的 bundle 与此处同源同版本。
7. 三层协作的 Dovetail 部分（已实现，[ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md)）：`daily` 插件经 `task_source` 把成员的 bot 手上的 Ticket、子任务和执行者推进 Alcove 任务面板，面板上改计划经 `plan.update` 回到引擎；`daily-tools` 引擎让 Router 为每个 Ticket 选执行者、并行用子 Ticket，`task.launch` 带 `executor` 与 `worktree`，项目 Issue 做完计划后停在「待确认」、本人点「开工」才派；`cloister` 插件把 `local_task` 确认卡挪进面板，并为本机执行的代码类、文件类 Issue 做 git 令牌推送与待定 revision；总 bot 的引擎新增 `project.read`、`knowledge.write`（一律提交待定 revision）、`notify` 三项能力和两个新 Source，仍不派单、不执行、不改状态、不批准。

首期外：第三方插件；其它 IM、其它 SSO 插件；插件评分、评论等市场功能。

## 3. 功能需求

- F1 索引与每个包独立签名；Alcove/Gatehouse 校验签名链；组织镜像可追加自己的公钥用于定制插件。
- F2 `daily`：个人用户装上即有日常 bot：对话、记忆积累、设提醒、到点提醒；提醒在 Alcove 运行时触发（宿主侧定时器），不依赖 dsh 进程常驻。
- F3 `daily-tools` 引擎行为与原型一致的部分：Trigger → Eval → Decision → Ticket/Mandate；Subscription 扇出；Outbox 先存后发；重启恢复。新增：memory.read/write、schedule.create/list/cancel、task.launch(local)；云端模式下 task.launch(cloud) 与 org-tools 由 `platform-core` 注入。
- F4 `cloister`：所有组织功能只经 Cloister API；Alcove 核心零改动即可装卸；卸载或退出组织后组织工作区按架构文档 4.4 不可读。
- F5 `gatehouse-cloister`：策略不可达时按 Gatehouse 的 fail-closed 行为。
- F6 项目 Issue：引擎接受 Issue 后建的 Ticket 交付（`ready`）时带交付物（文件、代码 PR、答复），要评审的不因 `ready` 结束，等 Cloister 告知批准或拒绝；评审意见回到同一个 Worker 会话；Issue 撤回时 Ticket 立即停。`cloister` 插件在 Alcove 里提供项目看板页：看各列 Issue、交付单和成员 bot 的负载，新建 Issue、评论、评审。
- F7 三层协作（已实现，[ADR 0008](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0008-three-tiers-and-alcove-as-ade.md)）：成员的 Index（日常 bot，即 Router）默认主力环境为本机（`daily_bot.default_primary` 默认 `device`，只影响没有显式设置的组织和新加入的成员）。项目 Issue 仍以 `issue.assigned` Trigger 送给成员的 bot，主力在本机时经 `bot.turn` 到设备上的引擎，评审、返工与交付物回报照 F6，不另开收件通路。Router 为每个 Ticket 选执行者，并行用子 Ticket；项目 Issue 的计划做完后 Ticket 停在「待确认」，本人在 Alcove 面板（主力在云端时在客户端或企微卡片）上点「开工」才派 Worker，也可以先改计划或退回，设置里关不掉；计划以引擎为准，用户在 Alcove 面板上改计划经 `daily` 边车交回引擎。本机执行者不持有组织凭据：代码类由 `cloister` 插件经 git 代理推本代分支（`issue-<id>` 前缀），文件类提交待定 revision；回报可附 `executors` 执行摘要。总 bot 按能力授权新增三项（读全部项目；知识一律提交待定 revision，没有免审；通知），派单、执行、改状态、批准仍被宿主拒绝。

## 4. 非功能需求

- `daily` 宿主侧 Go 进程空闲 RSS ≤ 15 MB（验证周数据定）；`cloister` 同级。
- `daily-tools` 在 `daily` profile 下禁用文件、shell、MCP、子代理，用 `--dump-config` 校验 profile 的工具集合与预期一致。
- 引擎状态 SQLite 的 schema 版本化，向前兼容一个版本。

## 5. 验收标准（端到端）

- D1 市场：用 CLI 打包签名四个插件 → 发布到本地静态目录 → Alcove 里 `dovetail` 插件看到索引 → 安装 `daily` → 安装 `cloister`（自动带上依赖检查）→ 篡改一个包的字节 → 安装被拒；四个包都能直接 `dsh plugin --profile <p> add <tgz>` 装入一个空 profile 并通过 `--dump-config`。
- D2 日常 bot（个人）：装 `daily` → 对话三轮 → 设一条 2 分钟后的提醒 → 关闭 dsh 回合进程（空闲退出）→ 到点提醒由宿主侧弹出 → 再对话一轮，记忆里有前三轮的事实。
- D3 引擎：用 stdin Source 驱动 `daily-tools`：发一条需要工作的消息 → Eval accept → Ticket 创建 → task.launch(local) → Alcove 拉起 worker → report → Router 转达 → Outbox 到对话视图；重启引擎进程后 Ticket 状态与未发消息恢复。
- D4 组织：配合 Cloister e2e 环境：装 `cloister` → 企微扫码加入 → 新建组织工作区 → 本地执行经网关 → 派云端任务 → 租约切换 → 主力环境切到本机再切回 → 退出组织后组织工作区不可读。
- D5 `gatehouse-cloister`：Gatehouse org 模式 + 本插件 + Cloister 假策略端点 → 部门与分级生效；策略端点宕机 → Gatehouse 503。
- D6 项目 Issue：用 stdin Source 驱动引擎走完「接受 → 缺交付物被拒 → 交付 → 等评审 → 评审意见回到同一会话 → 再交付 → 批准后结束」，另验撤回立即停止；附 `thread`、`ticket` 表快照与变更流记录（SPEC 9.6）。
- D7 三层（已实现，`bundles/daily-tools/e2e/report/D7-three-tier.md`）：引擎用 stdin Source 宿主驱动：个人请求被拆成两个并行的子 Ticket，各选执行者，`task.launch` 带 `executor` 与 `worktree`，未登记的执行者被宿主以 `accepted: false` 拒绝，Router 改选；`plan.update` 改派后引擎按新执行者重跑；父 Ticket 汇总，报告带 `executors`；项目 Issue 做完计划后停在待确认，开工之前不派 Worker，退回则 Issue 回到待分派。总 bot 形态的引擎在没声明新能力时三个工具报错，声明后读到项目数据、知识写入一律得到待定 revision、通知发到成员，没有派单、改状态、批准的工具可调。`daily` 边车与 `cloister` 插件对假 Alcove 和假 Cloister：引擎的 `ticket.changed` 变成 `tasks.upsert` 进面板、`onTaskEdit` 转成 `plan.update`；`local_task` 卡进面板；代码类经 git 代理推本代分支（`issue-<id>` 前缀），令牌不在执行者环境里（SPEC 9.6）。
