// Public JS binding for trusted hosts. Pass an MCP tools/call adapter already
// bound to one session. No JS or user-supplied protocol methods cross the wire.
export function createCua (callTool) {
  let currentApp
  async function call (name, args = {}) {
    const { content, isError } = await callTool(name, args)
    if (isError) throw new Error(content[0].text)
    return content
  }
  function bind (kind, target, assertCurrent) {
    let frame
    let tree
    let revision
    let busy = false
    const native = kind === 'computer'
    async function run (steps, { full = false, screenshot = false } = {}) {
      assertCurrent()
      if (busy) throw new Error('请等待当前操作结束')
      busy = true
      try {
        if (steps && native && !frame) throw new Error('请先读取窗口状态')
        const previous = frame
        frame = undefined
        const read = all => native
          ? call('computer_snapshot', { window: target, full: all, screenshot })
          : call('browser_snapshot', { tab: target, diff: !all })
        let content = steps
          ? await call('cua_' + kind, { ...(native ? { frame: previous } : { tab: target }), steps })
          : await read(full || tree === undefined)
        const summary = steps ? JSON.parse(content.shift().text) : {}
        if (summary.observationError) {
          tree = undefined
          return summary
        }
        let state = JSON.parse(content.shift().text)
        if (state.mode === 'diff' && (tree === undefined || revision !== state.base)) {
          content = await read(true)
          state = JSON.parse(content.shift().text)
        }
        revision = state.revision
        if (state.mode === 'diff') {
          const lines = tree.split('\n')
          lines.splice(state.start, state.remove, ...state.insert)
          tree = lines.join('\n')
        } else {
          tree = state.tree ?? content.shift()?.text ?? ''
        }
        frame = state.frame
        const image = content.find(item => item.type === 'image')
        return { ...summary, ...state, tree, image }
      } finally {
        busy = false
      }
    }
    return {
      getAXState: options => run(null, options),
      getScreenshot: async () => {
        assertCurrent()
        if (native) return (await run(null, { screenshot: true })).image
        return (await call('browser_screenshot', { tab: target }))[0]
      },
      batch: steps => run(steps),
      click: ref => run([{ action: 'click', ref }]),
      setValue: (ref, text) => run([{ action: 'fill', ref, text }]),
      pressKey: key => run([{ action: 'press', key }])
    }
  }
  return {
    async getApp (app, { mode = 'background' } = {}) {
      const grant = JSON.parse((await call('computer_start', { app, mode }))[0].text)
      currentApp = grant
      const check = () => {
        if (currentApp !== grant) throw new Error('应用授权已更换')
      }
      return {
        ...grant,
        getWindow (window) {
          check()
          if (!grant.windows.some(w => w.window === window)) throw new Error('窗口未授权')
          return bind('computer', window, check)
        },
        async stop () { check(); currentApp = undefined; await call('computer_stop') }
      }
    },
    async getTab (tab) {
      const binding = bind('browser', tab, () => {})
      await binding.getAXState({ full: true })
      return binding
    },
    async listTabs () { return JSON.parse((await call('browser_tabs'))[0].text) },
    async connect (options = {}) { return JSON.parse((await call('browser_connect', options))[0].text) },
    async disconnect () { await call('browser_disconnect') }
  }
}
