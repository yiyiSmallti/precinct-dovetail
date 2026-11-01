# Dovetail 首期执行 Spec

版本 0.1 · 对应 PRD 0.1

## 1. 仓库结构

```
registry/
  schema/index.schema.json       索引：plugins[]{ name, versions[]{ version, hosts, requires, sha256, size, url, signature } }, signedAt, signature
  cli/                           Go：dovetail pack | sign | publish | mirror | verify
plugins/
  alcove/dovetail/               Go；市场视图插件
  alcove/daily/                  Go；日常 bot 宿主侧；manifest 声明 dsh_bundles: daily-tools，profiles: daily
  alcove/cloister/               Go；组织功能；manifest requires: daily；dsh_bundles: platform-core, org-tools；profiles: worker
  gatehouse/cloister/            Go；Gatehouse AuthPolicy + AuditSink 插件
bundles/
  daily-tools/                   TS；引擎（原型改造）+ 记忆/日程/任务工具；pnpm；engines.dsh 锁范围
  platform-core/                 TS；接收注入的归属与令牌、provider 切换、org-tools 挂载、跨归属复制拦截、禁 session-log 上传
  org-tools/                     TS；日历、通讯录、组织知识、投递；凭据不入环境，调用经 Cloister API 的短时效 business_token
profiles/
  daily/cordis.patch.yml         禁用文件、shell、MCP、子代理；只加载 daily-tools（+ platform-core 当组织）
  worker/cordis.patch.yml        完整工具 + platform-core + org-tools
sdk/
  alcove-plugin-go/              Alcove 插件协议 v1 的 Go 封装（从 Alcove 仓库的协议文档实现，不引用其源码）
  gatehouse-plugin-go/           Gatehouse 插件接口 v1 的 Go 封装（同上）
e2e/
```

两份 SDK 只是对两个宿主公开协议的实现，不共享宿主源码，符合"不共享代码库"原则。

## 2. 包格式与签名

- 包：`<name>-<version>-<platform>.dvt`（zip）：`manifest.json`、`bin/`、`bundles/*.tgz`、`SIGNATURE`。
- 签名：Ed25519，对 `manifest.json` 与各文件 sha256 清单签名；索引整体再签一次。公钥分发：第一方公钥内置在 Alcove/Gatehouse，组织公钥由 Cloister 策略下发。
- 镜像：`dovetail mirror <index_url> <dir>` 下载索引与全部包并校验，组织放到内网静态站；Alcove 策略 `alcove_plugins.registry` 指过去。

## 3. `daily-tools` 引擎改造计划（对 dsh-superagent-prototype）

保留：Engine（同步、单事务命令、定时 pass）、Store（SQLite 表结构：trigger/disposition/trigger_thread/thread/ticket/decision/effect/outbox/kv）、Effects 与重试、Outbox、Policy/Mandate/Subscription、orchestrator 工具（eval/route/report）、router 与 worker 两类 preset 的提示词骨架。

去掉：GitHub 与 Feishu Source、面板 Web UI、tmux 服务脚本、`gh`/`lark-cli` 包装器。

改造：

1. Source 接口外置：引擎不再内置任何 Source，改为通过 dsh bundle 暴露的 JSON-RPC 方法 `source.deliver(trigger)` 接收宿主送来的 Trigger，`channel.send(message)` 把 Outbox 消息交给宿主投递。宿主（Alcove `daily` 插件或 Cloister bot 宿主）实现两端。
2. 状态目录：`stateDir` 固定为 bot 工作区目录（cwd），SQLite 文件名不变，便于同步。
3. 回合进程非常驻：引擎在进程启动时恢复、在宿主通知空闲时把未完成 Effect 落库并允许退出；宿主负责在新 Trigger 到来时拉起进程并重放 `source.deliver`。
4. 新工具：`memory.read/write/forget`（append-only 记录表 `memory`）、`schedule.create/list/cancel`（表 `schedule`，到点由宿主程序化层触发，不经模型）、`task.launch({executor: local|cloud, workspace, prompt})`（本地：宿主拉起 worker；云端：由 `platform-core` 注入的实现调 Cloister API）。
5. Worker 侧：`worker` profile 下的 dsh 会话通过 `orchestrator.report` 向引擎报告；本机交互式任务的审批直接呈现（Alcove 原生能力），云端任务的审批经报告转达。
6. 多租户无关：引擎永远单租户（一个 bot 工作区一个实例），多租户在宿主。

