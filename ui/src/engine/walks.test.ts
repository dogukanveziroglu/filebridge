import { afterEach, expect, test, vi } from 'vitest'
import type { FakeEngine } from '../fake/engine'
import { signedIn } from '../test/engine'
import { EngineError } from './errors'
import type { EngineStore } from './store'
import type { Walk } from './types'
import { mostHits, WalkFollower } from './walks'

const media = 'c_w5t2hn6p3rzd'
const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
const followers: WalkFollower[] = []
afterEach(() => {
  for (const each of followers.splice(0)) each.stop()
  store.stop()
})

async function open() {
  ;({ fake, store } = await signedIn())
}
function follow(connection: string, path: string, name: string): WalkFollower {
  const follower = new WalkFollower(store.client, { at: [{ connection, path }], find: { name } })
  followers.push(follower)
  return follower
}
const hasEnded = (follower: WalkFollower) => vi.waitFor(() => expect(follower.get().end).not.toBeNull())

/** Lets the next answers to a question about a walk get lost, after the engine has given them. */
function lose(count: number, error = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })) {
  const original = store.client.walk.bind(store.client)
  const cursors: (string | null)[] = []
  let left = count
  vi.spyOn(store.client, 'walk').mockImplementation(async (id, cursor) => {
    cursors.push(cursor)
    const answer = await original(id, cursor)
    if (left-- > 0) throw error
    return answer
  })
  return cursors
}

test('every hit is there once, in all pages, and the engine keeps nothing of it', async () => {
  await open()
  const follower = follow(media, 'masters', '')
  await hasEnded(follower)
  expect(follower.get()).toMatchObject({ end: 'done', error: null, walk: { folders: 0, files: 140, is_proven: true } })
  const paths = new Set(follower.get().hits.map(({ path }) => path))
  expect(paths.size).toBe(140)
  await vi.waitFor(() => expect(fake.walks.all).toHaveLength(0))
})

test('after a lost answer the same question gets it again', async () => {
  await open()
  const asked = lose(2)
  const seen: unknown[] = []
  const follower = follow(backup, 'daily', 'backup')
  follower.subscribe(() => seen.push(follower.get().error?.code))
  await hasEnded(follower)
  // It has said so meanwhile, and what was lost is there now.
  expect(seen).toContain('engine_unreachable')
  expect(asked.slice(0, 3)).toEqual([null, null, null])
  expect(follower.get()).toMatchObject({ end: 'done', error: null })
  expect(new Set(follower.get().hits.map(({ path }) => path)).size).toBe(90)
  expect(follower.get().hits).toHaveLength(90)
})

test('it ends when there are more hits than anybody looks through', async () => {
  await open()
  const follower = follow(media, 'thumbnails', 'thumb')
  await hasEnded(follower)
  expect(follower.get().end).toBe('full')
  expect(follower.get().hits).toHaveLength(mostHits)
  await vi.waitFor(() => expect(fake.walks.all).toHaveLength(0))
})

test('exactly as many hits as there is room for are all of them', async () => {
  await open()
  const follower = follow(media, 'thumbnails', 'thumb_01') // from 010000 to 019999
  await hasEnded(follower)
  expect(follower.get()).toMatchObject({ end: 'done' })
  expect(follower.get().hits).toHaveLength(mostHits)
})

test('whoever stops it before the engine has answered leaves no walk there', async () => {
  await open()
  fake.delay = 20
  const follower = follow(backup, '', 'a')
  follower.stop()
  expect(follower.get().end).toBe('stopped')
  const stop = vi.spyOn(store.client, 'stopWalk')
  await vi.waitFor(() => expect(stop).toHaveBeenCalled())
  await vi.waitFor(() => expect(fake.walks.all).toHaveLength(0))
  expect(follower.get()).toMatchObject({ walk: null, hits: [] })
})

test('what comes after the end changes nothing', async () => {
  await open()
  const answers: (() => void)[] = []
  const original = store.client.walk.bind(store.client)
  const ask = vi.spyOn(store.client, 'walk').mockImplementation(async (id, cursor) => {
    const answer = await original(id, cursor)
    await new Promise<void>((resolve) => answers.push(resolve))
    return answer
  })
  const follower = follow(backup, 'daily', 'backup')
  await vi.waitFor(() => expect(answers).toHaveLength(1))
  follower.stop('left')
  answers[0]?.()
  await vi.waitFor(() => expect(fake.walks.all).toHaveLength(0))
  await Promise.resolve()
  expect(follower.get()).toMatchObject({ end: 'left', walk: null, hits: [] })
  expect(ask).toHaveBeenCalledTimes(1)
})

test('it asks no more when the engine does not know it any more, or has refused it', async () => {
  await open()
  fake.walks.pace = 0
  const follower = follow(backup, '', 'a')
  await vi.waitFor(() => expect(follower.get().walk).not.toBeNull())
  fake.walks.forget()
  await hasEnded(follower)
  expect(follower.get()).toMatchObject({ end: 'broken', error: { code: 'not_found' } })

  for (let n = 0; n < 16; n++) fake.walks.start({ at: [{ connection: backup, path: '' }], count: true })
  const refused = follow(backup, '', 'a')
  await hasEnded(refused)
  expect(refused.get()).toMatchObject({ end: 'broken', walk: null, error: { code: 'in_use' } })
})

test('after the answer of the user, an old answer of the engine does not ask again', async () => {
  await open()
  const now = (state: Walk['state']): Walk => ({
    id: 'w_1', state, reason: null, folders: 1, files: 0, bytes: 0, requests: 10_000, unsized: 0, unknown: 0,
    unread: 0, problems: [], is_proven: true, hits: [], next: state === 'done' ? null : '0',
  })
  const answers: ((walk: Walk) => void)[] = []
  let hears = () => {}
  vi.spyOn(store.client, 'startWalk').mockResolvedValue(now('working'))
  vi.spyOn(store.client, 'stopWalk').mockResolvedValue()
  vi.spyOn(store.client, 'walk').mockImplementation(() => new Promise((resolve) => answers.push(resolve)))
  const goOn = vi.spyOn(store.client, 'goOnWithWalk').mockImplementation(() => new Promise((resolve) => (hears = resolve)))
  const next = async (n: number, state: Walk['state']) => {
    await vi.waitFor(() => expect(answers).toHaveLength(n))
    answers[n - 1]?.(now(state))
  }
  const follower = follow(media, '', 'a')
  await next(1, 'asks')
  await vi.waitFor(() => expect(answers).toHaveLength(2)) // on its way when the user clicks
  void follower.goOn()
  void follower.goOn()
  expect(goOn).toHaveBeenCalledTimes(1)
  answers[1]?.(now('asks'))
  await vi.waitFor(() => expect(answers).toHaveLength(3))
  expect(follower.get().isAnswered).toBe(true)
  hears()
  await Promise.resolve()
  answers[2]?.(now('asks'))
  await vi.waitFor(() => expect(answers).toHaveLength(4))
  expect(follower.get().isAnswered).toBe(true)
  await next(4, 'asks') // because of another ten thousand, or the first answer was lost
  await vi.waitFor(() => expect(follower.get().isAnswered).toBe(false))
  await next(5, 'done')
  await hasEnded(follower)
  expect(follower.get().end).toBe('done')
})
