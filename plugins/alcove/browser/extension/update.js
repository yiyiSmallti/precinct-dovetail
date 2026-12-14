// The signed Alcove package replaces the unpacked folder as a unit. Read
// only our own manifest. No URL, version or code is supplied by a web page.
const alarm = 'alcove-extension-update'
const current = chrome.runtime.getManifest()
let checking = false
let reloading = false

function newer (version) {
  if (typeof version !== 'string' || !/^\d+(?:\.\d+){0,3}$/.test(version)) return false
  const next = version.split('.').map(Number)
  const prior = current.version.split('.').map(Number)
  if (next.some(n => n > 65535)) return false
  for (let i = 0; i < 4; i++) {
    const diff = (next[i] || 0) - (prior[i] || 0)
    if (diff) return diff > 0
  }
  return false
}

export function watchUpdates (idle) {
  async function check () {
    if (!idle() || checking || reloading) return
    checking = true
    try {
      const response = await fetch(chrome.runtime.getURL('manifest.json'), { cache: 'no-store' })
      if (!response.ok) return
      const disk = await response.json()
      if (!current.key || disk.key !== current.key || disk.manifest_version !== 3 || !newer(disk.version)) return
      // A pairing or tab operation can start while the file is being read.
      if (!idle()) return
      reloading = true
      chrome.runtime.reload()
    } catch {
      // The folder can be between atomic renames. Retry on the next wake.
      reloading = false
    } finally {
      checking = false
    }
  }
  chrome.alarms.onAlarm.addListener(event => { if (event.name === alarm) void check() })
  chrome.alarms.get(alarm).then(existing => {
    if (!existing) return chrome.alarms.create(alarm, { periodInMinutes: 1 })
  })
  void check()
  return check
}
