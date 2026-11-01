# Dovetail

Precinct 系列 · 插件市场：签名索引、插件包格式、镜像工具、市场插件本身；只上第一方插件。所有 Alcove 插件都是标准 dsh 插件 npm 包；dsh bundle 用 TS，宿主侧边车用 Go。

## 定位

燕尾榉：不用胶水把两块木头接起来。Dovetail 是系列里唯一允许同时了解多个项目的仓库，其它项目之间不共享代码库，它们之间的所有关联都以这里的插件形式存在。

## 市场

- 索引：签名的静态 JSON，可由 GitHub Releases 或任意静态站托管；组织可镜像到内网，并在策略里设置白名单、强制安装列表与签名要求。
- 包格式：遵循 dsh 官方插件协议的 npm 包（`.tgz`：`engines.dsh`、组合包 patch、依赖），宿主侧能力写在 `package.json` 的 `alcove`（或 `gatehouse`）字段，可带边车可执行文件；外加 Ed25519 分离签名 `.tgz.sig`（[ADR 0001](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0001-plugin-packages-are-dsh-packages.md)）。
- 市场本身是插件：Alcove 插件 `dovetail` 提供索引浏览、安装、更新、离线导入，随 Alcove 安装包预装、可卸载；[Gatehouse](https://github.com/yiyiSmallti/precinct-gatehouse) 同样以插件形式接市场。
- 只上第一方插件，不接受第三方；客户定制插件由第一方交付。dsh bundle 生态不经 Dovetail，走 dsh 原生 npm 机制，由 [Alcove](https://github.com/yiyiSmallti/precinct-alcove) 按工作区归属与策略白名单装载。

## 首期插件

| 插件 | 宿主 | 内容 |
| --- | --- | --- |
| `dovetail` | Alcove | 市场视图：索引、安装、更新、离线导入 |
| `daily` | Alcove | Go 薄宿主（对话视图、本地 Source、程序化过滤与提醒、唤醒 daily 回合进程、Outbox 投递、bot 工作区）；dsh bundle `daily-tools`：编排引擎本体，改造 [deepseek-ai/dsh-superagent-prototype](https://github.com/deepseek-ai/dsh-superagent-prototype)（MIT）的 Engine/Store/Effects/Outbox 与 orchestrator 工具，加记忆、日程、发起任务；状态 SQLite 在 bot 工作区；profile `daily`（禁用文件、shell、MCP、子代理）。云端与本机同一份 |
| `cloister` | Alcove | 组织功能全部：加入/退出组织、令牌与策略快照、工作区归属与迁移、组织密钥加解密、同步与租约、主力环境切换、云端任务派发/事件/结果、本地任务请求确认、企微深链；dsh bundle `platform-core`、`org-tools`；profile `worker`。依赖 `daily` |
| `gatehouse-cloister` | Gatehouse | 校验 Cloister 令牌、拉取策略、上报审计 |

[Cloister](https://github.com/yiyiSmallti/precinct-cloister) 云沙盒使用的 dsh bundle 与 Alcove 侧同一来源、同版本。每个插件用 dsh 原生的 `engines.dsh` 声明 dsh 版本范围，并在 `alcove.host` 声明 Alcove 版本范围，宿主升级时只需对应插件跟进。

## 与系列其它项目的关系

总览与架构文档见 [Charter](https://github.com/yiyiSmallti/precinct-charter)。

## 文档

- [首期 PRD](docs/PRD.md)
- [首期执行 Spec](docs/SPEC.md)

## 状态

设计阶段。许可：MIT。
