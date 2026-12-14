// Only these fixed operations are exposed. The bridge never accepts protocol
// methods, selectors or JavaScript from the caller.
export function webURL (value) {
  let url
  try { url = new URL(value) } catch {}
  if (!url || !['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
    throw new Error('仅支持普通 HTTP(S) 网页')
  }
  return url
}

function send (page, method, params = {}) {
  return chrome.debugger.sendCommand({ tabId: page.id }, method, params)
}

async function location (page) {
  const { frameTree } = await send(page, 'Page.getFrameTree')
  return webURL(frameTree.frame.url).href
}

async function until (signal, check, timeout = 10000) {
  const deadline = Date.now() + timeout
  do {
    signal.throwIfAborted()
    if (await check()) return
    await new Promise(resolve => setTimeout(resolve, 120))
  } while (Date.now() < deadline)
  throw new Error('等待超时，请检查当前网页')
}

async function snapshot (state, page, offset = 0) {
  const url = await location(page)
  const { nodes } = await send(page, 'Accessibility.getFullAXTree')
  const refs = new Map()
  const previous = new Map([...page.refs].map(([ref, node]) => [node.backendNodeId, ref]))
  const lines = []
  let title = ''
  for (const node of nodes) {
    if (node.ignored) continue
    const role = node.role?.value
    if (!role || ['none', 'generic', 'InlineTextBox'].includes(role)) continue
    const name = String(node.name?.value ?? '').replace(/\s+/g, ' ')
    if (role === 'RootWebArea') title = name
    if (role === 'StaticText' && !name) continue
    let marker = ''
    if (node.backendDOMNodeId && !['StaticText', 'RootWebArea'].includes(role)) {
      const ref = previous.get(node.backendDOMNodeId) ?? 'e' + state.nextRef++
      refs.set(ref, { backendNodeId: node.backendDOMNodeId, role })
      marker = ' [ref=' + ref + ']'
    }
    // Never serialize form values. Expose labels and relevant control states.
    const flags = (node.properties || []).filter(p => ['checked', 'disabled', 'selected', 'expanded'].includes(p.name))
      .map(p => p.name + '=' + p.value.value)
    lines.push([role, JSON.stringify(name) + marker, ...flags].join(' '))
  }
  page.refs = refs
  const tree = lines.join('\n')
  const end = offset + 20000
  return { value: { tab: page.id, url, title, nextOffset: tree.length > end ? end : null }, tree: tree.slice(offset, end) }
}

async function element (page, ref, action, value) {
  const target = page.refs.get(ref)
  if (!target) throw new Error('引用已失效，请重新读取快照')
  const { object } = await send(page, 'DOM.resolveNode', { backendNodeId: target.backendNodeId })
  try {
    const reply = await send(page, 'Runtime.callFunctionOn', {
      objectId: object.objectId, returnByValue: true,
      arguments: [{ value: action }, { value: value ?? '' }],
      functionDeclaration: function (action, value) {
        if (!this.isConnected || this.disabled || this.getAttribute('aria-disabled') === 'true') return false
        this.scrollIntoView({ block: 'center', inline: 'nearest' })
        if (action === 'click') { this.click(); return true }
        this.focus()
        if (action === 'focus') return document.activeElement === this
        if (action === 'select') {
          if (!(this instanceof HTMLSelectElement)) return false
          const option = [...this.options].find(o => !o.disabled && o.label === value)
          if (!option) return false
          this.selectedIndex = option.index
        } else if (action === 'fill') {
          if (this.readOnly) return false
          if (this.isContentEditable) this.textContent = value
          else {
            if (!(this instanceof HTMLTextAreaElement || this instanceof HTMLInputElement)) return false
            if (['password', 'file', 'hidden', 'checkbox', 'radio'].includes(this.type)) return false
            const proto = this instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype
            Object.getOwnPropertyDescriptor(proto, 'value').set.call(this, value)
          }
        } else return false
        this.dispatchEvent(new Event('input', { bubbles: true }))
        this.dispatchEvent(new Event('change', { bubbles: true }))
        if (!this.isConnected) return false
        if (action === 'select') return this.selectedOptions[0]?.label === value
        return (this.isContentEditable ? this.textContent : this.value) === value
      }.toString()
    })
    if (reply.exceptionDetails || !reply.result.value) throw new Error('该控件不支持此操作，请重新读取快照')
  } finally {
    await send(page, 'Runtime.releaseObject', { objectId: object.objectId }).catch(() => {})
  }
}

async function press (page, key) {
  const keys = { Enter: 13, Tab: 9, Escape: 27, Backspace: 8, Delete: 46, ArrowLeft: 37, ArrowRight: 39, ArrowUp: 38, ArrowDown: 40, Home: 36, End: 35, PageUp: 33, PageDown: 34, Space: 32 }
  const parts = key.split('+')
  const base = parts.pop()
  const mods = { Shift: 8, Control: 2, Alt: 1, Meta: 4, ControlOrMeta: navigator.platform.startsWith('Mac') ? 4 : 2 }
  if (parts.some(m => !Object.hasOwn(mods, m)) || (!Object.hasOwn(keys, base) && !/^[a-zA-Z0-9]$/.test(base))) throw new Error('按键不支持')
  const modifiers = parts.reduce((v, m) => v | mods[m], 0)
  const data = { key: base === 'Space' ? ' ' : base, modifiers, windowsVirtualKeyCode: keys[base] ?? base.toUpperCase().charCodeAt(0) }
  const text = base === 'Enter' ? '\r' : data.key.length === 1 && !modifiers ? data.key : undefined
  await send(page, 'Input.dispatchKeyEvent', { ...data, type: 'keyDown', text })
  await send(page, 'Input.dispatchKeyEvent', { ...data, type: 'keyUp' })
}

export async function command (state, name, args, signal, attach) {
  let page = state.pages.get(args.tab ?? state.active)
  if (name === 'browser_tabs') {
    const tabs = []
    for (const item of state.pages.values()) {
      tabs.push({ tab: item.id, active: item.id === state.active, created: item.created, url: await location(item).catch(() => null) })
    }
    return { value: tabs }
  }
  if (!page && !(name === 'browser_open' && args.newTab !== false)) throw new Error('未共享该标签页，请新开网页或从扩展中共享此页')
  if (name === 'browser_close') return { value: { released: page.id, closed: page.created }, release: page.id, close: page.created }
  if (name === 'browser_open') {
    const url = webURL(args.url).href
    if (args.newTab !== false) {
      const tab = await chrome.tabs.create({ url, active: true })
      signal.throwIfAborted()
      page = await attach(state, tab.id, true)
    } else {
      await chrome.tabs.update(page.id, { url })
    }
    await until(signal, async () => (await chrome.tabs.get(page.id)).status === 'complete', 15000)
    return snapshot(state, page)
  }
  await location(page)
  signal.throwIfAborted()
  switch (name) {
    case 'browser_switch':
      await chrome.tabs.update(page.id, { active: true })
      state.active = page.id
      return snapshot(state, page)
    case 'browser_snapshot': return snapshot(state, page, args.offset)
    case 'browser_screenshot': {
      const { data } = await send(page, 'Page.captureScreenshot', { format: 'jpeg', quality: 82 })
      return { jpeg: data }
    }
    case 'browser_wait':
      await until(signal, async () => {
        const { nodes } = await send(page, 'Accessibility.getFullAXTree')
        return nodes.some(n => !n.ignored && String(n.name?.value || '').includes(args.text))
      })
      return snapshot(state, page)
    case 'browser_history':
      if (args.action === 'back') await chrome.tabs.goBack(page.id)
      else if (args.action === 'forward') await chrome.tabs.goForward(page.id)
      else await chrome.tabs.reload(page.id)
      await until(signal, async () => (await chrome.tabs.get(page.id)).status === 'complete')
      return snapshot(state, page)
    case 'browser_click': await element(page, args.ref, 'click'); break
    case 'browser_fill': await element(page, args.ref, 'fill', args.text); break
    case 'browser_select': await element(page, args.ref, 'select', args.label); break
    case 'browser_press':
      if (args.ref) await element(page, args.ref, 'focus')
      signal.throwIfAborted()
      await press(page, args.key)
      break
    case 'browser_scroll': {
      const { cssVisualViewport } = await send(page, 'Page.getLayoutMetrics')
      await send(page, 'Input.dispatchMouseEvent', {
        type: 'mouseWheel', x: cssVisualViewport.clientWidth / 2, y: cssVisualViewport.clientHeight / 2,
        deltaX: 0, deltaY: args.deltaY
      })
      break
    }
    default: throw new Error('未知操作')
  }
  const effect = ['browser_select', 'browser_fill'].includes(name) ? 'confirmed' : 'unverifiable'
  return { value: { completed: name, tab: page.id, effect } }
}
