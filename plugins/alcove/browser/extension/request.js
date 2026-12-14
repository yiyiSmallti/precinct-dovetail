// Shared by the installer and the extension worker. Only the worker reads
// the invitation through chrome.runtime.getURL. It is not a web resource.
export const requestFile = 'alcove-connect.json'
export const requestTTL = 120000

export function isRequest (value) {
  return value?.type === 'alcove-connect-v1' &&
    typeof value.id === 'string' && /^[\w-]{16}$/.test(value.id) &&
    Number.isInteger(value.port) && value.port >= 1024 && value.port <= 65535 &&
    typeof value.token === 'string' && /^[\w-]{16}$/.test(value.token) &&
    typeof value.proof === 'string' && /^[\w-]{32}$/.test(value.proof) &&
    Number.isSafeInteger(value.expires)
}
