# 浏览器控制

`@precinct/browser` 由 Alcove 个人工作区的 MCP 服务和 Chrome / Edge 的 Manifest V3 扩展组成。它连接用户正在使用的浏览器。浏览器和 Alcove 必须在同一台电脑上。

## 首次安装

1. 安装 Alcove 插件，启动新任务，要求连接浏览器。工具 `browser_connect` 会给出插件中的 `extension` 目录和两分钟有效的配对码。
2. 在 Chrome 打开 `chrome://extensions`，或在 Edge 打开 `edge://extensions`，启用开发者模式，选择「加载已解压的扩展程序」，选中上述目录。单独分发的扩展压缩包需要先解压，保留含 manifest.json 的目录。浏览器版本需为 Chromium 116 或以上。
3. 切到准备共享的普通网页，点击 Alcove 扩展图标。核对网站地址，粘贴来自自己当前任务的配对码，选择「连接并共享此页」。浏览器会显示调试提示。回到 Alcove 继续任务。

如果扩展来自插件的版本目录，升级后需重新加载新版本的扩展。配对码过期时重新调用 `browser_connect`。同一服务同时接受一个任务连接。新任务需要重新配对。

## 共享范围

- 扩展仅对用户确认的标签页及任务显式新开的标签页调用浏览器调试接口。点击页面链接弹出的其他标签页不会自动共享。需要操作已有的其他网页时，在该页打开扩展并点「同时共享此标签页」。普通浏览器配置中的其他标签页不会出现在工具列表中。
- 共享页可读取网页、截图、点击、填写表单和导航。页面内容与截图会作为工具结果送给当前模型。尽量避免共享敏感页面，密码、验证码和登录由用户自行处理。
- 配对使用仅监听 127.0.0.1 的临时 WebSocket、固定扩展来源和一次性随机码。服务不接受任意脚本或调试协议指令。权限为 activeTab 和 debugger，无全站常驻内容脚本。
- 点击扩展内「停止共享所有页面」或调用 `browser_disconnect` 即可停止。连接中断、用户取消调试或闲置 15 分钟也会结束共享。结束共享保留网页。仅由任务新建的标签页可用 `browser_close` 单独关闭。

## 构建

在 Dovetail 仓库根目录执行以下命令。插件包内包含扩展和 ws 依赖，使用 Alcove 自带 Node。运行时无需另装浏览器驱动。

```sh
plugins/alcove/browser/build.sh
go run ./registry/cli pack plugins/alcove/browser -o dist
(cd plugins/alcove/browser/extension && zip -X ../../../../dist/alcove-browser-extension.zip manifest.json *.js *.css *.html)
```

正式安装需要受信的同名 .tgz.sig。见 [签名与市场流程](../../../registry/README.md)。

## 批处理和增量快照

`browser_snapshot` 可按共享的 `tab` 读取，传 `diff=true` 请求增量。长页面继续用 `nextOffset` 分页。绑定的标签页可用 `cua_browser` 提交最多 8 个动作，顶层指定 `tab`，每一步传 `action` 和对应的单步参数。表单赋值和选项选择会读回控件值。点击、按键等动作需要核实页面变化，批处理会在这一步停下并返回最新快照。

两个插件共用 `createCua(callTool)` 接口。完成配对后，用 `cua.listTabs()` 获取已共享标签页，再用 `await cua.getTab(tabId)` 绑定目标。标签页和原生窗口都支持 `getAXState()`、`getScreenshot()`、`click(ref)`、`setValue(ref, text)`、`pressKey(key)` 和 `batch(steps)`。详见 [Computer Use](../computer-use/README.md)。

支持回合通知的 Index 会在任务完成或中断时结束共享。仅生成配对码的回合可以等待用户确认，配对码仍在两分钟后失效。
