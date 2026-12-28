import { afterEach, beforeEach, expect, test } from 'vitest'
import type { EngineStore } from '../engine/store'
import type { NewWalk, Walk } from '../engine/types'
import { signedIn } from '../test/engine'
import type { FakeEngine } from './engine'

// The rules of internal/walk that the screens go by.

const at = [{ connection: 'c_w5t2hn6p3rzd', path: 'thumbnails' }]

let fake: FakeEngine
let store: EngineStore
beforeEach(async () => {
  ;({ fake, store } = await signedIn())
})
afterEach(() => store.stop())

const start = (body: NewWalk) => store.client.startWalk(body)
const refused = (code: string) => expect.objectContaining({ code }) as Error

test('a cursor gives up what is before it, and can be used again', async () => {
  const { id, hits } = await start({ at, find: { name: 'thumb' } })
  expect(hits).toEqual([])
  const first = await store.client.walk(id, null)
  expect(first.hits).toHaveLength(500)
  const second = await store.client.walk(id, first.next)
  expect(second.hits[0]?.name).toBe('thumb_000501.webp')
  expect((await store.client.walk(id, first.next)).hits).toEqual(second.hits)
  await expect(store.client.walk(id, null)).rejects.toEqual(refused('bad_request'))
  await expect(store.client.walk(id, '9000000')).rejects.toEqual(refused('bad_request'))
})

test('it wants to know what to do, and takes nothing that it does not know', async () => {
  await expect(start({ at: [], count: true })).rejects.toEqual(refused('bad_request'))
  await expect(start({ at })).rejects.toEqual(refused('bad_request'))
  await expect(start({ at, count: true, find: {} })).rejects.toEqual(refused('bad_request'))
  await expect(start({ at, find: { larger: 1 } })).rejects.toEqual(refused('bad_request'))
  await expect(start({ at: [{ connection: 'c_none', path: '' }], count: true })).rejects.toEqual(refused('not_found'))
})

test('four are at work, and sixteen are the most', async () => {
  fake.walks.pace = 0
  const all: Walk[] = []
  for (let n = 0; n < 16; n++) all.push(await start({ at, count: true }))
  expect(all.map(({ state }) => state)).toEqual([...Array(4).fill('working'), ...Array(12).fill('waiting')])
  expect(all[4]?.reason?.code).toBe('in_use')
  await expect(start({ at, count: true })).rejects.toEqual(refused('in_use'))
  await store.client.stopWalk(all[0]?.id ?? '')
  await store.client.stopWalk('w_none')
  expect((await store.client.walk(all[4]?.id ?? '', null)).state).toBe('working')
  // One that has ended makes room.
  fake.walks.pace = 1
  expect((await store.client.walk(all[1]?.id ?? '', null)).state).toBe('done')
  await start({ at, count: true })
  await start({ at, count: true })
  await expect(store.client.walk(all[1]?.id ?? '', null)).rejects.toEqual(refused('not_found'))
})

test('a file and a folder that is not there', async () => {
  const count = async (path: string) => store.client.walk((await start({ at: [{ connection: 'local', path }], count: true })).id, null)
  expect(await count('home/user/Documents/Budget 2026.xlsx')).toMatchObject({ state: 'done', files: 1, bytes: 48_220, folders: 0 })
  expect(await count('no/such')).toMatchObject({ state: 'done', files: 0, unread: 1, problems: [{ path: 'no/such', error: { code: 'path_not_found' } }] })
})
