# 浏览器控制

`@precinct/browser` 由 Alcove 个人工作区的 MCP 服务和 Chrome / Edge 的 Manifest V3 扩展组成。它连接用户正在使用的浏览器。浏览器和 Alcove 必须在同一台电脑上。

## 首次安装

1. 在 Alcove 的「插件 → 浏览器控制」详情页，找到「安装浏览器扩展」，点击「安装到 Edge」或「安装到 Chrome」。Alcove 会准备文件并打开扩展管理页，定位到 `Alcove Browser` 文件夹。也可以在任务里说「帮我安装 Edge 的 Alcove 扩展」。
2. 在浏览器里开启「开发者模式」，点击「加载已解压的扩展程序」，选择 `Alcove Browser`。找不到目录时回到插件详情页，点「打开文件夹」或「复制路径」。Mac 上在选择文件夹时按 ⌘⇧G 即可粘贴路径。若管理页没有自动打开，在地址栏输入 `chrome://extensions/` 或 `edge://extensions/`。使用 Chromium 116 或更高版本。
3. 保持 Alcove 运行，在普通浏览器窗口的工具栏打开 Alcove 扩展。选择「整个浏览器」或「仅指定页」，点击「连接 Alcove」并按提示确认权限。看到「已连接」就可以关掉弹窗了。无需先创建会话或输入配对码。

从 0.2.6 起，点击「连接 Alcove」会记住此浏览器。此时不会读取页面或连接调试器。选择「仅指定页」后，任务开始时没有已共享的网页，请在需要共享的网页上打开扩展并点「共享此标签页」。任务自己新开的网页也可用。若未连接到客户端，请打开 Alcove、确认「浏览器控制」已启用，再点击连接。

## 记住此浏览器

若已有任务发起连接请求，扩展会显示该任务的授权选项。确认是自己发起的任务后，选择「整个浏览器」或「仅当前页」，按需勾选「记住此浏览器」。不勾选时只授权这次共享。任务请求两分钟内有效，过期后可以直接点「连接 Alcove」。

已记住的浏览器会在任务需要时自动连接，必要时 Alcove 会尝试启动已识别的 Chrome 或 Edge。多配置用户请打开首次授权的浏览器配置。每台电脑记住一个配置，新授权记住的配置会替换之前的记录。

- 同一对话可继续操作共享页，闲置 15 分钟后断开。进行中的任务不会被其他对话接管。新对话按授权范围重新连接，不继承前一对话的元素引用和工具状态。
- 已在 0.2.2 记住的浏览器升级后仍保留指定页模式。从扩展点「授权整个浏览器」即可扩大范围，无需重新配对。切回指定页模式时点「撤销整个浏览器授权」。
- 打开扩展可暂停自动连接并停止共享，之后点「恢复自动连接」即可。点「取消记住此浏览器」会清除本地扩展的配对信息，下次需重新配对。若更换了配置或重装 Alcove，取消旧记录后重新配对。
- 本机扩展与插件分别保存配对密钥，不同步到云端。后台服务仅在本机转交短时加密邀请，模型看不到长期密钥。扩展记住授权范围，页面内容和调试连接不随浏览器重启恢复。若 Alcove 不在线，暂停和取消记住仍在扩展端生效，但本机可能保留原启动偏好。

## 内置安装脚本

Alcove 不执行 npm 安装钩子。插件通过 `browser_connect` 调用随包的 `install-extension.mjs`，也可在浏览器插件根目录用 Node 单独运行。脚本只用 Node 内置模块和包里的扩展，不需要 npm 安装依赖。单独运行只负责安装，授权需在浏览器扩展中确认。

| 运行命令 | MCP 的 `install` 参数 | 行为 |
| --- | --- | --- |
| `node install-extension.mjs` | `auto` | 在常用位置依次查找 Chrome、Edge、Chromium，选第一个找到的浏览器 |
| `node install-extension.mjs edge` | `edge` | 请求打开 Edge 扩展页并定位文件夹 |
| `node install-extension.mjs chrome` | `chrome` | 请求打开 Chrome 扩展页并定位文件夹 |
| `node install-extension.mjs chromium` | `chromium` | 启动独立的 Chromium 配置并自动加载扩展，macOS 也会查找 Chrome for Testing |
| `node install-extension.mjs prepare` | `prepare` 或省略参数 | 只同步本地文件，返回目录，不打开窗口 |

