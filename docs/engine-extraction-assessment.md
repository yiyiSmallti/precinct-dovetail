# 验证周第 6 项：superagent 原型引擎抽取可行性

2026-11-01 · 对象：[deepseek-ai/dsh-superagent-prototype](https://github.com/deepseek-ai/dsh-superagent-prototype) `6337fc8`（2026-10-31）· 结论供 Charter `validation/validation-report.md` 引用

## 做了什么、没做什么

- 做了：读 `src/core`、`src/app`、`src/executor`、`src/sources`，按 import 关系画依赖，标出 GitHub/飞书与 dsh Session API 的耦合点，对照 [`daily-tools` 宿主接口 v1](../bundles/daily-tools/HOST-INTERFACE.md) 估改动量。
- 实跑（2026-11-01，用户同意装依赖、不接模型）：见下文"实测"一节。模型的两步（Router 判定、Router 转达结果）由测试直接调用对应的 orchestrator 工具代替，其余都是原型的真实代码路径。

## 结构与依赖

| 层 | 行数 | 依赖 |
| --- | --- | --- |
| `src/core`（Engine、model、tickets、evals、assignments、intake、ports） | 2,088 | 不 import 任何其它目录或 dsh 包；只有三处注释与一条恢复提示文本提到 GitHub |
| `src/app`（Runtime、Store、Effects、Outbox、Sessions、Assessor、工具、设置、迁移） | 5,292 | `../sources` 29 处、dsh 包 15 种（cordis、dsh-agent、dsh-session、session-controller、host-webserver 等） |
| `src/executor`（DshExecutor、WorkerSlots） | 838 | `../app`、dsh-agent/session |
| `src/sources`（GitHub、飞书、registry、kind） | 2,059 | core、infra |
| 面板（`src/client`、`app/http.ts`、`app/views`） | ≈ 6,900（与上面部分重叠） | React、dsh-host-webserver |

关键事实：

1. **核心已经和 Source 解耦**。`core/ports.ts` 定义了 `Policy`、`Assessor`、`Executor`、`Outbox`、`Repositories` 端口，Engine 只依赖这些接口。
2. **原型本来就有 Source 插件机制**。`sources/kind.ts` 的 `SourceKind` 带 `channel.send(message) → 'sent' | 'gone'`（抛错表示稍后重试），`app/source-context.ts` 给每个 kind 一个 `receive(trigger)`。宿主接口的 `source.deliver` / `channel.send` 正好落在这两个点上：写一个 `host` SourceKind，`receive` 由 IPC 的 `source.deliver` 驱动，`channel.send` 转成 IPC 调用；`retry_later` 对应抛错，`dropped` 对应 `'gone'`。语义一一对应，不需要动 Engine。
3. **Executor 是端口**。`DshExecutor` 在同一 dsh 进程里开 worker Session；本机任务改为一个 `HostExecutor implements Executor`，`start/deliver/stop` 对应 `task.launch/input/stop`，宿主回来的 `task.update` 调 `Engine.assignmentStarted` / report 路径。Router（Assessor）仍在进程内用 dsh Session，不动。
4. **Store** 用 Node 内置 `node:sqlite`（`DatabaseSync`），表 `trigger/disposition/thread/ticket/decision/outbox/trigger_thread/effect/kv`，有 schema 版本号与迁移（`app/migration.ts` 616 行）。新增 `memory`、`schedule` 表走同一迁移机制即可；状态目录本来就是参数。
5. **GitHub/飞书耦合集中在 `app` 的 8 个文件**：`runtime.ts`（装配 GitHub/飞书 kind）、`links.ts`、`cards.ts`、`resources.ts`、`assessment.ts`（读仓库路径与飞书上下文）、`migration.ts`（历史迁移引用飞书链接）、`settings.ts`、`prompts.ts`（提示词按是否有飞书切换）。都是"调用某个 Source 的具体函数"，不是结构性耦合。

## 改动量估算

| 改动 | 估计行数 | 是否触及 Engine 核心 |
| --- | --- | --- |
| 宿主连接客户端（握手、重连语义、帧收发；可直接沿用一致性套件的 `rpc.mjs`） | 150 | 否 |
| `host` SourceKind（receive + channel + scope） | 120 | 否 |
| `HostExecutor` | 150 | 否 |
| `engine.idle`：停收新工作、等 Effects 空闲、退出（Effects 已有 `idle()`） | 60 | 否 |
| Runtime 装配去掉 GitHub/飞书、面板与 http | 删除为主，改 ≈ 150 | 否 |
| `app` 里 8 个文件的 GitHub/飞书调用改为可选或删除 | ≈ 200 | 否 |
| 新工具 memory / schedule / task.launch + 两张表与迁移 | 350 | 否 |
| 合计新增与修改 | ≈ 1,200，另删除 ≈ 9,000 | 否 |

其中对应判定条件"加一个 stdin Source"的那部分（宿主连接 + `host` SourceKind + 装配）约 300 行上下，处在阈值边缘；但它完全不碰 `src/core`。

## 实测

| 项 | 结果 |
| --- | --- |
| 原型原样（dsh 0.2.1-alpha.2） | `tsc` 0 错；vitest 1197 个测试 1196 过，1 个失败在飞书事件消费（`tests/sources.spec.ts`，与我们无关，飞书 Source 会删） |
| 升到 dsh 0.2.1-rc.5、cordis 4.0.5 | `tsc` 4 个错误，全在面板与 `app/http.ts`（`ConfigFormSnapshot.mode` 字段没了、一个可选端口号），这些代码都会删；vitest 结果与 alpha.2 相同（1196/1197）。剩一个 peer 告警：`cordis-plugin-include` 需要 ~1.0.10 |
| stdin/宿主 Source 改动 | 新增 [`bundles/daily-tools/spike/daily-host.ts`](https://github.com/yiyiSmallti/precinct-dovetail/blob/5dee71f591c36678c70c73e4c2b149fa79bb0c1f/bundles/daily-tools/spike/daily-host.ts) **88 行**（宿主连接 + `chat` SourceKind），`src/core` 与 `src/app` **零修改** |
| 全链路 | [`spike/daily-host.spec.ts`](https://github.com/yiyiSmallti/precinct-dovetail/blob/5dee71f591c36678c70c73e4c2b149fa79bb0c1f/bundles/daily-tools/spike/daily-host.spec.ts)：宿主经套接字 `source.deliver` 一行文本 → 落库（重放得 duplicate）→ 候选送到 Router Session → accept → Ticket + worker Session 拉起 → worker `orchestrator_report ready` → Ticket 结束 → Router `orchestrator_reply` → Outbox → `channel.send` 回到宿主，宿主依次收到 acknowledgement 与 reply。通过 |

未覆盖：重启恢复（Ticket 与未发消息）在原型自己的测试里有（`runtime.spec`、`outbox.spec`），本次没有在宿主 Source 上重测；worker 仍是原型的进程内 Session，`HostExecutor`（`task.launch`）属于 D3。

判定：stdin Source 改动 88 行 ≤ 300 行，且不触及 Engine 核心 → **确认"改造原型"路线**。

## 初步结论

- **确认"改造原型"路线**：核心与 Source、Executor 已经按端口分离，宿主接口 v1 的方法都能映射到现有端口，Engine 不需要改。主要工作量在删除（面板、两个 Source）和新增工具，不在重写。
- **dsh 版本风险已排除大半**：rc.5 上类型与测试结果与 alpha.2 相同，只有要删的面板代码报错。
- **仍待实测**（需要模型 key）：真实模型下 Router 的判定质量与冷启动耗时（影响 daily 回合进程的唤醒延迟）。
