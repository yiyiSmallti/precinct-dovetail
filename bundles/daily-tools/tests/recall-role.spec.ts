import { DatabaseSync } from 'node:sqlite'
import { expect, it } from 'vitest'
import { Recall } from '../src/app/recall.ts'

it('renames the person\'s old role in the index, so what they forgot stays out of a conversation read again', async () => {
  const db = new DatabaseSync(':memory:')
  const open = () => new Recall(db, { read: async () => [], masterId: () => 'main', atomic: work => work(), diaryChanged: () => {} })
  const conversation = (updatedAt: string, texts: string[]) => ({ id: 'c1', workspace: 'w', title: 't', updatedAt,
    messages: texts.map(text => ({ role: 'user' as const, text })) })
  const first = open()
  first.takePersonal([conversation('2026-12-01T04:00:00.000Z', ['报价三万二'])])
  first.forgetDay('2026-12-01', '2026-12-02T04:00:00.000Z', { start: '2026-12-01T00:00:00.000Z', end: '2026-12-02T00:00:00.000Z' })
  first.takePersonal([conversation('2026-12-03T04:00:00.000Z', ['报价三万二', '周五开会讨论'])])
  // As an engine from before the rename left it.
  db.exec("UPDATE history SET role = '主人'; UPDATE personal_forgotten SET role = '主人'")

  const again = open()
  again.takePersonal([conversation('2026-12-04T04:00:00.000Z', ['报价三万二', '周五开会讨论'])])
  expect((await again.search({ query: '报价三万二' })).hits).toEqual([])
  expect((await again.search({ query: '周五开会讨论' })).hits.map(hit => hit.role)).toEqual(['原话'])
  db.close()
})
