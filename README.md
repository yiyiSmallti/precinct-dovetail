# Dovetail

Precinct 系列 · 集成插件：把 Alcove / dsh、Gatehouse、Cloister 接起来。

## 定位

燕尾榉：不用胶水把两块木头接起来。Dovetail 是系列里唯一允许同时了解多个项目的仓库，其它项目之间不共享代码库。

## 内容（按宿主分包发布）

- dsh bundle（TypeScript）：`platform-core`（接收客户端注入的工作区归属与短时效令牌、按归属切换 provider、挂载 org-tools、跨归属复制拦截、禁用 session-log 上传）、`daily-tools`（记忆、日程、信箱、发起任务；append-only 记录）、`org-tools`（日历、通讯录、组织知识、投递）；profile `daily`、`worker`。运行在 Alcove 的本机 dsh 运行时和 Cloister 的云沙盒里。
- Gatehouse 插件（Go）：`gatehouse-cloister`，校验 Cloister 令牌、拉取策略、上报审计。
- Alcove connector（Go）：`alcove-cloister`，加入组织、工作区归属、同步与租约、bot 主力环境切换的客户端侧。

每个插件在清单里声明兼容的宿主版本范围（机制同 dsh 的 `engines.dsh`）。宿主升级时只需对应插件跟进，宿主之间不互相约束版本。

## 与系列其它项目的关系

总览与架构文档见 [Charter](https://github.com/yiyiSmallti/charter)。

## 状态

设计阶段。许可：待定。