JavaScript 客户端可调用 `await cua.connect({ install: 'edge' })`。插件已连接时只返回连接状态。普通 [Chrome](https://developer.chrome.com/docs/extensions/how-to/distribute/install-extensions) 和 [Edge](https://learn.microsoft.com/en-us/microsoft-edge/extensions-chromium/getting-started/extension-sideloading) 需要用户确认加载本地扩展。脚本不会修改浏览器策略、偏好、开发者模式或网页授权。独立 Chromium 窗口没有日常浏览器的登录状态。

## 更新和移除

首次授权需要加载插件管理的固定目录。macOS 放在 `~/Library/Application Support/Alcove/BrowserControl/Alcove Browser`，Windows 放在 `%LOCALAPPDATA%\Alcove\BrowserControl\Alcove Browser`，Linux 放在 `$XDG_DATA_HOME/Alcove/BrowserControl/Alcove Browser`（默认在 `~/.local/share` 下）。若固定目录不可写，仍可尝试自动重连已记住的浏览器，首次授权需先恢复目录写入权限。

- 从 0.2.4 起，在 Alcove「插件」页更新浏览器控制，插件启动时会把随包扩展自动同步到已有的固定目录。浏览器保持开发者模式开启。扩展在后台启动、重新连接及每分钟检查本地版本，空闲时自动重载。共享期间继续使用当前版本，断开共享后再切换。无需重启浏览器，配对及授权范围会保留。浏览器要求确认新权限时仍需自行确认。
- 从 0.2.3 或更早版本首次升级，旧后台尚不支持自动更新。若浏览器一直开着，在结束共享后打开一次工具栏的 Alcove 扩展，即可触发切换。若扩展被停用或更新失败，请检查开发者模式和插件详情页提示，再尝试在扩展管理页重新加载。
- 从旧版本目录或 ZIP 加载的扩展请改用固定目录。首次加载仍需用户确认。自动同步不会启动浏览器、编辑用户配置、降级扩展，或替换含其他文件的目录。
- 如需移除，请在 Alcove 运行时先从扩展中取消记住并停止共享，再从浏览器扩展管理页移除扩展并删除对应的 `Alcove Browser` 文件夹。独立窗口的浏览数据保留在同级 `Chromium` 目录。

## 共享范围

- **整个浏览器**。确认 HTTP 和 HTTPS 网站权限后，当前配置下所有普通窗口里已有和新开的网页都可用，包括链接打开的新页。任务调用 `browser_tabs` 时才列出窗口、标题和网址，列表省略查询参数和片段。选择具体网页时才连接该页的调试接口。排除隐私窗口、本地文件和浏览器内部页。浏览器限制访问的网页可能无法操作。
- **仅当前页**。只共享你指定的网页和任务新开的标签页。需要额外网页时，在该页打开扩展并点「同时共享此标签页」。新对话自动连接时共享列表为空。浏览器端撤销全站授权后，插件也会退出整个浏览器模式。
- 共享页可读取网页、截图、点击、填写表单和导航。页面内容与截图会作为工具结果送给当前模型。尽量避免共享敏感页面，密码、验证码和登录由用户自行处理。
- 固定目录中的 `alcove-relay.json` 只用于定位本机服务。点击连接时，扩展与插件通过临时的 `alcove-connect.json` 核对这次请求。该文件含短期连接凭据，不要转发、复制或上传。请求用过、取消或超时后失效。插件不会在工具结果中返回凭据，扩展不会把文件开放给网页。
- 连接使用仅监听 127.0.0.1 的临时 WebSocket，核对扩展来源和双方的一次性凭据。服务不接受任意脚本或调试协议指令。扩展用 activeTab 和 debugger 操作共享页面，用 storage 和 alarms 记住本地授权并恢复待机，无全站常驻内容脚本。
- 点击扩展内「停止共享所有页面」或调用 `browser_disconnect` 即可停止。连接中断、用户取消调试或闲置 15 分钟也会结束共享。结束共享保留网页。仅由任务新建的标签页可用 `browser_close` 单独关闭。

## 构建

在 Dovetail 仓库根目录执行以下命令。插件包内包含扩展和 ws 依赖，使用 Alcove 自带 Node。运行时无需另装浏览器驱动。

```sh
plugins/alcove/browser/build.sh
go run ./registry/cli pack plugins/alcove/browser -o dist
(cd plugins/alcove/browser/extension && zip -X ../../../../dist/alcove-browser-extension.zip manifest.json *.js *.css *.html *.png)
```

正式安装需要受信的同名 .tgz.sig。见 [签名与市场流程](../../../registry/README.md)。

## 批处理和增量快照

`browser_snapshot` 可按共享的 `tab` 读取，传 `diff=true` 请求增量。长页面继续用 `nextOffset` 分页。绑定的标签页可用 `cua_browser` 提交最多 8 个动作，顶层指定 `tab`，每一步传 `action` 和对应的单步参数。表单赋值和选项选择会读回控件值。点击、按键等动作需要核实页面变化，批处理会在这一步停下并返回最新快照。

两个插件共用 `createCua(callTool)` 接口。完成配对后，用 `cua.listTabs()` 获取已共享标签页，再用 `await cua.getTab(tabId)` 绑定目标。标签页和原生窗口都支持 `getAXState()`、`getScreenshot()`、`click(ref)`、`setValue(ref, text)`、`pressKey(key)` 和 `batch(steps)`。详见 [Computer Use](../computer-use/README.md)。

支持回合通知的 Index 会在中断时结束共享。未勾选记住时，实际操作过页面的回合完成也会结束共享。只发起连接的回合可以等待用户确认，请求仍在两分钟后失效。
