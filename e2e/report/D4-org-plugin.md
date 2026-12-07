# D4 组织：cloister 插件对真实 Cloister

结果：**通过** · 运行于 2026-12-07 19:32:28 UTC · dovetail a5a6cc6 · cloister 2504e38

cloister 插件的核心（`plugins/alcove/cloister/internal/core`，假 Alcove 宿主与假 daily 边车）对真实的 access、sync、bothost 与假企微；编排器是替身，不跑真实沙盒。每个测试一份全新的云。

| 步骤 | 结果 | 细节 |
| --- | --- | --- |
| 加入、批准、策略、实例、本机回合、退出并取回导出 | ✅ | real Cloister: join, approve, policy, instance, device turns, leave, export fetched (2 triggers, 2 messages, workspace archive false) all passed --- PASS: TestRealCloister (1.27s)  |
| 组织工作区：同步与租约、网关令牌、只读设备、退出与撤销时删除 | ✅ | real Cloister org workspaces: mark, sync, gateway token, second device, cloud task skipped (no real sandboxes), revoke of one device, departure wiping every device all passed --- PASS: TestRealOrgWorkspace (1.02s)  |
| 云端 bot 的本机任务：卡片、接受、拒绝、停止、结果回传 | ✅ | --- PASS: TestRealLocalTask (5.62s)  |
| 邀请码加入：编的码被拒、手打的码能用、要批准、码不落盘 | ✅ | --- PASS: TestRealInvite (0.29s)  |
| 会话仓库：旧连廊暂存后补传、三轮三段、离线补传、回包丢失、重启重发、待确认段丢失按 seq 认下、结束、个人不传 | ✅ | --- PASS: TestRealSessions (4.02s)  |
