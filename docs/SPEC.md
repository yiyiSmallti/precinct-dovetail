# Dovetail 首期执行 Spec

版本 0.1 · 对应 PRD 0.1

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
4. 新工具：`memory.read/write/forget`（append-only 记录表 `memory`）、`schedule.create/list/cancel`（表 `schedule`，到点由宿主程序化层触发，不经模型）、`task.launch({executor: local|cloud, workspace, prompt})`（本地：宿主拉起 worker；云端：由 `platform-core` 注入的实现调 Cloister API）。
5. Worker 侧：`worker` profile 下的 dsh 会话通过 `orchestrator.report` 向引擎报告；本机交互式任务的审批直接呈现（Alcove 原生能力），云端任务的审批经报告转达。
6. 多租户无关：引擎永远单租户（一个 bot 工作区一个实例），多租户在宿主。

依赖锁定：`engines.dsh` 与 Alcove 随包的 dsh 版本一致；每次 dsh 升级重跑 D2、D3。

## 4. `platform-core` 与 `org-tools`

- `platform-core`：启动时读宿主注入的环境（归属、gateway_token、Cloister API 地址、business_token 获取方式）；按归属切 provider（个人直连，组织走 Gatehouse）；禁 `session-log-deepseek`；在文件工具层拦截跨归属路径（源与目标工作区归属不同即拦截并要求确认、记审计）；为 `daily-tools` 注入 `task.launch(cloud)` 实现。
  - 实现现状（2026-11-02）：provider 切换与禁 session-log 已做，形式是 `plugins/alcove/cloister/cordis.patch.yml`（纯 patch，`!!js` 读环境变量给 pi-ai 加 `precinct-gateway` 路由），随 Alcove `workspace.attach` 装进组织工作区 profile；宿主侧由启动钩子返回 `provider` 选路由、不注入个人凭据（precinct-alcove#21）。跨归属拦截、`org-tools`、`task.launch(cloud)` 注入待做，届时再拆成独立包。
- `org-tools`：日历、通讯录、组织知识、投递四组工具，全部调用 Cloister API，凭据为短时效 business_token，由宿主在拉起时注入，不进 env 的持久部分；工具描述可被 Gatehouse 脱敏。

## 5. Alcove 侧插件（Go）

- `daily`：边车子进程；能力 `settings_page, inbox, runtime_launch_hook, background, workspace_hook`。职责：bot 工作区目录（`%LOCALAPPDATA%\Alcove\bot\`）；本地 Source（对话视图输入、定时器到点、本地任务事件）；程序化过滤（去重、到点提醒直接投递）；需要 Eval 的 Trigger → 确保 daily 回合进程在跑（经 Alcove `runtime` RPC 拉起，cwd = bot 工作区，profile daily）→ `source.deliver`；接 `channel.send` → `inbox.post` 到对话视图；Outbox 补发。
- `cloister`：边车子进程；能力全部（含 `workspace_session`：本机任务在组织工作区里跑会话）。职责见 PRD F4；与 Cloister 的通信全部 HTTPS + org_token；同步引擎（内容寻址文件、JSONL 追加、SQLite 变更流）；租约；加解密（组织密钥，AES-GCM，密钥随 org_token 刷新）；主力环境切换 UI（设置页 + 卡片）；没有自己的对话视图，组织 bot 不直接和用户对话，通知和卡片经 org link 交给 `daily` 显示在日常助手的对话里；`local_task_request` 确认卡（插件 README「本机任务」）；企微深链处理。
- `dovetail`：边车子进程；能力 `settings_page, sidebar_item, plugin_install`。插件市场：侧栏入口（有更新时标数量，直接打开市场页）+ 设置页（索引地址一行，每个包一张卡片）；读签名索引（URL 或离线镜像目录，设置里填），按 `engines.alcove` 与已装版本列出可装、可更新的包；下载后先对索引里的 sha256、大小，再用宿主给的信任公钥（`plugins.trustedKeys`）验签，最后交 Alcove `plugins.install`：宿主自己再验一遍签名、跑预检，每次安装或更新都由用户在 Alcove 里确认。Alcove 安装包内置一份签好的 dovetail，首次启动预装；用户卸载后不再自动装回。

## 6. 里程碑

- M1 市场（1.5 周）：schema、CLI（pnpm pack + 签名 + verify 里的 dsh 安装校验）、镜像；`dovetail` 插件。验收 D1。
- M2 引擎改造（3 周）：按第 3 节 1–4；stdin Source 测试宿主；验收 D3。
- M3 `daily` 插件（2 周）：宿主侧 + profile；验收 D2。
- M4 `platform-core`/`org-tools`/`worker` profile（2 周）。
- M5 `cloister` 插件（3 周，与 Cloister 后端并行，依赖其 API 稳定）；验收 D4。
- M6 `gatehouse-cloister`（1 周）；验收 D5（已完成：`e2e/d5-gatehouse-cloister.sh` 对 Cloister 假端点通过，报告 `e2e/report/D5-gatehouse-cloister.md`；部门用 Cloister 假端点签发令牌时指定的值验证）。
- 合计约 12.5 周，M2/M3 与 M4/M5 可两人并行压到 8 周。

## 7. 测试策略

端到端为唯一机制：`e2e/` 用 Go 驱动真实 Alcove 测试构建 + 真实 Gatehouse + Cloister 的 e2e 环境（或其假端点），跑 D1–D5，报告与截图到 `e2e/report/`。引擎的 D3 用 stdin Source 宿主，报告附 SQLite 各表的前后快照作为工件。不写单元测试。

## 8. 风险

- 原型是研究代码，Engine 与 Session 管理的耦合可能比文档显示的深：验证周第 6 项先量改动量。
- 两份 Go SDK 要跟随宿主协议演进：协议版本号握手，SDK 按主版本分支。
- `cloister` 插件体量最大且依赖后端：先用 Cloister 的契约 schema 搭假端点推进，不等后端。
