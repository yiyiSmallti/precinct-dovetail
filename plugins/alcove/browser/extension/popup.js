const el = id => document.getElementById(id)
const form = document.querySelector('form')
const send = msg => chrome.runtime.sendMessage(msg)
const [tab] = await chrome.tabs.query({ active: true, currentWindow: true })
const origin = /^https?:/.test(tab?.url) ? new URL(tab.url).origin : null

function show (result) {
  const active = result.connected
  const saved = result.remembered
  el('title').textContent = active ? (result.count ? '正在共享网页' : '已连接，尚未共享网页') : saved ? '已记住此浏览器' : '共享当前网页'
  el('state').textContent = active ? '已连接' : result.paused ? '已暂停' : saved ? '待连接' : '未共享'
  el('page').textContent = active ? '已共享 ' + result.count + ' 页 · ' + (origin || '当前页不支持共享') : origin || '请先切换到普通网页'
  el('share').hidden = !active || result.shared || !origin
  el('share').disabled = false
  form.hidden = active || saved
  el('mode').hidden = !saved
  el('mode').textContent = result.paused ? '已暂停自动连接。恢复后可继续使用，无需配对。' : '已记住此浏览器。Alcove 可自动新开任务页，已有页面需单独共享。同一对话闲置 15 分钟后结束共享。'
  el('stop').hidden = !active && (!saved || result.paused)
  el('stop').textContent = saved ? (active ? '停止共享并暂停自动连接' : '暂停自动连接') : '停止共享所有页面'
  el('resume').hidden = !result.paused
  el('forget').hidden = !saved
  el('share').textContent = result.count ? '同时共享此标签页' : '共享此标签页'
  el('connect').disabled = !origin
  el('message').textContent = result.error || ''
}
show(await send({ kind: 'status', tab: tab?.id }))
form.onsubmit = async event => {
  event.preventDefault()
  el('connect').disabled = true
  el('message').textContent = '正在连接本机 Alcove…'
  const code = el('code').value.trim()
  el('code').value = ''
  show(await send({ kind: 'connect', tab: tab.id, origin, code, remember: el('remember').checked }))
}
el('share').onclick = async () => {
  el('share').disabled = true
  show(await send({ kind: 'share', tab: tab.id, origin }))
}
for (const kind of ['stop', 'resume', 'forget']) {
  el(kind).onclick = async () => {
    el('remember').checked = false
    show(await send({ kind, tab: tab?.id }))
  }
}

chrome.runtime.onMessage.addListener((msg, sender) => {
  if (sender.id === chrome.runtime.id && msg.kind === 'changed') send({ kind: 'status', tab: tab?.id }).then(show)
})
