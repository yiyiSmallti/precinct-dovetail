import { supported } from './driver.mjs'
import { randomUUID } from 'node:crypto'
import { tool, choice, integer, string, text } from './stdio.mjs'
import { surface, runSteps, treeUpdate } from './cua.mjs'

const ref = { ...string(32), description: '本次窗口树 [N] 对应 eN，例如 [4] 用 e4' }
const frame = { ...string(36), description: '最新窗口快照的单次 frame，60 秒有效' }
const window = integer(1, Number.MAX_SAFE_INTEGER)
const flag = { type: 'boolean' }
const point = { x: integer(0, 65535), y: integer(0, 65535) }
const shortcuts = { SelectAll: 'a', Copy: 'c', Paste: 'v', Undo: 'z', Redo: 'z', Find: 'f', Save: 's' }
const keys = ['Enter', 'Tab', 'Escape', 'Space', 'Backspace', 'Delete', 'Left', 'Right', 'Up', 'Down',
  'Home', 'End', 'PageUp', 'PageDown', 'Shift+Tab', ...Object.keys(shortcuts)]
const actions = {
  click: tool('computer_click', '点击控件 ref 或窗口截图的 x,y。', { frame, ref, ...point, button: choice('left', 'double', 'right') }, ['frame']),
  fill: tool('computer_fill', '通过控件引用设置值。', { frame, ref, text: string(4000, 0) }, ['frame', 'ref', 'text']),
  type: tool('computer_type', '向目标控件或窗口焦点输入单行文字。', { frame, ref, text: string(1000) }, ['frame', 'text']),
  press: tool('computer_key', '在目标控件或窗口按键。', { frame, ref, key: choice(...keys) }, ['frame', 'key']),
  scroll: tool('computer_scroll', '在控件或窗口截图坐标滚动，正值向下。', { frame, ref, ...point, lines: integer(-50, 50) }, ['frame', 'lines']),
  move: tool('computer_move', '在窗口截图上移动指针。', { frame, ...point }, ['frame', 'x', 'y']),
  drag: tool('computer_drag', '在窗口截图内从 x,y 拖到 toX,toY。', { frame, ...point, toX: point.x, toY: point.y }, ['frame', 'x', 'y', 'toX', 'toY'])
}
const batch = surface('computer', actions, { frame }, ['frame'])
export const tools = [
  tool('computer_status', '检查驱动平台和当前会话的授权状态，不读取屏幕。', {}, [], true),
  tool('computer_start', '本机确认操作一个运行中的应用，返回窗口列表。app 传名称、macOS bundle ID 或数字 PID 字符串（Linux 只支持 PID）。默认仅后台，前台模式需单独确认。', {
    app: string(512), mode: choice('background', 'foreground')
  }, ['app']),
  tool('computer_windows', '列出当前授权应用的窗口。', {}),
  tool('computer_snapshot', '读取窗口无障碍树，默认增量。第一次指定 window，full=true 重读全树，screenshot=true 附窗口截图。', {
    window, full: flag, screenshot: flag
  }),
  tool('computer_screenshot', '读取授权窗口的截图和控件树。', { window, full: flag }),
  ...Object.values(actions), batch.entry,
  tool('computer_stop', '撤销当前会话授权并关闭驱动。', {})
]

function operation (name, args, snap, mode) {
  const { ref, x, y, toX, toY, lines, button, key, text: value } = args
  const { target, revision, capture, refs, width, height } = snap
  const options = { target, delivery_mode: mode }
  if (Number.isSafeInteger(revision) && name !== 'computer_move') options.ui_tree_revision = revision
  if (ref !== undefined) {
    if (x !== undefined || y !== undefined || !refs.has(ref)) throw new Error('请使用本次快照的单个有效 ref')
    options.element_token = refs.get(ref)
  }
  if (value && /[\u0000-\u001f\u007f]/.test(value)) throw new Error('输入文字中不能含有控制字符')
  if (['computer_move', 'computer_drag', 'computer_click', 'computer_scroll'].includes(name) && !ref) {
    if (!(x < width && y < height) || (name === 'computer_drag' && !(toX < width && toY < height))) {
      throw new Error('请使用本次窗口截图范围内的坐标或控件 ref')
    }
    if (name !== 'computer_drag') Object.assign(options, { x, y })
  }
  switch (name) {
    case 'computer_click':
      if (!ref && capture) options.capture_id = capture
      return ['click', { ...options, button: button === 'right' ? 'right' : 'left', count: button === 'double' ? 2 : 1 }]
    case 'computer_fill': {
      const { pid, window_id } = target
      return ['set_value', { pid, window_id, element_token: options.element_token, value, ui_tree_revision: options.ui_tree_revision }]
    }
    case 'computer_type': return ['type_text', { ...options, text: value, literal: true }]
    case 'computer_key':
      if (Object.hasOwn(shortcuts, key)) {
        const keys = [process.platform === 'darwin' ? 'cmd' : 'ctrl', ...(key === 'Redo' ? ['shift'] : []), shortcuts[key]]
        return ['hotkey', { ...options, keys }]
      }
      return ['press_key', { ...options, ...(key === 'Shift+Tab' ? { key: 'tab', modifiers: ['shift'] } : { key: key.toLowerCase() }) }]
    case 'computer_scroll':
      if (!lines) throw new Error('滚动行数不能为零')
      return ['scroll', { ...options, by: 'line', direction: lines > 0 ? 'down' : 'up', amount: Math.abs(lines) }]
    case 'computer_move': return ['move_cursor', options]
    case 'computer_drag': return ['drag', { ...options, from_x: x, from_y: y, to_x: toX, to_y: toY }]
    default: throw new Error('未知操作')
  }
}

