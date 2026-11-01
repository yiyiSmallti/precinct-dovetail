# D5 gatehouse-cloister

结果：**通过** · 运行于 2026-11-01 17:48:18 UTC · gatehouse 6fc14e8 · cloister f3c5d61

真实 Gatehouse（`mode: org`）+ `gatehouse-cloister`（AuthPolicy + AuditSink，同一可执行文件）+ Cloister 假端点（`precinct-cloister/fake`）。两个假模型提供方：`local`（本地目标）与 `cloud`（外部目标）。路由组名取自假端点策略快照的 `allowed_groups`。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| internal 令牌 → 外部强模型可用 | ✅ | status=200 model=cloud/strong |
| 部门与租户来自 Cloister | ✅ | Gatehouse 审计：tenant=org_fake user=u_li department=市场部 policy_version=3（Cloister 签发时部门=市场部） |
| confidential 令牌 → 只走本地 | ✅ | status=200 model=local/a data_class=confidential department=研发部，外部模型新增请求 0 次 |
| confidential 指定外部组 → 拒绝 | ✅ | status=403 code=no_allowed_target |
| 无效令牌 → 401 | ✅ | status=401 code=invalid_token |
| Cloister 越权（forbidden-model）→ 403 | ✅ | status=403 code=policy_denied |
| 审计记录送达 Cloister（origin gateway） | ✅ | Cloister 收到 5 条；confidential 那条 actor=u_zhang target=local redaction_mode=audit；result 种类 ['denied', 'ok'] |
| 策略端点宕机 → Gatehouse 503 | ✅ | status=503 code=policy_unavailable |