依赖锁定：`engines.dsh` 与 Alcove 随包的 dsh 版本一致；每次 dsh 升级重跑 D2、D3。

## 4. `platform-core` 与 `org-tools`

- `platform-core`：启动时读宿主注入的环境（归属、gateway_token、Cloister API 地址、business_token 获取方式）；按归属切 provider（个人直连，组织走 Gatehouse）；禁 `session-log-deepseek`；在文件工具层拦截跨归属路径（源与目标工作区归属不同即拦截并要求确认、记审计）；为 `daily-tools` 注入 `task.launch(cloud)` 实现。
- `org-tools`：日历、通讯录、组织知识、投递四组工具，全部调用 Cloister API，凭据为短时效 business_token，由宿主在拉起时注入，不进 env 的持久部分；工具描述可被 Gatehouse 脱敏。

## 5. Alcove 侧插件（Go）

- `daily`：子进程；能力 `settings_page, inbox, runtime_launch_hook, background, workspace_hook`。职责：bot 工作区目录（`%LOCALAPPDATA%\Alcove\bot\`）；本地 Source（对话视图输入、定时器到点、本地任务事件）；程序化过滤（去重、到点提醒直接投递）；需要 Eval 的 Trigger → 确保 daily 回合进程在跑（经 Alcove `runtime` RPC 拉起，cwd = bot 工作区，profile daily）→ `source.deliver`；接 `channel.send` → `inbox.post` 到对话视图；Outbox 补发。
- `cloister`：子进程；能力全部。职责见 PRD F4；与 Cloister 的通信全部 HTTPS + org_token；同步引擎（内容寻址文件、JSONL 追加、SQLite 变更流）；租约；加解密（组织密钥，AES-GCM，密钥随 org_token 刷新）；主力环境切换 UI（设置页 + 卡片）；`local_task_request` 确认卡；企微深链处理。
- `dovetail`：子进程；能力 `settings_page, sidebar_item, background`。

## 6. 里程碑

- M1 市场（1.5 周）：schema、CLI、签名、镜像；`dovetail` 插件。验收 D1。
- M2 引擎改造（3 周）：按第 3 节 1–4；stdin Source 测试宿主；验收 D3。
- M3 `daily` 插件（2 周）：宿主侧 + profile；验收 D2。
- M4 `platform-core`/`org-tools`/`worker` profile（2 周）。
- M5 `cloister` 插件（3 周，与 Cloister 后端并行，依赖其 API 稳定）；验收 D4。
- M6 `gatehouse-cloister`（1 周）；验收 D5。
- 合计约 12.5 周，M2/M3 与 M4/M5 可两人并行压到 8 周。

## 7. 测试策略

端到端为唯一机制：`e2e/` 用 Go 驱动真实 Alcove 测试构建 + 真实 Gatehouse + Cloister 的 e2e 环境（或其假端点），跑 D1–D5，报告与截图到 `e2e/report/`。引擎的 D3 用 stdin Source 宿主，报告附 SQLite 各表的前后快照作为工件。不写单元测试。

## 8. 风险

- 原型是研究代码，Engine 与 Session 管理的耦合可能比文档显示的深：验证周第 6 项先量改动量。
- 两份 Go SDK 要跟随宿主协议演进：协议版本号握手，SDK 按主版本分支。
- `cloister` 插件体量最大且依赖后端：先用 Cloister 的契约 schema 搭假端点推进，不等后端。
