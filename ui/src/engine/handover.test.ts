import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import type { FakeEngine } from '../fake/engine'
import { find } from '../fake/tree'
import { signedIn } from '../test/engine'
import { EngineError } from './errors'
import type { Given, HandOver } from './handover'
import type { EngineStore } from './store'
import type { DropPiece } from './types'

// What the screens do with it is in screens/files/upload.test.tsx, and what a real browser does in e2e/fake.upload.spec.ts.

const target = { connection: 'c_k3v7m2q9ab4x', path: 'photos' }
let fake: FakeEngine
let store: EngineStore

beforeEach(async () => {
  ;({ fake, store } = await signedIn())
  Object.assign(store.handOvers.waits, { first: 1, longest: 5 })
})
afterEach(() => store.stop())

const file = (path: string, size = 3) => ({ path, file: new File([new Uint8Array(size)], path.slice(path.lastIndexOf('/') + 1), { lastModified: Date.UTC(2024, 4, 1) }) })
/** One that has changed since somebody has chosen it. */
const changed = (path: string) => {
  const own = file(path)
  own.file.slice = () => ({ arrayBuffer: () => Promise.reject(new DOMException('changed', 'NotReadableError')) }) as unknown as Blob
  return own
}
const given = (files: Given['files'], folders: string[] = []): Given => ({ files, folders, lost: [] })
const now = () => store.handOvers.get()[0] as HandOver
const ended = () => vi.waitFor(() => expect(now().state).not.toBe('working'))
const list = () => fake.transfers.list()
/** What a transfer has got, by the paths in the drop. */
function arrived(): Record<string, string> {
  const files: Record<string, string> = {}
  const [disk] = fake.connections
  const look = (path: string, name: string) => {
    const node = disk && find(disk.tree, path)
    if (node?.kind === 'folder') for (const child of node.children.keys()) look(`${path}/${child}`, name === '' ? child : `${name}/${child}`)
    if (node?.kind === 'folder' && node.children.size === 0) files[`${name}/`] = ''
    if (node?.kind === 'file') files[name] = `${node.size} ${node.mtime}`
  }
  for (const id of fake.drops.kept) look(`home/user/filebridge/.incoming/${id}`, '')
  return files
}
const lost = new EngineError({ code: 'engine_unreachable', message: 'the engine does not answer', retryable: true })
/** Lets the engine do it, and loses its answer. */
function loseAnswer(name: 'sendPiece' | 'sendDrop' | 'makeDropFolder'): void {
  const original = store.client[name].bind(store.client) as (...args: unknown[]) => Promise<never>
  vi.spyOn(store.client, name).mockImplementationOnce(async (...args: unknown[]) => {
    await original(...args)
    throw lost
  })
}
/** The engine says nothing to these pieces, until somebody gives them up. */
function hold(isHeld: (piece: DropPiece) => boolean): void {
  const original = store.client.sendPiece.bind(store.client)
  vi.spyOn(store.client, 'sendPiece').mockImplementation((id, piece, bytes, signal) =>
    isHeld(piece) ? new Promise((_, no) => signal.addEventListener('abort', () => no(signal.reason))) : original(id, piece, bytes, signal),
  )
}
/** Whether the browser asks before the page goes. */
const asks = () => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }))

test('files go in pieces, with their folders and times, and each answer can be lost', async () => {
  for (const name of ['makeDropFolder', 'sendPiece', 'sendDrop'] as const) loseAnswer(name)
  const piece = vi.spyOn(store.client, 'sendPiece')
  expect(asks()).toBe(false)
  store.handOvers.begin({ target, on_conflict: 'skip', target_has: '2023 Garden' }, given([file('docs/film.mov', 9_000_000), file('docs/ığdır.txt'), file('none.txt', 0)], ['docs/empty']))
  expect(asks()).toBe(true)
  await ended()
  expect(asks()).toBe(false)
  expect(now()).toMatchObject({ state: 'sent', files: 3, bytes: 9_000_003, handed: 9_000_003, error: null, lost: [], renamed: [], hasFolders: true })
  const time = '2024-05-01T00:00:00.000Z'
  expect(arrived()).toEqual({ 'docs/film.mov': `9000000 ${time}`, 'docs/ığdır.txt': `3 ${time}`, 'none.txt': `0 ${time}`, 'docs/empty/': '' })
  // After the lost answer comes a smaller piece from the same place, and then larger ones again.
  expect(piece.mock.calls.slice(0, 4).map(([, { n, from }, bytes]) => [n, from, bytes.byteLength / 1024])).toEqual([[1, 0, 4096], [1, 0, 2048], [1, 2 << 20, 4096], [1, 6 << 20, 9_000_000 / 1024 - 6144]])
  expect(list()).toHaveLength(1)
  expect(list()[0]).toMatchObject({ id: now().transfer?.id, target, on_conflict: 'skip', operation: 'copy' })
  expect(store.getState().transfers.data).toHaveLength(1)
})

