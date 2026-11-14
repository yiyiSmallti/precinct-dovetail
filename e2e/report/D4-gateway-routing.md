# D4 本机组织工作区经组织网关（platform-core）

结果：**通过** · 运行于 2026-11-14 06:19:29 UTC · dsh 0.2.1-rc.5 · gatehouse c3e38e7 · cloister 9289075

真实 dsh 运行时（sdk 模板 + `dsh plugin add` 装入 @precinct/cloister，即 Alcove 的 workspace.attach）按 Alcove 的方式起 SDK 会话（initialize 选 precinct-gateway/auto），模型调用经 pi-ai openai-completions 路由到真实 Gatehouse（org 模式 + gatehouse-cloister），令牌由 Cloister 假端点解析。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| cloister 包装进工作区 profile，platform-core 层生效 | ✅ | `dsh plugin add` 之后 `--dump-config` 里有 @precinct/cloister 层与 precinct-gateway 路由 |
| internal 工作区：回合经 Gatehouse 应答 | ✅ | SDK {"initialized":true,"answered":true,"error":""}；Gatehouse 审计 user=u_li data_class=internal；外部提供方收到 1 次 |
| 上游拿不到设备令牌 | ✅ | 上游请求 Authorization 不是 gateway_token（由 Gatehouse 换成提供方凭据） |
| confidential 工作区：只走本地目标 | ✅ | SDK {"initialized":true,"answered":true,"error":""}；data_class=confidential；外部新增 0 次，本地 1 次（网关地址带 /v1 也可） |
| 无效 gateway_token：回合失败，不改走别处 | ✅ | SDK {"initialized":true,"answered":false,"error":""}；模型提供方没有新请求 |
| 运行中换新网关令牌：凭据文件改写后同一进程恢复 | ✅ | 启动环境和凭据文件里都是过期令牌时回合失败；边车改写凭据文件后，不重启 dsh 的下一回合经 Gatehouse 应答：SDK {"initialized":true,"answered":false,"error":"","answeredAfterRotate":true} |
| 没有网关环境：precinct-gateway 路由不存在 | ✅ | SDK {"initialized":false,"answered":false,"error":"{\"code\":-32603,\"message\":\"no adapter registered for provider \\\"precinct-gateway\\\"\"}"} |
| 组织进程关闭会话日志上传 | ✅ | session-log-deepseek 在有网关环境时 disabled |
