# alcove-plugin-go

Alcove 宿主扩展协议 v1（Alcove SPEC 3.2，Charter `docs/protocols.md`）边车端的 Go 封装，按协议文档实现，不引用 Alcove 源码。

- `jsonrpc/`：一行一帧的双向 JSON-RPC 2.0，边车 stdio 和 `daily-tools` 宿主接口的本机 IPC 都用它。
- `alcoveplugin`：`Serve(ctx, plugin)` 在 stdin/stdout 上应答 `hello`，把 `launchHook`、`onWorkspaceEvent`、`onUiAction`、`onInboxInput`、`onDeepLink`、`shutdown` 分给 `Plugin` 接口；`Host` 调宿主的 `runtime.ensure`、`runtime.registerLaunchHook`、`inbox.post`、`ui.register/update`、`settings.read/write`、`keychain.ref`、`log`。宿主调用都等握手完成后才发，所以 `Ready` 里不要同步等它们。

用法见 `plugins/alcove/daily/sidecar/main.go`。