test('a file counts also if its disk is gone before the engine has said that it has all of it', async () => {
  const film = file('film.mov', 9_000_000)
  const gone = changed('film.mov').file
  const original = store.client.sendPiece.bind(store.client)
  let tries = 0
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (id, piece, bytes, signal) => {
    await original(id, piece, bytes, signal)
    if (piece.from + bytes.byteLength < piece.size || tries++ > 0) return
    film.file.slice = () => gone.slice()
    throw lost
  })
  store.handOvers.begin({ target }, given([film, file('a.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'sent', files: 2, lost: [] })
  expect(Object.keys(arrived()).toSorted()).toEqual(['a.txt', 'film.mov'])
})

test('it counts too if only the beginning of its last piece has got an answer, and nothing is read twice for that', async () => {
  const film = file('film.mov', 3 << 20)
  const gone = changed('film.mov').file
  const original = store.client.sendPiece.bind(store.client)
  const sizes: number[] = []
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (id, piece, bytes, signal) => {
    sizes.push(bytes.byteLength >> 10)
    await original(id, piece, bytes, signal)
    if (piece.path !== 'film.mov' || sizes.length > 1) return
    film.file.slice = () => gone.slice()
    throw lost
  })
  store.handOvers.begin({ target }, given([film, file('a.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'sent', files: 2, lost: [] })
  expect(sizes).toEqual([3072, 2048, 1024, 0])
  expect(Object.keys(arrived()).toSorted()).toEqual(['a.txt', 'film.mov'])
})

test('a line that is too slow for a piece in a minute gets smaller ones', async () => {
  const original = store.client.sendPiece.bind(store.client)
  const sizes: number[] = []
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (id, piece, bytes, signal) => {
    sizes.push(bytes.byteLength / 1024)
    if (bytes.byteLength > 300_000) throw new EngineError({ code: 'bad_request', message: 'cannot read the request body: i/o timeout', retryable: false })
    await original(id, piece, bytes, signal)
  })
  store.handOvers.begin({ target }, given([file('a.iso', 600 << 10)]))
  await ended()
  expect(now().state).toBe('sent')
  expect(sizes.slice(0, 5)).toEqual([600, 600, 600, 512, 256])
})

test('two files with one name, and names that the engine refuses, do not stop the others', async () => {
  const original = store.client.sendPiece.bind(store.client)
  vi.spyOn(store.client, 'sendPiece').mockImplementation(async (id, piece, bytes, signal) => {
    // It knows more names that are the same than the page.
    if (piece.path === 'strasse.txt') throw new EngineError({ code: 'exists', message: 'Something else has this name', retryable: false, details: { field: 'path' } })
    await original(id, piece, bytes, signal)
  })
  const names = ['a/report.pdf', 'report.pdf', 'report.pdf', 'Report.PDF', 'report (2).pdf', '.profile', '.profile', 'straße.txt', 'strasse.txt', '.filebridge-trash/x', 'fb-a.partial']
  store.handOvers.begin({ target }, given([...names.map((name) => file(name)), changed('b.txt')]))
  await ended()
  expect(now().state).toBe('sent')
  expect(Object.keys(arrived()).toSorted()).toEqual(['.profile', '.profile (2)', 'Report (3).PDF', 'a/report.pdf', 'report (2) (2).pdf', 'report (2).pdf', 'report.pdf', 'strasse (2).txt', 'straße.txt'].toSorted())
  expect(now().renamed).toHaveLength(5)
  expect(now().lost.map(({ path }) => path)).toEqual(['.filebridge-trash/x', 'fb-a.partial', 'b.txt'])
  expect(now().lost[2]?.why).toBe('it was changed or cannot be read')
  expect(now()).toMatchObject({ files: 9, bytes: 27, handed: 27 })
})

test('a second name is none that something at the target has, because nobody was asked about that', async () => {
  const files = ['report.pdf', 'Report.pdf', 'docs/a.txt', 'report (3).pdf', 'c\u0327ay.txt', 'çay.txt'].map((name) => file(name))
  store.handOvers.begin({ target, on_conflict: 'replace' }, given(files), ['report.pdf', 'REPORT (2).PDF', 'çay (2).txt', 'docs'])
  await ended()
  // What was chosen keeps its name, also if it replaces something.
  expect(Object.keys(arrived()).toSorted()).toEqual(['report.pdf', 'Report (3).pdf', 'docs/a.txt', 'report (3) (2).pdf', 'c\u0327ay.txt', 'çay (3).txt'].toSorted())
})

test('very many files that cannot be read do not draw the screen again for each of them', async () => {
  const told = vi.fn<() => void>()
  store.handOvers.subscribe(told)
  vi.spyOn(performance, 'now').mockReturnValue(0)
  store.handOvers.begin({ target }, given([...Array.from({ length: 500 }, (_, n) => changed(`${n}.txt`)), file('a.txt')]))
  await ended()
  expect(now().lost).toHaveLength(500)
  expect(now().files).toBe(1)
  expect(told.mock.calls.length).toBeLessThan(10)
})

test('what is lost or gets another name is noted in one list, and not in a new one for each of 100,000 files', async () => {
  const lists = new Set<unknown>()
  store.handOvers.subscribe(() => void lists.add(now().lost).add(now().renamed))
  let clock = 0
  vi.spyOn(performance, 'now').mockImplementation(() => (clock += 1_000)) // so that each change is told
  store.handOvers.begin({ target }, given([...Array.from({ length: 20 }, (_, n) => changed(`${n}.txt`)), ...Array.from({ length: 20 }, () => file('a.txt'))]))
  await ended()
  expect([now().lost.length, now().renamed.length]).toEqual([20, 19])
  // Of each, the empty one of the beginning and the one that has grown.
  expect(lists.size).toBeLessThanOrEqual(4)
})

test('a full disk only stops it until there is room again', async () => {
  fake.drops.room = 5
  store.handOvers.begin({ target }, given([file('a.iso', 6)]))
  await ended()
  expect(now()).toMatchObject({ state: 'failed', mayRun: false, error: { code: 'no_room' } })
  const original = store.client.createDrop.bind(store.client)
  vi.spyOn(store.client, 'createDrop').mockImplementationOnce(async (...args) => {
    const drop = await original(...args)
    fake.drops.room = 1
    return drop
  })
  store.handOvers.begin({ target }, given([file('a.iso', 5)]))
  await vi.waitFor(() => expect(now().error?.code).toBe('no_room'))
  expect(now().state).toBe('working')
  // When it goes on, nobody says any more that it does not.
  const errors: unknown[] = []
  const send = store.client.sendDrop.bind(store.client)
  vi.spyOn(store.client, 'sendDrop').mockImplementation((...args) => {
    errors.push(now().error)
    return send(...args)
  })
  fake.drops.room = 100
  await ended()
  expect(now().state).toBe('sent')
  expect(errors).toEqual([null])
})

test('nothing is copied if the engine has begun anew, or if no file could be read', async () => {
  const original = store.client.sendPiece.bind(store.client)
  vi.spyOn(store.client, 'sendPiece').mockImplementationOnce(async (...args) => {
    await original(...args)
    fake.drops.forget()
  })
  store.handOvers.begin({ target }, given([file('a.txt'), file('b.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'failed', mayRun: false, error: { code: 'not_found' } })
  // Not once more: the engine keeps room for each drop that it has begun.
  const create = vi.spyOn(store.client, 'createDrop').mockRejectedValueOnce(lost)
  store.handOvers.begin({ target }, given([file('a.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'failed', mayRun: false, error: { code: 'engine_unreachable' } })
  expect(create).toHaveBeenCalledTimes(1)
  store.handOvers.begin({ target }, given([changed('a.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'failed', error: null, lost: [{ path: 'a.txt' }] })
  expect(list()).toEqual([])
  expect(fake.drops.kept).toEqual([])
})

test('a disk that says nothing is asked again, and "Cancel" does not wait for it', async () => {
  const silent = file('a.txt')
  const slice = vi.spyOn(silent.file, 'slice').mockReturnValueOnce({ arrayBuffer: () => new Promise(() => {}) } as unknown as Blob)
  store.handOvers.waits.answer = 20
  const errors = new Set<string | undefined>()
  store.handOvers.subscribe(() => void errors.add(now().error?.message))
  store.handOvers.begin({ target }, given([silent]))
  await ended()
  expect(now()).toMatchObject({ state: 'sent', error: null, lost: [] })
  expect([...errors]).toContain('the disk with this file does not answer')

  store.handOvers.waits.answer = 90_000
  const before = fake.drops.kept.length
  slice.mockReset().mockReturnValue({ arrayBuffer: () => new Promise(() => {}) } as unknown as Blob)
  store.handOvers.begin({ target }, given([silent]))
  await vi.waitFor(() => expect(slice).toHaveBeenCalled())
  now().cancel()
  await ended()
  expect(now()).toMatchObject({ state: 'cancelled', error: null, mayRun: false })
  expect(fake.drops.kept).toHaveLength(before)
  expect(asks()).toBe(false)
})

test('a disk that is too slow for a piece in time is asked for smaller ones', async () => {
  const slow = file('a.iso', 2 << 20)
  const slice = slow.file.slice.bind(slow.file)
  const sizes: number[] = []
  vi.spyOn(slow.file, 'slice').mockImplementation((from = 0, to = 0) => {
    sizes.push((to - from) / 1024)
    return to - from > 512 << 10 ? ({ arrayBuffer: () => new Promise(() => {}) } as unknown as Blob) : slice(from, to)
  })
  store.handOvers.waits.answer = 50
  store.handOvers.begin({ target }, given([slow]))
  await vi.waitFor(() => expect(now().state).toBe('sent'), { timeout: 10_000 })
  expect(now()).toMatchObject({ handed: 2 << 20, error: null, lost: [] })
  expect(sizes.slice(0, 4)).toEqual([2048, 2048, 1024, 512])
})

test('cancelled in the middle, nothing is copied and nothing stays', async () => {
  hold(({ from }) => from > 0)
  store.handOvers.begin({ target }, given([file('a.iso', 9_000_000)]))
  await vi.waitFor(() => expect(now().handed).toBeGreaterThan(0))
  now().cancel()
  await ended()
  expect(now()).toMatchObject({ state: 'cancelled', error: null, mayRun: false })
  expect(list()).toEqual([])
  expect(fake.drops.kept).toEqual([])

  // Also if the engine says nothing more. It forgets the files by itself then.
  store.handOvers.waits.end = 20
  vi.spyOn(store.client, 'deleteDrop').mockImplementation((_, signal) => new Promise((_ok, no) => signal.addEventListener('abort', () => no(lost))))
  store.handOvers.begin({ target }, given([file('a.iso', 9_000_000)]))
  await vi.waitFor(() => expect(now().handed).toBeGreaterThan(0))
  now().cancel()
  await ended()
  expect(now()).toMatchObject({ state: 'cancelled', mayRun: false })
})

test('cancelled when the engine has just begun to copy, the transfer is cancelled too', async () => {
  const original = store.client.sendDrop.bind(store.client)
  vi.spyOn(store.client, 'sendDrop').mockImplementation(async (...args) => {
    await original(...args)
    now().cancel()
    throw lost
  })
  store.handOvers.begin({ target }, given([file('a.txt')]))
  await ended()
  expect(now().state).toBe('sent')
  expect(now().transfer?.state).toBe('cancelled')
  expect(list().map(({ state }) => state)).toEqual(['cancelled'])
})

test('an engine that says nothing more about the transfer does not hold up the end', async () => {
  store.handOvers.waits.end = 20
  const silent = (signal?: AbortSignal) => new Promise<never>((_, no) => signal?.addEventListener('abort', () => no(signal.reason)))
  vi.spyOn(store.client, 'controlTransfer').mockImplementation((_id, _action, signal) => silent(signal))
  vi.spyOn(store.client, 'transfer').mockImplementation((_id, signal) => silent(signal))
  const original = store.client.sendDrop.bind(store.client)
  const refused = new EngineError({ code: 'internal', message: 'broken', retryable: false })
  for (const isCancelled of [true, false]) {
    vi.spyOn(store.client, 'sendDrop').mockImplementationOnce(async (...args) => {
      await original(...args)
      if (isCancelled) now().cancel()
      throw isCancelled ? lost : refused
    })
    store.handOvers.begin({ target }, given([file('a.txt')]))
    await ended()
    expect(now()).toMatchObject({ state: isCancelled ? 'cancelled' : 'failed', mayRun: true })
    store.handOvers.forget(now().id)
  }
})

test('if the session ends before the last answer, nobody says that nothing was copied', async () => {
  const original = store.sendDrop.bind(store)
  vi.spyOn(store, 'sendDrop').mockImplementationOnce(async (...args) => {
    await original(...args)
    fake.endSessions()
    throw lost
  })
  store.handOvers.begin({ target }, given([file('a.txt')]))
  await ended()
  expect(now()).toMatchObject({ state: 'failed', mayRun: true })
  // The page still shows it after a new sign-in, until somebody takes it away.
  await store.signIn(fake.ticket())
  store.handOvers.forget(now().id)
  expect(store.handOvers.get()).toEqual([])
})