export function desktop (consent, openDriver, now = Date.now) {
  let grant
  function close (state = grant) {
    if (!state || grant !== state) return
    grant = undefined
    clearTimeout(state.timer)
    state.driver?.close()
  }
  function endTurn (session) {
    if (grant?.session === session) close()
  }
  function check (state, signal) {
    signal.throwIfAborted()
    if (state !== grant || now() >= state.until) {
      close(state)
      throw new Error('授权已过期，请重新调用 computer_start')
    }
  }
  async function execute (name, args, { session, signal }) {
    if (grant && now() >= grant.until) close()
    if (name === 'computer_status') {
      return [text({ platform: process.platform, backend: 'cua-driver', supported, authorized: !!grant && grant.session === session })]
    }
    if (grant && grant.session !== session) throw new Error('另一个会话正在使用电脑，请稍后重试')
    if (name === 'computer_stop') {
      close()
      return [text('已停止电脑操作')]
    }
    if (name === 'computer_start') {
      if (!supported) throw new Error('不支持当前平台')
      close()
      const mode = args.mode ?? 'background'
      const identity = await consent(args.app, mode, signal)
      signal.throwIfAborted()
      if (!identity.approved || !Number.isSafeInteger(identity.pid) || identity.pid <= 0) throw new Error('用户未同意或应用已退出')
      const state = grant = { session, pid: identity.pid, mode, until: now() + 300000, windows: new Set() }
      state.timer = setTimeout(() => close(state), 300000)
      state.timer.unref()
      try {
        state.driver = openDriver(identity, () => close(state))
        await state.driver.start(signal)
      } catch (err) { close(state); throw err }
    }
    const state = grant
    if (!state) throw new Error('没有有效授权，请先调用 computer_start')
    const { pid, mode } = state
    async function call (tool, params) {
      check(state, signal)
      const result = await state.driver.call(tool, params, signal)
      check(state, signal)
      return result
    }
    if (name === 'computer_start' || name === 'computer_windows') {
      state.snap = undefined
      try {
        const { data } = await call('list_windows', { pid })
        const windows = data.windows.filter(w => w.pid === pid && Number.isSafeInteger(w.window_id) && w.window_id > 0)
          .map(w => ({ window: w.window_id, title: String(w.title || '').slice(0, 256) }))
        state.windows = new Set(windows.map(w => w.window))
        if (!state.windows.has(state.window)) {
          state.tree = undefined
          state.window = windows.length === 1 ? windows[0].window : undefined
        }
        return [text({ pid, mode, windows, expiresAt: state.until })]
      } catch (err) { close(state); throw err }
    }
    async function observe (id, screenshot, full) {
      if (!state.windows.has(id)) throw new Error('请从 computer_windows 返回的列表选择授权窗口')
      state.snap = undefined
      const { data, images } = await call('get_window_state', {
        pid, window_id: id, include_screenshot: screenshot, tree_format: 'both', max_elements: 500,
        max_image_dimension: 1600, screenshot_format: 'jpeg'
      })
      if (data.pid !== pid || data.window_id !== id) throw new Error('窗口目标不一致，请重新读取窗口列表')
      const refs = new Map()
      for (const el of data.elements ?? []) {
        const token = el.element_token
        if (typeof token !== 'string' || !token.startsWith(data.snapshot_id + ':')) continue
        const index = token.slice(token.lastIndexOf(':') + 1)
        if (/^\d+$/.test(index)) refs.set('e' + index, token)
      }
      const tree = data.tree_markdown ?? (data.elements ?? []).map(e =>
        '[' + (e.element_token?.split(':').at(-1) ?? '-') + '] ' + e.role + ' ' + (e.label ?? e.name ?? '')).join('\n')
      const update = treeUpdate(!full && state.window === id ? state.tree : undefined, tree)
      state.window = id
      state.tree = tree
      const picture = screenshot && images?.[0]
      const snap = state.snap = {
        frame: randomUUID(), time: now(), target: { kind: 'window', pid, window_id: id },
        refs, revision: data.ui_tree_revision, capture: data.capture_id,
        width: picture ? data.screenshot_width : undefined, height: picture ? data.screenshot_height : undefined
      }
      const content = [text({ window: id, frame: snap.frame, width: snap.width, height: snap.height,
        complete: data.elements_complete, ...update, ...(screenshot && !picture ? { screenshotUnavailable: true } : {}) })]
      if (picture) content.push({ type: 'image', mimeType: picture.mimeType, data: picture.data })
      return content
    }
    if (name === 'computer_snapshot' || name === 'computer_screenshot') {
      return observe(args.window ?? state.window, name === 'computer_screenshot' || !!args.screenshot, args.full)
    }

    const snap = state.snap
    if (!snap || snap.frame !== args.frame || now() - snap.time >= 60000) throw new Error('窗口快照已失效，请重新读取')
    const steps = name === batch.entry.name ? batch.prepare(args) : [{ name, args }]
    const commands = steps.map(s => operation(s.name, s.args, snap, mode))
    if (commands.length > 1 && commands.some(([, a]) => a.x !== undefined || a.from_x !== undefined)) {
      throw new Error('坐标只用于单步操作，请重新观察后继续')
    }
    state.snap = undefined
    return runSteps(commands, async ([operation, input]) => {
      if (now() - snap.time >= 60000) throw new Error('窗口快照已失效')
      const { data, effect } = await call(operation, input)
      return { name: operation, effect: effect ?? 'unverifiable', escalation: data.action?.escalation ?? data.escalation }
    }, () => observe(state.window, false, false), signal)
  }
  return { execute, close, endTurn }
}
