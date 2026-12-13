# 电脑操作 · Computer Use

个人工作区插件 `@precinct/computer-use`。它用 [Cua Driver 0.73.7](https://github.com/trycua/cua/releases/tag/cua-driver-rs-v0.73.7) 的独立 MCP 进程控制用户选定的应用。网页任务优先使用配套的 [浏览器扩展](../browser/README.md)。

## 开始使用

打开目标应用，在 Alcove 中指定任务和窗口，例如「在文本编辑的空白测试文档里输入 Alcove，然后检查结果」。核对本机弹窗里的程序路径、进程号和前后台模式。允许后，模型可读取该应用的窗口、控件和选定窗口的截图。控件文本、图像和操作结果会进入当前模型上下文和会话记录。

- macOS 建议 14 及以上，支持 Intel 和 Apple Silicon。按系统提示授予辅助功能和屏幕录制权限。首次使用或权限变化后可能需要重启任务。
- Windows 需要交互式桌面。部分程序只接受前台输入，不能在安全桌面使用。
- Linux 需要图形会话、glibc、AT-SPI 和 `/usr/bin/zenity`。用数字 PID 指定应用。Wayland 下控件和窗口截图可用性受桌面环境限制。
- 默认请求后台操作。切到前台需重新用 `mode=foreground` 授权，可能影响你的焦点和输入。插件不会自动切换到前台或退回全屏操作。
- 一个服务同时授权一个应用和一个 Index 会话，最长 5 分钟。切换应用会撤销旧授权。用 `computer_stop` 可立即释放。支持回合通知的 Index 在任务完成、失败或中断时也会回收驱动。其他 MCP 宿主请显式停止或关闭连接。

## 控件和状态

`computer_start` 返回该 PID 下的窗口。用 `computer_snapshot` 读取控件树，每个 `[N]` 对应引用 `eN`，每个 `frame` 只用于一次调用且 60 秒失效。设置 `screenshot=true` 可同时获取窗口图像。坐标相对于该图像，单次只能执行一个坐标操作。可用 `full=true` 重新读取完整控件树。

`cua_computer` 接受同一窗口内的 1 至 8 个动作。结果含每一步的 `effect`、未执行数 `remaining` 和新的控件树。只有 `confirmed` 才继续下一步。增量返回 `base` 和 `revision`，在上次树从 0 起的第 `start` 行删除 `remove` 行，插入 `insert` 各行。没有匹配的基线时请重读全树。

```json
{"frame":"<上次快照的 frame>","steps":[{"action":"fill","ref":"e1","text":"Alcove"},{"action":"click","ref":"e2"}]}
```

两个插件都从 `./cua` 导出同一个 [JavaScript 客户端](../../../sdk/alcove-mcp/client.mjs)。宿主传入绑定当前会话的 `callTool(name, args)`，返回 MCP 的 `{content, isError}`。客户端负责回填增量、更新 frame 和检查绑定。模型只能请求固定操作。

```js
import { createCua } from '@precinct/computer-use/cua'

const cua = createCua(callTool)
const app = await cua.getApp('TextEdit')
try {
  const window = app.getWindow(selectedWindowId)
  const { tree } = await window.getAXState()
  // 从 tree 选择目标控件后，用 window.setValue(ref, text) 填写并读取结果。
} finally {
  await app.stop()
}
```

## 构建

在装有 Xcode、Go 和 Node 的 Mac 上，从 Dovetail 仓库根目录运行以下命令。

```sh
plugins/alcove/computer-use/build.sh
go run ./registry/cli pack plugins/alcove/computer-use -o dist
```

Linux 打包任务通过 `COMPUTER_USE_MAC_BINARY` 指向同版 `native/build-mac.sh` 输出。构建脚本验证驱动发行包的 SHA-256，缓存目录可用 `CUA_BUILD_CACHE` 指定。包内保留上游许可和第三方声明。程序通过 `mcp --direct` 和受限应用清单启动，关闭上游遥测，不另开网络监听。正式分发需要受信的市场签名。
