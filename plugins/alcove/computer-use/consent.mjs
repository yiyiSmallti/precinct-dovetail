import { execFile } from 'node:child_process'
import { readlink } from 'node:fs/promises'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'

const run = promisify(execFile)
const helper = { darwin: 'alcove-desktop-macos', win32: 'alcove-desktop.exe' }[process.platform]
const invalid = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u

export async function consent (app, mode, signal) {
  if (!app.trim() || invalid.test(app)) throw new Error('应用标识无效')
  const options = { signal, windowsHide: true, timeout: 60000, maxBuffer: 16384 }
  if (process.platform === 'linux') {
    if (!/^[1-9]\d{0,8}$/.test(app)) throw new Error('Linux 请指定已运行应用的数字 PID')
    const executable = await readlink('/proc/' + app + '/exe')
    if (!executable.startsWith('/') || invalid.test(executable)) throw new Error('无法确认程序路径')
    const delivery = mode === 'foreground' ? '允许切到前台操作。' : '仅限后台操作。'
    const message = '允许 Alcove 在 5 分钟内读取窗口、截图并操作以下应用？\n' + executable +
      '\nPID ' + app + '\n控件和截图会发送给当前模型。' + delivery + '可在 Alcove 停止任务。'
    try {
      await run('/usr/bin/zenity', ['--question', '--no-markup', '--default-cancel',
        '--title=Alcove · 电脑操作', '--text=' + message], options)
    } catch (err) {
      if (err.code === 'ENOENT') throw new Error('Linux 授权需要安装 zenity')
      return { approved: false }
    }
    return { approved: await readlink('/proc/' + app + '/exe') === executable, pid: Number(app), executable }
  }
  if (!helper) throw new Error('不支持当前平台')
  try {
    const { stdout } = await run(fileURLToPath(new URL(helper, import.meta.url)), [app, mode], options)
    return JSON.parse(stdout)
  } catch (err) {
    signal.throwIfAborted()
    if (err.code === 3) throw new Error('找不到唯一的运行中应用，请使用准确的应用名称或 PID')
    throw new Error('本机授权失败或超时，请检查本机授权助手')
  }
}
