const el = id => document.getElementById(id)
const form = document.querySelector('form')
const [tab] = await chrome.tabs.query({ active: true, currentWindow: true })
const origin = /^https?:/.test(tab?.url) ? new URL(tab.url).origin : null
const sites = { origins: chrome.runtime.getManifest().optional_host_permissions }
const all = '可跨窗口查看和操作已打开及新开的普通网页。不含隐私窗口、本地文件和浏览器内部页。'
const send = (kind, args) => chrome.runtime.sendMessage({ kind, tab: tab?.id, origin, ...args })

function range () {
  const wide = el('wide').checked
  el('connect').disabled = tab?.incognito || (!wide && !origin)
  el('connect').textContent = wide ? '授权整个浏览器' : '连接并共享此页'
  el('range').textContent = wide ? all : '仅共享你指定的标签页和任务新开的网页。'
  el('page').textContent = tab?.incognito ? '请在普通窗口连接' : wide ? '选择授权范围' : origin || '请先切换到普通网页'
}

function show (result) {
  el('reload').hidden = true
  const { connected, remembered, wide, paused, count } = result
  const paired = connected || remembered
  el('title').textContent = !paired ? '连接浏览器' : wide ? '整个浏览器已授权' : '仅共享指定标签页'
  el('state').textContent = connected ? '已连接' : paused ? '已暂停' : remembered ? '待连接' : '未连接'
  form.hidden = paired
  if (paired) {
    el('page').textContent = wide ? all : (connected ? '已共享 ' + count + ' 页。' : '') + '授权整个浏览器后可跨窗口操作所有普通网页。'
  } else range()
  el('mode').hidden = !remembered
  el('mode').textContent = paused ? '已暂停自动连接，恢复后无需配对。' : '已记住此浏览器。后续任务将按此范围自动连接。'
  el('enable').hidden = !paired || wide || tab?.incognito
  el('revoke').hidden = !paired || !wide
  el('share').hidden = wide || !connected || result.shared || !origin || tab?.incognito
  el('share').textContent = count ? '同时共享此标签页' : '共享此标签页'
  el('stop').hidden = !connected && (!remembered || paused)
  el('stop').textContent = remembered ? (connected ? '停止共享并暂停自动连接' : '暂停自动连接') : '停止共享所有页面'
  el('resume').hidden = !paused
  el('forget').hidden = !remembered
  el('message').textContent = result.error || ''
}

async function act (kind, button, args) {
  button.disabled = true
  el('message').textContent = ''
  try {
    if (kind === 'enable' || args?.wide) {
      if (!await chrome.permissions.request(sites)) throw new Error('未获网站权限。可重新授权或仅共享指定页。')
    }
    if (kind === 'connect') {
      el('message').textContent = '正在连接本机 Alcove…'
      el('code').value = ''
    }
    show(await send(kind, args))
  } catch (err) {
    el('message').textContent = err.message
  } finally {
    button.disabled = false
    if (form.hidden === false) range()
  }
}

form.onchange = range
form.onsubmit = event => {
  event.preventDefault()
  void act('connect', el('connect'), {
    code: el('code').value.trim(), wide: el('wide').checked, remember: el('remember').checked
  })
}
for (const kind of ['enable', 'revoke', 'share', 'stop', 'resume', 'forget']) {
  el(kind).onclick = () => {
    el('remember').checked = false
    void act(kind, el(kind))
  }
}

// The new popup may open before the upgraded browser worker has taken over.
// Never show a permission button that the old worker will silently ignore.
async function refresh () {
  for (let attempt = 0; attempt < 5; attempt++) {
    const result = await send('status').catch(() => undefined)
    // A live 0.2.3 worker cannot poll the new folder yet. The popup is
    // read from disk on open, so it can complete that first upgrade itself.
    if (result?.connected === false && !result.version) {
      el('title').textContent = '正在更新扩展'
      el('page').textContent = '更新完成后可继续使用原来的配对。'
      chrome.runtime.reload()
      return
    }
    if (typeof result?.wide === 'boolean') return show(result)
    await new Promise(resolve => setTimeout(resolve, 250))
  }
  el('title').textContent = '需要重新加载扩展'
  el('page').textContent = '后台正在更新。请重新加载，然后再次打开 Alcove 扩展。'
  form.hidden = true
  el('reload').hidden = false
}
el('reload').onclick = () => chrome.runtime.reload()
chrome.runtime.onMessage.addListener((msg, sender) => {
  if (sender.id === chrome.runtime.id && msg.kind === 'changed') void refresh()
})
await refresh()
