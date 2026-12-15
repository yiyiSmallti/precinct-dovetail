// Shared by the installer and the extension worker. Only the worker reads
// the invitation through chrome.runtime.getURL. It is not a web resource.
export const requestFile = 'alcove-connect.json'
export const relayFile = 'alcove-relay.json'
export const requestTTL = 120000

export const validPort = port => Number.isInteger(port) && port >= 1024 && port <= 65535
export const isRelay = value => value?.type === 'alcove-relay-v1' && validPort(value.port)

export function isRequest (value) {
  return ['alcove-connect-v1', 'alcove-enroll-v1'].includes(value?.type) &&
    typeof value.id === 'string' && /^[\w-]{16}$/.test(value.id) &&
    validPort(value.port) &&
    typeof value.token === 'string' && /^[\w-]{16}$/.test(value.token) &&
    typeof value.proof === 'string' && /^[\w-]{32}$/.test(value.proof) &&
    Number.isSafeInteger(value.expires)
}
