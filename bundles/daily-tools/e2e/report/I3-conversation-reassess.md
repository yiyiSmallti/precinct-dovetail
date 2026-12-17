# I3 对话 · 评估被替换后的回答

`pnpm exec vitest run --config e2e/i3.config.ts`：真实 `Conversation`，主 Session 日志按 Index 的事件写，Outbox 记下引擎发出的回答。

## 两个请求都送达

- 同一条消息先后以 eval-3、eval-4 送达且都进了日志：只发回先进去的那个回合的回答（1 条：「周报看过了，没问题。」）。

