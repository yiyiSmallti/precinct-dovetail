import assert from 'node:assert/strict'
import { mkdir, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { pathToFileURL } from 'node:url'

const [op, quire, work, ...pages] = process.argv.slice(2)
const quireModule = (file) => import(pathToFileURL(path.join(quire, file)).href)
const marks = {
  docx: ['Word before revision', 'Word after revision'],
  xlsx: ['Excel before revision', 'Excel after revision'],
}

if (op === 'fixtures') {
  const [{ createDocx }, { createXlsx }] = await Promise.all([
    quireModule('plugin/lib/docx.js'), quireModule('plugin/lib/xlsx.js'),
  ])
  for (const [index, side] of ['before', 'after'].entries()) {
    const dir = path.join(work, side)
    await mkdir(dir, { recursive: true })
    await writeFile(path.join(dir, '方案.docx'), (await createDocx('# ' + marks.docx[index])).buffer)
    await writeFile(path.join(dir, '清单.xlsx'), createXlsx([{ name: 'Budget', rows: [[marks.xlsx[index], 40 + index]] }]).buffer)
  }
} else {
  const [{ Chrome, chromePath }, { Cleanup }] = await Promise.all([
    quireModule('e2e/chrome.mjs'), quireModule('e2e/harness.mjs'),
  ])
  const cleanup = new Cleanup()
  try {
    const bin = chromePath()
    assert.ok(bin, 'Chrome is required to verify the real Quire pages')
    const chrome = await Chrome.start(bin, work, cleanup)
    for (const [url, expected] of pages.map((url, i) => [url, [marks.docx, marks.xlsx, [marks.xlsx[0]]][i]])) {
      await chrome.navigate(url)
      await chrome.waitLoaded()
      const widths = await chrome.eval(`return Array.from(document.querySelectorAll('iframe'),
        frame => ({left: frame.getBoundingClientRect().left, width: frame.clientWidth, sandbox: frame.getAttribute('sandbox')}))`)
      assert.equal(widths.length, expected.length, url)
      assert.ok(widths.every(frame => frame.width > 250 && frame.sandbox === ''), JSON.stringify(widths))
      if (widths.length === 2) assert.ok(widths[0].left + widths[0].width <= widths[1].left)
      const { frameTree } = await chrome.send(chrome.session, 'Page.getFrameTree')
      const { targetInfos } = await chrome.send('', 'Target.getTargets')
      // The sandboxed srcdoc frames have opaque origins and Chrome renders
      // them out of process. Read their actual layout, not the srcdoc markup.
      const frames = targetInfos.filter(t => t.type === 'iframe' && t.parentFrameId === frameTree.frame.id)
      assert.equal(frames.length, expected.length)
      const byLabel = new Map()
      for (const { targetId } of frames) {
        const { backendNodeId } = await chrome.send(chrome.session, 'DOM.getFrameOwner', { frameId: targetId })
        const { node } = await chrome.send(chrome.session, 'DOM.describeNode', { backendNodeId })
        const label = node.attributes[node.attributes.indexOf('title') + 1]
        const { sessionId } = await chrome.send('', 'Target.attachToTarget', { targetId, flatten: true })
        const { strings, documents } = await chrome.send(sessionId, 'DOMSnapshot.captureSnapshot', { computedStyles: [] })
        byLabel.set(label, documents[0].layout.text.map(i => strings[i]).join(' '))
      }
      for (const [i, marker] of expected.entries()) {
        const text = byLabel.get(['交付前版本', '交付后版本'][i])
        assert.ok(text?.includes(marker), text)
      }
    }
    console.log('PASS: Chrome rendered Word and Excel revision pairs side by side, and the single-version Quire preview')
  } finally {
    await cleanup.run()
  }
}
