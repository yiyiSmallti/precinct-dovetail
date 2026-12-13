# Dovetail

Precinct 系列 · 插件市场：签名索引、插件包格式、镜像工具、市场插件本身；只上第一方插件。所有 Alcove 插件都是标准 dsh 插件 npm 包；dsh bundle 用 TS，宿主侧边车用 Go。

## 定位

燕尾榉：不用胶水把两块木头接起来。Dovetail 是系列里唯一允许同时了解多个项目的仓库，其它项目之间不共享代码库，它们之间的所有关联都以这里的插件形式存在。

## 市场

- 索引：签名的静态 JSON，可由 GitHub Releases 或任意静态站托管；组织可镜像到内网，并在策略里设置白名单、强制安装列表与签名要求。
- 包格式：遵循 dsh 官方插件协议的 npm 包（`.tgz`：`engines.dsh`、组合包 patch、依赖），宿主侧能力写在 `package.json` 的 `alcove`（或 `gatehouse`）字段，可带边车可执行文件；外加 Ed25519 分离签名 `.tgz.sig`（[ADR 0001](https://github.com/yiyiSmallti/precinct-charter/blob/main/docs/adr/0001-plugin-packages-are-dsh-packages.md)）。
- 市场本身是插件：Alcove 插件 `dovetail` 提供索引浏览、安装、更新、离线导入，随 Alcove 安装包预装、可卸载；[Gatehouse](https://github.com/yiyiSmallti/precinct-gatehouse) 同样以插件形式接市场。
- 只上第一方插件，不接受第三方；客户定制插件由第一方交付。dsh bundle 生态不经 Dovetail，走 dsh 原生 npm 机制，由 [Alcove](https://github.com/yiyiSmallti/precinct-alcove) 按工作区归属与策略白名单装载。

## 第一方插件

| 插件 | 宿主 | 内容 |
| --- | --- | --- |
| `dovetail` | Alcove | 市场视图：索引、安装、更新、离线导入 |
| `daily` | Alcove | Go 薄宿主（对话视图、本地 Source、程序化过滤与提醒、唤醒 daily 回合进程、Outbox 投递、bot 工作区）；dsh bundle `daily-tools`：编排引擎本体，改造 [deepseek-ai/dsh-superagent-prototype](https://github.com/deepseek-ai/dsh-superagent-prototype)（MIT）的 Engine/Store/Effects/Outbox 与 orchestrator 工具，加记忆、日程、发起任务；状态 SQLite 在 bot 工作区；profile `daily`（禁用文件、shell、MCP、子代理）。云端与本机同一份 |
| `cloister` | Alcove | 组织功能全部：加入/退出组织、令牌与策略快照、工作区归属与迁移、组织密钥加解密、同步与租约、主力环境切换、云端任务派发/事件/结果、本地任务请求确认、企微深链；dsh bundle `platform-core`、`org-tools`；profile `worker`。依赖 `daily` |
| [`browser`](plugins/alcove/browser) | Alcove | 用 Chrome 或 Edge 扩展配对用户共享的标签页，可操作表单、管理标签页和截图 |
| [`computer-use`](plugins/alcove/computer-use) | Alcove | 通过 Cua Driver 操作本机授权窗口，支持控件定位、增量读取和批处理 |
| `gatehouse-cloister` | Gatehouse | 校验 Cloister 令牌、拉取策略、上报审计 |

[Cloister](https://github.com/yiyiSmallti/precinct-cloister) 云沙盒使用的 dsh bundle 与 Alcove 侧同一来源、同版本。每个插件用 dsh 原生的 `engines.dsh` 声明 dsh 版本范围，并在 `alcove.host` 声明 Alcove 版本范围，宿主升级时只需对应插件跟进。

## 与系列其它项目的关系

总览与架构文档见 [Charter](https://github.com/yiyiSmallti/precinct-charter)。

## 文档

- [首期 PRD](docs/PRD.md)
- [首期执行 Spec](docs/SPEC.md)

## 状态

浏览器和电脑操作是两个可分别安装的个人工作区插件，通过 Alcove 的 MCP 服务和技能目录接入。在装有 Xcode、Go 和 Node 的 Mac 上可运行以下测试。测试驱动只在开发目录使用 Playwright，加载扩展的隔离浏览器只访问本机测试页。电脑测试启动真实 Cua 进程检查越界拒绝，使用模拟窗口测试授权、控件引用、增量和批处理。

```sh
plugins/alcove/browser/build.sh
plugins/alcove/computer-use/build.sh
npm ci --prefix e2e/controls --ignore-scripts
node e2e/controls/node_modules/playwright-core/cli.js install chromium --no-shell
node --test e2e/controls.test.mjs
```

在已授权辅助功能和屏幕录制的 Mac 上，可手动运行 `node --test e2e/controls/mac-window.mjs`。它只操作自己启动的测试窗口，检查文本写入、复选框回调、增量回读和窗口截图。

验收脚本在 `e2e/`，报告写到 `e2e/report/`。[e2e 工作流](.github/workflows/e2e.yml) 将报告上传为 `e2e-report` 和 `e2e-report-d4-d5` 工件。

- D1：CLI 打包签名、发布到静态目录、镜像，篡改过的包校验被拒。`dovetail` 插件在 Alcove 里浏览、安装、更新的一段在 Alcove 的 e2e（`e2e/market_test.go`）里。
- D2：`daily` 包装进 Alcove 同款的 daily profile 后能启动、工具范围正确。PRD 里 D2 的对话、提醒、记忆一段在 Alcove 的 e2e（`e2e/daily_test.go`）里，要给它打好的包才跑。
- D4：组织工作区的模型调用经真实 Gatehouse；`cloister` 插件对真实 Cloister 的加入、工作区、本地任务、退出。
- D5：`gatehouse-cloister` 夹在真实 Gatehouse 与 Cloister 假端点之间。

`daily-tools` 的类型检查、单元测试和宿主接口一致性套件（假宿主对假引擎）在 `.github/workflows/check.yml` 里跑；接真实引擎的验收在 [Cloister](https://github.com/yiyiSmallti/precinct-cloister) 的 `c6-engine` job 里。

还没做：

- D3（引擎）的验收：派本地任务到 Alcove 拉起 worker 再回报、重启后恢复，没有一条脚本把它串起来。
- 设备为主时不能通过 bot 改设置；暂停之后只能在设置页恢复。
- `daily`、`cloister`、`gatehouse-cloister` 还是预发布版本（`0.1.0-alpha.N`），没有打 tag。

许可：MIT。
