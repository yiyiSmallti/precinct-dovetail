const el = id => document.getElementById(id)
const form = document.querySelector('form')
const send = msg => chrome.runtime.sendMessage(msg)
const [tab] = await chrome.tabs.query({ active: true, currentWindow: true })
const origin = /^https?:/.test(tab?.url) ? new URL(tab.url).origin : null

function show (result) {
  const active = result.connected
  el('title').textContent = active ? '正在共享网页' : '共享当前网页'
  el('state').textContent = active ? '已连接' : '未共享'
  el('page').textContent = active ? '已共享 ' + result.count + ' 页 · ' + (origin || '当前页不支持共享') : origin || '请先切换到普通网页'
  el('share').hidden = !active || result.shared || !origin
  el('share').disabled = false
  form.hidden = active
  el('stop').hidden = !active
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
  show(await send({ kind: 'connect', tab: tab.id, origin, code }))
}
el('share').onclick = async () => {
  el('share').disabled = true
  show(await send({ kind: 'share', tab: tab.id, origin }))
}
el('stop').onclick = async () => show(await send({ kind: 'stop' }))

chrome.runtime.onMessage.addListener((msg, sender) => {
  if (sender.id === chrome.runtime.id && msg.kind === 'disconnected') show({ connected: false })
})
